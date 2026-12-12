package middleware

import (
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// RequestLogger logs one line per request with its status, size,
// duration and request ID. Health checks are logged at debug level so
// container probes don't flood the log.
func RequestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := wrapWriter(w, r)

			next.ServeHTTP(ww, r)

			status := ww.Status()
			if status == 0 {
				status = http.StatusOK // nothing written; net/http sends 200
			}
			level := slog.LevelInfo
			if r.URL.Path == "/health" || r.URL.Path == "/ready" {
				level = slog.LevelDebug
			}
			logger.LogAttrs(r.Context(), level, "request",
				slog.String("method", r.Method),
				slog.String("path", loggedPath(r.URL.Path)),
				slog.Int("status", status),
				slog.Int("bytes", ww.BytesWritten()),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
				slog.String("request_id", RequestID(r.Context())),
				slog.String("remote", ClientIP(r)),
			)
		})
	}
}

// downloadPrefix starts download links, whose path is a bearer token.
const downloadPrefix = "/api/v1/downloads/"

// loggedPath keeps download-link tokens out of the logs.
func loggedPath(p string) string {
	if strings.HasPrefix(p, downloadPrefix) && len(p) > len(downloadPrefix) {
		return downloadPrefix + "[redacted]"
	}
	return p
}
