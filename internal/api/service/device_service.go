package service

import (
	"context"
	"database/sql/driver"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/repository"
	"gosync/internal/database"
	"gosync/internal/models"
)

// lastSeenResolution limits how often a device's last_seen_at is
// written, so busy devices don't cost a write per request.
const lastSeenResolution = time.Minute

type DeviceService struct {
	db        *gorm.DB
	q         *repository.Query
	libraries *LibraryService
	now       func() time.Time
}

func NewDeviceService(db *gorm.DB, libraries *LibraryService) *DeviceService {
	return &DeviceService{db: db, q: repository.Use(db), libraries: libraries, now: func() time.Time { return time.Now().UTC() }}
}

// Create registers a device under the client-chosen ID. Repeating the
// request with the same ID and body returns the existing device with
// created=false; the same ID with a different body (or another user's
// device) is an id_conflict.
func (s *DeviceService) Create(ctx context.Context, userID uuid.UUID, in dto.CreateDeviceInput) (dto.Device, bool, error) {
	if in.Platform == "" {
		in.Platform = "other"
	}
	device := &models.Device{ID: in.ID, UserID: userID, Name: in.Name, Platform: in.Platform}

	err := s.q.Device.WithContext(ctx).Create(device)
	if err == nil {
		return toDeviceDTO(device, nil), true, nil
	}
	if !database.IsUniqueViolation(err, "devices_pkey") {
		return dto.Device{}, false, apperror.Internal("failed to create device", err)
	}

	existing, err := s.find(ctx, userID, in.ID)
	if err != nil {
		if isNotFound(err) {
			return dto.Device{}, false, apperror.IDConflict("device id is already in use")
		}
		return dto.Device{}, false, err
	}
	if existing.Name != in.Name || existing.Platform != in.Platform {
		return dto.Device{}, false, apperror.IDConflict("a device with this id already exists with a different name or platform")
	}
	return existing, false, nil
}

// List returns the user's devices, oldest first, with their sync states.
func (s *DeviceService) List(ctx context.Context, userID uuid.UUID) ([]dto.Device, error) {
	d := s.q.Device
	devices, err := d.WithContext(ctx).Where(d.UserID.Eq(userID)).Order(d.CreatedAt, d.ID).Find()
	if err != nil {
		return nil, apperror.Internal("failed to list devices", err)
	}

	ids := make([]uuid.UUID, len(devices))
	for i, dev := range devices {
		ids[i] = dev.ID
	}
	states, err := s.syncStates(ctx, ids...)
	if err != nil {
		return nil, err
	}

	out := make([]dto.Device, len(devices))
	for i, dev := range devices {
		out[i] = toDeviceDTO(dev, states[dev.ID])
	}
	return out, nil
}

// Get returns one of the user's devices.
func (s *DeviceService) Get(ctx context.Context, userID, deviceID uuid.UUID) (dto.Device, error) {
	return s.find(ctx, userID, deviceID)
}

// Revoke marks one of the user's devices revoked, and drops its push
// tokens. Revoking twice keeps the first revocation time.
func (s *DeviceService) Revoke(ctx context.Context, userID, deviceID uuid.UUID) error {
	if _, err := s.find(ctx, userID, deviceID); err != nil {
		return err
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		d := repository.Use(tx).Device
		if _, err := d.WithContext(ctx).Where(d.ID.Eq(deviceID), d.RevokedAt.IsNull()).Update(d.RevokedAt, s.now()); err != nil {
			return err
		}
		return forgetDevice(tx, deviceID)
	})
	if err != nil {
		return apperror.Internal("failed to revoke device", err)
	}
	return nil
}

// PutSyncState records how far the device has applied a library.
func (s *DeviceService) PutSyncState(ctx context.Context, userID, deviceID uuid.UUID, in dto.SyncStateInput) error {
	device, err := s.find(ctx, userID, deviceID)
	if err != nil {
		return err
	}
	if device.RevokedAt != nil {
		return apperror.DeviceRevoked()
	}

	library, err := s.libraries.Get(ctx, userID, in.LibraryID)
	if err != nil {
		return err
	}
	if in.AckedSeq > library.HeadSeq {
		return apperror.BadRequest("acked_seq is ahead of the library's head_seq").
			WithDetail("field", "acked_seq").WithDetail("rule", "lte_head_seq")
	}

	now := s.now()
	err = s.q.DeviceSyncState.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "device_id"}, {Name: "library_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"acked_seq", "root_hash", "updated_at"}),
		}).
		Create(&models.DeviceSyncState{
			DeviceID:  deviceID,
			LibraryID: in.LibraryID,
			AckedSeq:  in.AckedSeq,
			RootHash:  in.RootHash,
			UpdatedAt: now,
		})
	if err != nil {
		return apperror.Internal("failed to record sync state", err)
	}

	s.touch(ctx, deviceID)
	return nil
}

