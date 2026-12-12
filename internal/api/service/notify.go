package service

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
)

// headsChannel is the Postgres channel library writes notify on, so watch
// streams on every server instance learn of writes made on any of them
// (PROTOCOL.md §14.2). The payload is "<library id>:<head_seq>".
const headsChannel = "gosync_heads"

// ListenerName is the listener connection's application_name, as
// pg_stat_activity shows it.
const ListenerName = "gosync-heads-listener"

// notifyHead queues a head_seq notification inside tx. Postgres delivers
// it only if, and when, tx commits, so listeners never hear of a write
// that didn't happen.
func notifyHead(tx *gorm.DB, libraryID uuid.UUID, headSeq int64) error {
	return tx.Exec(`SELECT pg_notify(?, ?)`, headsChannel, libraryID.String()+":"+strconv.FormatInt(headSeq, 10)).Error
}

func parseHead(payload string) (uuid.UUID, int64, error) {
	id, seq, ok := strings.Cut(payload, ":")
	if !ok {
		return uuid.Nil, 0, fmt.Errorf("malformed notification %q", payload)
	}
	lib, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, 0, err
	}
	n, err := strconv.ParseInt(seq, 10, 64)
	return lib, n, err
}

// ListenHeads relays head_seq notifications from every server instance to
// this instance's broker until ctx ends. It holds one connection of its
// own and reconnects when that drops. Notifications sent while it was
// disconnected are lost, so after each (re)connect it publishes the
// current head of every library someone here is watching.
func ListenHeads(ctx context.Context, databaseURL string, db *gorm.DB, broker *Broker) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := listenOnce(ctx, databaseURL, db, broker, func() { backoff = time.Second })
		if ctx.Err() != nil {
			return
		}
		slog.WarnContext(ctx, "live update listener disconnected; retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, 30*time.Second)
	}
}

func listenOnce(ctx context.Context, databaseURL string, db *gorm.DB, broker *Broker, connected func()) error {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return err
	}
	cfg.RuntimeParams["application_name"] = ListenerName
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN "+headsChannel); err != nil {
		return err
	}
	connected()
	catchUp(ctx, db, broker)
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		lib, seq, err := parseHead(n.Payload)
		if err != nil {
			slog.WarnContext(ctx, "ignoring live update notification", "err", err)
			continue
		}
		broker.Publish(lib, seq)
	}
}

// catchUp publishes the head of every library with a watcher here.
func catchUp(ctx context.Context, db *gorm.DB, broker *Broker) {
	libs := broker.Libraries()
	if len(libs) == 0 {
		return
	}
	var heads []struct {
		ID       uuid.UUID
		EventSeq int64
	}
	if err := db.WithContext(ctx).Raw(`SELECT id, event_seq FROM libraries WHERE id IN ?`, libs).Scan(&heads).Error; err != nil {
		slog.WarnContext(ctx, "couldn't refresh watched libraries' heads", "err", err)
		return
	}
	for _, h := range heads {
		broker.Publish(h.ID, h.EventSeq)
	}
}
