package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
)

type fakeDevices map[uuid.UUID]error // device ID → result of VerifyDevice

func (f fakeDevices) VerifyDevice(_ context.Context, _ uuid.UUID, deviceID uuid.UUID) error {
	err, ok := f[deviceID]
	if !ok {
		return apperror.DeviceNotOwned()
	}
	return err
}

func TestRequireDevice(t *testing.T) {
	userID := uuid.New()
	good, revoked, unknown := uuid.New(), uuid.New(), uuid.New()
	verifier := fakeDevices{good: nil, revoked: apperror.DeviceRevoked()}

	tests := []struct {
		name       string
		header     string
		wantStatus int
		wantCode   apperror.Code
	}{
		{"valid device", good.String(), http.StatusOK, ""},
		{"missing header", "", http.StatusBadRequest, apperror.CodeMissingDeviceID},
		{"not a UUID", "laptop", http.StatusBadRequest, apperror.CodeInvalidRequest},
		{"unknown device", unknown.String(), http.StatusForbidden, apperror.CodeDeviceNotOwned},
		{"revoked device", revoked.String(), http.StatusForbidden, apperror.CodeDeviceRevoked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotDevice uuid.UUID
			h := RequireDevice(verifier)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotDevice = MustDeviceID(r)
			}))

			req := withUser(httptest.NewRequest(http.MethodPost, "/", nil), userID)
			if tt.header != "" {
				req.Header.Set(HeaderDeviceID, tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusOK {
				if gotDevice != good {
					t.Errorf("device ID = %v, want %v", gotDevice, good)
				}
				return
			}
			if body := decodeError(t, rec); body.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", body.Code, tt.wantCode)
			}
		})
	}
}

func TestRequireDeviceWithoutAuthIs500(t *testing.T) {
	h := RequireDevice(fakeDevices{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set(HeaderDeviceID, uuid.NewString())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500 for a mis-wired route", rec.Code)
	}
}
