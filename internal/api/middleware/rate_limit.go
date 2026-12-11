package middleware

import (
	"net"
	"net/http"
	"sync"
	"time"

	"gosync/internal/api/apperror"
)

// RateLimitByIP allows each client IP a burst of `burst` requests, refilled
// at `perMinute` requests per minute (a token bucket). Over the limit it
// answers 429 rate_limited with Retry-After.
//
// It is meant for unauthenticated endpoints such as login, where it slows
// password guessing. The client IP is r.RemoteAddr: X-Forwarded-For is
// not trusted, because any client can set it. Behind a reverse proxy every
// client shares the proxy's IP, so add a trusted real-IP step before this
// middleware when deploying that way.
//
// State is in memory and per process.
func RateLimitByIP(burst, perMinute int) func(http.Handler) http.Handler {
	l := newLimiter(float64(burst), float64(perMinute)/60, time.Now)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ok, wait := l.allow(clientIP(r)); !ok {
				WriteError(w, r, apperror.RateLimited(wait))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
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
