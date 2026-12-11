package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"gosync/internal/api/apperror"
)

// HandlerFunc is like http.HandlerFunc but can return an error.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// errorBody is the JSON error shape from api/openapi.yaml (Error schema).
type errorBody struct {
	Error     string         `json:"error"`
	Code      apperror.Code  `json:"code"`
	Details   map[string]any `json:"details,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
}

// ErrorHandler adapts a HandlerFunc to http.HandlerFunc, rendering any
// returned error as the API's JSON error body. If the handler already
// started the response before failing, the error is only logged, since
// the status line can no longer change.
func ErrorHandler(h HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ww := wrapWriter(w, r)
		err := h(ww, r)
		if err == nil {
			return
		}
		if ww.Status() != 0 {
			logError(r, apperror.Wrap(err), "handler failed after the response started")
			return
		}
		WriteError(ww, r, err)
	}
}

// WriteError renders err as the API's JSON error body. Middleware that
// rejects a request before a handler runs uses it too, so every error
// response has the same shape.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	// The client went away; nobody is left to read a response.
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return
	}

	appErr := apperror.Wrap(err)
	logError(r, appErr, "request failed")

	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if appErr.Status == http.StatusUnauthorized {
		h.Set("WWW-Authenticate", `Bearer realm="gosync"`)
	}
	if appErr.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(int(math.Ceil(appErr.RetryAfter.Seconds()))))
	}

	w.WriteHeader(appErr.Status)
	_ = json.NewEncoder(w).Encode(errorBody{
		Error:     appErr.Message,
		Code:      appErr.Code,
		Details:   appErr.Details,
		RequestID: RequestID(r.Context()),
	})
}

// NotFound is the router's handler for unknown routes.
func NotFound(w http.ResponseWriter, r *http.Request) {
	WriteError(w, r, apperror.NotFound("route not found"))
}

// MethodNotAllowed is the router's handler for a known route called with
// the wrong method. It sets the Allow header, which RFC 9110 requires on a 405.
func MethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if allowed := allowedMethods(r); len(allowed) > 0 {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
	}
	WriteError(w, r, apperror.MethodNotAllowed())
}

func allowedMethods(r *http.Request) []string {
	rctx := chi.RouteContext(r.Context())
	if rctx == nil || rctx.Routes == nil {
		return nil
	}
	var allowed []string
	for _, m := range []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	} {
		if rctx.Routes.Match(chi.NewRouteContext(), m, r.URL.Path) {
			allowed = append(allowed, m)
		}
	}
	return allowed
}

// logError logs 5xx errors with their cause at error level. Client errors
// are expected traffic, so they are logged at debug level only.
func logError(r *http.Request, appErr *apperror.AppError, msg string) {
	attrs := []any{
		"status", appErr.Status,
		"code", appErr.Code,
		"method", r.Method,
		"path", r.URL.Path,
		"request_id", RequestID(r.Context()),
	}
	if appErr.Status >= http.StatusInternalServerError {
		if appErr.Err != nil {
			attrs = append(attrs, "err", appErr.Err)
		}
		slog.ErrorContext(r.Context(), msg, attrs...)
		return
	}
	slog.DebugContext(r.Context(), msg, append(attrs, "message", appErr.Message)...)
}

// wrapWriter returns w if it already reports its status, otherwise wraps it.
func wrapWriter(w http.ResponseWriter, r *http.Request) chimw.WrapResponseWriter {
	if ww, ok := w.(chimw.WrapResponseWriter); ok {
		return ww
	}
	return chimw.NewWrapResponseWriter(w, r.ProtoMajor)
}
