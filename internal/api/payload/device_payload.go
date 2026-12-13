package payload

import (
	"time"

	"gosync/internal/api/dto"
)

type CreateDeviceRequest struct {
	ID       string `json:"id" validate:"required,uuid"`
	Name     string `json:"name" validate:"required,min=1,max=255"`
	Platform string `json:"platform" validate:"omitempty,oneof=macos ios web cli other"`
}

type DeviceInfo struct {
	ID         string                `json:"id"`
	Name       string                `json:"name"`
	Platform   string                `json:"platform"`
	CreatedAt  time.Time             `json:"created_at"`
	LastSeenAt *time.Time            `json:"last_seen_at"`
	RevokedAt  *time.Time            `json:"revoked_at"`
	SyncStates []DeviceSyncStateInfo `json:"sync_states"`
}

// DeviceSyncStateInfo is a device's sync state for one library.
type DeviceSyncStateInfo struct {
	LibraryID string    `json:"library_id"`
	AckedSeq  int64     `json:"acked_seq"`
	RootHash  string    `json:"root_hash"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ListDevicesResponse struct {
	Devices []DeviceInfo `json:"devices"`
}

type PutSyncStateRequest struct {
	LibraryID string `json:"library_id" validate:"required,uuid"`
	// A pointer, so a missing field fails "required" while 0 is valid.
	AckedSeq *int64 `json:"acked_seq" validate:"required,gte=0"`
	RootHash string `json:"root_hash" validate:"required,sha256hex"`
}

// PutPushTokenRequest is a device's APNs token of one kind (PROTOCOL.md
// §15).
type PutPushTokenRequest struct {
	Token       string `json:"token" validate:"required"`
	Environment string `json:"environment" validate:"required,oneof=sandbox production"`
}

func FromDevice(d dto.Device) DeviceInfo {
	states := make([]DeviceSyncStateInfo, len(d.SyncStates))
	for i, s := range d.SyncStates {
		states[i] = DeviceSyncStateInfo{
			LibraryID: s.LibraryID.String(),
			AckedSeq:  s.AckedSeq,
			RootHash:  s.RootHash,
			UpdatedAt: s.UpdatedAt,
		}
	}
	return DeviceInfo{
		ID:         d.ID.String(),
		Name:       d.Name,
		Platform:   d.Platform,
		CreatedAt:  d.CreatedAt,
		LastSeenAt: d.LastSeenAt,
		RevokedAt:  d.RevokedAt,
		SyncStates: states,
	}
}

func FromDevices(ds []dto.Device) []DeviceInfo {
	out := make([]DeviceInfo, len(ds))
	for i, d := range ds {
		out[i] = FromDevice(d)
	}
	return out
}
