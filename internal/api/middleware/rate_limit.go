package middleware

import (
	"context"
	"net/http"
	"sync"
	"time"

	"gosync/internal/api/apperror"
)

// A Limiter is a token bucket per key: each Allow takes a token, or says
// how long until one is free.
type Limiter interface {
	Allow(ctx context.Context, key string) (ok bool, wait time.Duration, err error)
}

// Limits makes named limiters, each allowing burst requests per key,
// refilled at perMinute requests a minute (a fraction for slower rates).
type Limits interface {
	Limiter(name string, burst int, perMinute float64) Limiter
}

// RateLimitByIP limits requests per client IP with l. Over the limit it
// answers 429 rate_limited with Retry-After.
//
// It is meant for unauthenticated endpoints such as login, where it slows
// password guessing. The client IP comes from ClientIP: the connection's
// address, or behind a proxy listed in TRUSTED_PROXIES, the address that
// proxy saw (see RealIP).
func RateLimitByIP(l Limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, wait, err := l.Allow(r.Context(), ClientIP(r))
			if err != nil {
				WriteError(w, r, apperror.Internal("rate limit check failed", err))
				return
			}
			if !ok {
				WriteError(w, r, apperror.RateLimited(wait))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimitByUser limits requests per signed-in user with l, for
// authenticated endpoints that could be used to probe, such as adding a
// library member by email. Mount it after RequireAuth.
func RateLimitByUser(l Limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, wait, err := l.Allow(r.Context(), MustUserID(r).String())
			if err != nil {
				WriteError(w, r, apperror.Internal("rate limit check failed", err))
				return
			}
			if !ok {
				WriteError(w, r, apperror.RateLimited(wait))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MemoryLimits keeps buckets in this process's memory: right for one
// server instance and for tests. Several instances need limits they all
// share (service.RateLimits), or each would grant the full limit.
func MemoryLimits() Limits { return memoryLimits{} }

type memoryLimits struct{}

func (memoryLimits) Limiter(_ string, burst int, perMinute float64) Limiter {
	return newLimiter(float64(burst), perMinute/60, time.Now)
}

func (l *limiter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	ok, wait := l.allow(key)
	return ok, wait, nil
}

type bucket struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	mu        sync.Mutex
	burst     float64
	rate      float64 // tokens per second
	now       func() time.Time
	buckets   map[string]*bucket
	lastSweep time.Time
}

func newLimiter(burst, ratePerSecond float64, now func() time.Time) *limiter {
	return &limiter{
		burst:     burst,
		rate:      ratePerSecond,
		now:       now,
		buckets:   make(map[string]*bucket),
		lastSweep: now(),
	}
}

// allow takes one token for key. If none is left it reports how long
// until one will be.
func (l *limiter) allow(key string) (bool, time.Duration) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.sweep(now)

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}

	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

// sweep drops buckets that have been idle long enough to refill
// completely, since a fresh bucket behaves the same. It runs at most once
// per refill period so allow stays O(1) amortized.
func (l *limiter) sweep(now time.Time) {
	fullAfter := time.Duration(l.burst / l.rate * float64(time.Second))
	if now.Sub(l.lastSweep) < fullAfter {
		return
	}
	for key, b := range l.buckets {
		if now.Sub(b.last) >= fullAfter {
			delete(l.buckets, key)
		}
	}
	l.lastSweep = now
}
