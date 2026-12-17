package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/storage"
)

// BlobService stores and serves file content (api/PROTOCOL.md §10).
//
// Content is stored once per hash (table blobs), and a library may use a
// hash only after uploading its bytes (table library_blobs). Every stored
// copy has its own storage key, so deleting an old copy can never touch a
// newer upload of the same hash. A blobs row exists only while its object
// does: objects are written before their row and deleted after it.
type BlobService struct {
	db          *gorm.DB
	store       storage.Storage
	maxFileSize int64
	quota       int64 // per library; 0 = unlimited
	userQuota   int64 // accounts' default (PROTOCOL.md §18.3); 0 = unlimited
}

func NewBlobService(db *gorm.DB, store storage.Storage, maxFileSize, quota int64) *BlobService {
	return &BlobService{db: db, store: store, maxFileSize: maxFileSize, quota: quota}
}

// SetUserQuota sets the quota of accounts that have none of their own.
func (s *BlobService) SetUserQuota(q int64) { s.userQuota = q }

func (s *BlobService) MaxFileSize() int64 { return s.maxFileSize }

// WithLimits returns a service on the same database and storage with
// other limits.
func (s *BlobService) WithLimits(maxFileSize, quota int64) *BlobService {
	return &BlobService{db: s.db, store: s.store, maxFileSize: maxFileSize, quota: quota, userQuota: s.userQuota}
}

// checkOwnerQuota is the authoritative check of the quota of the account
// the library's storage counts against, run after the upload has added
// size to the library's bytes_used. Uploads counting against one account
// take turns here, so two can't both fit in the room left for one.
func (s *BlobService) checkOwnerQuota(tx *gorm.DB, libraryID uuid.UUID, size int64) error {
	oq, ok, err := libraryOwnerQuota(tx, libraryID, s.userQuota)
	if err != nil || !ok {
		return err
	}
	if err := lockOwnerQuota(tx, oq.Owner); err != nil {
		return err
	}
	// Read again under the lock: an upload that held it may have committed.
	if oq, ok, err = libraryOwnerQuota(tx, libraryID, s.userQuota); err != nil || !ok {
		return err
	}
	if oq.Quota > 0 && oq.Used > oq.Quota {
		return apperror.QuotaExceeded(apperror.QuotaOwner, oq.Quota, oq.Used-size)
	}
	return nil
}

// Ping checks the content storage, for readiness checks.
func (s *BlobService) Ping(ctx context.Context) error { return s.store.Ping(ctx) }

// Missing returns, in request order, the hashes the library has no
// content for.
func (s *BlobService) Missing(ctx context.Context, libraryID uuid.UUID, hashes []string) ([]string, error) {
	var have []string
	if err := s.db.WithContext(ctx).Raw(`SELECT hash FROM library_blobs WHERE library_id = ? AND hash IN ?`, libraryID, hashes).
		Scan(&have).Error; err != nil {
		return nil, apperror.Internal("failed to look up content", err)
	}
	missing := []string{}
	for _, h := range hashes {
		if !slices.Contains(have, h) {
			missing = append(missing, h)
		}
	}
	return missing, nil
}

