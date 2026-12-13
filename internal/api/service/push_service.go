package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/database"
	"gosync/internal/push"
)

// Pusher delivers one push; *push.Client is the real one.
type Pusher interface {
	Send(ctx context.Context, n push.Notification) error
}

const (
	// pushLease is how long a sender holds a claimed push. An instance
	// that dies mid-send leaves its claim, and another sends the push once
	// the lease lapses.
	pushLease = 30 * time.Second
	// pushMaxAttempts is how often a push that keeps failing is tried
	// before it's dropped. A push only says "sync now": the device syncs
	// on its own schedule anyway.
	pushMaxAttempts = 5
	// pushParallel bounds the pushes one sender has in flight.
	pushParallel = 16
)

// PushService stores devices' APNs tokens and sends a push to a library's
// other devices when its head_seq advances (PROTOCOL.md §15). Writes queue
// pushes in push_outbox inside their transaction (queuePushes); senders
// on any number of server instances claim them with SKIP LOCKED.
type PushService struct {
	db       *gorm.DB
	sender   Pusher        // nil: tokens are kept, nothing is sent
	interval time.Duration // at most one push per device and library per interval
}

func NewPushService(db *gorm.DB) *PushService {
	return &PushService{db: db, interval: 5 * time.Second}
}

// SetSender turns sending on: through p, at most one push per device and
// library every interval.
func (s *PushService) SetSender(p Pusher, interval time.Duration) {
	s.sender = p
	s.interval = interval
}

// SetToken stores the device's token of one kind, replacing the one it
// had. A token another device held moves to this one: it belongs to the
// app install, which signed in again.
func (s *PushService) SetToken(ctx context.Context, userID, deviceID uuid.UUID, kind, token, environment string) error {
	if err := s.ownDevice(ctx, userID, deviceID); err != nil {
		return err
	}
	token = strings.ToLower(token)
	store := func() error {
		return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(`DELETE FROM push_tokens WHERE kind = ? AND token = ? AND device_id <> ?`, kind, token, deviceID).Error; err != nil {
				return err
			}
			return tx.Exec(`
				INSERT INTO push_tokens (device_id, kind, token, environment) VALUES (?, ?, ?, ?)
				ON CONFLICT (device_id, kind) DO UPDATE
				SET token = EXCLUDED.token, environment = EXCLUDED.environment, updated_at = now()`,
				deviceID, kind, token, environment).Error
		})
	}
	err := store()
	if database.IsUniqueViolation(err, "push_tokens_token_idx") {
		// Another device registered the same token at the same moment;
		// this one, registering now, gets it.
		err = store()
	}
	if err != nil {
		return apperror.Internal("failed to store push token", err)
	}
	return nil
}

// DeleteToken removes the device's token of one kind. Deleting a token
// that isn't there succeeds.
func (s *PushService) DeleteToken(ctx context.Context, userID, deviceID uuid.UUID, kind string) error {
	if err := s.ownDevice(ctx, userID, deviceID); err != nil {
		return err
	}
	if err := s.db.WithContext(ctx).Exec(`DELETE FROM push_tokens WHERE device_id = ? AND kind = ?`, deviceID, kind).Error; err != nil {
		return apperror.Internal("failed to delete push token", err)
	}
	return nil
}

func (s *PushService) ownDevice(ctx context.Context, userID, deviceID uuid.UUID) error {
	var rows []struct{ Revoked bool }
	err := s.db.WithContext(ctx).Raw(`SELECT revoked_at IS NOT NULL AS revoked FROM devices WHERE id = ? AND user_id = ?`,
		deviceID, userID).Scan(&rows).Error
	if err != nil {
		return apperror.Internal("failed to look up device", err)
	}
	if len(rows) == 0 {
		return apperror.NotFound("device not found")
	}
	if rows[0].Revoked {
		return apperror.DeviceRevoked()
	}
	return nil
}

// forgetDevice drops a revoked device's tokens and queued pushes.
func forgetDevice(tx *gorm.DB, deviceID uuid.UUID) error {
	if err := tx.Exec(`DELETE FROM push_tokens WHERE device_id = ?`, deviceID).Error; err != nil {
		return err
	}
	return tx.Exec(`DELETE FROM push_outbox WHERE device_id = ?`, deviceID).Error
}

// queuePushes runs inside a library write that took head_seq to headSeq:
// every device with a token whose user can read the library, except the
// writing device, should hear of it. A device's row already queued keeps
// its due time, so pushes coalesce.
func queuePushes(tx *gorm.DB, libraryID uuid.UUID, headSeq int64, writer *uuid.UUID) error {
	return tx.Exec(`
		INSERT INTO push_outbox (device_id, library_id, head_seq)
		SELECT DISTINCT d.id, m.library_id, ?::bigint
		FROM library_members m
		JOIN devices d ON d.user_id = m.user_id AND d.revoked_at IS NULL
		JOIN push_tokens t ON t.device_id = d.id
		WHERE m.library_id = ? AND d.id IS DISTINCT FROM ?::uuid
		ON CONFLICT (device_id, library_id) DO UPDATE
		SET head_seq = GREATEST(push_outbox.head_seq, EXCLUDED.head_seq)`,
		headSeq, libraryID, writer).Error
}

type duePush struct {
	DeviceID  uuid.UUID
	LibraryID uuid.UUID
	HeadSeq   int64
	Attempts  int
}

type pushToken struct {
	DeviceID    uuid.UUID
	Kind        string
	Token       string
	Environment string
}

