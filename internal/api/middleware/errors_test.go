package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"gosync/internal/api/apperror"
)

// decodeError reads the JSON error body from a recorded response.
func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorBody {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %v (%q)", err, rec.Body.String())
	}
	return body
}

func TestErrorHandlerRendersAppError(t *testing.T) {
	h := RequestIDMiddleware(ErrorHandler(func(w http.ResponseWriter, r *http.Request) error {
		return apperror.NameConflict("file", [16]byte{1})
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	body := decodeError(t, rec)
	if body.Code != apperror.CodeNameConflict {
		t.Errorf("code = %q, want name_conflict", body.Code)
	}
	if body.Details["existing_type"] != "file" {
		t.Errorf("details.existing_type = %v, want file", body.Details["existing_type"])
	}
	if body.RequestID == "" || body.RequestID != rec.Header().Get(HeaderRequestID) {
		t.Errorf("request_id = %q, header = %q; want equal and non-empty", body.RequestID, rec.Header().Get(HeaderRequestID))
	}
}

func TestErrorHandlerWrappedAndUnknownErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   apperror.Code
		wantMsg    string
	}{
		{"wrapped app error", fmt.Errorf("ctx: %w", apperror.Cycle()), http.StatusConflict, apperror.CodeCycle, ""},
		{"plain error hides cause", errors.New("pq: secret table detail"), http.StatusInternalServerError, apperror.CodeInternal, "internal server error"},
		{"max bytes", &http.MaxBytesError{Limit: 10}, http.StatusRequestEntityTooLarge, apperror.CodePayloadTooLarge, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := ErrorHandler(func(http.ResponseWriter, *http.Request) error { return tt.err })
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			body := decodeError(t, rec)
			if body.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", body.Code, tt.wantCode)
			}
			if tt.wantMsg != "" && body.Error != tt.wantMsg {
				t.Errorf("error = %q, want %q", body.Error, tt.wantMsg)
			}
			if strings.Contains(rec.Body.String(), "secret table") {
				t.Errorf("response leaks the underlying error: %s", rec.Body.String())
			}
		})
	}
}

func TestErrorHandlerDoesNotOverwriteStartedResponse(t *testing.T) {
	h := ErrorHandler(func(w http.ResponseWriter, r *http.Request) error {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"partial":`))
		return errors.New("encoder failed")
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want the original 200", rec.Code)
	}
	if got := rec.Body.String(); got != `{"partial":` {
		t.Errorf("body = %q, want only the handler's output", got)
	}
}

func TestWriteErrorHeaders(t *testing.T) {
	t.Run("401 has WWW-Authenticate", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, httptest.NewRequest(http.MethodGet, "/", nil), apperror.Unauthorized("no"))
		if got := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
			t.Errorf("WWW-Authenticate = %q, want Bearer challenge", got)
		}
	})
	t.Run("429 has Retry-After rounded up", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, httptest.NewRequest(http.MethodGet, "/", nil), apperror.RateLimited(1500*time.Millisecond))
		if got := rec.Header().Get("Retry-After"); got != "2" {
			t.Errorf("Retry-After = %q, want 2", got)
		}
	})
}

func TestWriteErrorSkipsCanceledRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)

	rec := httptest.NewRecorder()
	WriteError(rec, req, fmt.Errorf("query: %w", context.Canceled))

	if rec.Body.Len() != 0 {
		t.Errorf("wrote %q for a request whose client went away", rec.Body.String())
	}
}

func TestNotFoundAndMethodNotAllowed(t *testing.T) {
	r := chi.NewRouter()
	r.NotFound(NotFound)
	r.MethodNotAllowed(MethodNotAllowed)
	r.Route("/api/v1/files", func(r chi.Router) {
		r.Get("/{id}", func(http.ResponseWriter, *http.Request) {})
		r.Patch("/{id}", func(http.ResponseWriter, *http.Request) {})
	})

	t.Run("unknown route", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if body := decodeError(t, rec); body.Code != apperror.CodeNotFound {
			t.Errorf("code = %q, want not_found", body.Code)
		}
	})

	t.Run("wrong method in a subrouter", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/files/abc", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		if body := decodeError(t, rec); body.Code != apperror.CodeMethodNotAllowed {
			t.Errorf("code = %q, want method_not_allowed", body.Code)
		}
		if got := rec.Header().Get("Allow"); !strings.Contains(got, "GET") || !strings.Contains(got, "PATCH") {
			t.Errorf("Allow = %q, want GET and PATCH", got)
		}
	})
}
