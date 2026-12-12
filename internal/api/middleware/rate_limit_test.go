package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gosync/internal/api/apperror"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestLimiterBurstAndRefill(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	l := newLimiter(3, 1.0/10, clock.now) // burst 3, one token every 10s

	for i := range 3 {
		if ok, _ := l.allow("1.2.3.4"); !ok {
			t.Fatalf("request %d within burst was rejected", i+1)
		}
	}

	ok, wait := l.allow("1.2.3.4")
	if ok {
		t.Fatal("request over burst was allowed")
	}
	if wait != 10*time.Second {
		t.Errorf("wait = %v, want 10s", wait)
	}

	if ok, _ := l.allow("5.6.7.8"); !ok {
		t.Error("a different IP was limited by someone else's bucket")
	}

	clock.advance(10 * time.Second)
	if ok, _ := l.allow("1.2.3.4"); !ok {
		t.Error("request after refill was rejected")
	}
}

func TestLimiterSweepsIdleBuckets(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	l := newLimiter(2, 1, clock.now) // full again after 2s idle

	l.allow("a")
	l.allow("b")
	clock.advance(3 * time.Second)
	l.allow("c") // triggers the sweep

	if _, ok := l.buckets["a"]; ok {
		t.Error("idle bucket a was not swept")
	}
	if len(l.buckets) != 1 {
		t.Errorf("buckets = %d, want only c", len(l.buckets))
	}
}

func TestRateLimitByIPMiddleware(t *testing.T) {
	h := RateLimitByIP(MemoryLimits().Limiter("login", 2, 1))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	do := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.RemoteAddr = "203.0.113.7:51234"
		req.Header.Set("X-Forwarded-For", "198.51.100.1") // must not let clients pick their bucket
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	do()
	do()
	rec := do()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if body := decodeError(t, rec); body.Code != apperror.CodeRateLimited {
		t.Errorf("code = %q, want rate_limited", body.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("missing Retry-After header")
	}
}
