// Package router wires middleware, controllers and routes into the HTTP
// handler. Routes follow api/openapi.yaml.
package router

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	httpSwagger "github.com/swaggo/http-swagger"
	"gorm.io/gorm"

	"gosync/api"
	"gosync/internal/api/apperror"
	"gosync/internal/api/controller"
	"gosync/internal/api/middleware"
	"gosync/internal/api/service"
	"gosync/internal/chunker"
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

// Route overrides chi.Router.Route to pass down an AppRouter.
func (ar *AppRouter) Route(pattern string, fn func(sub *AppRouter)) {
	ar.Router.Route(pattern, func(sub chi.Router) {
		fn(&AppRouter{sub})
	})
}

// Group overrides chi.Router.Group to pass down an AppRouter.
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

// Deps is everything the router needs. main builds it from the config;
// tests build it against a test database.
type Deps struct {
	DB          *gorm.DB // used by /ready
	Auth        *service.AuthService
	Devices     *service.DeviceService
	Libraries   *service.LibraryService
	Directories *service.DirectoryService
	Files       *service.FileService
	Stars       *service.StarService
	Sync        *service.SyncService
	Blobs       *service.BlobService // file content; also checked by /ready
	// Pushes stores push tokens; nil makes one that stores them and sends
	// nothing.
	Pushes *service.PushService
	// UserQuota is accounts' default storage quota (USER_QUOTA), as
	// reported by /account and /admin; 0 = unlimited. Blobs enforces it.
	UserQuota int64
	// InvitationTTL is how long invitation links work (INVITATION_TTL);
	// zero means the default.
	InvitationTTL time.Duration

	JWTSecret string
	Logger    *slog.Logger

	// InsecureCookies drops the Secure flag from the browser session
	// cookie (COOKIE_SECURE=false). The zero value is secure.
	InsecureCookies bool
	// DownloadLinkTTL is how long download links last; zero means
	// config's default.
	DownloadLinkTTL time.Duration
	// TrustedProxies are the reverse proxies whose X-Forwarded-For names
	// the client; nil trusts none.
	TrustedProxies *middleware.TrustedProxies

	// WatchPing is the keep-alive interval of /sync/watch streams; zero
	// means controller.DefaultWatchPing.
	WatchPing time.Duration

	// Per-IP limits: login and register share one, refresh has its own.
	// Zero values mean the defaults from package config.
	// Limits holds the rate limiters' buckets; nil keeps them in memory.
	// Several server instances must share them (service.RateLimits).
	Limits                    middleware.Limits
	AuthRateLimitBurst        int
	AuthRateLimitPerMinute    int
	RefreshRateLimitBurst     int
	RefreshRateLimitPerMinute int
}

