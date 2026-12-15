package router

import "gosync/internal/api/controller"

// AdminRoutes registers the admin endpoints (PROTOCOL.md §18.2). Mount
// them behind RequireAdmin.
func AdminRoutes(r *AppRouter, c *controller.AdminController) {
	r.Get("/users", c.Users)
	r.Post("/users", c.CreateUser)
	r.Get("/users/{user_id}", c.User)
	r.Patch("/users/{user_id}", c.UpdateUser)
	r.Delete("/users/{user_id}", c.DeleteUser)
	r.Get("/libraries", c.Libraries)
	r.Get("/libraries/{library_id}", c.Library)
	r.Delete("/libraries/{library_id}", c.DeleteLibrary)
	r.Get("/invitations", c.Invitations)
	r.Post("/invitations", c.CreateInvitation)
	r.Delete("/invitations/{invitation_id}", c.DeleteInvitation)
}
