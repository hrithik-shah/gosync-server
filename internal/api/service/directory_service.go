package service

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/merkle"
	"gosync/internal/models"
)

type DirectoryService struct {
	store treeStore
}

func NewDirectoryService(db *gorm.DB, broker *Broker) *DirectoryService {
	return &DirectoryService{store: newTreeStore(db, broker)}
}

// Get returns a directory, tombstones included.
func (s *DirectoryService) Get(ctx context.Context, libraryID, id uuid.UUID) (dto.Directory, error) {
	d, err := loadDirectory(s.store.db.WithContext(ctx), libraryID, id)
	if err != nil {
		return dto.Directory{}, apperror.Internal("failed to load directory", err)
	}
	if d == nil {
		return dto.Directory{}, apperror.NotFound("directory not found")
	}
	out, err := directoryDTO(s.store.db.WithContext(ctx), d)
	if err != nil {
		return dto.Directory{}, apperror.Internal("failed to load directory", err)
	}
	return out, nil
}

// Create makes a directory under the client-chosen ID. A retry with the
// same ID, parent and name returns the original result with
// created=false (PROTOCOL.md §6).
func (s *DirectoryService) Create(ctx context.Context, libraryID, deviceID uuid.UUID, in dto.CreateDirectoryInput) (dto.DirectoryMutation, bool, error) {
	if err := validateName(in.Name); err != nil {
		return dto.DirectoryMutation{}, false, err
	}

	var out dto.DirectoryMutation
	created := false
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		var existing []models.Directory
		if err := w.tx.Raw(`SELECT * FROM directories WHERE id = ?`, in.ID).Scan(&existing).Error; err != nil {
			return err
		}
		if len(existing) > 0 {
			return replayDirectoryCreate(w, &existing[0], in, &out)
		}

		if _, err := w.liveParent(in.ParentID); err != nil {
			return err
		}
		if err := w.checkNameFree(in.ParentID, in.Name, uuid.Nil); err != nil {
			return err
		}

		seq := w.nextSeq()
		dir := models.Directory{
			ID:         in.ID,
			LibraryID:  libraryID,
			ParentID:   &in.ParentID,
			Name:       in.Name,
			MerkleHash: merkle.EmptyDirHash.String(),
			CreatedAt:  w.now,
			CreatedSeq: seq,
			UpdatedSeq: seq,
		}
		if err := w.tx.Create(&dir).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventDirCreated, dirTarget(in.ID),
			dto.DirCreatedPayload{DirID: in.ID, ParentID: in.ParentID, Name: in.Name}); err != nil {
			return err
		}
		w.markDirty(in.ParentID)
		created = true
		out.Seq = seq
		w.after(func() error { return loadDirectoryInto(w, in.ID, &out.Directory) })
		return nil
	})
	return out, created, err
}

// replayDirectoryCreate answers a create whose ID already exists: the
// same request again gets the original seq; anything else is an
// id_conflict. The request is compared with the original dir_created
// event, so a retry still matches after another device renamed the
// directory; if that event was pruned, with the current state.
func replayDirectoryCreate(w *libraryTx, d *models.Directory, in dto.CreateDirectoryInput, out *dto.DirectoryMutation) error {
	conflict := apperror.IDConflict("a directory with this id already exists with a different parent or name")
	if d.LibraryID != w.libraryID || d.ParentID == nil {
		return conflict
	}
	parent, name := *d.ParentID, d.Name
	raw, err := w.createdPayload(d.CreatedSeq)
	if err != nil {
		return err
	}
	if raw != nil {
		var p dto.DirCreatedPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		parent, name = p.ParentID, p.Name
	}
	if parent != in.ParentID || name != in.Name {
		return conflict
	}
	out.Seq = d.CreatedSeq
	out.Directory, err = directoryDTO(w.tx, d)
	return err
}

