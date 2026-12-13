package router

import "gosync/internal/api/controller"

// DeviceRoutes registers the device endpoints. They manage the devices
// themselves, so they don't require X-Device-ID.
func DeviceRoutes(r *AppRouter, deviceCtrl *controller.DeviceController) {
	r.Post("/", deviceCtrl.Create)
	r.Get("/", deviceCtrl.List)
	r.Get("/{device_id}", deviceCtrl.Get)
	r.Delete("/{device_id}", deviceCtrl.Revoke)
	r.Put("/{device_id}/sync-state", deviceCtrl.PutSyncState)
	r.Put("/{device_id}/push-tokens/{kind}", deviceCtrl.PutPushToken)
	r.Delete("/{device_id}/push-tokens/{kind}", deviceCtrl.DeletePushToken)
}
