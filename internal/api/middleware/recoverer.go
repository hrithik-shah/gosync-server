package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"gosync/internal/api/apperror"
)

// Recoverer turns a panic in any later handler into a logged 500 with the
// API's JSON error body. It replaces chi's Recoverer, which answers in
// plain text.
//
// http.ErrAbortHandler is re-panicked so net/http can abort the
// connection as that sentinel intends.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := wrapWriter(w, r)

		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}

			slog.ErrorContext(r.Context(), "panic serving request",
				"panic", rec,
				"method", r.Method,
				"path", r.URL.Path,
				"request_id", RequestID(r.Context()),
				"stack", string(debug.Stack()),
			)

			// If the handler already started the response, the status
			// line is gone; all that's left is to stop writing.
			if ww.Status() == 0 {
				WriteError(ww, r, apperror.Internal("internal server error", fmt.Errorf("panic: %v", rec)))
			}
		}()

		next.ServeHTTP(ww, r)
	})
}
