package router

import "gosync/internal/api/controller"

// LibraryRoutes registers the library endpoints. Everything under
// /{library_id} runs behind requireAccess, which rejects callers who
// aren't members.
func LibraryRoutes(r *AppRouter, libraryCtrl *controller.LibraryController, requireAccess Middleware) {
	r.Get("/", libraryCtrl.List)
	r.Route("/{library_id}", func(lib *AppRouter) {
		lib.Use(requireAccess)
		lib.Get("/", libraryCtrl.Get)
	})
}
