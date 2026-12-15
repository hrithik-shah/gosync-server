package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/utils/jwtutil"
)

type ctxKey int

const (
	userIDCtxKey ctxKey = iota
	deviceIDCtxKey
	libraryIDCtxKey
	libraryRoleCtxKey
	clientIPCtxKey
	userRoleCtxKey
)

// TokenVerifier checks an access token and returns the user it belongs
// to. Return jwtutil.ErrTokenExpired for an expired token so the client is
// told to refresh rather than log in again.
type TokenVerifier func(token string) (uuid.UUID, error)

// JWTVerifier verifies the API's HS256 access tokens with secret.
func JWTVerifier(secret string) TokenVerifier {
	return func(token string) (uuid.UUID, error) {
		return jwtutil.Decode(token, secret)
	}
}

// RequireAuth rejects requests without a valid "Authorization: Bearer
// <token>" header with a 401 and stores the authenticated user's ID in
// the request context.
//
// The 401 body carries details.reason (missing_token, invalid_token or
// token_expired) so clients know whether a refresh can fix it.
func RequireAuth(verify TokenVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r)
			if !ok {
				WriteError(w, r, apperror.UnauthorizedReason("missing or malformed bearer token", apperror.ReasonMissingToken))
				return
			}

			userID, err := verify(token)
			switch {
			case errors.Is(err, jwtutil.ErrTokenExpired):
				WriteError(w, r, apperror.UnauthorizedReason("access token expired", apperror.ReasonTokenExpired))
				return
			case errors.Is(err, jwtutil.ErrEmptySecret):
				WriteError(w, r, apperror.Internal("authentication is misconfigured", err))
				return
			case err != nil:
				WriteError(w, r, apperror.UnauthorizedReason("invalid access token", apperror.ReasonInvalidToken))
				return
			}

			ctx := context.WithValue(r.Context(), userIDCtxKey, userID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// bearerToken extracts the token from the Authorization header. The scheme
// name is case-insensitive (RFC 9110 §11.1).
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

// UserID returns the authenticated user's ID set by RequireAuth.
func UserID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(userIDCtxKey).(uuid.UUID)
	return id, ok
}

// MustUserID returns the authenticated user's ID. It panics if the route
// isn't behind RequireAuth, which is a programming error.
func MustUserID(r *http.Request) uuid.UUID {
	id, ok := UserID(r.Context())
	if !ok {
		panic("middleware.MustUserID: route is not behind RequireAuth")
	}
	return id
}
