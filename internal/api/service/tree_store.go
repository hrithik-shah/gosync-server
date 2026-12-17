package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/database"
	"gosync/internal/merkle"
	"gosync/internal/models"
)

// treeStore is the data access shared by the directory, file and sync
// services.
type treeStore struct {
	db     *gorm.DB
	broker *Broker
	now    func() time.Time
}

func newTreeStore(db *gorm.DB, broker *Broker) treeStore {
	return treeStore{db: db, broker: broker, now: time.Now}
}

// libraryTx is one write transaction on a library. It holds the
// library's row lock for its whole life, which
//   - hands out gap-free seqs in commit order (PROTOCOL.md §3.1): the next
//     writer can't read event_seq until this transaction commits;
//   - serializes Merkle updates, so recomputing ancestors never races.
type libraryTx struct {
	tx        *gorm.DB
	libraryID uuid.UUID
	deviceID  *uuid.UUID
	start     int64 // event_seq when the transaction began
	seq       int64 // last seq allocated
	now       time.Time

	dirty  map[uuid.UUID]struct{} // directories whose hash chain to the root must be recomputed
	onDone []func() error
}

// write runs fn in a library write transaction, then brings Merkle
// hashes up to date, stores the new event_seq and commits. Watchers are
// notified after the commit.
func (s treeStore) write(ctx context.Context, libraryID uuid.UUID, deviceID *uuid.UUID, fn func(*libraryTx) error) error {
	var w *libraryTx
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var head []int64
		if err := tx.Raw(`SELECT event_seq FROM libraries WHERE id = ? FOR UPDATE`, libraryID).Scan(&head).Error; err != nil {
			return err
		}
		if len(head) == 0 {
			return apperror.NotFound("library not found")
		}
		w = &libraryTx{
			tx:        tx,
			libraryID: libraryID,
			deviceID:  deviceID,
			start:     head[0],
			seq:       head[0],
			// Postgres keeps microseconds; truncating here makes event
			// payloads and later reads agree.
			now:   s.now().UTC().Truncate(time.Microsecond),
			dirty: map[uuid.UUID]struct{}{},
		}
		if err := fn(w); err != nil {
			return err
		}
		if err := w.updateHashes(); err != nil {
			return err
		}
		for _, f := range w.onDone {
			if err := f(); err != nil {
				return err
			}
		}
		if w.seq != w.start {
			if err := tx.Exec(`UPDATE libraries SET event_seq = ? WHERE id = ?`, w.seq, libraryID).Error; err != nil {
				return err
			}
			if err := queuePushes(tx, libraryID, w.seq, deviceID); err != nil {
				return err
			}
			return notifyHead(tx, libraryID, w.seq)
		}
		return nil
	})
	if err != nil {
		return wrapWriteError(err)
	}
	// This instance's watchers hear at once; other instances' through
	// the notification sent on commit (ListenHeads).
	if w.seq != w.start && s.broker != nil {
		s.broker.Publish(libraryID, w.seq)
	}
	return nil
}

// wrapWriteError maps a concurrent create of the same client ID in
// another library (a primary-key race the pre-checks can't see) to
// id_conflict, and anything unexpected to a 500.
func wrapWriteError(err error) error {
	for _, pk := range []string{"directories_pkey", "files_pkey", "file_versions_pkey"} {
		if database.IsUniqueViolation(err, pk) {
			return apperror.IDConflict("id is already in use")
		}
	}
	return wrapInternal(err, "failed to write")
}

func (w *libraryTx) nextSeq() int64 {
	w.seq++
	return w.seq
}

// after registers f to run once hashes are current, still inside the
// transaction: the place to load the response.
func (w *libraryTx) after(f func() error) { w.onDone = append(w.onDone, f) }

// markDirty schedules dirID and its ancestors for hash recomputation.
// Mark the parent of whatever changed: an item's own name and placement
// are part of its parent's hash, not its own.
func (w *libraryTx) markDirty(dirID uuid.UUID) { w.dirty[dirID] = struct{}{} }

type eventTarget struct {
	dirID     *uuid.UUID
	fileID    *uuid.UUID
	versionID *uuid.UUID
}

func dirTarget(id uuid.UUID) eventTarget  { return eventTarget{dirID: &id} }
func fileTarget(id uuid.UUID) eventTarget { return eventTarget{fileID: &id} }

