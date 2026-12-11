// Package access implements the middleware's access checks against the
// database.
package access

import (
	"context"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/middleware"
	"gosync/internal/api/repository"
	"gosync/internal/database"
)

// DeviceStore verifies X-Device-ID headers against the devices table.
type DeviceStore struct{}

var _ middleware.DeviceVerifier = DeviceStore{}

// VerifyDevice implements middleware.DeviceVerifier. An unknown device and
// another user's device both get device_not_owned, so device IDs can't be
// probed.
func (DeviceStore) VerifyDevice(ctx context.Context, userID, deviceID uuid.UUID) error {
	d := repository.Device
	device, err := d.WithContext(ctx).
		Where(d.ID.Eq(deviceID), d.UserID.Eq(userID)).
		First()
	if err != nil {
		if database.IsNotFoundError(err) {
			return apperror.DeviceNotOwned()
		}
		return apperror.Internal("failed to look up device", err)
	}
	if device.RevokedAt != nil {
		return apperror.DeviceRevoked()
	}
	return nil
}
