package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// verifyLease is how long a claimed version stays claimed. An instance
// that dies mid-check leaves its claim, and another takes the version
// over once the lease lapses.
const verifyLease = 30 * time.Minute

// VerifyContent checks up to limit versions that haven't been checked:
// their chunks, read in order, must hash to the version's content_hash
// (PROTOCOL.md §13.4). Versions are trusted when created; this finds a
// wrong content_hash soon after. It reads at most rate bytes a second
// (0: no limit) and returns how many versions it checked and how many
// failed.
//
// Any number of server instances can run it at once: each claims one
// version at a time with a lease, skipping versions others hold.
func (s *BlobService) VerifyContent(ctx context.Context, limit int, rate int64) (checked, failed int, err error) {
	for checked < limit {
		v, ok, err := s.claimUnverified(ctx)
		if err != nil || !ok {
			return checked, failed, err
		}
		good, err := s.verifyVersion(ctx, v, rate)
		if err != nil {
			// Storage trouble: release the claim so a later run retries.
			s.db.WithContext(context.WithoutCancel(ctx)).Exec(`UPDATE file_versions SET verify_lease_until = NULL WHERE id = ?`, v.ID)
			return checked, failed, err
		}
		if err := s.db.WithContext(ctx).Exec(`
			UPDATE file_versions SET verified_at = now(), content_ok = ?, verify_lease_until = NULL WHERE id = ?`,
			good, v.ID).Error; err != nil {
			return checked, failed, err
		}
		checked++
		if good != nil && !*good {
			failed++
		}
	}
	return checked, failed, nil
}

type unverified struct {
	ID          uuid.UUID
	FileID      uuid.UUID
	Size        int64
	ContentHash string
}

func (s *BlobService) claimUnverified(ctx context.Context) (unverified, bool, error) {
	var rows []unverified
	err := s.db.WithContext(ctx).Raw(`
		UPDATE file_versions SET verify_lease_until = now() + make_interval(secs => ?)
		WHERE id = (
			SELECT id FROM file_versions
			WHERE verified_at IS NULL AND squashed_at IS NULL
			  AND (verify_lease_until IS NULL OR verify_lease_until < now())
			ORDER BY created_at LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING id, file_id, size, content_hash`, verifyLease.Seconds()).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return unverified{}, false, err
	}
	return rows[0], true, nil
}

// verifyVersion hashes a version's chunks. It returns nil when the
// version has no chunks left (it was squashed meanwhile), and an error
// only when storage fails.
func (s *BlobService) verifyVersion(ctx context.Context, v unverified, rate int64) (*bool, error) {
	var chunks []Chunk
	if err := s.db.WithContext(ctx).Raw(`
		SELECT b.storage_key AS key, vc.start, vc.size
		FROM version_chunks vc JOIN blobs b ON b.hash = vc.chunk_hash
		WHERE vc.version_id = ? ORDER BY vc.idx`, v.ID).Scan(&chunks).Error; err != nil {
		return nil, err
	}
	if len(chunks) == 0 {
		return nil, nil
	}
	rd := s.Reader(ctx, Content{VersionID: v.ID, Hash: v.ContentHash, Size: v.Size, Chunks: chunks})
	defer rd.Close()
	h := sha256.New()
	n, err := io.Copy(h, &pacedReader{ctx: ctx, r: rd, rate: rate, start: time.Now()})
	if err != nil {
		return nil, err
	}
	got := hex.EncodeToString(h.Sum(nil))
	good := got == v.ContentHash && n == v.Size
	if !good {
		slog.ErrorContext(ctx, "version content doesn't match its content_hash",
			"version_id", v.ID, "file_id", v.FileID, "content_hash", v.ContentHash, "actual_hash", got,
			"size", v.Size, "actual_size", n)
	}
	return &good, nil
}

// pacedReader reads at most rate bytes a second on average.
type pacedReader struct {
	ctx   context.Context
	r     io.Reader
	rate  int64
	start time.Time
	n     int64
}

func (p *pacedReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.rate > 0 {
		due := time.Duration(float64(p.n) / float64(p.rate) * float64(time.Second))
		if wait := due - time.Since(p.start); wait > 0 {
			select {
			case <-p.ctx.Done():
				return n, p.ctx.Err()
			case <-time.After(wait):
			}
		}
	}
	return n, err
}

// RunVerifier checks new versions every interval until ctx ends, working
// through the whole queue each time.
func (s *BlobService) RunVerifier(ctx context.Context, interval time.Duration, rate int64) {
	const batch = 100
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for {
			checked, failed, err := s.VerifyContent(ctx, batch, rate)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "content check failed", "err", err)
			}
			if checked > 0 {
				slog.InfoContext(ctx, "checked version content", "versions", checked, "mismatched", failed)
			}
			if err != nil || checked < batch {
				break
			}
		}
	}
}
