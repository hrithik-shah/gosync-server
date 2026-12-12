package service

import (
	"context"
	"sync"
	"time"

	"gorm.io/gorm"

	"gosync/internal/api/middleware"
)

// RateLimits keeps rate-limit buckets in Postgres, so every server
// instance draws on the same ones (PROTOCOL.md §14.3).
type RateLimits struct{ db *gorm.DB }

func NewRateLimits(db *gorm.DB) *RateLimits { return &RateLimits{db: db} }

func (r *RateLimits) Limiter(name string, burst, perMinute int) middleware.Limiter {
	rate := float64(perMinute) / 60
	return &pgLimiter{
		db:        r.db,
		prefix:    name + ":",
		burst:     float64(burst),
		rate:      rate,
		fullAfter: time.Duration(float64(burst) / rate * float64(time.Second)),
	}
}

type pgLimiter struct {
	db        *gorm.DB
	prefix    string
	burst     float64
	rate      float64 // tokens per second
	fullAfter time.Duration

	mu        sync.Mutex
	lastSweep time.Time
}

// Allow refills and takes a token in one statement: the upsert locks the
// bucket's row, so concurrent requests on any instance queue on it and
// each sees the last one's result.
func (l *pgLimiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	l.sweep(ctx)
	args := map[string]any{"key": l.prefix + key, "burst": l.burst, "rate": l.rate}
	var left []float64
	err := l.db.WithContext(ctx).Raw(`
		INSERT INTO rate_limits AS r (key, tokens, updated_at)
		VALUES (@key, @burst - 1, clock_timestamp())
		ON CONFLICT (key) DO UPDATE SET
			tokens = least(@burst, r.tokens + extract(epoch FROM clock_timestamp() - r.updated_at) * @rate) - 1,
			updated_at = clock_timestamp()
		WHERE least(@burst, r.tokens + extract(epoch FROM clock_timestamp() - r.updated_at) * @rate) >= 1
		RETURNING tokens`, args).Scan(&left).Error
	if err != nil {
		return false, 0, err
	}
	if len(left) == 1 {
		return true, 0, nil
	}
	// Limited: the row is unchanged, so its tokens keep refilling.
	var have []float64
	if err := l.db.WithContext(ctx).Raw(`
		SELECT least(@burst, tokens + extract(epoch FROM clock_timestamp() - updated_at) * @rate)
		FROM rate_limits WHERE key = @key`, args).Scan(&have).Error; err != nil {
		return false, 0, err
	}
	wait := time.Second
	if len(have) == 1 && have[0] < 1 {
		wait = time.Duration((1 - have[0]) / l.rate * float64(time.Second))
	}
	return false, wait, nil
}

// sweep deletes this limiter's buckets that have sat long enough to be
// full again, at most once per refill period per instance: a missing
// bucket behaves exactly like a full one. A bucket used meanwhile no
// longer matches the condition, which Postgres rechecks after the row
// lock, so it stays.
func (l *pgLimiter) sweep(ctx context.Context) {
	l.mu.Lock()
	due := time.Since(l.lastSweep) >= l.fullAfter
	if due {
		l.lastSweep = time.Now()
	}
	l.mu.Unlock()
	if !due {
		return
	}
	l.db.WithContext(context.WithoutCancel(ctx)).Exec(`
		DELETE FROM rate_limits WHERE starts_with(key, ?) AND updated_at < clock_timestamp() - make_interval(secs => ?)`,
		l.prefix, l.fullAfter.Seconds())
}