// VerifyDevice implements middleware.DeviceVerifier. An unknown device
// and another user's device both get device_not_owned, so device IDs
// can't be probed.
func (s *DeviceService) VerifyDevice(ctx context.Context, userID, deviceID uuid.UUID) error {
	d := s.q.Device
	device, err := d.WithContext(ctx).Where(d.ID.Eq(deviceID), d.UserID.Eq(userID)).First()
	if err != nil {
		if database.IsNotFoundError(err) {
			return apperror.DeviceNotOwned()
		}
		return apperror.Internal("failed to look up device", err)
	}
	if device.RevokedAt != nil {
		return apperror.DeviceRevoked()
	}
	s.touch(ctx, deviceID)
	return nil
}

// touch updates last_seen_at at most once per lastSeenResolution. A
// failure is logged, not returned: it must not fail the request.
func (s *DeviceService) touch(ctx context.Context, deviceID uuid.UUID) {
	now := s.now()
	d := s.q.Device
	_, err := d.WithContext(ctx).
		Where(d.ID.Eq(deviceID)).
		Where(d.WithContext(ctx).Where(d.LastSeenAt.IsNull()).Or(d.LastSeenAt.Lt(now.Add(-lastSeenResolution)))).
		Update(d.LastSeenAt, now)
	if err != nil {
		slog.WarnContext(ctx, "failed to update device last_seen_at", "device_id", deviceID, "err", err)
	}
}

func (s *DeviceService) find(ctx context.Context, userID, deviceID uuid.UUID) (dto.Device, error) {
	d := s.q.Device
	device, err := d.WithContext(ctx).Where(d.ID.Eq(deviceID), d.UserID.Eq(userID)).First()
	if err != nil {
		if database.IsNotFoundError(err) {
			return dto.Device{}, apperror.NotFound("device not found")
		}
		return dto.Device{}, apperror.Internal("failed to look up device", err)
	}
	states, err := s.syncStates(ctx, device.ID)
	if err != nil {
		return dto.Device{}, err
	}
	return toDeviceDTO(device, states[device.ID]), nil
}

func (s *DeviceService) syncStates(ctx context.Context, deviceIDs ...uuid.UUID) (map[uuid.UUID][]dto.DeviceSyncState, error) {
	out := make(map[uuid.UUID][]dto.DeviceSyncState)
	if len(deviceIDs) == 0 {
		return out, nil
	}
	ss := s.q.DeviceSyncState
	ids := make([]driver.Valuer, len(deviceIDs))
	for i, id := range deviceIDs {
		ids[i] = id
	}
	rows, err := ss.WithContext(ctx).Where(ss.DeviceID.In(ids...)).Order(ss.LibraryID).Find()
	if err != nil {
		return nil, apperror.Internal("failed to load sync states", err)
	}
	for _, r := range rows {
		out[r.DeviceID] = append(out[r.DeviceID], dto.DeviceSyncState{
			LibraryID: r.LibraryID,
			AckedSeq:  r.AckedSeq,
			RootHash:  r.RootHash,
			UpdatedAt: r.UpdatedAt.UTC(),
		})
	}
	return out, nil
}

func toDeviceDTO(d *models.Device, states []dto.DeviceSyncState) dto.Device {
	if states == nil {
		states = []dto.DeviceSyncState{}
	}
	return dto.Device{
		ID:         d.ID,
		Name:       d.Name,
		Platform:   d.Platform,
		CreatedAt:  d.CreatedAt.UTC(),
		LastSeenAt: utcPtr(d.LastSeenAt),
		RevokedAt:  utcPtr(d.RevokedAt),
		SyncStates: states,
	}
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func isNotFound(err error) bool {
	ae := apperror.Wrap(err)
	return ae.Code == apperror.CodeNotFound
}
