package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gosync/internal/api/apperror"
	"gosync/internal/api/utils/httputil"
)

func TestLimitBody(t *testing.T) {
	type payload struct {
		Name string `json:"name" validate:"required"`
	}
	h := LimitBody(32)(ErrorHandler(func(w http.ResponseWriter, r *http.Request) error {
		var p payload
		return httputil.DecodeAndValidate(r, &p)
	}))

	big := `{"name":"` + strings.Repeat("x", 100) + `"}`

	t.Run("declared length over the cap", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big)))
		assertTooLarge(t, rec)
	})

	t.Run("unknown length over the cap", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", io.NopCloser(strings.NewReader(big)))
		req.ContentLength = -1 // chunked
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertTooLarge(t, rec)
	})

	t.Run("within the cap", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"a"}`)))
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
	})
}

func assertTooLarge(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	if body := decodeError(t, rec); body.Code != apperror.CodePayloadTooLarge {
		t.Errorf("code = %q, want payload_too_large", body.Code)
	}
}
