package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/chunker"
	"gosync/internal/merkle"
	"gosync/internal/models"
)

type FileService struct {
	store treeStore
	// minVersionInterval is the least time between two versions of one
	// file from one device; 0 turns the limit off (PROTOCOL.md §13.6).
	minVersionInterval time.Duration
	// maxSquashWindow caps how old a version may be and still be
	// squashed (PROTOCOL.md §13.5).
	maxSquashWindow time.Duration
}

// DefaultMaxSquashWindow is MAX_SQUASH_WINDOW's default.
const DefaultMaxSquashWindow = 24 * time.Hour

func NewFileService(db *gorm.DB, broker *Broker) *FileService {
	return &FileService{store: newTreeStore(db, broker), maxSquashWindow: DefaultMaxSquashWindow}
}

// VersionRules returns MIN_VERSION_INTERVAL and MAX_SQUASH_WINDOW.
func (s *FileService) VersionRules() (minInterval, maxSquashWindow time.Duration) {
	return s.minVersionInterval, s.maxSquashWindow
}

// SetVersionRules sets MIN_VERSION_INTERVAL and MAX_SQUASH_WINDOW. Call
// it before serving.
func (s *FileService) SetVersionRules(minInterval, maxSquashWindow time.Duration) {
	s.minVersionInterval, s.maxSquashWindow = minInterval, maxSquashWindow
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
		chunks, err := w.requireContent(in.Version, "version.")
		if err != nil {
			return err
		}
		seq := w.nextSeq()
		file := models.File{
			ID:         in.ID,
			LibraryID:  libraryID,
			ParentID:   in.ParentID,
			Name:       in.Name,
			MerkleHash: merkle.FileHash([]merkle.Head{{VersionID: in.Version.ID, ContentHash: contentHash}}).String(),
			Size:       in.Version.Size,
			CreatedAt:  w.now,
			CreatedSeq: seq,
			UpdatedSeq: seq,
		}
		if err := w.tx.Create(&file).Error; err != nil {
			return err
		}
		version, err := w.insertVersion(in.ID, in.Version, nil, chunks, seq)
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
			return replayVersion(w, v, fileID, in.NewVersionInput, parents, &out)
		}
		if row.DeletedAt != nil {
			return apperror.FileDeleted()
		}

		named, err := loadVersionRows(w.tx, fileID, parents)
		if err != nil {
			return err
		}
		if len(named) != len(parents) {
			return apperror.InvalidParent("parent_version_ids must all be versions of this file").
				WithDetail("field", "parent_version_ids")
		}
		if err := s.checkVersionRate(w, fileID, deviceID); err != nil {
			return err
		}
		chunks, err := w.requireContent(in.NewVersionInput, "")
		if err != nil {
			return err
		}

		// The stored parents name no squashed version: each squashed one
		// stands for the versions it was derived from (PROTOCOL.md §13.5).
		var squashed *models.FileVersion
		if in.Squash {
			squashed, err = s.squashable(w, fileID, deviceID, named)
			if err != nil {
				return err
			}
		}
		stored, err := resolveParents(w.tx, named)
		if err != nil {
			return err
		}
		if squashed != nil {
			if stored, err = storedParents(w.tx, squashed.ID); err != nil {
				return err
			}
		}

		seq := w.nextSeq()
		version, err := w.insertVersion(fileID, in.NewVersionInput, stored, chunks, seq)
		if err != nil {
			return err
		}
		if squashed != nil {
			if err := w.squash(squashed.ID, in.ID); err != nil {
				return err
			}
			out.SquashedVersionID = &squashed.ID
		}
		// Every ancestor the request names or implies stops being a head.
		replaced := append(slices.Clone(parents), stored...)
		if err := w.tx.Exec(`DELETE FROM file_heads WHERE file_id = ? AND version_id IN ?`, fileID, replaced).Error; err != nil {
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
		// The new version is the newest head: it sets the file's size.
		if err := w.tx.Exec(`UPDATE files SET merkle_hash = ?, size = ?, updated_seq = ? WHERE id = ?`, h.String(), in.Size, seq, fileID).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventVersionCreated, eventTarget{fileID: &fileID, versionID: &in.ID},
			dto.VersionCreatedPayload{FileID: fileID, Version: version, Heads: heads, Conflict: len(heads) > 1,
				SquashedVersionID: out.SquashedVersionID}); err != nil {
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

// replayVersion answers a create whose version ID already exists. The
// stored parents are the request's with squashed versions resolved, so
// the comparison resolves the request's too.
func replayVersion(w *libraryTx, v dto.Version, fileID uuid.UUID, in dto.NewVersionInput, parents []uuid.UUID, out *dto.VersionMutation) error {
	conflict := apperror.IDConflict("a version with this id already exists with a different body")
	if v.FileID != fileID || !sameContent(v, in) {
		return conflict
	}
	named, err := loadVersionRows(w.tx, fileID, parents)
	if err != nil {
		return err
	}
	if len(named) != len(parents) {
		return conflict
	}
	want, err := resolveParents(w.tx, named)
	if err != nil {
		return err
	}
	if !slices.Equal(v.ParentVersionIDs, want) {
		return conflict
	}
	var squashed []uuid.UUID
	if err := w.tx.Raw(`SELECT id FROM file_versions WHERE squashed_into = ?`, v.ID).Scan(&squashed).Error; err != nil {
		return err
	}
	if len(squashed) > 0 {
		out.SquashedVersionID = &squashed[0]
	}
	out.Seq, out.Version = v.Seq, v
	return loadFileInto(w, fileID, &out.File)
}

// loadVersionRows loads those of ids that are versions of fileID.
func loadVersionRows(db *gorm.DB, fileID uuid.UUID, ids []uuid.UUID) ([]models.FileVersion, error) {
	var rows []models.FileVersion
	err := db.Raw(`SELECT * FROM file_versions WHERE file_id = ? AND id IN ?`, fileID, ids).Scan(&rows).Error
	return rows, err
}

// storedParents returns a version's parents as stored.
func storedParents(db *gorm.DB, id uuid.UUID) ([]uuid.UUID, error) {
	ps := []uuid.UUID{}
	err := db.Raw(`SELECT parent_id FROM file_version_parents WHERE version_id = ?`, id).Scan(&ps).Error
	sortIDs(ps)
	return ps, err
}

// resolveParents replaces each squashed version among vs with its stored
// parents. One level is enough: a version can only be squashed while it
// is a head, and a head is no version's parent, so the parents of a
// squashed version are never squashed themselves.
func resolveParents(db *gorm.DB, vs []models.FileVersion) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	for _, v := range vs {
		if v.SquashedAt == nil {
			out = append(out, v.ID)
			continue
		}
		ps, err := storedParents(db, v.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, ps...)
	}
	sortIDs(out)
	return slices.Compact(out), nil
}

