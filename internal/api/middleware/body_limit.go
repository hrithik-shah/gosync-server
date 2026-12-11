package middleware

import (
	"context"
	"io"
	"net/http"
)

type bodyLimitKey struct{}

type bodyLimit struct{ max int64 }

// LimitBody caps request bodies at maxBytes. A route can raise the cap
// for itself with RaiseBodyLimit (content uploads do), so the cap is
// enforced when the handler first reads the body, not before routing:
//   - a declared Content-Length over the cap fails the first read;
//   - otherwise the body is an http.MaxBytesReader, which fails a read
//     past the cap.
//
// Either way the handler gets an *http.MaxBytesError, which WriteError
// renders as a 413.
func LimitBody(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lim := &bodyLimit{max: maxBytes}
			r = r.WithContext(context.WithValue(r.Context(), bodyLimitKey{}, lim))
			if r.Body != nil && r.Body != http.NoBody {
				r.Body = &limitedBody{w: w, declared: r.ContentLength, lim: lim, body: r.Body}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RaiseBodyLimit replaces the LimitBody cap for the routes it wraps.
func RaiseBodyLimit(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if lim, ok := r.Context().Value(bodyLimitKey{}).(*bodyLimit); ok {
				lim.max = maxBytes
			}
			next.ServeHTTP(w, r)
		})
	}
}

type limitedBody struct {
	w        http.ResponseWriter
	declared int64 // Content-Length, -1 if unknown
	lim      *bodyLimit
	body     io.ReadCloser
	r        io.ReadCloser // the MaxBytesReader, made on the first read
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.r == nil {
		if b.declared > b.lim.max {
			return 0, &http.MaxBytesError{Limit: b.lim.max}
		}
		b.r = http.MaxBytesReader(b.w, b.body, b.lim.max)
	}
	return b.r.Read(p)
}

func (b *limitedBody) Close() error { return b.body.Close() }