// Update renames and/or moves a directory. A rename and a move in one
// request emit dir_renamed then dir_moved. Setting the current values
// again is a no-op that returns the directory's updated_seq.
func (s *DirectoryService) Update(ctx context.Context, libraryID, deviceID, id uuid.UUID, in dto.UpdateItemInput) (dto.DirectoryMutation, error) {
	if in.Name != nil {
		if err := validateName(*in.Name); err != nil {
			return dto.DirectoryMutation{}, err
		}
	}

	var out dto.DirectoryMutation
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		d, err := loadDirectory(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if d == nil {
			return apperror.NotFound("directory not found")
		}
		if d.ParentID == nil {
			return apperror.InvalidTarget("the root directory can't be renamed or moved")
		}
		if in.IfMatch != nil && *in.IfMatch != d.UpdatedSeq {
			return preconditionFailed(w, d)
		}
		if d.DeletedAt != nil {
			return apperror.DirectoryDeleted()
		}

		oldParent, newParent := *d.ParentID, *d.ParentID
		if in.ParentID != nil {
			newParent = *in.ParentID
		}
		newName := d.Name
		if in.Name != nil {
			newName = *in.Name
		}
		renamed, moved := newName != d.Name, newParent != oldParent
		if !renamed && !moved {
			out.Seq = d.UpdatedSeq
			out.Directory, err = directoryDTO(w.tx, d)
			return err
		}

		if moved {
			if _, err := w.liveParent(newParent); err != nil {
				return err
			}
			cycle, err := w.isSelfOrAncestor(id, newParent)
			if err != nil {
				return err
			}
			if cycle {
				return apperror.Cycle()
			}
		}
		if err := w.checkNameFree(newParent, newName, id); err != nil {
			return err
		}

		if renamed {
			out.Seq = w.nextSeq()
			if err := w.record(out.Seq, models.EventDirRenamed, dirTarget(id),
				dto.DirRenamedPayload{DirID: id, OldName: d.Name, NewName: newName}); err != nil {
				return err
			}
		}
		if moved {
			out.Seq = w.nextSeq()
			if err := w.record(out.Seq, models.EventDirMoved, dirTarget(id),
				dto.DirMovedPayload{DirID: id, OldParentID: oldParent, NewParentID: newParent}); err != nil {
				return err
			}
			w.markDirty(newParent)
		}
		if err := w.tx.Exec(`UPDATE directories SET name = ?, parent_id = ?, updated_seq = ? WHERE id = ?`,
			newName, newParent, out.Seq, id).Error; err != nil {
			return err
		}
		w.markDirty(oldParent)
		w.after(func() error { return loadDirectoryInto(w, id, &out.Directory) })
		return nil
	})
	return out, err
}

// Delete tombstones a directory and its live subtree with one
// dir_deleted event. Deleting a tombstone returns its original seq.
func (s *DirectoryService) Delete(ctx context.Context, libraryID, deviceID, id uuid.UUID, ifMatch *int64) (dto.DirectoryMutation, error) {
	var out dto.DirectoryMutation
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		d, err := loadDirectory(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if d == nil {
			return apperror.NotFound("directory not found")
		}
		if d.ParentID == nil {
			return apperror.InvalidTarget("the root directory can't be deleted")
		}
		if d.DeletedAt != nil {
			out.Seq = *d.DeletedSeq
			out.Directory, err = directoryDTO(w.tx, d)
			return err
		}
		if ifMatch != nil && *ifMatch != d.UpdatedSeq {
			return preconditionFailed(w, d)
		}

		seq := w.nextSeq()
		args := map[string]any{"id": id, "now": w.now, "seq": seq}
		// Files first: the CTE walks live directories, which the second
		// statement tombstones.
		const subtree = `WITH RECURSIVE sub AS (
				SELECT id FROM directories WHERE id = @id
				UNION ALL
				SELECT d.id FROM directories d JOIN sub ON d.parent_id = sub.id WHERE d.deleted_at IS NULL
			)`
		if err := w.tx.Exec(subtree+`
			UPDATE files SET deleted_at = @now, deleted_seq = @seq, updated_seq = @seq
			WHERE parent_id IN (SELECT id FROM sub) AND deleted_at IS NULL`, args).Error; err != nil {
			return err
		}
		if err := w.tx.Exec(subtree+`
			UPDATE directories SET deleted_at = @now, deleted_seq = @seq, updated_seq = @seq
			WHERE id IN (SELECT id FROM sub)`, args).Error; err != nil {
			return err
		}
		if err := w.record(seq, models.EventDirDeleted, dirTarget(id), dto.DirDeletedPayload{DirID: id}); err != nil {
			return err
		}
		w.markDirty(*d.ParentID)
		out.Seq = seq
		w.after(func() error { return loadDirectoryInto(w, id, &out.Directory) })
		return nil
	})
	return out, err
}

