package router

import "gosync/internal/api/controller"

type libraryControllers struct {
	library   *controller.LibraryController
	directory *controller.DirectoryController
	file      *controller.FileController
	star      *controller.StarController
	sync      *controller.SyncController
	content   *controller.ContentController
}

// libraryGuards are the checks the library routes need.
type libraryGuards struct {
	access Middleware // the caller is a member; 404 otherwise
	writer Middleware // the caller can write
	owner  Middleware // the caller is an owner
	device Middleware // a registered, non-revoked X-Device-ID
	// addMember rate-limits adding members by email, per user: each try
	// tells whether an account exists.
	addMember Middleware
	// upload and version raise the body cap from the JSON limit for
	// content and for chunk lists.
	upload, version Middleware
}

// LibraryRoutes registers the library endpoints. Everything under
// /{library_id} runs behind g.access, which rejects callers who aren't
// members. Tree mutations also need writer access and a registered,
// non-revoked X-Device-ID, which becomes the events' origin. Content
// uploads produce no events, so they need writer access but no device.
// Renaming, tagging and deleting the library and managing its members
// need an owner (PROTOCOL.md §16). Tags on directories and files emit
// events, so they need a writer and a device like other tree mutations
// (§19).
func LibraryRoutes(r *AppRouter, c libraryControllers, g libraryGuards) {
	requireWriter, requireDevice, uploadLimit, versionLimit := g.writer, g.device, g.upload, g.version
	r.Get("/", c.library.List)
	r.Post("/", c.library.Create)
	r.Route("/{library_id}", func(lib *AppRouter) {
		lib.Use(g.access)
		lib.Get("/", c.library.Get)

		owner := lib.With(g.owner)
		owner.Patch("/", c.library.Update)
		owner.Delete("/", c.library.Delete)
		owner.Patch("/tags", c.library.Tags)
		lib.Get("/item-tags", c.library.ItemTags)
		lib.Get("/members", c.library.Members)
		owner.With(g.addMember).Post("/members", c.library.AddMember)
		owner.Patch("/members/{user_id}", c.library.UpdateMember)
		// Owners remove anyone; members remove themselves (the service
		// checks which).
		lib.Delete("/members/{user_id}", c.library.RemoveMember)

		write := lib.With(requireWriter, requireDevice)

		write.Post("/directories", c.directory.Create)
		lib.Get("/directories/{directory_id}", c.directory.Get)
		write.Patch("/directories/{directory_id}", c.directory.Update)
		write.Delete("/directories/{directory_id}", c.directory.Delete)
		write.Post("/directories/{directory_id}/restore", c.directory.Restore)
		lib.Get("/directories/{directory_id}/children", c.directory.Children)
		write.Patch("/directories/{directory_id}/tags", c.directory.Tags)

		write.With(versionLimit).Post("/files", c.file.Create)
		lib.Get("/files/{file_id}", c.file.Get)
		write.Patch("/files/{file_id}", c.file.Update)
		write.Delete("/files/{file_id}", c.file.Delete)
		write.Post("/files/{file_id}/restore", c.file.Restore)
		write.With(versionLimit).Post("/files/{file_id}/versions", c.file.CreateVersion)
		lib.Get("/files/{file_id}/versions", c.file.ListVersions)
		lib.Get("/files/{file_id}/versions/{version_id}", c.file.GetVersion)
		write.Patch("/files/{file_id}/tags", c.file.Tags)

		// Stars are the caller's own bookmarks, not library data: readers
		// can star too, and starring writes no event, so needs no device.
		lib.Put("/directories/{directory_id}/star", c.star.StarDirectory)
		lib.Delete("/directories/{directory_id}/star", c.star.UnstarDirectory)
		lib.Put("/files/{file_id}/star", c.star.StarFile)
		lib.Delete("/files/{file_id}/star", c.star.UnstarFile)

		upload := lib.With(requireWriter)
		upload.Post("/blobs/missing", c.content.Missing)
		upload.With(uploadLimit).Put("/blobs/{hash}", c.content.Upload)
		lib.Get("/blobs/{hash}", c.content.DownloadBlob)
		lib.Get("/files/{file_id}/content", c.content.DownloadFile)
		lib.Get("/files/{file_id}/versions/{version_id}/content", c.content.DownloadVersion)
		lib.Get("/files/{file_id}/versions/{version_id}/chunks", c.content.VersionChunks)
		lib.Post("/files/{file_id}/versions/{version_id}/download-link", c.content.CreateDownloadLink)

		// Sync only reads: readers can sync too, and need no device.
		lib.Post("/sync/plan", c.sync.Plan)
		lib.Get("/sync/events", c.sync.Events)
		lib.Post("/sync/tree", c.sync.Tree)
		lib.Get("/sync/watch", c.sync.Watch)
	})
}