func (w *libraryTx) record(seq int64, typ models.EventType, target eventTarget, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return w.tx.Create(&models.Event{
		LibraryID: w.libraryID,
		Seq:       seq,
		Type:      typ,
		FileID:    target.fileID,
		DirID:     target.dirID,
		VersionID: target.versionID,
		DeviceID:  w.deviceID,
		Payload:   data,
		CreatedAt: w.now,
	}).Error
}

// createdPayload returns the payload of the event at seq, or nil if it
// was pruned.
func (w *libraryTx) createdPayload(seq int64) (json.RawMessage, error) {
	var rows []struct{ Payload json.RawMessage }
	err := w.tx.Raw(`SELECT payload FROM events WHERE library_id = ? AND seq = ?`, w.libraryID, seq).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0].Payload, nil
}

// ── placement checks ──

// liveParent returns the directory parentID if it is live and in this
// library.
func (w *libraryTx) liveParent(parentID uuid.UUID) (*models.Directory, error) {
	d, err := loadDirectory(w.tx, w.libraryID, parentID)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, apperror.NotFound("parent directory not found").WithDetail("parent_id", parentID)
	}
	if d.DeletedAt != nil {
		return nil, apperror.ParentDeleted()
	}
	return d, nil
}

// checkNameFree fails with name_conflict if a live item other than self
// already has name in parentID. Files and directories share one
// namespace per directory (PROTOCOL.md §1).
func (w *libraryTx) checkNameFree(parentID uuid.UUID, name string, self uuid.UUID) error {
	var hit []struct {
		Kind string
		ID   uuid.UUID
	}
	err := w.tx.Raw(`
		SELECT 'directory' AS kind, id FROM directories WHERE parent_id = @p AND name = @n AND deleted_at IS NULL AND id <> @self
		UNION ALL
		SELECT 'file', id FROM files WHERE parent_id = @p AND name = @n AND deleted_at IS NULL AND id <> @self
		LIMIT 1`,
		map[string]any{"p": parentID, "n": name, "self": self}).Scan(&hit).Error
	if err != nil {
		return err
	}
	if len(hit) > 0 {
		return apperror.NameConflict(hit[0].Kind, hit[0].ID)
	}
	return nil
}

// isSelfOrAncestor reports whether dirID is target or one of target's
// ancestors, i.e. whether moving dirID under target would make a cycle.
func (w *libraryTx) isSelfOrAncestor(dirID, target uuid.UUID) (bool, error) {
	var found []bool
	err := w.tx.Raw(`
		WITH RECURSIVE up AS (
			SELECT id, parent_id FROM directories WHERE id = @target
			UNION ALL
			SELECT d.id, d.parent_id FROM directories d JOIN up ON d.id = up.parent_id
		)
		SELECT EXISTS (SELECT 1 FROM up WHERE id = @dir)`,
		map[string]any{"target": target, "dir": dirID}).Scan(&found).Error
	return len(found) > 0 && found[0], err
}

// ── Merkle maintenance (PROTOCOL.md §5.2) ──

// updateHashes recomputes every dirty directory and its ancestors up to
// the root: their hashes and their sizes (§17). A chain stops early once
// a directory comes out unchanged: its ancestors can't change either.
func (w *libraryTx) updateHashes() error {
	for id := range w.dirty {
		if err := w.updateChain(id); err != nil {
			return err
		}
	}
	return nil
}

func (w *libraryTx) updateChain(dirID uuid.UUID) error {
	id := &dirID
	for id != nil {
		d, err := loadDirectory(w.tx, w.libraryID, *id)
		if err != nil {
			return err
		}
		if d == nil || d.DeletedAt != nil {
			return nil // a tombstone's hash feeds no live ancestor
		}
		st, err := computeDirState(w.tx, d.ID)
		if err != nil {
			return err
		}
		if st.hash.String() == d.MerkleHash && st.size == d.Size && st.files == d.FileCount {
			return nil
		}
		if err := st.save(w.tx, d.ID); err != nil {
			return err
		}
		id = d.ParentID
	}
	return nil
}

