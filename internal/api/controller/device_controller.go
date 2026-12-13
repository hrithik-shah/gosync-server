package controller

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/push"
)

type DeviceController struct {
	devices *service.DeviceService
	pushes  *service.PushService
}

func NewDeviceController(devices *service.DeviceService, pushes *service.PushService) *DeviceController {
	return &DeviceController{devices: devices, pushes: pushes}
}

// Create handles POST /devices. A replay of an earlier create returns 200.
func (c *DeviceController) Create(w http.ResponseWriter, r *http.Request) error {
	var req payload.CreateDeviceRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	device, created, err := c.devices.Create(r.Context(), middleware.MustUserID(r), dto.CreateDeviceInput{
		ID:       uuid.MustParse(req.ID), // validated as a UUID above
		Name:     req.Name,
		Platform: req.Platform,
	})
	if err != nil {
		return err
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return httputil.WriteJSON(w, status, payload.FromDevice(device))
}

// List handles GET /devices.
func (c *DeviceController) List(w http.ResponseWriter, r *http.Request) error {
	devices, err := c.devices.List(r.Context(), middleware.MustUserID(r))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ListDevicesResponse{Devices: payload.FromDevices(devices)})
}

// Get handles GET /devices/{device_id}.
func (c *DeviceController) Get(w http.ResponseWriter, r *http.Request) error {
	deviceID, err := httputil.ParseUUIDParam(r, "device_id")
	if err != nil {
		return err
	}

	device, err := c.devices.Get(r.Context(), middleware.MustUserID(r), deviceID)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromDevice(device))
}

// Revoke handles DELETE /devices/{device_id}.
func (c *DeviceController) Revoke(w http.ResponseWriter, r *http.Request) error {
	deviceID, err := httputil.ParseUUIDParam(r, "device_id")
	if err != nil {
		return err
	}

	if err := c.devices.Revoke(r.Context(), middleware.MustUserID(r), deviceID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// PutSyncState handles PUT /devices/{device_id}/sync-state.
func (c *DeviceController) PutSyncState(w http.ResponseWriter, r *http.Request) error {
	deviceID, err := httputil.ParseUUIDParam(r, "device_id")
	if err != nil {
		return err
	}
	var req payload.PutSyncStateRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	err = c.devices.PutSyncState(r.Context(), middleware.MustUserID(r), deviceID, dto.SyncStateInput{
		LibraryID: uuid.MustParse(req.LibraryID), // validated as a UUID above
		AckedSeq:  *req.AckedSeq,
		RootHash:  req.RootHash,
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// PutPushToken handles PUT /devices/{device_id}/push-tokens/{kind}.
func (c *DeviceController) PutPushToken(w http.ResponseWriter, r *http.Request) error {
	deviceID, kind, err := pushTokenParams(r)
	if err != nil {
		return err
	}
	var req payload.PutPushTokenRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	if !push.ValidToken(req.Token) {
		return apperror.BadRequest("token must be an APNs device token in hex").
			WithDetail("field", "token").WithDetail("rule", "apns_token")
	}
	if err := c.pushes.SetToken(r.Context(), middleware.MustUserID(r), deviceID, kind, req.Token, req.Environment); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// DeletePushToken handles DELETE /devices/{device_id}/push-tokens/{kind}.
func (c *DeviceController) DeletePushToken(w http.ResponseWriter, r *http.Request) error {
	deviceID, kind, err := pushTokenParams(r)
	if err != nil {
		return err
	}
	if err := c.pushes.DeleteToken(r.Context(), middleware.MustUserID(r), deviceID, kind); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func pushTokenParams(r *http.Request) (uuid.UUID, string, error) {
	deviceID, err := httputil.ParseUUIDParam(r, "device_id")
	if err != nil {
		return uuid.Nil, "", err
	}
	kind := chi.URLParam(r, "kind")
	if kind != push.KindFileProvider && kind != push.KindApp {
		return uuid.Nil, "", apperror.BadRequest("kind must be fileprovider or app").
			WithDetail("field", "kind").WithDetail("rule", "oneof")
	}
	return deviceID, kind, nil
}
