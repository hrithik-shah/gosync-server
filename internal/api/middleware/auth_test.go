package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/utils/jwtutil"
)

const testSecret = "test-secret-that-is-at-least-32-bytes-long"

func TestRequireAuth(t *testing.T) {
	userID := uuid.New()

	valid, err := jwtutil.Encode(userID, testSecret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := jwtutil.Encode(userID, testSecret, -time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	otherSecret, err := jwtutil.Encode(userID, "a-different-secret-that-is-32-bytes!!", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		header     string
		wantStatus int
		wantReason string
	}{
		{"valid token", "Bearer " + valid, http.StatusOK, ""},
		{"lowercase scheme", "bearer " + valid, http.StatusOK, ""},
		{"no header", "", http.StatusUnauthorized, apperror.ReasonMissingToken},
		{"wrong scheme", "Basic " + valid, http.StatusUnauthorized, apperror.ReasonMissingToken},
		{"empty token", "Bearer ", http.StatusUnauthorized, apperror.ReasonMissingToken},
		{"garbage token", "Bearer not.a.jwt", http.StatusUnauthorized, apperror.ReasonInvalidToken},
		{"wrong secret", "Bearer " + otherSecret, http.StatusUnauthorized, apperror.ReasonInvalidToken},
		{"expired token", "Bearer " + expired, http.StatusUnauthorized, apperror.ReasonTokenExpired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotUser uuid.UUID
			h := RequireAuth(JWTVerifier(testSecret))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotUser = MustUserID(r)
			}))

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusOK {
				if gotUser != userID {
					t.Errorf("user ID = %v, want %v", gotUser, userID)
				}
				return
			}
			body := decodeError(t, rec)
			if body.Code != apperror.CodeUnauthorized {
				t.Errorf("code = %q, want unauthorized", body.Code)
			}
			if body.Details["reason"] != tt.wantReason {
				t.Errorf("details.reason = %v, want %q", body.Details["reason"], tt.wantReason)
			}
		})
	}
}

func TestRequireAuthEmptySecretIs500(t *testing.T) {
	h := RequireAuth(JWTVerifier(""))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler ran with an unverifiable token")
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer anything")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

// withUser simulates RequireAuth having run.
func withUser(r *http.Request, id uuid.UUID) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userIDCtxKey, id))
}
