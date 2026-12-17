package indexer

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"gosync/internal/api/service"
)

// ExtractorVersion is this indexer's reading of files. Raise it when the
// extractors read more, or better: content an older indexer read is read
// again (Prepare).
const ExtractorVersion = 1

// Content is tried this many times. Each claim counts, so content that
// crashes the indexer, or outlasts its lease, is given up on too.
const maxAttempts = 3

// Indexer works through content_text (migration 00014): it claims
// content waiting to be read, reads its text and stores it with a
// full-text index. Any number of indexers can run at once: each claims
// one content at a time with a lease, skipping content others hold.
type Indexer struct {
	db      *gorm.DB
	blobs   *service.BlobService
	x       *Extractor
	timeout time.Duration

	done, skipped, failed atomic.Int64
}

// New returns an indexer that reads content through blobs, giving each
// file timeout.
func New(db *gorm.DB, blobs *service.BlobService, x *Extractor, timeout time.Duration) *Indexer {
	return &Indexer{db: db, blobs: blobs, x: x, timeout: timeout}
}

// lease is how long a claim lasts: an indexer that dies mid-file leaves
// its claim, and another takes the content over once it lapses.
func (ix *Indexer) lease() time.Duration { return 2*ix.timeout + time.Minute }

// Prepare runs when an indexer starts. Content an older indexer read is
// read again, and so are PDFs skipped for want of pdftotext, if this
// indexer has it. Until then, search uses the text already stored.
func (ix *Indexer) Prepare(ctx context.Context) (int64, error) {
	db := ix.db.WithContext(ctx)
	res := db.Exec(`
		UPDATE content_text SET state = 'pending', attempts = 0, lease_until = NULL
		WHERE state <> 'pending' AND extractor < ?`, ExtractorVersion)
	if res.Error != nil {
		return 0, res.Error
	}
	n := res.RowsAffected
	if ix.x.PDFToText != "" {
		res = db.Exec(`
			UPDATE content_text SET state = 'pending', attempts = 0, lease_until = NULL
			WHERE state = 'skipped' AND note = ?`, ReasonNoPDFReader)
		if res.Error != nil {
			return n, res.Error
		}
		n += res.RowsAffected
	}
	return n, nil
}

// Sweep queues the current content of every file that has no row (the
// server queues new content as it's stored; this catches anything
// else), and removes the text of content no file has any more. Deleted
// files keep their content, which comes back with them.
func (ix *Indexer) Sweep(ctx context.Context) (queued, removed int64, err error) {
	db := ix.db.WithContext(ctx)
	res := db.Exec(`
		INSERT INTO content_text (content_hash)
		SELECT DISTINCT v.content_hash FROM file_heads h JOIN file_versions v ON v.id = h.version_id
		WHERE NOT EXISTS (SELECT 1 FROM content_text c WHERE c.content_hash = v.content_hash)
		ON CONFLICT DO NOTHING`)
	if res.Error != nil {
		return 0, 0, res.Error
	}
	queued = res.RowsAffected
	// An hour's grace: content just stored may not be a head for long,
	// but the work of reading it isn't thrown away mid-read.
	res = db.Exec(`
		DELETE FROM content_text c
		WHERE c.created_at < now() - interval '1 hour'
		  AND (c.lease_until IS NULL OR c.lease_until < now())
		  AND NOT EXISTS (
			SELECT 1 FROM file_versions v JOIN file_heads h ON h.version_id = v.id
			WHERE v.content_hash = c.content_hash)`)
	if res.Error != nil {
		return queued, 0, res.Error
	}
	return queued, res.RowsAffected, nil
}

type claim struct {
	ContentHash string
	Attempts    int
}

// Next claims one content waiting to be read and reads it. ok is false
// when nothing is waiting.
func (ix *Indexer) Next(ctx context.Context) (ok bool, err error) {
	var rows []claim
	err = ix.db.WithContext(ctx).Raw(`
		UPDATE content_text SET lease_until = now() + make_interval(secs => ?), attempts = attempts + 1
		WHERE content_hash = (
			SELECT content_hash FROM content_text
			WHERE state = 'pending' AND (lease_until IS NULL OR lease_until < now())
			ORDER BY created_at LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING content_hash, attempts`, ix.lease().Seconds()).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return false, err
	}
	return true, ix.index(ctx, rows[0])
}

func (ix *Indexer) index(ctx context.Context, c claim) error {
	log := slog.With("content_hash", c.ContentHash)
	if c.Attempts > maxAttempts {
		log.WarnContext(ctx, "giving up on content that stopped the indexer", "attempts", c.Attempts-1)
		return ix.finish(ctx, c, "failed", "", "gave up: reading it stopped the indexer, or took too long")
	}
	content, found, err := ix.blobs.ContentByHash(ctx, c.ContentHash)
	if err != nil {
		return ix.retry(ctx, c, err)
	}
	if !found {
		// Squashed or purged before it was read. Its row goes, so a file
		// that has it later queues it again; the sweep queues it too, if a
		// file has it after all.
		return ix.db.WithContext(context.WithoutCancel(ctx)).Exec(`DELETE FROM content_text WHERE content_hash = ?`, c.ContentHash).Error
	}

	fileCtx, cancel := context.WithTimeout(ctx, ix.timeout)
	defer cancel()
	rd := ix.blobs.Reader(fileCtx, content)
	defer rd.Close()
	started := time.Now()
	res, err := ix.x.Extract(fileCtx, content.Name, content.Size, rd)

	var skipped *Skipped
	var unreadable *Unreadable
	switch {
	case errors.As(err, &skipped):
		ix.skipped.Add(1)
		return ix.finish(ctx, c, "skipped", skipped.Format, skipped.Reason)
	case errors.As(err, &unreadable):
		ix.failed.Add(1)
		log.InfoContext(ctx, "content couldn't be read", "format", unreadable.Format, "err", unreadable.Err)
		return ix.finish(ctx, c, "failed", unreadable.Format, truncate(unreadable.Err.Error(), 500))
	case err != nil:
		return ix.retry(ctx, c, err)
	}
	if err := ix.save(ctx, c, res); err != nil {
		return err
	}
	ix.done.Add(1)
	log.DebugContext(ctx, "indexed content", "format", res.Format, "bytes", len(res.Text), "took", time.Since(started).String())
	return nil
}

