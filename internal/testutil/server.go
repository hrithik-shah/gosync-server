package testutil

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"gosync/internal/api/payload"
	"gosync/internal/api/router"
	"gosync/internal/api/service"
	"gosync/internal/mail"
	"gosync/internal/storage"
)

// JWTSecret signs access tokens in test servers.
const JWTSecret = "test-server-secret-at-least-32-bytes-long"

// Server is a full API server on a fresh database, storing content in a
// temporary directory.
type Server struct {
	DB         *gorm.DB
	URL        string
	API        *APIClient
	Sync       *service.SyncService
	Blobs      *service.BlobService
	Files      *service.FileService
	Broker     *service.Broker
	StorageDir string
}

// WithLimits sets the server's largest upload and library quota (0 =
// unlimited).
func WithLimits(maxFileSize, quota int64) func(*router.Deps) {
	return func(d *router.Deps) {
		d.Blobs = d.Blobs.WithLimits(maxFileSize, quota)
		d.Libraries = service.NewLibraryService(d.DB, quota)
	}
}

// WithInviteOnly makes signing up need an invitation, as it does by
// default outside tests (OPEN_REGISTRATION=false).
func WithInviteOnly() func(*router.Deps) {
	return func(d *router.Deps) { d.Auth.SetOpenRegistration(false) }
}

// EmailPublicURL is the web UI's address in emails from test servers.
const EmailPublicURL = "https://web.example"

// WithEmail gives the server email (PROTOCOL.md §18.5): it is kept in
// box, with links to EmailPublicURL.
func WithEmail(box *mail.Memory) func(*router.Deps) {
	return func(d *router.Deps) { d.Auth.SetEmail(service.NewEmail(box, EmailPublicURL, d.Limits)) }
}

// WithRequireTwoFactor asks every account for a sign-in code
// (REQUIRE_TWO_FACTOR). It needs WithEmail first.
func WithRequireTwoFactor() func(*router.Deps) {
	return func(d *router.Deps) { d.Auth.SetRequireTwoFactor(true) }
}

// WithUserQuota sets accounts' default storage quota (USER_QUOTA).
func WithUserQuota(quota int64) func(*router.Deps) {
	return func(d *router.Deps) {
		d.Blobs.SetUserQuota(quota)
		d.UserQuota = quota
	}
}

// NewServer starts the real router, wired as cmd/server wires it, on a
// new database. opts can adjust the dependencies first.
func NewServer(t testing.TB, opts ...func(*router.Deps)) *Server {
	t.Helper()
	return NewServerWithReadTimeout(t, 0, opts...)
}

// NewServerWithReadTimeout is NewServer with the http.Server's
// ReadTimeout set, as cmd/server sets it, for tests of long requests.
func NewServerWithReadTimeout(t testing.TB, readTimeout time.Duration, opts ...func(*router.Deps)) *Server {
	t.Helper()
	db, _ := NewDBWithURL(t)
	return newInstance(t, db, "", t.TempDir(), readTimeout, opts...)
}

// NewCluster starts n server instances that share one database and one
// content directory, as replicas behind a load balancer would, each with
// its own broker and live-update listener (service.ListenHeads).
func NewCluster(t testing.TB, n int, opts ...func(*router.Deps)) []*Server {
	t.Helper()
	db, url := NewDBWithURL(t)
	dir := t.TempDir()
	out := make([]*Server, n)
	for i := range out {
		out[i] = newInstance(t, db, url, dir, 0, opts...)
	}
	return out
}

// newInstance wires one server instance as cmd/server does. With a
// databaseURL it also listens for other instances' writes.
func newInstance(t testing.TB, db *gorm.DB, databaseURL, dir string, readTimeout time.Duration, opts ...func(*router.Deps)) *Server {
	t.Helper()
	broker := service.NewBroker()
	libraries := service.NewLibraryService(db, 0)
	syncSvc := service.NewSyncService(db, broker)
	store, err := storage.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if databaseURL != "" {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			service.ListenHeads(ctx, databaseURL, db, broker)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
	deps := router.Deps{
		DB: db,
		Auth: service.NewAuthService(db, service.AuthConfig{
			JWTSecret:  JWTSecret,
			AccessTTL:  15 * time.Minute,
			RefreshTTL: 24 * time.Hour,
			BcryptCost: bcrypt.MinCost,
			// Most tests sign people up; WithInviteOnly closes it.
			OpenRegistration: true,
		}),
		Devices:                   service.NewDeviceService(db, libraries),
		Libraries:                 libraries,
		Directories:               service.NewDirectoryService(db, broker),
		Files:                     service.NewFileService(db, broker),
		Stars:                     service.NewStarService(db),
		Sync:                      syncSvc,
		Blobs:                     service.NewBlobService(db, store, 64<<20, 0),
		JWTSecret:                 JWTSecret,
		Logger:                    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Limits:                    service.NewRateLimits(db),
		AuthRateLimitBurst:        1000,
		AuthRateLimitPerMinute:    1000,
		RefreshRateLimitBurst:     1000,
		RefreshRateLimitPerMinute: 1000,
	}
	for _, o := range opts {
		o(&deps)
	}
	srv := httptest.NewUnstartedServer(router.New(deps))
	srv.Config.ReadTimeout = readTimeout
	srv.Start()
	// Watch streams outlive requests; end them before the server closes.
	t.Cleanup(srv.Close)
	t.Cleanup(broker.Close)
	return &Server{DB: db, URL: srv.URL, API: NewAPIClient(t, srv.URL), Sync: syncSvc, Blobs: deps.Blobs, Files: deps.Files, Broker: broker, StorageDir: dir}
}

// User is a registered, logged-in test user.
type User struct {
	ID        string
	LibraryID string
	RootID    string
	Access    string
	Refresh   string
}

// Password is every test user's password.
const Password = "correct horse battery"

// SignUp registers and logs in a user, and looks up their default
// library and its root directory.
func (s *Server) SignUp(t testing.TB, email string) User {
	t.Helper()
	var reg payload.RegisterResponse
	s.API.Do(Request{Method: "POST", Path: "/auth/register",
		Body: map[string]string{"email": email, "password": Password, "name": "Test User"},
	}).Want(t, 201).JSON(t, &reg)

	var tokens payload.AuthResponse
	s.API.Do(Request{Method: "POST", Path: "/auth/login",
		Body: map[string]string{"email": email, "password": Password},
	}).Want(t, 200).JSON(t, &tokens)

	var lib payload.LibraryInfo
	s.API.Do(Request{Method: "GET", Path: "/libraries/" + reg.DefaultLibraryID, Token: tokens.AccessToken}).
		Want(t, 200).JSON(t, &lib)

	return User{ID: reg.ID, LibraryID: lib.ID, RootID: lib.RootDirectoryID, Access: tokens.AccessToken, Refresh: tokens.RefreshToken}
}

// AddDevice registers a new device for the user and returns its ID.
func (s *Server) AddDevice(t testing.TB, u User, name string) string {
	t.Helper()
	id := uuid.NewString()
	s.API.Do(Request{Method: "POST", Path: "/devices", Token: u.Access,
		Body: map[string]string{"id": id, "name": name, "platform": "cli"}}).Expect(t, 201, "")
	return id
}
