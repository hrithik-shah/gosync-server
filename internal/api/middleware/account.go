package middleware

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/models"
)

// AccountStatus is what each request needs to know about its account.
type AccountStatus struct {
	Role     models.UserRole
	Disabled bool
}

// AccountChecker looks up an account's current status. ok is false when
// the account no longer exists.
type AccountChecker interface {
	AccountStatus(ctx context.Context, userID uuid.UUID) (status AccountStatus, ok bool, err error)
}

// RequireAccount checks, after RequireAuth, that the token's account
// still exists and isn't disabled, and stores its site-wide role in the
// request context (PROTOCOL.md §18). Access tokens are stateless, so
// without this a deleted or disabled account would keep access until its
// token expired.
//
// A deleted account gets 401 invalid_token, as a token for no account
// would; a disabled one gets 403 account_disabled.
func RequireAccount(c AccountChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID, ok := UserID(r.Context())
			if !ok {
				WriteError(w, r, apperror.Internal("RequireAccount used without RequireAuth", nil))
				return
			}
			status, ok, err := c.AccountStatus(r.Context(), userID)
			switch {
			case err != nil:
				WriteError(w, r, apperror.Internal("failed to look up account", err))
				return
			case !ok:
				WriteError(w, r, apperror.UnauthorizedReason("the account no longer exists", apperror.ReasonInvalidToken))
				return
			case status.Disabled:
				WriteError(w, r, apperror.AccountDisabled())
				return
			}
			ctx := context.WithValue(r.Context(), userRoleCtxKey, status.Role)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// UserRole returns the account's site-wide role set by RequireAccount.
func UserRole(ctx context.Context) (models.UserRole, bool) {
	role, ok := ctx.Value(userRoleCtxKey).(models.UserRole)
	return role, ok
}

// RequireAdmin rejects, with 403, callers who aren't admins. Mount it
// after RequireAccount.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role, ok := UserRole(r.Context())
		if !ok {
			WriteError(w, r, apperror.Internal("RequireAdmin used without RequireAccount", nil))
			return
		}
		if role != models.UserRoleAdmin {
			WriteError(w, r, apperror.Forbidden("this needs an admin account"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
