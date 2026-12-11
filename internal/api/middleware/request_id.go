package middleware

import (
	"context"
	"net/http"
	"regexp"

	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
)

// HeaderRequestID is read from requests and always set on responses.
const HeaderRequestID = "X-Request-ID"

// A caller-supplied ID is kept only if it is short and plain, so it can't
// inject content into logs or bloat them.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// RequestID gives every request an ID: the caller's X-Request-ID if it is
// well-formed, otherwise a new UUID. The ID is stored under chi's
// RequestIDKey, so chi's Logger prints it too. It is echoed in the
// X-Request-ID response header and in error bodies, so a user can quote
// it in a bug report.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderRequestID)
		if !validRequestID.MatchString(id) {
			id = uuid.NewString()
		}

		w.Header().Set(HeaderRequestID, id)
		ctx := context.WithValue(r.Context(), chimw.RequestIDKey, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequestID returns the request's ID, or "" outside RequestIDMiddleware.
func RequestID(ctx context.Context) string {
	return chimw.GetReqID(ctx)
}