// Upload stores size bytes read from body as the content hash for the
// library. created is false when the library already had the content, in
// which case body is not read. Nothing is kept unless the bytes hash to
// hash.
func (s *BlobService) Upload(ctx context.Context, libraryID uuid.UUID, hash string, size int64, body io.Reader) (blob dto.Blob, created bool, err error) {
	if size > s.maxFileSize {
		return dto.Blob{}, false, apperror.PayloadTooLarge(s.maxFileSize)
	}
	db := s.db.WithContext(ctx)

	// Already in this library: skip the body, and restart the grace
	// period so the content isn't collected before its version arrives.
	var known []int64
	if err := db.Raw(`
		UPDATE library_blobs lb SET last_used_at = now() FROM blobs b
		WHERE lb.library_id = ? AND lb.hash = ? AND b.hash = lb.hash
		RETURNING b.size`, libraryID, hash).Scan(&known).Error; err != nil {
		return dto.Blob{}, false, apperror.Internal("failed to look up content", err)
	}
	if len(known) > 0 {
		return dto.Blob{Hash: hash, Size: known[0]}, false, nil
	}

	// Fail fast on quota; rechecked atomically when the upload is recorded.
	if s.quota > 0 {
		var used int64
		if err := db.Raw(`SELECT bytes_used FROM libraries WHERE id = ?`, libraryID).Scan(&used).Error; err != nil {
			return dto.Blob{}, false, apperror.Internal("failed to read usage", err)
		}
		if used+size > s.quota {
			return dto.Blob{}, false, apperror.QuotaExceeded(apperror.QuotaLibrary, s.quota, used)
		}
	}
	if oq, ok, err := libraryOwnerQuota(db, libraryID, s.userQuota); err != nil {
		return dto.Blob{}, false, apperror.Internal("failed to read usage", err)
	} else if ok && oq.Quota > 0 && oq.Used+size > oq.Quota {
		return dto.Blob{}, false, apperror.QuotaExceeded(apperror.QuotaOwner, oq.Quota, oq.Used)
	}

	// Store under a fresh key while hashing, then keep it only if it
	// matches. Even when another library already has this hash we take
	// the bytes: uploading them is how a library proves it has them.
	key := fmt.Sprintf("sha256/%s/%s/%s", hash[:2], hash, uuid.NewString())
	if p, ok := s.store.(storage.Placer); ok {
		key = p.Place(hash, key) // which bucket, with several
	}
	h := sha256.New()
	src := &countingReader{r: body}
	if err := s.store.Put(ctx, key, io.TeeReader(src, h), size); err != nil {
		s.deleteObject(ctx, key)
		if src.err != nil {
			return dto.Blob{}, false, uploadReadError(src.err, size, src.n)
		}
		return dto.Blob{}, false, apperror.Unavailable("content storage failed", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != hash || src.n != size {
		s.deleteObject(ctx, key)
		return dto.Blob{}, false, apperror.ContentMismatch(got, src.n)
	}

	keep := false
	err = db.Transaction(func(tx *gorm.DB) error {
		// Lock the library first, as every library write does. Without
		// it, the library_blobs insert takes a share lock on the library
		// row (its foreign key) and later needs it again, deadlocking with
		// a writer queued for the row in between.
		if err := tx.Exec(`SELECT 1 FROM libraries WHERE id = ? FOR UPDATE`, libraryID).Error; err != nil {
			return err
		}
		var storedKey string
		if err := tx.Raw(`
			INSERT INTO blobs (hash, size, storage_key) VALUES (?, ?, ?)
			ON CONFLICT (hash) DO UPDATE SET last_used_at = now()
			RETURNING storage_key`, hash, size, key).Scan(&storedKey).Error; err != nil {
			return err
		}
		keep = storedKey == key

		var inserted bool
		if err := tx.Raw(`
			INSERT INTO library_blobs (library_id, hash) VALUES (?, ?)
			ON CONFLICT (library_id, hash) DO UPDATE SET last_used_at = now()
			RETURNING xmax = 0`, libraryID, hash).Scan(&inserted).Error; err != nil {
			return err
		}
		if !inserted {
			return nil // a concurrent upload to this library won
		}
		created = true
		res := tx.Exec(`
			UPDATE libraries SET bytes_used = bytes_used + @size
			WHERE id = @lib AND (@quota = 0 OR bytes_used + @size <= @quota)`,
			map[string]any{"size": size, "lib": libraryID, "quota": s.quota})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var used int64
			_ = tx.Raw(`SELECT bytes_used FROM libraries WHERE id = ?`, libraryID).Scan(&used).Error
			return apperror.QuotaExceeded(apperror.QuotaLibrary, s.quota, used)
		}
		return s.checkOwnerQuota(tx, libraryID, size)
	})
	if err != nil || !keep {
		// Rolled back, or another copy is already stored: ours is spare.
		s.deleteObject(ctx, key)
	}
	if err != nil {
		var ae *apperror.AppError
		if errors.As(err, &ae) {
			return dto.Blob{}, false, ae
		}
		return dto.Blob{}, false, apperror.Internal("failed to record content", err)
	}
	return dto.Blob{Hash: hash, Size: size}, created, nil
}

// deleteObject removes a stored object, best effort: a leftover object
// with no row wastes space but is never read.
func (s *BlobService) deleteObject(ctx context.Context, key string) {
	if err := s.store.Delete(context.WithoutCancel(ctx), key); err != nil {
		slog.WarnContext(ctx, "failed to delete stored content", "key", key, "err", err)
	}
}

type countingReader struct {
	r   io.Reader
	n   int64
	err error // first read error other than EOF
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && err != io.EOF && c.err == nil {
		c.err = err
	}
	return n, err
}

// uploadReadError explains a failure to read the request body.
func uploadReadError(err error, want, got int64) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return err // WriteError renders it as 413
	}
	return apperror.BadRequest(fmt.Sprintf("upload ended after %d of %d bytes", got, want)).
		WithDetail("field", "body").WithDetail("rule", "incomplete")
}

