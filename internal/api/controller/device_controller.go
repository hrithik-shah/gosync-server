package controller

import (
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
)

type DeviceController struct {
	devices *service.DeviceService
}

func NewDeviceController(devices *service.DeviceService) *DeviceController {
	return &DeviceController{devices: devices}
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
