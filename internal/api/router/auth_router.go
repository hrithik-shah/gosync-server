package router

import "gosync/internal/api/controller"

// AuthRoutes registers the auth endpoints. The unauthenticated ones are
// rate limited per client IP to slow password guessing.
func AuthRoutes(r *AppRouter, authCtrl *controller.AuthController, requireAuth, rateLimit Middleware) {
	limited := r.With(rateLimit)
	limited.Post("/login", authCtrl.Login)
	limited.Post("/register", authCtrl.Register)
	// limited.Post("/refresh", authCtrl.Refresh) TODO

	r.With(requireAuth).Post("/logout", authCtrl.Logout)
}