// Content is what a download serves: a version's bytes as its chunks.
type Content struct {
	VersionID uuid.UUID
	Hash      string // the version's content_hash, used as the ETag
	Size      int64
	Name      string // the file's name, for Content-Disposition
	Chunks    []Chunk
}

type Chunk struct {
	Key   string
	Start int64 // offset in the file
	Size  int64
}

// VersionContent looks up a version's content for download.
func (s *BlobService) VersionContent(ctx context.Context, libraryID, fileID, versionID uuid.UUID) (Content, error) {
	db := s.db.WithContext(ctx)
	rows, err := s.versionRow(ctx, libraryID, fileID, versionID)
	if err != nil {
		return Content{}, err
	}
	var chunks []Chunk
	if err := db.Raw(`
		SELECT b.storage_key AS key, vc.start, vc.size
		FROM version_chunks vc JOIN blobs b ON b.hash = vc.chunk_hash
		WHERE vc.version_id = ? ORDER BY vc.idx`, versionID).Scan(&chunks).Error; err != nil {
		return Content{}, apperror.Internal("failed to load version content", err)
	}
	if len(chunks) == 0 {
		return Content{}, apperror.NotFound("this version has no stored content")
	}
	return Content{VersionID: versionID, Hash: rows[0].ContentHash, Size: rows[0].Size, Name: rows[0].Name, Chunks: chunks}, nil
}

type versionRow struct {
	Size         int64
	ContentHash  string
	Name         string
	SquashedInto *uuid.UUID
}

// versionRow loads what downloads need of a version: 404 if it isn't
// the file's, 410 if it was squashed.
func (s *BlobService) versionRow(ctx context.Context, libraryID, fileID, versionID uuid.UUID) ([]versionRow, error) {
	var rows []versionRow
	if err := s.db.WithContext(ctx).Raw(`
		SELECT v.size, v.content_hash, f.name, v.squashed_into
		FROM file_versions v JOIN files f ON f.id = v.file_id
		WHERE v.id = ? AND v.file_id = ? AND f.library_id = ?`, versionID, fileID, libraryID).Scan(&rows).Error; err != nil {
		return nil, apperror.Internal("failed to load version", err)
	}
	if len(rows) == 0 {
		return nil, apperror.NotFound("version not found")
	}
	if rows[0].SquashedInto != nil {
		return nil, apperror.VersionSquashed(*rows[0].SquashedInto)
	}
	return rows, nil
}

// VersionChunks returns a version's chunk list (PROTOCOL.md §13.2), so a
// client can fetch only the chunks it lacks.
func (s *BlobService) VersionChunks(ctx context.Context, libraryID, fileID, versionID uuid.UUID) (dto.VersionChunks, error) {
	if _, err := s.versionRow(ctx, libraryID, fileID, versionID); err != nil {
		return dto.VersionChunks{}, err
	}
	out := dto.VersionChunks{Chunks: []dto.VersionChunk{}}
	if err := s.db.WithContext(ctx).Raw(`
		SELECT chunk_hash AS hash, size, start AS "offset" FROM version_chunks
		WHERE version_id = ? ORDER BY idx`, versionID).Scan(&out.Chunks).Error; err != nil {
		return dto.VersionChunks{}, apperror.Internal("failed to load chunks", err)
	}
	if len(out.Chunks) == 0 {
		return dto.VersionChunks{}, apperror.NotFound("this version has no stored content")
	}
	return out, nil
}

