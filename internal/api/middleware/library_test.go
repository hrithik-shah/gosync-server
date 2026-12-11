package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"gosync/internal/api/apperror"
)

type fakeLibraries map[uuid.UUID]Role // library ID → caller's role

func (f fakeLibraries) LibraryRole(_ context.Context, _ uuid.UUID, libraryID uuid.UUID) (Role, error) {
	role, ok := f[libraryID]
	if !ok {
		return "", apperror.NotFound("library not found")
	}
	return role, nil
}

func TestRoleAtLeast(t *testing.T) {
	tests := []struct {
		role, min Role
		want      bool
	}{
		{RoleOwner, RoleWriter, true},
		{RoleWriter, RoleWriter, true},
		{RoleReader, RoleWriter, false},
		{RoleReader, RoleReader, true},
		{Role("admin"), RoleReader, false}, // unknown roles grant nothing
		{Role(""), RoleReader, false},
	}
	for _, tt := range tests {
		if got := tt.role.AtLeast(tt.min); got != tt.want {
			t.Errorf("%q.AtLeast(%q) = %v, want %v", tt.role, tt.min, got, tt.want)
		}
	}
}

func TestLibraryAccess(t *testing.T) {
	userID := uuid.New()
	owned, shared, other := uuid.New(), uuid.New(), uuid.New()
	libs := fakeLibraries{owned: RoleOwner, shared: RoleReader}

	r := chi.NewRouter()
	r.Route("/libraries/{library_id}", func(r chi.Router) {
		r.Use(RequireLibraryAccess(libs))
		r.Get("/files", func(w http.ResponseWriter, r *http.Request) {
			if id := MustLibraryID(r); id != owned && id != shared {
				t.Errorf("library ID in context = %v", id)
			}
		})
		r.With(RequireLibraryRole(RoleWriter)).Post("/files", func(http.ResponseWriter, *http.Request) {})
	})

	tests := []struct {
		name       string
		method     string
		library    string
		wantStatus int
		wantCode   apperror.Code
	}{
		{"owner reads", http.MethodGet, owned.String(), http.StatusOK, ""},
		{"owner writes", http.MethodPost, owned.String(), http.StatusOK, ""},
		{"reader reads", http.MethodGet, shared.String(), http.StatusOK, ""},
		{"reader cannot write", http.MethodPost, shared.String(), http.StatusForbidden, apperror.CodeForbidden},
		{"no access looks like not found", http.MethodGet, other.String(), http.StatusNotFound, apperror.CodeNotFound},
		{"bad library ID", http.MethodGet, "main", http.StatusBadRequest, apperror.CodeInvalidRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := withUser(httptest.NewRequest(tt.method, "/libraries/"+tt.library+"/files", nil), userID)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantCode != "" {
				if body := decodeError(t, rec); body.Code != tt.wantCode {
					t.Errorf("code = %q, want %q", body.Code, tt.wantCode)
				}
			}
		})
	}
}