func New(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.AuthRateLimitBurst == 0 {
		d.AuthRateLimitBurst = config.AuthRateLimitBurst
	}
	if d.AuthRateLimitPerMinute == 0 {
		d.AuthRateLimitPerMinute = config.AuthRateLimitPerMinute
	}
	if d.RefreshRateLimitBurst == 0 {
		d.RefreshRateLimitBurst = config.RefreshRateLimitBurst
	}
	if d.RefreshRateLimitPerMinute == 0 {
		d.RefreshRateLimitPerMinute = config.RefreshRateLimitPerMinute
	}
	if d.DownloadLinkTTL == 0 {
		d.DownloadLinkTTL = config.Defaults.DownloadLinkTTL()
	}

	base := chi.NewRouter()
	base.Use(middleware.RequestIDMiddleware) // first, so every log line and error body has the ID
	base.Use(middleware.RealIP(d.TrustedProxies))
	base.Use(middleware.RequestLogger(d.Logger))
	base.Use(middleware.Recoverer) // after the logger, so a recovered panic is logged as a 500
	base.NotFound(middleware.NotFound)
	base.MethodNotAllowed(middleware.MethodNotAllowed)

	r := &AppRouter{base}

	// Operational endpoints, outside the versioned API.
	r.Router.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	r.Get("/ready", readyHandler(d.DB, d.Blobs))
	r.Router.Get("/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(api.OpenAPI)
	})
	r.Router.Get("/swagger/*", httpSwagger.Handler(httpSwagger.URL("/openapi.yaml")))

	requireAuth := middleware.RequireAuth(middleware.JWTVerifier(d.JWTSecret))
	if d.Limits == nil {
		d.Limits = middleware.MemoryLimits()
	}
	authRateLimit := middleware.RateLimitByIP(d.Limits.Limiter("auth", d.AuthRateLimitBurst, float64(d.AuthRateLimitPerMinute)))
	refreshRateLimit := middleware.RateLimitByIP(d.Limits.Limiter("refresh", d.RefreshRateLimitBurst, float64(d.RefreshRateLimitPerMinute)))

	if d.InvitationTTL == 0 {
		d.InvitationTTL = config.Defaults.InvitationTTL()
	}
	invitations := service.NewInvitationService(d.DB, d.InvitationTTL, d.Auth.Email())
	authCtrl := controller.NewAuthController(d.Auth, invitations, !d.InsecureCookies)
	if d.Pushes == nil {
		d.Pushes = service.NewPushService(d.DB)
	}
	deviceCtrl := controller.NewDeviceController(d.Devices, d.Pushes)
	accounts := service.NewAccountService(d.DB, d.UserQuota)
	accountCtrl := controller.NewAccountController(accounts, d.Auth)
	adminCtrl := controller.NewAdminController(service.NewAdminService(d.DB, d.Auth, d.Libraries, d.UserQuota), invitations)
	libraryCtrls := libraryControllers{
		library:   controller.NewLibraryController(d.Libraries),
		directory: controller.NewDirectoryController(d.Directories),
		file:      controller.NewFileController(d.Files),
		star:      controller.NewStarController(d.Stars),
		sync:      controller.NewSyncController(d.Sync, d.Libraries, d.WatchPing),
		content: controller.NewContentController(d.Blobs, controller.DownloadLinks{
			Secret: d.JWTSecret, TTL: d.DownloadLinkTTL, Libraries: d.Libraries,
		}),
	}
	minInterval, squashWindow := d.Files.VersionRules()
	metaCtrl := controller.NewMetaController(d.Blobs.MaxFileSize(), minInterval, squashWindow, controller.SignUp{
		Open: d.Auth.OpenRegistration(), Email: d.Auth.Email().Enabled(), TwoFactorRequired: d.Auth.RequireTwoFactor(),
	})

	r.Route("/api/v1", func(api *AppRouter) {
		api.Use(middleware.LimitBody(config.MaxRequestBodyBytes))

		api.Route("/auth", func(sub *AppRouter) {
			AuthRoutes(sub, authCtrl, requireAuth, authRateLimit, refreshRateLimit)
		})
		api.Get("/meta/protocol", metaCtrl.Protocol)
		// The link's token is the credential (PROTOCOL.md §10.3).
		api.Get("/downloads/{token}", libraryCtrls.content.Download)

		api.Group(func(sub *AppRouter) {
			// Every request checks its account still exists and is
			// enabled (PROTOCOL.md §18); logout, above, doesn't.
			sub.Use(requireAuth, middleware.RequireAccount(accounts))

			sub.Get("/account", accountCtrl.Get)
			// Asks for the password, so it's limited like signing in.
			sub.With(middleware.RateLimitByUser(d.Limits.Limiter("account-password", config.AuthRateLimitBurst, config.AuthRateLimitPerMinute))).
				Patch("/account", accountCtrl.Update)
			sub.Route("/admin", func(s *AppRouter) {
				s.Use(middleware.RequireAdmin)
				AdminRoutes(s, adminCtrl)
			})
			sub.Route("/devices", func(s *AppRouter) { DeviceRoutes(s, deviceCtrl) })
			sub.Get("/stars", libraryCtrls.star.List)
			sub.Get("/search", controller.NewSearchController(service.NewSearchService(d.DB)).Search)
			sub.Route("/libraries", func(s *AppRouter) {
				LibraryRoutes(s, libraryCtrls, libraryGuards{
					access:    middleware.RequireLibraryAccess(d.Libraries),
					writer:    middleware.RequireLibraryRole(middleware.RoleWriter),
					owner:     middleware.RequireLibraryRole(middleware.RoleOwner),
					device:    middleware.RequireDevice(d.Devices),
					addMember: middleware.RateLimitByUser(d.Limits.Limiter("add-member", config.AddMemberBurst, config.AddMemberPerMinute)),
					upload:    middleware.RaiseBodyLimit(d.Blobs.MaxFileSize()),
					version:   middleware.RaiseBodyLimit(VersionBodyLimit(d.Blobs.MaxFileSize())),
				})
			})
		})
	})

	return r
}

// VersionBodyLimit is the body cap for creating a file or version: room
// for the longest chunk list a file of maxFileSize can have (PROTOCOL.md
// §13.2), at about 100 bytes of JSON a chunk.
func VersionBodyLimit(maxFileSize int64) int64 {
	return max(config.MaxRequestBodyBytes, (maxFileSize/chunker.MinSize+1)*128+64<<10)
}

// readyHandler reports whether the server can reach the database and
// the content storage, for container orchestration.
func readyHandler(db *gorm.DB, blobs *service.BlobService) middleware.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		sqlDB, err := db.DB()
		if err == nil {
			err = sqlDB.PingContext(r.Context())
		}
		if err != nil {
			return apperror.Unavailable("database unavailable", err)
		}
		if err := blobs.Ping(r.Context()); err != nil {
			return apperror.Unavailable("content storage unavailable", err)
		}
		_, err = w.Write([]byte("ok"))
		return err
	}
}