// ContentByHash finds stored content by its hash, for the indexer
// (PROTOCOL.md §20.3): the newest version with that content whose chunks
// are still stored, and its file's name. ok is false when none is.
func (s *BlobService) ContentByHash(ctx context.Context, hash string) (c Content, ok bool, err error) {
	db := s.db.WithContext(ctx)
	var rows []versionRow
	var ids []uuid.UUID
	if err := db.Raw(`
		SELECT v.id FROM file_versions v
		WHERE v.content_hash = ? AND v.squashed_at IS NULL
		  AND EXISTS (SELECT 1 FROM version_chunks vc WHERE vc.version_id = v.id)
		ORDER BY v.created_at DESC LIMIT 1`, hash).Scan(&ids).Error; err != nil {
		return Content{}, false, err
	}
	if len(ids) == 0 {
		return Content{}, false, nil
	}
	if err := db.Raw(`
		SELECT v.size, v.content_hash, f.name FROM file_versions v JOIN files f ON f.id = v.file_id
		WHERE v.id = ?`, ids[0]).Scan(&rows).Error; err != nil || len(rows) == 0 {
		return Content{}, false, err
	}
	var chunks []Chunk
	if err := db.Raw(`
		SELECT b.storage_key AS key, vc.start, vc.size
		FROM version_chunks vc JOIN blobs b ON b.hash = vc.chunk_hash
		WHERE vc.version_id = ? ORDER BY vc.idx`, ids[0]).Scan(&chunks).Error; err != nil {
		return Content{}, false, err
	}
	if len(chunks) == 0 {
		return Content{}, false, nil
	}
	return Content{VersionID: ids[0], Hash: hash, Size: rows[0].Size, Name: rows[0].Name, Chunks: chunks}, true, nil
}

// LibraryBlob looks up one piece of content the library holds, for
// GET /blobs/{hash}. Holding it means having uploaded it (§10.2), and
// content a version uses stays held, so readers can fetch every chunk of
// every version.
func (s *BlobService) LibraryBlob(ctx context.Context, libraryID uuid.UUID, hash string) (Content, error) {
	var rows []struct {
		Key  string
		Size int64
	}
	if err := s.db.WithContext(ctx).Raw(`
		SELECT b.storage_key AS key, b.size FROM library_blobs lb JOIN blobs b ON b.hash = lb.hash
		WHERE lb.library_id = ? AND lb.hash = ?`, libraryID, hash).Scan(&rows).Error; err != nil {
		return Content{}, apperror.Internal("failed to look up content", err)
	}
	if len(rows) == 0 {
		return Content{}, apperror.NotFound("content not found in this library")
	}
	return Content{Hash: hash, Size: rows[0].Size, Name: hash, Chunks: []Chunk{{Key: rows[0].Key, Size: rows[0].Size}}}, nil
}

// HeadContent looks up a file's current content. A file with several
// heads has no single content: that's a file_conflict.
func (s *BlobService) HeadContent(ctx context.Context, libraryID, fileID uuid.UUID) (Content, error) {
	var heads []uuid.UUID
	if err := s.db.WithContext(ctx).Raw(`
		SELECT h.version_id FROM file_heads h JOIN files f ON f.id = h.file_id
		WHERE h.file_id = ? AND f.library_id = ?`, fileID, libraryID).Scan(&heads).Error; err != nil {
		return Content{}, apperror.Internal("failed to load file", err)
	}
	switch len(heads) {
	case 0:
		return Content{}, apperror.NotFound("file not found")
	case 1:
		return s.VersionContent(ctx, libraryID, fileID, heads[0])
	default:
		sortIDs(heads)
		return Content{}, apperror.FileConflict(heads)
	}
}