// recomputeSubtree recomputes the hashes and sizes of root and every
// live directory below it, deepest first. Restore needs this: a restored
// subtree may have lost children (restored elsewhere) while it was
// deleted.
func (w *libraryTx) recomputeSubtree(root uuid.UUID) error {
	var dirs []struct {
		ID    uuid.UUID
		Depth int
	}
	err := w.tx.Raw(`
		WITH RECURSIVE sub AS (
			SELECT id, 0 AS depth FROM directories WHERE id = ?
			UNION ALL
			SELECT d.id, sub.depth + 1 FROM directories d JOIN sub ON d.parent_id = sub.id WHERE d.deleted_at IS NULL
		)
		SELECT id, depth FROM sub ORDER BY depth DESC`, root).Scan(&dirs).Error
	if err != nil {
		return err
	}
	for _, d := range dirs {
		st, err := computeDirState(w.tx, d.ID)
		if err != nil {
			return err
		}
		if err := st.save(w.tx, d.ID); err != nil {
			return err
		}
	}
	return nil
}

// dirState is what a directory stores about its live children: its
// Merkle hash (§5) and the total size and number of files below it (§17).
type dirState struct {
	hash  merkle.Hash
	size  int64
	files int64
}

func (st dirState) save(db *gorm.DB, dirID uuid.UUID) error {
	return db.Exec(`UPDATE directories SET merkle_hash = ?, size = ?, file_count = ? WHERE id = ?`,
		st.hash.String(), st.size, st.files, dirID).Error
}

// computeDirState computes a directory's state from its live children's
// stored ones.
func computeDirState(db *gorm.DB, dirID uuid.UUID) (dirState, error) {
	var rows []struct {
		Kind       string
		ID         uuid.UUID
		Name       string
		MerkleHash string
		Size       int64
		Files      int64
	}
	err := db.Raw(`
		SELECT 'D' AS kind, id, name, merkle_hash, size, file_count AS files FROM directories WHERE parent_id = @p AND deleted_at IS NULL
		UNION ALL
		SELECT 'F', id, name, merkle_hash, size, 1 FROM files WHERE parent_id = @p AND deleted_at IS NULL`,
		map[string]any{"p": dirID}).Scan(&rows).Error
	if err != nil {
		return dirState{}, err
	}
	var st dirState
	entries := make([]merkle.Entry, len(rows))
	for i, r := range rows {
		st.size += r.Size
		st.files += r.Files
		h, err := merkle.ParseHash(r.MerkleHash)
		if err != nil {
			return dirState{}, err
		}
		kind := merkle.KindDirectory
		if r.Kind == "F" {
			kind = merkle.KindFile
		}
		entries[i] = merkle.Entry{Kind: kind, ID: r.ID, Name: r.Name, Hash: h}
	}
	st.hash = merkle.DirHash(entries)
	return st, nil
}

func computeFileHash(db *gorm.DB, fileID uuid.UUID) (merkle.Hash, error) {
	var rows []struct {
		ID          uuid.UUID
		ContentHash string
	}
	err := db.Raw(`
		SELECT v.id, v.content_hash FROM file_heads h JOIN file_versions v ON v.id = h.version_id
		WHERE h.file_id = ?`, fileID).Scan(&rows).Error
	if err != nil {
		return merkle.Hash{}, err
	}
	heads := make([]merkle.Head, len(rows))
	for i, r := range rows {
		h, err := merkle.ParseHash(r.ContentHash)
		if err != nil {
			return merkle.Hash{}, err
		}
		heads[i] = merkle.Head{VersionID: r.ID, ContentHash: h}
	}
	return merkle.FileHash(heads), nil
}

// ── loading ──

