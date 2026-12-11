package service

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/merkle"
	"gosync/internal/models"
)

type FileService struct {
	store treeStore
}

func NewFileService(db *gorm.DB, broker *Broker) *FileService {
	return &FileService{store: newTreeStore(db, broker)}
}

// Get returns a file with its heads, tombstones included.
func (s *FileService) Get(ctx context.Context, libraryID, id uuid.UUID) (dto.File, error) {
	f, err := loadFile(s.store.db.WithContext(ctx), libraryID, id)
	if err != nil {
		return dto.File{}, apperror.Internal("failed to load file", err)
	}
	if f == nil {
		return dto.File{}, apperror.NotFound("file not found")
	}
	return *f, nil
}

// Create makes a file with its first version. A retry with the same IDs
// and body returns the original result with created=false.
func (s *FileService) Create(ctx context.Context, libraryID, deviceID uuid.UUID, in dto.CreateFileInput) (dto.FileMutation, bool, error) {
	if err := validateName(in.Name); err != nil {
		return dto.FileMutation{}, false, err
	}
	in.Version.Mtime = normalizeTime(in.Version.Mtime)

	var out dto.FileMutation
	created := false
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		var existing []models.File
		if err := w.tx.Raw(`SELECT * FROM files WHERE id = ?`, in.ID).Scan(&existing).Error; err != nil {
			return err
		}
		if len(existing) > 0 {
			return replayFileCreate(w, &existing[0], in, &out)
		}
		taken, err := versionExists(w.tx, in.Version.ID)
		if err != nil {
			return err
		}
		if taken {
			return apperror.IDConflict("version id is already in use")
		}

		if _, err := w.liveParent(in.ParentID); err != nil {
			return err
		}
		if err := w.checkNameFree(in.ParentID, in.Name, uuid.Nil); err != nil {
			return err
		}

		contentHash, err := merkle.ParseHash(in.Version.ContentHash)
		if err != nil {
			return apperror.BadRequest("invalid content_hash").WithDetail("field", "version.content_hash")
		}
		if err := w.requireContent(in.Version, "version.size"); err != nil {
			return err
		}
		seq := w.nextSeq()
		file := models.File{
			ID:         in.ID,
			LibraryID:  libraryID,
			ParentID:   in.ParentID,
			Name:       in.Name,
			MerkleHash: merkle.FileHash([]merkle.Head{{VersionID: in.Version.ID, ContentHash: contentHash}}).String(),
			CreatedAt:  w.now,
			CreatedSeq: seq,
			UpdatedSeq: seq,
		}
		if err := w.tx.Create(&file).Error; err != nil {
			return err
		}
		version, err := w.insertVersion(in.ID, in.Version, nil, seq)
		if err != nil {
			return err
		}
		if err := w.tx.Create(&models.FileHead{FileID: in.ID, VersionID: in.Version.ID}).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventFileCreated, eventTarget{fileID: &in.ID, versionID: &in.Version.ID},
			dto.FileCreatedPayload{FileID: in.ID, ParentID: in.ParentID, Name: in.Name, Version: version}); err != nil {
			return err
		}
		w.markDirty(in.ParentID)
		created = true
		out.Seq = seq
		w.after(func() error { return loadFileInto(w, in.ID, &out.File) })
		return nil
	})
	return out, created, err
}

// replayFileCreate answers a create whose file ID already exists,
// comparing the request with the original file_created event (or, if it
// was pruned, the current state).
func replayFileCreate(w *libraryTx, f *models.File, in dto.CreateFileInput, out *dto.FileMutation) error {
	conflict := apperror.IDConflict("a file with this id already exists with a different body")
	if f.LibraryID != w.libraryID {
		return conflict
	}
	raw, err := w.createdPayload(f.CreatedSeq)
	if err != nil {
		return err
	}
	var original dto.FileCreatedPayload
	if raw != nil {
		if err := json.Unmarshal(raw, &original); err != nil {
			return err
		}
	} else {
		original.ParentID, original.Name = f.ParentID, f.Name
		vs, err := loadVersions(w.tx, []uuid.UUID{in.Version.ID})
		if err != nil {
			return err
		}
		original.Version = vs[in.Version.ID]
	}
	v := original.Version
	if original.ParentID != in.ParentID || original.Name != in.Name ||
		v.ID != in.Version.ID || v.FileID != in.ID || !sameContent(v, in.Version) {
		return conflict
	}

	current, err := loadFile(w.tx, w.libraryID, f.ID)
	if err != nil {
		return err
	}
	out.Seq, out.File = f.CreatedSeq, *current
	return nil
}