// Reader returns the content as one seekable stream, so ranges can be
// served from it. Each chunk is opened lazily at the current offset.
func (s *BlobService) Reader(ctx context.Context, c Content) *ContentReader {
	return &ContentReader{ctx: ctx, store: s.store, c: c}
}

// ContentReader reads a version's chunks as one io.ReadSeeker.
type ContentReader struct {
	ctx   context.Context
	store storage.Storage
	c     Content
	off   int64
	rc    io.ReadCloser // the open chunk, positioned at off
	rcEnd int64         // file offset where the open chunk ends
	// Err is the first storage error, for logging: by the time a read
	// fails mid-download, the response status has been sent.
	Err error
}

func (r *ContentReader) Seek(offset int64, whence int) (int64, error) {
	abs := offset
	switch whence {
	case io.SeekCurrent:
		abs += r.off
	case io.SeekEnd:
		abs += r.c.Size
	}
	if abs < 0 {
		return 0, errors.New("content: negative position")
	}
	if abs != r.off {
		r.closeChunk()
		r.off = abs
	}
	return abs, nil
}

func (r *ContentReader) Read(p []byte) (int, error) {
	for {
		if r.off >= r.c.Size {
			return 0, io.EOF
		}
		if r.rc == nil {
			i := sort.Search(len(r.c.Chunks), func(i int) bool { return r.c.Chunks[i].Start+r.c.Chunks[i].Size > r.off })
			if i == len(r.c.Chunks) {
				return 0, r.fail(fmt.Errorf("content: no chunk covers offset %d", r.off))
			}
			ch := r.c.Chunks[i]
			rc, err := r.store.Open(r.ctx, ch.Key, r.off-ch.Start, ch.Start+ch.Size-r.off)
			if err != nil {
				return 0, r.fail(err)
			}
			r.rc, r.rcEnd = rc, ch.Start+ch.Size
		}
		n, err := r.rc.Read(p)
		r.off += int64(n)
		if r.off >= r.rcEnd {
			r.closeChunk() // next Read moves to the next chunk
			err = nil
		}
		if err == io.EOF {
			return n, r.fail(fmt.Errorf("content: chunk ended %d bytes early: %w", r.rcEnd-r.off, io.ErrUnexpectedEOF))
		}
		if err != nil {
			return n, r.fail(err)
		}
		if n > 0 {
			return n, nil
		}
	}
}

func (r *ContentReader) fail(err error) error {
	if r.Err == nil {
		r.Err = err
	}
	return err
}

func (r *ContentReader) closeChunk() {
	if r.rc != nil {
		_ = r.rc.Close()
		r.rc = nil
	}
}

// Close releases the open chunk, if any.
func (r *ContentReader) Close() error {
	r.closeChunk()
	return nil
}

