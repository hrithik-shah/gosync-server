package middleware

import (
	"net/http"

	"gosync/internal/api/apperror"
)

// LimitBody caps request bodies at maxBytes. A request whose
// Content-Length already exceeds the cap gets a 413 right away. Otherwise
// the body is wrapped in http.MaxBytesReader, and a handler that reads past
// the cap gets an *http.MaxBytesError, which WriteError renders as a 413.
func LimitBody(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > maxBytes {
				WriteError(w, r, apperror.PayloadTooLarge(maxBytes))
				return
			}
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			}
			next.ServeHTTP(w, r)
		})
	}
}
