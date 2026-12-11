package router

import "gosync/internal/api/controller"

// DirectoryRoutes registers the directory endpoints. Mutations require
// X-Device-ID.
func DirectoryRoutes(r *AppRouter, dirCtrl *controller.DirectoryController, requireDevice Middleware) {
	mutate := r.With(requireDevice)

	mutate.Post("/", dirCtrl.Create)
	r.Get("/root", dirCtrl.GetRootMetadata)
	r.Get("/{id}", dirCtrl.GetMetadata)
	r.Get("/{id}/list", dirCtrl.ListContents)
	mutate.Patch("/{id}", dirCtrl.Update)
	mutate.Post("/{id}/move", dirCtrl.Move)
	mutate.Delete("/{id}", dirCtrl.Delete)
}
