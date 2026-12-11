package middleware

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
)

// HeaderDeviceID identifies the device making a change. It is recorded as
// the origin of the events the change produces (api/PROTOCOL.md §3.1).
const HeaderDeviceID = "X-Device-ID"

// DeviceVerifier checks that deviceID is a registered, non-revoked device
// of userID. It returns apperror.DeviceNotOwned (also for unknown devices,
// so other users' device IDs can't be probed) or apperror.DeviceRevoked.
type DeviceVerifier interface {
	VerifyDevice(ctx context.Context, userID, deviceID uuid.UUID) error
}

// RequireDevice requires a valid X-Device-ID header and stores the device
// ID in the request context. Apply it to mutation routes only: the
// contract requires the header on every mutation and on nothing else.
// It must run after RequireAuth.
func RequireDevice(v DeviceVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID, ok := UserID(r.Context())
			if !ok {
				WriteError(w, r, apperror.Internal("RequireDevice used without RequireAuth", nil))
				return
			}

			raw := r.Header.Get(HeaderDeviceID)
			if raw == "" {
				WriteError(w, r, apperror.MissingDeviceID())
				return
			}
			deviceID, err := uuid.Parse(raw)
			if err != nil {
				WriteError(w, r, apperror.BadRequest("X-Device-ID must be a UUID"))
				return
			}

			if err := v.VerifyDevice(r.Context(), userID, deviceID); err != nil {
				WriteError(w, r, err)
				return
			}

			ctx := context.WithValue(r.Context(), deviceIDCtxKey, deviceID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// DeviceID returns the device ID set by RequireDevice.
func DeviceID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(deviceIDCtxKey).(uuid.UUID)
	return id, ok
}

// MustDeviceID returns the device ID. It panics if the route isn't behind
// RequireDevice, which is a programming error.
func MustDeviceID(r *http.Request) uuid.UUID {
	id, ok := DeviceID(r.Context())
	if !ok {
		panic("middleware.MustDeviceID: route is not behind RequireDevice")
	}
	return id
}
