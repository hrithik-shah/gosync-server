package router

import "gosync/internal/api/controller"

// AuthRoutes mounts the auth endpoints. Password and code attempts
// (login, register), and anything with a token from an email, share
// credentialLimit; refresh has its own refreshLimit, so a browser
// reloading pages can't use up the budget for signing in.
func AuthRoutes(r *AppRouter, authCtrl *controller.AuthController, requireAuth, credentialLimit, refreshLimit Middleware) {
	credentials := r.With(credentialLimit)
	credentials.Post("/register", authCtrl.Register)
	credentials.Post("/login", authCtrl.Login)
	credentials.Post("/login/code", authCtrl.LoginCode)
	credentials.Post("/invitation", authCtrl.Invitation)
	credentials.Post("/signup", authCtrl.SignUp)
	credentials.Post("/verify-email", authCtrl.VerifyEmail)
	r.With(refreshLimit).Post("/refresh", authCtrl.Refresh)

	r.With(requireAuth).Post("/logout", authCtrl.Logout)
}