// loadDirectory returns the directory, or nil if it doesn't exist in the
// library.
func loadDirectory(db *gorm.DB, libraryID, id uuid.UUID) (*models.Directory, error) {
	var rows []models.Directory
	err := db.Raw(`SELECT * FROM directories WHERE id = ? AND library_id = ?`, id, libraryID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func loadFileRow(db *gorm.DB, libraryID, id uuid.UUID) (*models.File, error) {
	var rows []models.File
	err := db.Raw(`SELECT * FROM files WHERE id = ? AND library_id = ?`, id, libraryID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// loadFile returns the file with its heads, or nil if it doesn't exist
// in the library.
func loadFile(db *gorm.DB, libraryID, id uuid.UUID) (*dto.File, error) {
	f, err := loadFileRow(db, libraryID, id)
	if err != nil || f == nil {
		return nil, err
	}
	files, err := filesToDTO(db, []models.File{*f})
	if err != nil {
		return nil, err
	}
	return &files[0], nil
}

// filesToDTO converts file rows, loading all their heads in two queries.
func filesToDTO(db *gorm.DB, rows []models.File) ([]dto.File, error) {
	out := make([]dto.File, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, f := range rows {
		ids[i] = f.ID
	}
	var heads []models.FileHead
	if err := db.Raw(`SELECT * FROM file_heads WHERE file_id IN ?`, ids).Scan(&heads).Error; err != nil {
		return nil, err
	}
	versionIDs := make([]uuid.UUID, len(heads))
	for i, h := range heads {
		versionIDs[i] = h.VersionID
	}
	versions, err := loadVersions(db, versionIDs)
	if err != nil {
		return nil, err
	}
	byFile := make(map[uuid.UUID][]dto.Version)
	for _, h := range heads {
		byFile[h.FileID] = append(byFile[h.FileID], versions[h.VersionID])
	}
	tags, err := tagsOn(db, "file_id", ids)
	if err != nil {
		return nil, err
	}
	for i, f := range rows {
		hs := byFile[f.ID]
		sortVersions(hs)
		out[i] = dto.File{
			ID:         f.ID,
			LibraryID:  f.LibraryID,
			ParentID:   f.ParentID,
			Name:       f.Name,
			Heads:      hs,
			Conflict:   len(hs) > 1,
			MerkleHash: f.MerkleHash,
			Tags:       orEmpty(tags[f.ID]),
			CreatedAt:  f.CreatedAt.UTC(),
			UpdatedSeq: f.UpdatedSeq,
			DeletedAt:  utcPtr(f.DeletedAt),
		}
	}
	return out, nil
}

// loadVersions loads versions by id, with their parents.
func loadVersions(db *gorm.DB, ids []uuid.UUID) (map[uuid.UUID]dto.Version, error) {
	out := make(map[uuid.UUID]dto.Version, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []models.FileVersion
	if err := db.Raw(`SELECT * FROM file_versions WHERE id IN ?`, ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return versionsToDTO(db, rows)
}

func versionsToDTO(db *gorm.DB, rows []models.FileVersion) (map[uuid.UUID]dto.Version, error) {
	out := make(map[uuid.UUID]dto.Version, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, v := range rows {
		ids[i] = v.ID
	}
	var parents []models.FileVersionParent
	if err := db.Raw(`SELECT * FROM file_version_parents WHERE version_id IN ?`, ids).Scan(&parents).Error; err != nil {
		return nil, err
	}
	byVersion := make(map[uuid.UUID][]uuid.UUID)
	for _, p := range parents {
		byVersion[p.VersionID] = append(byVersion[p.VersionID], p.ParentID)
	}
	for _, v := range rows {
		ps := byVersion[v.ID]
		if ps == nil {
			ps = []uuid.UUID{}
		}
		sortIDs(ps)
		out[v.ID] = dto.Version{
			ID:               v.ID,
			FileID:           v.FileID,
			ParentVersionIDs: ps,
			Size:             v.Size,
			ContentHash:      v.ContentHash,
			Mtime:            v.Mtime.UTC(),
			DeviceID:         v.DeviceID,
			CreatedAt:        v.CreatedAt.UTC(),
			Seq:              v.Seq,
			SquashedInto:     v.SquashedInto,
		}
	}
	return out, nil
}

func toDirectoryDTO(d *models.Directory) dto.Directory {
	return dto.Directory{
		ID:         d.ID,
		LibraryID:  d.LibraryID,
		ParentID:   d.ParentID,
		Name:       d.Name,
		MerkleHash: d.MerkleHash,
		Size:       d.Size,
		FileCount:  d.FileCount,
		Tags:       []string{}, // directoriesToDTO fills them in
		CreatedAt:  d.CreatedAt.UTC(),
		UpdatedSeq: d.UpdatedSeq,
		DeletedAt:  utcPtr(d.DeletedAt),
	}
}

// Versions and IDs are ordered by UUID bytes everywhere: the Merkle
// hashing order, and Postgres's uuid ordering.
func sortIDs(ids []uuid.UUID) {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
}

func sortVersions(vs []dto.Version) {
	slices.SortFunc(vs, func(a, b dto.Version) int { return bytes.Compare(a.ID[:], b.ID[:]) })
}

// snapshot runs fn in a read-only REPEATABLE READ transaction, so every
// query in it sees one consistent state of the library.
func (s treeStore) snapshot(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return s.db.WithContext(ctx).Transaction(fn, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}
