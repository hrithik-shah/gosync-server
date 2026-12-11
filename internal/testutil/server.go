package testutil

import (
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
)

// JWTSecret signs access tokens in test servers.
const JWTSecret = "test-server-secret-at-least-32-bytes-long"

// Server is a full API server on a fresh database.
type Server struct {
	DB   *gorm.DB
	URL  string
	API  *APIClient
	Sync *service.SyncService
}

// NewServer starts the real router, wired as cmd/server wires it, on a
// new database. opts can adjust the dependencies first.
func NewServer(t *testing.T, opts ...func(*router.Deps)) *Server {
	t.Helper()
	db := NewDB(t)
	broker := service.NewBroker()
	libraries := service.NewLibraryService(db)
	syncSvc := service.NewSyncService(db, broker)
	deps := router.Deps{
		DB: db,
		Auth: service.NewAuthService(db, service.AuthConfig{
			JWTSecret:  JWTSecret,
			AccessTTL:  15 * time.Minute,
			RefreshTTL: 24 * time.Hour,
			BcryptCost: bcrypt.MinCost,
		}),
		Devices:                service.NewDeviceService(db, libraries),
		Libraries:              libraries,
		Directories:            service.NewDirectoryService(db, broker),
		Files:                  service.NewFileService(db, broker),
		Sync:                   syncSvc,
		JWTSecret:              JWTSecret,
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthRateLimitBurst:     1000,
		AuthRateLimitPerMinute: 1000,
	}
	for _, o := range opts {
		o(&deps)
	}
	srv := httptest.NewServer(router.New(deps))
	// Watch streams outlive requests; end them before the server closes.
	t.Cleanup(srv.Close)
	t.Cleanup(broker.Close)
	return &Server{DB: db, URL: srv.URL, API: NewAPIClient(t, srv.URL), Sync: syncSvc}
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
func (s *Server) SignUp(t *testing.T, email string) User {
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
func (s *Server) AddDevice(t *testing.T, u User, name string) string {
	t.Helper()
	id := uuid.NewString()
	s.API.Do(Request{Method: "POST", Path: "/devices", Token: u.Access,
		Body: map[string]string{"id": id, "name": name, "platform": "cli"}}).Expect(t, 201, "")
	return id
}
