package middleware

import (
	"encoding/json"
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
		h.ServeHTTP(rec, jsonRequest(strings.NewReader(big)))
		assertTooLarge(t, rec)
	})

	t.Run("unknown length over the cap", func(t *testing.T) {
		req := jsonRequest(io.NopCloser(strings.NewReader(big)))
		req.ContentLength = -1 // chunked
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertTooLarge(t, rec)
	})

	t.Run("within the cap", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, jsonRequest(strings.NewReader(`{"name":"a"}`)))
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
	})
}

func TestRaiseBodyLimit(t *testing.T) {
	read := ErrorHandler(func(w http.ResponseWriter, r *http.Request) error {
		_, err := io.ReadAll(r.Body)
		return err
	})
	body := strings.Repeat("x", 100)

	t.Run("raised cap admits a larger body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		LimitBody(32)(RaiseBodyLimit(200)(read)).ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
	})
	t.Run("raised cap still caps", func(t *testing.T) {
		rec := httptest.NewRecorder()
		LimitBody(32)(RaiseBodyLimit(50)(read)).ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body)))
		assertTooLarge(t, rec)
		var e struct {
			Details struct {
				LimitBytes int64 `json:"limit_bytes"`
			} `json:"details"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if e.Details.LimitBytes != 50 {
			t.Errorf("limit_bytes = %d, want the raised cap 50", e.Details.LimitBytes)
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

func jsonRequest(body io.Reader) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.Header.Set("Content-Type", "application/json")
	return req
}