// Update renames and/or moves a file. It never creates a version.
func (s *FileService) Update(ctx context.Context, libraryID, deviceID, id uuid.UUID, in dto.UpdateItemInput) (dto.FileMutation, error) {
	if in.Name != nil {
		if err := validateName(*in.Name); err != nil {
			return dto.FileMutation{}, err
		}
	}

	var out dto.FileMutation
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		f, err := loadFile(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if f == nil {
			return apperror.NotFound("file not found")
		}
		if in.IfMatch != nil && *in.IfMatch != f.UpdatedSeq {
			return apperror.PreconditionFailed(f)
		}
		if f.DeletedAt != nil {
			return apperror.FileDeleted()
		}

		oldParent, newParent := f.ParentID, f.ParentID
		if in.ParentID != nil {
			newParent = *in.ParentID
		}
		newName := f.Name
		if in.Name != nil {
			newName = *in.Name
		}
		renamed, moved := newName != f.Name, newParent != oldParent
		if !renamed && !moved {
			out.Seq, out.File = f.UpdatedSeq, *f
			return nil
		}

		if moved {
			if _, err := w.liveParent(newParent); err != nil {
				return err
			}
		}
		if err := w.checkNameFree(newParent, newName, id); err != nil {
			return err
		}

		if renamed {
			out.Seq = w.nextSeq()
			if err := w.record(out.Seq, models.EventFileRenamed, fileTarget(id),
				dto.FileRenamedPayload{FileID: id, OldName: f.Name, NewName: newName}); err != nil {
				return err
			}
		}
		if moved {
			out.Seq = w.nextSeq()
			if err := w.record(out.Seq, models.EventFileMoved, fileTarget(id),
				dto.FileMovedPayload{FileID: id, OldParentID: oldParent, NewParentID: newParent}); err != nil {
				return err
			}
			w.markDirty(newParent)
		}
		if err := w.tx.Exec(`UPDATE files SET name = ?, parent_id = ?, updated_seq = ? WHERE id = ?`,
			newName, newParent, out.Seq, id).Error; err != nil {
			return err
		}
		w.markDirty(oldParent)
		w.after(func() error { return loadFileInto(w, id, &out.File) })
		return nil
	})
	return out, err
}

// Delete tombstones a file. Deleting a tombstone returns its original
// seq.
func (s *FileService) Delete(ctx context.Context, libraryID, deviceID, id uuid.UUID, ifMatch *int64) (dto.FileMutation, error) {
	var out dto.FileMutation
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		row, err := loadFileRow(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if row == nil {
			return apperror.NotFound("file not found")
		}
		if row.DeletedAt != nil {
			out.Seq = *row.DeletedSeq
			return loadFileInto(w, id, &out.File)
		}
		if ifMatch != nil && *ifMatch != row.UpdatedSeq {
			current, err := loadFile(w.tx, libraryID, id)
			if err != nil {
				return err
			}
			return apperror.PreconditionFailed(current)
		}

		seq := w.nextSeq()
		if err := w.tx.Exec(`UPDATE files SET deleted_at = ?, deleted_seq = ?, updated_seq = ? WHERE id = ?`,
			w.now, seq, seq, id).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventFileDeleted, fileTarget(id), dto.FileDeletedPayload{FileID: id}); err != nil {
			return err
		}
		w.markDirty(row.ParentID)
		out.Seq = seq
		w.after(func() error { return loadFileInto(w, id, &out.File) })
		return nil
	})
	return out, err
}

// Restore brings back a deleted file, optionally under another parent or
// name. Restoring a live file is a no-op.
func (s *FileService) Restore(ctx context.Context, libraryID, deviceID, id uuid.UUID, in dto.RestoreInput) (dto.FileMutation, error) {
	if in.Name != nil {
		if err := validateName(*in.Name); err != nil {
			return dto.FileMutation{}, err
		}
	}

	var out dto.FileMutation
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		f, err := loadFile(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if f == nil {
			return apperror.NotFound("file not found")
		}
		if f.DeletedAt == nil {
			out.Seq, out.File = f.UpdatedSeq, *f
			return nil
		}

		parent, name := f.ParentID, f.Name
		if in.ParentID != nil {
			parent = *in.ParentID
		}
		if in.Name != nil {
			name = *in.Name
		}
		if _, err := w.liveParent(parent); err != nil {
			return err
		}
		if err := w.checkNameFree(parent, name, id); err != nil {
			return err
		}

		seq := w.nextSeq()
		if err := w.tx.Exec(`
			UPDATE files SET parent_id = ?, name = ?, deleted_at = NULL, deleted_seq = NULL, updated_seq = ?
			WHERE id = ?`, parent, name, seq, id).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventFileRestored, fileTarget(id),
			dto.FileRestoredPayload{FileID: id, ParentID: parent, Name: name, Heads: f.Heads}); err != nil {
			return err
		}
		w.markDirty(parent)
		out.Seq = seq
		w.after(func() error { return loadFileInto(w, id, &out.File) })
		return nil
	})
	return out, err
}