// Restore brings back a deleted directory and the part of its subtree
// that was deleted with it, optionally under another parent or name.
// Restoring a live directory is a no-op.
func (s *DirectoryService) Restore(ctx context.Context, libraryID, deviceID, id uuid.UUID, in dto.RestoreInput) (dto.DirectoryMutation, error) {
	if in.Name != nil {
		if err := validateName(*in.Name); err != nil {
			return dto.DirectoryMutation{}, err
		}
	}

	var out dto.DirectoryMutation
	err := s.store.write(ctx, libraryID, &deviceID, func(w *libraryTx) error {
		d, err := loadDirectory(w.tx, libraryID, id)
		if err != nil {
			return err
		}
		if d == nil {
			return apperror.NotFound("directory not found")
		}
		if d.DeletedAt == nil {
			out.Seq = d.UpdatedSeq
			out.Directory, err = directoryDTO(w.tx, d)
			return err
		}

		parent, name := *d.ParentID, d.Name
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

		// Place it first, while it is still a tombstone: the live-name
		// unique index would reject the old name if it is now taken.
		if err := w.tx.Exec(`UPDATE directories SET parent_id = ?, name = ? WHERE id = ?`, parent, name, id).Error; err != nil {
			return err
		}

		seq := w.nextSeq()
		args := map[string]any{"id": id, "deleted": *d.DeletedSeq, "seq": seq}
		// Only the subtree below this directory that the same delete
		// tombstoned: if an ancestor's delete took it, the ancestor and
		// its other children stay deleted.
		const subtree = `WITH RECURSIVE sub AS (
				SELECT id FROM directories WHERE id = @id
				UNION ALL
				SELECT d.id FROM directories d JOIN sub ON d.parent_id = sub.id WHERE d.deleted_seq = @deleted
			)`
		if err := w.tx.Exec(subtree+`
			UPDATE files SET deleted_at = NULL, deleted_seq = NULL, updated_seq = @seq
			WHERE parent_id IN (SELECT id FROM sub) AND deleted_seq = @deleted`, args).Error; err != nil {
			return err
		}
		if err := w.tx.Exec(subtree+`
			UPDATE directories SET deleted_at = NULL, deleted_seq = NULL, updated_seq = @seq
			WHERE id IN (SELECT id FROM sub)`, args).Error; err != nil {
			return err
		}
		if err := w.recomputeSubtree(id); err != nil {
			return err
		}
		if err := w.record(seq, models.EventDirRestored, dirTarget(id),
			dto.DirRestoredPayload{DirID: id, ParentID: parent, Name: name}); err != nil {
			return err
		}
		w.markDirty(parent)
		out.Seq = seq
		w.after(func() error { return loadDirectoryInto(w, id, &out.Directory) })
		return nil
	})
	return out, err
}

type childCursor struct {
	Name string    `json:"n"`
	Kind string    `json:"k"`
	ID   uuid.UUID `json:"i"`
}

