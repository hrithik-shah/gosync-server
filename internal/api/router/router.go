package router

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	_ "gosync/docs" // generated docs package — blank import registers the spec

	httpSwagger "github.com/swaggo/http-swagger"

	"gosync/internal/api/access"
	"gosync/internal/api/controller"
	"gosync/internal/api/middleware"
	"gosync/internal/config"
)

// Middleware is the standard net/http middleware signature.
type Middleware = func(http.Handler) http.Handler

type AppRouter struct {
	chi.Router
}

func (ar *AppRouter) Get(pattern string, h middleware.HandlerFunc) {
	ar.Router.Get(pattern, middleware.ErrorHandler(h))
}
func (ar *AppRouter) Post(pattern string, h middleware.HandlerFunc) {
	ar.Router.Post(pattern, middleware.ErrorHandler(h))
}
func (ar *AppRouter) Put(pattern string, h middleware.HandlerFunc) {
	ar.Router.Put(pattern, middleware.ErrorHandler(h))
}
func (ar *AppRouter) Delete(pattern string, h middleware.HandlerFunc) {
	ar.Router.Delete(pattern, middleware.ErrorHandler(h))
}
func (ar *AppRouter) Patch(pattern string, h middleware.HandlerFunc) {
	ar.Router.Patch(pattern, middleware.ErrorHandler(h))
}

// Route overrides chi.Router.Route to automatically pass down an AppRouter instance
func (ar *AppRouter) Route(pattern string, fn func(sub *AppRouter)) {
	ar.Router.Route(pattern, func(sub chi.Router) {
		fn(&AppRouter{sub})
	})
}

// Group overrides chi.Router.Group to pass down an AppRouter instance.
func (ar *AppRouter) Group(fn func(sub *AppRouter)) {
	ar.Router.Group(func(sub chi.Router) {
		fn(&AppRouter{sub})
	})
}

// With overrides chi.Router.With to return an AppRouter, so per-route
// middleware can be combined with the error-returning handler methods.
func (ar *AppRouter) With(mws ...Middleware) *AppRouter {
	return &AppRouter{ar.Router.With(mws...)}
}

func New() http.Handler {
	cfg := config.Get()

	baseRouter := chi.NewRouter()
	baseRouter.Use(middleware.RequestIDMiddleware) // first, so every log line and error body has the ID
	baseRouter.Use(chimw.Logger)
	baseRouter.Use(middleware.Recoverer) // after Logger, so a recovered panic is logged as a 500
	baseRouter.NotFound(middleware.NotFound)
	baseRouter.MethodNotAllowed(middleware.MethodNotAllowed)

	r := &AppRouter{baseRouter}

	r.Router.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	r.Router.Get("/swagger/*", httpSwagger.WrapHandler)

	requireAuth := middleware.RequireAuth(middleware.JWTVerifier(cfg.JWTSecret()))
	requireDevice := middleware.RequireDevice(access.DeviceStore{})
	authRateLimit := middleware.RateLimitByIP(config.AuthRateLimitBurst, config.AuthRateLimitPerMinute)

	// userCtrl := controller.NewUserController() TODO
	authCtrl := controller.NewAuthController()
	fileCtrl := controller.NewFileController()
	dirCtrl := controller.NewDirectoryController()
	syncCtrl := controller.NewSyncController()
	deviceCtrl := controller.NewDeviceController()

	r.Route("/api/v1", func(api *AppRouter) {
		api.Use(middleware.LimitBody(config.MaxRequestBodyBytes))

		api.Route("/auth", func(sub *AppRouter) {
			AuthRoutes(sub, authCtrl, requireAuth, authRateLimit)
		})

		api.Group(func(sub *AppRouter) {
			sub.Use(requireAuth)

			// wrappedSub.Route("/users", func(s *AppRouter) { UserRoutes(s, userCtrl) }) TODO
			sub.Route("/files", func(s *AppRouter) { FileRoutes(s, fileCtrl, requireDevice) })
			sub.Route("/directories", func(s *AppRouter) { DirectoryRoutes(s, dirCtrl, requireDevice) })
			sub.Route("/sync", func(s *AppRouter) { SyncRoutes(s, syncCtrl) })
			sub.Route("/devices", func(s *AppRouter) { DeviceRoutes(s, deviceCtrl) })

			// Library-scoped routes from api/openapi.yaml mount here once the
			// libraries table exists (Phase 0):
			//
			//   sub.Route("/libraries/{library_id}", func(lib *AppRouter) {
			//       lib.Use(middleware.RequireLibraryAccess(access.LibraryStore{}))
			//       mutate := lib.With(middleware.RequireLibraryRole(middleware.RoleWriter), requireDevice)
			//       ...
			//   })
		})
	})

	return r
}