// retry gives content back after a failure that may pass, such as
// storage being unreachable: a little later each time, then not at all.
func (ix *Indexer) retry(ctx context.Context, c claim, cause error) error {
	db := ix.db.WithContext(context.WithoutCancel(ctx))
	if ctx.Err() != nil {
		// Shutting down: this try doesn't count.
		return db.Exec(`UPDATE content_text SET lease_until = NULL, attempts = attempts - 1 WHERE content_hash = ?`, c.ContentHash).Error
	}
	if c.Attempts >= maxAttempts {
		ix.failed.Add(1)
		slog.WarnContext(ctx, "giving up on content", "content_hash", c.ContentHash, "err", cause)
		return ix.finish(ctx, c, "failed", "", truncate(cause.Error(), 500))
	}
	slog.WarnContext(ctx, "couldn't read content; trying again later", "content_hash", c.ContentHash, "err", cause)
	return db.Exec(`UPDATE content_text SET lease_until = now() + make_interval(mins => ?) WHERE content_hash = ?`,
		c.Attempts, c.ContentHash).Error
}

// finish records content as skipped or failed, with no text.
func (ix *Indexer) finish(ctx context.Context, c claim, state, format, note string) error {
	return ix.db.WithContext(context.WithoutCancel(ctx)).Exec(`
		UPDATE content_text SET state = @state, format = NULLIF(@format, ''), note = @note, body = NULL, tsv = NULL,
			extractor = @extractor, lease_until = NULL, indexed_at = now()
		WHERE content_hash = @hash`,
		map[string]any{"state": state, "format": format, "note": note, "extractor": ExtractorVersion, "hash": c.ContentHash}).Error
}

// save stores content's text and its index. A tsvector holds at most
// 1 MB: text that makes a larger one is shortened until it fits.
func (ix *Indexer) save(ctx context.Context, c claim, res Result) error {
	// Quiet: a tsvector too large is expected, and handled here.
	db := ix.db.Session(&gorm.Session{Logger: ix.db.Logger.LogMode(logger.Silent)}).WithContext(context.WithoutCancel(ctx))
	body := res.Text
	for {
		err := db.Exec(`
			UPDATE content_text SET state = 'done', format = @format, note = NULLIF(@note, ''), body = @body,
				tsv = to_tsvector('simple', @body), extractor = @extractor, lease_until = NULL, indexed_at = now()
			WHERE content_hash = @hash`,
			map[string]any{"format": res.Format, "note": res.Note, "body": body, "extractor": ExtractorVersion, "hash": c.ContentHash}).Error
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "54000" && len(body) > 1<<10 { // program_limit_exceeded
			body = truncate(body, len(body)/2)
			slog.InfoContext(ctx, "text too varied to index whole; keeping less", "content_hash", c.ContentHash, "bytes", len(body))
			continue
		}
		return err
	}
}

// truncate cuts s to at most n bytes, between characters.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Run indexes until ctx ends: workers read content at once, looking for
// more every poll when there's none, and the table is swept every sweep.
func (ix *Indexer) Run(ctx context.Context, workers int, poll, sweep time.Duration) {
	if n, err := ix.Prepare(ctx); err != nil {
		slog.ErrorContext(ctx, "couldn't queue content to read again", "err", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "reading content again with this indexer", "count", n)
	}
	ix.sweep(ctx)
	ix.logBacklog(ctx)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				ok, err := ix.Next(ctx)
				if err != nil && ctx.Err() == nil {
					slog.ErrorContext(ctx, "indexing failed", "err", err)
				}
				if !ok || err != nil {
					sleep(ctx, poll)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(sweep)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				ix.sweep(ctx)
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		ix.report(ctx)
	}()
	wg.Wait()
}

func (ix *Indexer) sweep(ctx context.Context) {
	queued, removed, err := ix.Sweep(ctx)
	switch {
	case err != nil && ctx.Err() == nil:
		slog.ErrorContext(ctx, "content sweep failed", "err", err)
	case queued > 0 || removed > 0:
		slog.InfoContext(ctx, "content sweep", "queued", queued, "removed", removed)
	}
}

func (ix *Indexer) logBacklog(ctx context.Context) {
	var pending int64
	if err := ix.db.WithContext(ctx).Raw(`SELECT count(*) FROM content_text WHERE state = 'pending'`).Scan(&pending).Error; err == nil {
		slog.InfoContext(ctx, "content waiting to be read", "count", pending)
	}
}

// report logs what was read each minute, when anything was.
func (ix *Indexer) report(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		done, skipped, failed := ix.done.Swap(0), ix.skipped.Swap(0), ix.failed.Swap(0)
		if done+skipped+failed > 0 {
			slog.InfoContext(ctx, "read content", "indexed", done, "skipped", skipped, "failed", failed)
			ix.logBacklog(ctx)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Drain reads everything waiting, one at a time, and returns how many it
// read. For tests, and for running the indexer once.
func (ix *Indexer) Drain(ctx context.Context) (int, error) {
	n := 0
	for {
		ok, err := ix.Next(ctx)
		if err != nil || !ok {
			return n, err
		}
		n++
	}
}
