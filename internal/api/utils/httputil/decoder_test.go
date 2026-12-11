package httputil

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gosync/internal/api/apperror"
)

type newVersion struct {
	Size int64 `json:"size" validate:"gte=0"`
}

type createFile struct {
	ParentDirectoryID string     `json:"parent_id" validate:"required,uuid"`
	Name              string     `json:"name" validate:"required"`
	Version           newVersion `json:"version"`
}

func TestDecodeAndValidate(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantCode  apperror.Code
		wantField string
		wantRule  string
	}{
		{"valid", `{"parent_id":"8a6e0804-2bd0-4672-b79d-d97027f9071a","name":"a.txt","version":{"size":1}}`, "", "", ""},
		{"unknown fields ignored", `{"parent_id":"8a6e0804-2bd0-4672-b79d-d97027f9071a","name":"a","future":1}`, "", "", ""},
		{"empty body", ``, apperror.CodeInvalidRequest, "", ""},
		{"not JSON", `{`, apperror.CodeInvalidRequest, "", ""},
		{"missing field uses JSON name", `{"name":"a"}`, apperror.CodeInvalidRequest, "parent_id", "required"},
		{"bad uuid", `{"parent_id":"x","name":"a"}`, apperror.CodeInvalidRequest, "parent_id", "uuid"},
		{"nested field path", `{"parent_id":"8a6e0804-2bd0-4672-b79d-d97027f9071a","name":"a","version":{"size":-1}}`, apperror.CodeInvalidRequest, "version.size", "gte"},
		{"wrong type", `{"parent_id":"8a6e0804-2bd0-4672-b79d-d97027f9071a","name":7}`, apperror.CodeInvalidRequest, "name", "type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
			var dst createFile
			err := DecodeAndValidate(req, &dst)

			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var ae *apperror.AppError
			if !errors.As(err, &ae) {
				t.Fatalf("err = %v, want an AppError", err)
			}
			if ae.Status != http.StatusBadRequest || ae.Code != tt.wantCode {
				t.Errorf("got %d %q, want 400 %q", ae.Status, ae.Code, tt.wantCode)
			}
			if tt.wantField != "" && ae.Details["field"] != tt.wantField {
				t.Errorf("details.field = %v, want %q", ae.Details["field"], tt.wantField)
			}
			if tt.wantRule != "" && ae.Details["rule"] != tt.wantRule {
				t.Errorf("details.rule = %v, want %q", ae.Details["rule"], tt.wantRule)
			}
		})
	}
}

func TestDecodeAndValidateNonStructIsInternal(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`"x"`))
	var s string
	var ae *apperror.AppError
	if err := DecodeAndValidate(req, &s); !errors.As(err, &ae) || ae.Status != http.StatusInternalServerError {
		t.Errorf("err = %v, want a 500 for a handler bug", err)
	}
}