// checkVersionRate refuses a version sooner than minVersionInterval after
// the same device's previous version of the file (PROTOCOL.md §13.6).
func (s *FileService) checkVersionRate(w *libraryTx, fileID, deviceID uuid.UUID) error {
	if s.minVersionInterval <= 0 {
		return nil
	}
	var last []time.Time
	if err := w.tx.Raw(`
		SELECT created_at FROM file_versions WHERE file_id = ? AND device_id = ?
		ORDER BY created_at DESC LIMIT 1`, fileID, deviceID).Scan(&last).Error; err != nil {
		return err
	}
	if len(last) == 0 {
		return nil
	}
	if wait := s.minVersionInterval - w.now.Sub(last[0]); wait > 0 {
		return apperror.RateLimited(wait).
			WithDetail("reason", "version_rate").
			WithDetail("min_interval_ms", s.minVersionInterval.Milliseconds())
	}
	return nil
}

// squashable returns the version a squash request would replace, or nil
// when the rules don't allow it, in which case the version is created
// normally (PROTOCOL.md §13.5): the request names exactly one parent; it
// is a current head, came from the same device, isn't a merge, and is
// younger than maxSquashWindow.
func (s *FileService) squashable(w *libraryTx, fileID, deviceID uuid.UUID, named []models.FileVersion) (*models.FileVersion, error) {
	if len(named) != 1 {
		return nil, nil
	}
	p := named[0]
	if p.SquashedAt != nil || p.DeviceID == nil || *p.DeviceID != deviceID || w.now.Sub(p.CreatedAt) > s.maxSquashWindow {
		return nil, nil
	}
	var facts struct {
		Head    bool
		Parents int
	}
	if err := w.tx.Raw(`
		SELECT EXISTS (SELECT 1 FROM file_heads WHERE file_id = @f AND version_id = @v) AS head,
		       (SELECT count(*) FROM file_version_parents WHERE version_id = @v) AS parents`,
		map[string]any{"f": fileID, "v": p.ID}).Scan(&facts).Error; err != nil {
		return nil, err
	}
	if !facts.Head || facts.Parents > 1 {
		return nil, nil
	}
	return &p, nil
}

// squash marks old as replaced by into and drops its chunk list, so
// content only it used is collected (PROTOCOL.md §10.4).
func (w *libraryTx) squash(old, into uuid.UUID) error {
	if err := w.tx.Exec(`UPDATE file_versions SET squashed_at = ?, squashed_into = ? WHERE id = ?`, w.now, into, old).Error; err != nil {
		return err
	}
	return w.tx.Exec(`DELETE FROM version_chunks WHERE version_id = ?`, old).Error
}

