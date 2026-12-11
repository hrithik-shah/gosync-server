package middleware

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"gosync/internal/api/apperror"
)

// Role is a user's access level in a library.
type Role string

const (
	RoleReader Role = "reader"
	RoleWriter Role = "writer"
	RoleOwner  Role = "owner"
)

func (r Role) rank() int {
	switch r {
	case RoleReader:
		return 1
	case RoleWriter:
		return 2
	case RoleOwner:
		return 3
	default:
		return 0
	}
}

// AtLeast reports whether r grants at least the access of min.
func (r Role) AtLeast(min Role) bool {
	return r.rank() > 0 && r.rank() >= min.rank()
}

// LibraryAuthorizer returns userID's role in libraryID. It returns
// apperror.NotFound when the library doesn't exist or the user has no
// access, so callers can't tell the two apart.
type LibraryAuthorizer interface {
	LibraryRole(ctx context.Context, userID, libraryID uuid.UUID) (Role, error)
}

// RequireLibraryAccess resolves the {library_id} URL parameter, rejects
// callers with no access to that library (404), and stores the library ID
// and the caller's role in the request context. Mount it on the
// /libraries/{library_id} subrouter, after RequireAuth.
func RequireLibraryAccess(a LibraryAuthorizer) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID, ok := UserID(r.Context())
			if !ok {
				WriteError(w, r, apperror.Internal("RequireLibraryAccess used without RequireAuth", nil))
				return
			}

			libraryID, err := uuid.Parse(chi.URLParam(r, "library_id"))
			if err != nil {
				WriteError(w, r, apperror.BadRequest("library_id must be a UUID"))
				return
			}

			role, err := a.LibraryRole(r.Context(), userID, libraryID)
			if err != nil {
				WriteError(w, r, err)
				return
			}
			if !role.AtLeast(RoleReader) {
				WriteError(w, r, apperror.NotFound("library not found"))
				return
			}

			ctx := context.WithValue(r.Context(), libraryIDCtxKey, libraryID)
			ctx = context.WithValue(ctx, libraryRoleCtxKey, role)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireLibraryRole rejects callers whose role is below min with a 403.
// Apply it to mutation routes (min = RoleWriter), after
// RequireLibraryAccess.
func RequireLibraryRole(min Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role, ok := LibraryRole(r.Context())
			if !ok {
				WriteError(w, r, apperror.Internal("RequireLibraryRole used without RequireLibraryAccess", nil))
				return
			}
			if !role.AtLeast(min) {
				WriteError(w, r, apperror.Forbidden("this action needs "+string(min)+" access to the library"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// LibraryID returns the library ID set by RequireLibraryAccess.
func LibraryID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(libraryIDCtxKey).(uuid.UUID)
	return id, ok
}

// LibraryRole returns the caller's role set by RequireLibraryAccess.
func LibraryRole(ctx context.Context) (Role, bool) {
	role, ok := ctx.Value(libraryRoleCtxKey).(Role)
	return role, ok
}

// MustLibraryID returns the library ID. It panics if the route isn't
// behind RequireLibraryAccess, which is a programming error.
func MustLibraryID(r *http.Request) uuid.UUID {
	id, ok := LibraryID(r.Context())
	if !ok {
		panic("middleware.MustLibraryID: route is not behind RequireLibraryAccess")
	}
	return id
}