// CollectGarbage removes content uploads that no version uses once they
// have been unused for grace (PROTOCOL.md §10.4), then deletes stored
// copies no library holds. It returns how many library uploads and stored
// copies it removed.
func (s *BlobService) CollectGarbage(ctx context.Context, grace time.Duration) (uploads, copies int64, err error) {
	db := s.db.WithContext(ctx)
	args := map[string]any{"grace": grace.Seconds()}

	// 1. Unused uploads, per library under the library lock: version
	// creation checks library_blobs under the same lock, so content can't
	// be collected between that check and the version's insert.
	var libs []uuid.UUID
	if err := db.Raw(`
		SELECT DISTINCT lb.library_id FROM library_blobs lb
		WHERE lb.last_used_at < now() - make_interval(secs => @grace) AND NOT EXISTS (`+usedInLibrary+`)`, args).
		Scan(&libs).Error; err != nil {
		return 0, 0, err
	}
	for _, lib := range libs {
		var n int64
		err := db.Transaction(func(tx *gorm.DB) error {
			// SKIP LOCKED: a library being written to, or collected by
			// another instance, waits for the next round.
			var locked []int
			if err := tx.Raw(`SELECT 1 FROM libraries WHERE id = ? FOR UPDATE SKIP LOCKED`, lib).Scan(&locked).Error; err != nil || len(locked) == 0 {
				return err
			}
			return tx.Raw(`
				WITH gone AS (
					DELETE FROM library_blobs lb
					WHERE lb.library_id = @lib AND lb.last_used_at < now() - make_interval(secs => @grace)
					  AND NOT EXISTS (`+usedInLibrary+`)
					RETURNING lb.hash
				), freed AS (
					SELECT count(*) AS n, coalesce(sum(b.size), 0) AS bytes FROM gone JOIN blobs b ON b.hash = gone.hash
				)
				UPDATE libraries SET bytes_used = bytes_used - freed.bytes FROM freed WHERE id = @lib
				RETURNING freed.n`, map[string]any{"lib": lib, "grace": grace.Seconds()}).Scan(&n).Error
		})
		if err != nil {
			return uploads, 0, err
		}
		uploads += n
	}

	// 2. Stored copies nothing holds. Each row is deleted on its own, and
	// its object only after the delete commits. A concurrent upload of
	// the same hash either refreshed last_used_at first (so this skips
	// the row) or inserts a new row with its own key.
	var candidates []string
	if err := db.Raw(`
		SELECT b.hash FROM blobs b
		WHERE b.last_used_at < now() - make_interval(secs => @grace) AND `+unheld, args).Scan(&candidates).Error; err != nil {
		return uploads, 0, err
	}
	for _, hash := range candidates {
		var keys []string
		err := db.Raw(`
			DELETE FROM blobs b WHERE b.hash = @hash AND b.last_used_at < now() - make_interval(secs => @grace) AND `+unheld+`
			RETURNING b.storage_key`, map[string]any{"hash": hash, "grace": grace.Seconds()}).Scan(&keys).Error
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			continue // referenced since the check: keep it
		}
		if err != nil {
			return uploads, copies, err
		}
		for _, k := range keys {
			s.deleteObject(ctx, k)
			copies++
		}
	}
	return uploads, copies, nil
}

// usedInLibrary is true when a version in library_blobs row lb's library
// uses lb's content.
const usedInLibrary = `
	SELECT 1 FROM version_chunks vc
	JOIN file_versions v ON v.id = vc.version_id
	JOIN files f ON f.id = v.file_id
	WHERE f.library_id = lb.library_id AND vc.chunk_hash = lb.hash`

// unheld is true when no library and no version holds blobs row b.
const unheld = `
	NOT EXISTS (SELECT 1 FROM library_blobs lb WHERE lb.hash = b.hash)
	AND NOT EXISTS (SELECT 1 FROM version_chunks vc WHERE vc.chunk_hash = b.hash)`

// RunGC collects garbage every interval until ctx ends.
func (s *BlobService) RunGC(ctx context.Context, interval, grace time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			uploads, copies, err := s.CollectGarbage(ctx, grace)
			switch {
			case err != nil && ctx.Err() == nil:
				slog.ErrorContext(ctx, "content garbage collection failed", "err", err)
			case uploads > 0 || copies > 0:
				slog.InfoContext(ctx, "collected unused content", "uploads", uploads, "stored_copies", copies)
			}
		}
	}
}

// AdoptLegacyKeys prefixes stored copies' keys from before bucket pooling
// with prefix, the pool's name for the bucket that holds them
// (storage.Pool.LegacyPrefix), so they stay found however the pool
// changes later. It runs at startup, in batches, and is safe on every
// instance at once: each batch skips rows another one holds.
func (s *BlobService) AdoptLegacyKeys(ctx context.Context, prefix string) (int64, error) {
	var total int64
	for {
		res := s.db.WithContext(ctx).Exec(`
			UPDATE blobs SET storage_key = ? || storage_key
			WHERE hash IN (SELECT hash FROM blobs WHERE storage_key NOT LIKE 'store/%' LIMIT 1000 FOR UPDATE SKIP LOCKED)`, prefix)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected == 0 {
			return total, nil
		}
	}
}