// CreateVersion adds a version to the file's DAG and applies the head
// rule (PROTOCOL.md §2.1):
//
//	heads := (heads − parent_version_ids) ∪ {new}
//
// A stale parent is never rejected: it makes a fork.
func (s *FileService) CreateVersion(ctx context.Context, libraryID, deviceID, fileID uuid.UUID, in dto.CreateVersionInput) (dto.VersionMutation, bool, error) {
	in.Mtime = normalizeTime(in.Mtime)
	parents := slices.Clone(in.ParentVersionIDs)
	sortIDs(parents)

	var out dto.VersionMutation
	created := false
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		row, err := loadFileRow(w.tx, libraryID, fileID)
		if err != nil {
			return err
		}
		if row == nil {
			return apperror.NotFound("file not found")
		}

		vs, err := loadVersions(w.tx, []uuid.UUID{in.ID})
		if err != nil {
			return err
		}
		if v, ok := vs[in.ID]; ok {
			if v.FileID != fileID || !sameContent(v, in.NewVersionInput) || !slices.Equal(v.ParentVersionIDs, parents) {
				return apperror.IDConflict("a version with this id already exists with a different body")
			}
			out.Seq, out.Version = v.Seq, v
			return loadFileInto(w, fileID, &out.File)
		}
		if row.DeletedAt != nil {
			return apperror.FileDeleted()
		}

		var known int64
		if err := w.tx.Raw(`SELECT count(*) FROM file_versions WHERE file_id = ? AND id IN ?`, fileID, parents).
			Scan(&known).Error; err != nil {
			return err
		}
		if known != int64(len(parents)) {
			return apperror.InvalidParent("parent_version_ids must all be versions of this file").
				WithDetail("field", "parent_version_ids")
		}
		if err := w.requireContent(in.NewVersionInput, "size"); err != nil {
			return err
		}

		seq := w.nextSeq()
		version, err := w.insertVersion(fileID, in.NewVersionInput, parents, seq)
		if err != nil {
			return err
		}
		if err := w.tx.Exec(`DELETE FROM file_heads WHERE file_id = ? AND version_id IN ?`, fileID, parents).Error; err != nil {
			return err
		}
		if err := w.tx.Create(&models.FileHead{FileID: fileID, VersionID: in.ID}).Error; err != nil {
			return err
		}

		var heads []uuid.UUID
		if err := w.tx.Raw(`SELECT version_id FROM file_heads WHERE file_id = ?`, fileID).Scan(&heads).Error; err != nil {
			return err
		}
		sortIDs(heads)
		h, err := computeFileHash(w.tx, fileID)
		if err != nil {
			return err
		}
		if err := w.tx.Exec(`UPDATE files SET merkle_hash = ?, updated_seq = ? WHERE id = ?`, h.String(), seq, fileID).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventVersionCreated, eventTarget{fileID: &fileID, versionID: &in.ID},
			dto.VersionCreatedPayload{FileID: fileID, Version: version, Heads: heads, Conflict: len(heads) > 1}); err != nil {
			return err
		}
		w.markDirty(row.ParentID)
		created = true
		out.Seq, out.Version = seq, version
		w.after(func() error { return loadFileInto(w, fileID, &out.File) })
		return nil
	})
	return out, created, err
}

// requireContent checks that the library has uploaded the version's
// content and that its size matches (PROTOCOL.md §10.1). It runs under
// the library lock, which garbage collection also takes, so the content
// can't be collected between this check and the version's insert.
func (w *libraryTx) requireContent(in dto.NewVersionInput, sizeField string) error {
	var sizes []int64
	if err := w.tx.Raw(`
		SELECT b.size FROM library_blobs lb JOIN blobs b ON b.hash = lb.hash
		WHERE lb.library_id = ? AND lb.hash = ?`, w.libraryID, in.ContentHash).Scan(&sizes).Error; err != nil {
		return err
	}
	if len(sizes) == 0 {
		return apperror.ContentMissing([]string{in.ContentHash})
	}
	if sizes[0] != in.Size {
		return apperror.BadRequest("size doesn't match the uploaded content's size").
			WithDetail("field", sizeField).WithDetail("rule", "content_size")
	}
	return nil
}

