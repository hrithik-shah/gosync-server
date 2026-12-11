package router

import "gosync/internal/api/controller"

// FileRoutes registers the file endpoints. Mutations require X-Device-ID.
func FileRoutes(r *AppRouter, fileCtrl *controller.FileController, requireDevice Middleware) {
	mutate := r.With(requireDevice)

	mutate.Post("/", fileCtrl.Upload)
	r.Get("/{id}", fileCtrl.GetMetadata)
	mutate.Patch("/{id}", fileCtrl.Update)
	mutate.Post("/{id}/move", fileCtrl.Move)
	mutate.Delete("/{id}", fileCtrl.Delete)

	mutate.Post("/{id}/content", fileCtrl.UploadNewFileContent) // TODO: Consider merging this with the Upload endpoint to simplify the API and reduce redundancy.
	r.Get("/{id}/content", fileCtrl.GetFileContent)
	r.Get("/{id}/versions/{version}", fileCtrl.GetFileVersion)

	r.Get("/{id}/versions", fileCtrl.ListFileVersions)
	// mutate.Post("/{id}/versions/{version}/restore", fileCtrl.RestoreFileVersion) TODO
}
