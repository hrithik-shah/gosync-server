package router

import "gosync/internal/api/controller"

// AuthRoutes registers the auth endpoints. The unauthenticated ones are
// rate limited per client IP to slow password guessing.
// AuthRoutes mounts the auth endpoints. Password attempts (login,
// register) share credentialLimit; refresh has its own refreshLimit, so a
// browser reloading pages can't use up the budget for signing in.
func AuthRoutes(r *AppRouter, authCtrl *controller.AuthController, requireAuth, credentialLimit, refreshLimit Middleware) {
	credentials := r.With(credentialLimit)
	credentials.Post("/register", authCtrl.Register)
	credentials.Post("/login", authCtrl.Login)
	r.With(refreshLimit).Post("/refresh", authCtrl.Refresh)

	r.With(requireAuth).Post("/logout", authCtrl.Logout)
}