// requireContent checks a new version's content and returns its chunk
// list (PROTOCOL.md §10.1, §13.2): every chunk uploaded to this library,
// with the size it was uploaded with, and the sizes adding up to the
// version's. Without a chunk list the content is one chunk, the whole
// file. It runs under the library lock, which garbage collection also
// takes, so content can't be collected between this check and the
// version's insert.
//
// field prefixes the names of the request fields in errors.
func (w *libraryTx) requireContent(in dto.NewVersionInput, field string) ([]dto.ChunkRef, error) {
	chunks := in.Chunks
	whole := chunks == nil
	if whole {
		chunks = []dto.ChunkRef{{Hash: in.ContentHash, Size: in.Size}}
	} else {
		var total int64
		for _, c := range chunks {
			total += c.Size
		}
		bad := func(rule, msg string) error {
			return apperror.BadRequest(msg).WithDetail("field", field+"chunks").WithDetail("rule", rule)
		}
		switch {
		case total != in.Size:
			return nil, bad("chunk_sizes", fmt.Sprintf("chunk sizes add up to %d, not size %d", total, in.Size))
		case int64(len(chunks)) > maxChunks(in.Size):
			return nil, bad("chunk_count", fmt.Sprintf("a file of %d bytes has at most %d chunks", in.Size, maxChunks(in.Size)))
		case len(chunks) == 1 && chunks[0].Hash != in.ContentHash:
			return nil, bad("chunk_hash", "a single chunk is the whole file: its hash must be content_hash")
		}
	}

	distinct := make([]string, 0, len(chunks))
	seen := make(map[string]bool, len(chunks))
	for _, c := range chunks {
		if !seen[c.Hash] {
			seen[c.Hash] = true
			distinct = append(distinct, c.Hash)
		}
	}
	var rows []struct {
		Hash string
		Size int64
	}
	if err := w.tx.Raw(`
		SELECT b.hash, b.size FROM library_blobs lb JOIN blobs b ON b.hash = lb.hash
		WHERE lb.library_id = ? AND lb.hash = ANY (?::text[])`, w.libraryID, textArray(distinct)).Scan(&rows).Error; err != nil {
		return nil, err
	}
	sizes := make(map[string]int64, len(rows))
	for _, r := range rows {
		sizes[r.Hash] = r.Size
	}
	missing := []string{}
	for _, h := range distinct {
		if _, ok := sizes[h]; !ok {
			missing = append(missing, h)
		}
	}
	if len(missing) > 0 {
		return nil, apperror.ContentMissing(missing)
	}
	for i, c := range chunks {
		if sizes[c.Hash] == c.Size {
			continue
		}
		name := fmt.Sprintf("%schunks[%d].size", field, i)
		if whole {
			name = field + "size"
		}
		return nil, apperror.BadRequest("size doesn't match the uploaded content's size").
			WithDetail("field", name).WithDetail("rule", "content_size")
	}
	return chunks, nil
}

// maxChunks is the most chunks a file of size bytes can have: every chunk
// but the last is at least chunker.MinSize.
func maxChunks(size int64) int64 { return size/chunker.MinSize + 1 }

// textArray formats hex strings as a Postgres text[] literal. One array
// parameter instead of one parameter each keeps long chunk lists under
// Postgres' 65535-parameter limit.
func textArray(ss []string) string { return "{" + strings.Join(ss, ",") + "}" }

func (w *libraryTx) insertVersion(fileID uuid.UUID, in dto.NewVersionInput, parents []uuid.UUID, chunks []dto.ChunkRef, seq int64) (dto.Version, error) {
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
	// A single chunk is the whole file, whose hash the upload checked.
	// Longer lists wait for the background check (PROTOCOL.md §13.4).
	if len(chunks) == 1 {
		ok := true
		v.VerifiedAt, v.ContentOK = &w.now, &ok
	}
	if err := w.tx.Create(&v).Error; err != nil {
		return dto.Version{}, err
	}
	// New content waits for the indexer (PROTOCOL.md §20.3), which reads
	// each distinct content once.
	if err := w.tx.Exec(`INSERT INTO content_text (content_hash) VALUES (?) ON CONFLICT DO NOTHING`, v.ContentHash).Error; err != nil {
		return dto.Version{}, err
	}
	if len(parents) > 0 {
		rows := make([]models.FileVersionParent, len(parents))
		for i, p := range parents {
			rows[i] = models.FileVersionParent{VersionID: in.ID, ParentID: p}
		}
		if err := w.tx.Create(&rows).Error; err != nil {
			return dto.Version{}, err
		}
	}
	rows := make([]models.VersionChunk, len(chunks))
	var off int64
	for i, c := range chunks {
		rows[i] = models.VersionChunk{VersionID: in.ID, Idx: i, ChunkHash: c.Hash, Start: off, Size: c.Size}
		off += c.Size
	}
	if err := w.tx.CreateInBatches(&rows, 1000).Error; err != nil {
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

	// Squashed versions leave the history (PROTOCOL.md §13.5).
	query, args := `SELECT * FROM file_versions WHERE file_id = @f AND squashed_at IS NULL`, map[string]any{"f": fileID, "limit": limit + 1}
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