// ListChildren lists a directory's children ordered by name (byte
// order), then type and id.
func (s *DirectoryService) ListChildren(ctx context.Context, libraryID, id uuid.UUID, cursor string, limit int, includeDeleted bool) (dto.ChildPage, error) {
	db := s.store.db.WithContext(ctx)
	d, err := loadDirectory(db, libraryID, id)
	if err != nil {
		return dto.ChildPage{}, apperror.Internal("failed to load directory", err)
	}
	if d == nil {
		return dto.ChildPage{}, apperror.NotFound("directory not found")
	}

	args := map[string]any{"p": id, "all": includeDeleted, "limit": limit + 1}
	where := ""
	if cursor != "" {
		var c childCursor
		if err := decodeCursor(cursor, &c); err != nil {
			return dto.ChildPage{}, err
		}
		where = `WHERE (c.name COLLATE "C", c.kind, c.id) > (@cn COLLATE "C", @ck, @ci)`
		args["cn"], args["ck"], args["ci"] = c.Name, c.Kind, c.ID
	}
	var rows []childCursor
	err = db.Raw(`
		SELECT c.kind, c.id, c.name FROM (
			SELECT 'directory' AS kind, id, name FROM directories WHERE parent_id = @p AND (@all OR deleted_at IS NULL)
			UNION ALL
			SELECT 'file', id, name FROM files WHERE parent_id = @p AND (@all OR deleted_at IS NULL)
		) c `+where+`
		ORDER BY c.name COLLATE "C", c.kind, c.id
		LIMIT @limit`, args).Scan(&rows).Error
	if err != nil {
		return dto.ChildPage{}, apperror.Internal("failed to list children", err)
	}

	page := dto.ChildPage{Entries: []dto.ChildEntry{}}
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextCursor = encodeCursor(rows[len(rows)-1])
	}

	var dirIDs, fileIDs []uuid.UUID
	for _, r := range rows {
		if r.Kind == "directory" {
			dirIDs = append(dirIDs, r.ID)
		} else {
			fileIDs = append(fileIDs, r.ID)
		}
	}
	dirs := map[uuid.UUID]dto.Directory{}
	if len(dirIDs) > 0 {
		var ds []models.Directory
		if err := db.Raw(`SELECT * FROM directories WHERE id IN ?`, dirIDs).Scan(&ds).Error; err != nil {
			return dto.ChildPage{}, apperror.Internal("failed to load directories", err)
		}
		converted, err := directoriesToDTO(db, ds)
		if err != nil {
			return dto.ChildPage{}, apperror.Internal("failed to load directories", err)
		}
		for _, d := range converted {
			dirs[d.ID] = d
		}
	}
	files := map[uuid.UUID]dto.File{}
	if len(fileIDs) > 0 {
		var fs []models.File
		if err := db.Raw(`SELECT * FROM files WHERE id IN ?`, fileIDs).Scan(&fs).Error; err != nil {
			return dto.ChildPage{}, apperror.Internal("failed to load files", err)
		}
		converted, err := filesToDTO(db, fs)
		if err != nil {
			return dto.ChildPage{}, apperror.Internal("failed to load files", err)
		}
		for _, f := range converted {
			files[f.ID] = f
		}
	}

	for _, r := range rows {
		if r.Kind == "directory" {
			d := dirs[r.ID]
			page.Entries = append(page.Entries, dto.ChildEntry{Type: "directory", Directory: &d})
		} else {
			f := files[r.ID]
			page.Entries = append(page.Entries, dto.ChildEntry{Type: "file", File: &f})
		}
	}
	return page, nil
}

func loadDirectoryInto(w *libraryTx, id uuid.UUID, dst *dto.Directory) error {
	d, err := loadDirectory(w.tx, w.libraryID, id)
	if err != nil {
		return err
	}
	*dst, err = directoryDTO(w.tx, d)
	return err
}

// preconditionFailed reports a failed If-Match with the directory as it
// is now.
func preconditionFailed(w *libraryTx, d *models.Directory) error {
	current, err := directoryDTO(w.tx, d)
	if err != nil {
		return err
	}
	return apperror.PreconditionFailed(current)
}