func (w *libraryTx) insertVersion(fileID uuid.UUID, in dto.NewVersionInput, parents []uuid.UUID, seq int64) (dto.Version, error) {
	v := models.FileVersion{
		ID:          in.ID,
		FileID:      fileID,
		Size:        in.Size,
		ContentHash: in.ContentHash,
		Mtime:       in.Mtime,
		DeviceID:    w.deviceID,
		CreatedAt:   w.now,
		Seq:         seq,
	}
	if err := w.tx.Create(&v).Error; err != nil {
		return dto.Version{}, err
	}
	for _, p := range parents {
		if err := w.tx.Create(&models.FileVersionParent{VersionID: in.ID, ParentID: p}).Error; err != nil {
			return dto.Version{}, err
		}
	}
	// Phase 2 manifests have one chunk: the whole file (PROTOCOL.md §10).
	if err := w.tx.Create(&models.VersionChunk{VersionID: in.ID, Idx: 0, ChunkHash: in.ContentHash, Start: 0, Size: in.Size}).Error; err != nil {
		return dto.Version{}, err
	}
	if parents == nil {
		parents = []uuid.UUID{}
	}
	return dto.Version{
		ID:               v.ID,
		FileID:           fileID,
		ParentVersionIDs: parents,
		Size:             v.Size,
		ContentHash:      v.ContentHash,
		Mtime:            v.Mtime,
		DeviceID:         v.DeviceID,
		CreatedAt:        v.CreatedAt,
		Seq:              seq,
	}, nil
}

type versionCursor struct {
	Seq int64 `json:"s"`
}

// ListVersions returns the file's whole DAG, newest first.
func (s *FileService) ListVersions(ctx context.Context, libraryID, fileID uuid.UUID, cursor string, limit int) (dto.VersionPage, error) {
	db := s.store.db.WithContext(ctx)
	f, err := loadFile(db, libraryID, fileID)
	if err != nil {
		return dto.VersionPage{}, apperror.Internal("failed to load file", err)
	}
	if f == nil {
		return dto.VersionPage{}, apperror.NotFound("file not found")
	}

	query, args := `SELECT * FROM file_versions WHERE file_id = @f`, map[string]any{"f": fileID, "limit": limit + 1}
	if cursor != "" {
		var c versionCursor
		if err := decodeCursor(cursor, &c); err != nil {
			return dto.VersionPage{}, err
		}
		query += ` AND seq < @before`
		args["before"] = c.Seq
	}
	var rows []models.FileVersion
	if err := db.Raw(query+` ORDER BY seq DESC LIMIT @limit`, args).Scan(&rows).Error; err != nil {
		return dto.VersionPage{}, apperror.Internal("failed to list versions", err)
	}

	page := dto.VersionPage{Versions: []dto.Version{}, Heads: make([]uuid.UUID, len(f.Heads))}
	for i, h := range f.Heads {
		page.Heads[i] = h.ID
	}
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextCursor = encodeCursor(versionCursor{Seq: rows[len(rows)-1].Seq})
	}
	byID, err := versionsToDTO(db, rows)
	if err != nil {
		return dto.VersionPage{}, apperror.Internal("failed to load versions", err)
	}
	for _, r := range rows {
		page.Versions = append(page.Versions, byID[r.ID])
	}
	return page, nil
}

// GetVersion returns one version of a file.
func (s *FileService) GetVersion(ctx context.Context, libraryID, fileID, versionID uuid.UUID) (dto.Version, error) {
	db := s.store.db.WithContext(ctx)
	f, err := loadFileRow(db, libraryID, fileID)
	if err != nil {
		return dto.Version{}, apperror.Internal("failed to load file", err)
	}
	vs, err := loadVersions(db, []uuid.UUID{versionID})
	if err != nil {
		return dto.Version{}, apperror.Internal("failed to load version", err)
	}
	v, ok := vs[versionID]
	if f == nil || !ok || v.FileID != fileID {
		return dto.Version{}, apperror.NotFound("version not found")
	}
	return v, nil
}

func versionExists(db *gorm.DB, id uuid.UUID) (bool, error) {
	var n int64
	err := db.Raw(`SELECT count(*) FROM file_versions WHERE id = ?`, id).Scan(&n).Error
	return n > 0, err
}

func sameContent(v dto.Version, in dto.NewVersionInput) bool {
	return v.Size == in.Size && v.ContentHash == in.ContentHash && v.Mtime.Equal(in.Mtime)
}

// normalizeTime matches what Postgres stores (UTC, microseconds), so a
// replayed request compares equal to the stored row.
func normalizeTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Microsecond)
}

func loadFileInto(w *libraryTx, id uuid.UUID, dst *dto.File) error {
	f, err := loadFile(w.tx, w.libraryID, id)
	if err != nil {
		return err
	}
	*dst = *f
	return nil
}