// SendDue sends up to limit due pushes and returns how many devices it
// pushed to. Without a sender it does nothing.
func (s *PushService) SendDue(ctx context.Context, limit int) (int, error) {
	if s.sender == nil {
		return 0, nil
	}
	var due []duePush
	err := s.db.WithContext(ctx).Raw(`
		UPDATE push_outbox o SET lease_until = now() + make_interval(secs => ?)
		FROM (
			SELECT device_id, library_id FROM push_outbox
			WHERE head_seq > sent_seq AND due_at <= now()
			  AND (lease_until IS NULL OR lease_until < now())
			ORDER BY due_at LIMIT ?
			FOR UPDATE SKIP LOCKED
		) c
		WHERE o.device_id = c.device_id AND o.library_id = c.library_id
		RETURNING o.device_id, o.library_id, o.head_seq, o.attempts`,
		pushLease.Seconds(), limit).Scan(&due).Error
	if err != nil || len(due) == 0 {
		return 0, err
	}

	devices := make([]uuid.UUID, len(due))
	for i, d := range due {
		devices[i] = d.DeviceID
	}
	var tokens []pushToken
	if err := s.db.WithContext(ctx).Raw(`
		SELECT t.device_id, t.kind, t.token, t.environment
		FROM push_tokens t JOIN devices d ON d.id = t.device_id
		WHERE t.device_id IN ? AND d.revoked_at IS NULL
		ORDER BY t.device_id, t.kind`, devices).Scan(&tokens).Error; err != nil {
		s.release(ctx, due)
		return 0, err
	}
	byDevice := map[uuid.UUID][]pushToken{}
	for _, t := range tokens {
		byDevice[t.DeviceID] = append(byDevice[t.DeviceID], t)
	}

	var (
		wg     sync.WaitGroup
		sem    = make(chan struct{}, pushParallel)
		mu     sync.Mutex
		pushed int
	)
	for _, d := range due {
		wg.Add(1)
		sem <- struct{}{}
		go func(d duePush) {
			defer wg.Done()
			defer func() { <-sem }()
			ok := s.deliver(ctx, d, byDevice[d.DeviceID])
			if ok {
				mu.Lock()
				pushed++
				mu.Unlock()
			}
		}(d)
	}
	wg.Wait()
	return pushed, nil
}

// deliver sends d to each of the device's tokens and records the outcome.
// It reports whether any push went out.
func (s *PushService) deliver(ctx context.Context, d duePush, tokens []pushToken) bool {
	sent, retry := false, false
	var retryAfter time.Duration
	for _, t := range tokens {
		err := s.sender.Send(ctx, push.Notification{
			Kind: t.Kind, Token: t.Token, Environment: t.Environment, LibraryID: d.LibraryID, HeadSeq: d.HeadSeq,
		})
		var apnsErr *push.Error
		switch {
		case err == nil:
			sent = true
		case errors.As(err, &apnsErr) && apnsErr.TokenGone():
			slog.InfoContext(ctx, "dropping a push token APNs refused", "device_id", d.DeviceID, "kind", t.Kind, "reason", apnsErr.Reason)
			if err := s.db.WithContext(ctx).Exec(`DELETE FROM push_tokens WHERE kind = ? AND token = ?`, t.Kind, t.Token).Error; err != nil {
				slog.WarnContext(ctx, "failed to drop push token", "err", err)
			}
		case errors.As(err, &apnsErr) && !apnsErr.Retryable():
			slog.WarnContext(ctx, "APNs refused a push", "device_id", d.DeviceID, "kind", t.Kind, "status", apnsErr.Status, "reason", apnsErr.Reason)
		default:
			// A network failure, or a retryable refusal.
			retry = true
			if apnsErr != nil {
				retryAfter = max(retryAfter, apnsErr.RetryAfter)
			}
			slog.WarnContext(ctx, "push failed; will retry", "device_id", d.DeviceID, "kind", t.Kind, "err", err)
		}
	}

	db := s.db.WithContext(context.WithoutCancel(ctx))
	if retry && !sent && d.Attempts+1 < pushMaxAttempts {
		backoff := max(retryAfter, time.Duration(1<<d.Attempts)*time.Second)
		if err := db.Exec(`
			UPDATE push_outbox SET lease_until = NULL, attempts = attempts + 1, due_at = now() + make_interval(secs => ?)
			WHERE device_id = ? AND library_id = ?`, backoff.Seconds(), d.DeviceID, d.LibraryID).Error; err != nil {
			slog.WarnContext(ctx, "failed to reschedule a push", "err", err)
		}
		return false
	}
	// Done: sent, or nothing more to try. Writes since the claim stay
	// queued and go one interval from now.
	if err := db.Exec(`
		UPDATE push_outbox SET sent_seq = GREATEST(sent_seq, ?), lease_until = NULL, attempts = 0,
		       due_at = now() + make_interval(secs => ?)
		WHERE device_id = ? AND library_id = ?`, d.HeadSeq, s.interval.Seconds(), d.DeviceID, d.LibraryID).Error; err != nil {
		slog.WarnContext(ctx, "failed to record a push", "err", err)
	}
	return sent
}

// release gives claimed pushes back, for another pass.
func (s *PushService) release(ctx context.Context, due []duePush) {
	db := s.db.WithContext(context.WithoutCancel(ctx))
	for _, d := range due {
		db.Exec(`UPDATE push_outbox SET lease_until = NULL WHERE device_id = ? AND library_id = ?`, d.DeviceID, d.LibraryID)
	}
}

// RunSender sends due pushes every poll interval until ctx ends.
func (s *PushService) RunSender(ctx context.Context, poll time.Duration) {
	const batch = 200
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for {
			n, err := s.SendDue(ctx, batch)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "sending pushes failed", "err", err)
			}
			if err != nil || n < batch {
				break
			}
		}
	}
}
