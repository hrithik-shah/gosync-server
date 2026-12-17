package service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/service"
	"gosync/internal/models"
	"gosync/internal/testutil"
)

const password = "correct horse battery"

type services struct {
	db        *gorm.DB
	auth      *service.AuthService
	devices   *service.DeviceService
	libraries *service.LibraryService
}

func newServices(t *testing.T) services {
	t.Helper()
	db := testutil.NewDB(t)
	libraries := service.NewLibraryService(db, 0)
	return services{
		db: db,
		auth: service.NewAuthService(db, service.AuthConfig{
			JWTSecret:  "service-test-secret-at-least-32-bytes",
			AccessTTL:  time.Minute,
			RefreshTTL: time.Hour,
			BcryptCost: bcrypt.MinCost,

			OpenRegistration: true,
		}),
		devices:   service.NewDeviceService(db, libraries),
		libraries: libraries,
	}
}

func (s services) register(t *testing.T, email string) dto.Registration {
	t.Helper()
	reg, err := s.auth.Register(context.Background(), dto.RegisterInput{Email: email, Name: "Test", Password: password})
	if err != nil {
		t.Fatalf("register %s: %v", email, err)
	}
	return reg
}

func code(err error) apperror.Code {
	if err == nil {
		return ""
	}
	return apperror.Wrap(err).Code
}

func TestRegisterCreatesDefaultLibrary(t *testing.T) {
	t.Parallel()
	s := newServices(t)
	reg := s.register(t, "a@example.com")

	var member models.LibraryMember
	if err := s.db.Where("library_id = ? AND user_id = ?", reg.DefaultLibraryID, reg.UserID).First(&member).Error; err != nil {
		t.Fatalf("owner membership: %v", err)
	}
	if member.Role != models.RoleOwner {
		t.Errorf("role = %q, want owner", member.Role)
	}

	var roots int64
	s.db.Model(&models.Directory{}).Where("library_id = ? AND parent_id IS NULL", reg.DefaultLibraryID).Count(&roots)
	if roots != 1 {
		t.Errorf("library has %d root directories, want 1", roots)
	}
}

func TestRegisterIsAtomic(t *testing.T) {
	t.Parallel()
	s := newServices(t)
	s.register(t, "dup@example.com")

	_, err := s.auth.Register(context.Background(), dto.RegisterInput{Email: "DUP@example.com", Name: "x", Password: password})
	if code(err) != apperror.CodeEmailTaken {
		t.Fatalf("err = %v, want email_taken", err)
	}

	// The failed registration must not leave a library behind.
	var libraries int64
	s.db.Model(&models.Library{}).Count(&libraries)
	if libraries != 1 {
		t.Errorf("%d libraries after a failed registration, want 1", libraries)
	}
}

// Concurrent refreshes with one token: exactly one wins, and the losers'
// reuse detection logs the user out everywhere, including the winner's
// new token.
func TestRefreshConcurrentRotation(t *testing.T) {
	t.Parallel()
	s := newServices(t)
	s.register(t, "race@example.com")
	ctx := context.Background()

	in, err := s.auth.Login(ctx, "race@example.com", password)
	if err != nil {
		t.Fatal(err)
	}
	tokens := in.Tokens

	const n = 8
	// Open n connections first. Otherwise the first refresh finishes on
	// the one warm connection while the rest are still connecting, and
	// nothing overlaps.
	var warm sync.WaitGroup
	for range n {
		warm.Add(1)
		go func() {
			defer warm.Done()
			s.db.Exec("SELECT pg_sleep(0.05)")
		}()
	}
	warm.Wait()

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners []dto.AuthTokens
		start   = make(chan struct{})
	)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start // release all goroutines at once so the refreshes overlap
			got, err := s.auth.Refresh(ctx, tokens.RefreshToken)
			if err != nil {
				if code(err) != apperror.CodeUnauthorized {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			mu.Lock()
			winners = append(winners, got)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	if len(winners) != 1 {
		t.Fatalf("%d refreshes succeeded, want exactly 1", len(winners))
	}
	if _, err := s.auth.Refresh(ctx, winners[0].RefreshToken); code(err) != apperror.CodeUnauthorized {
		t.Errorf("winner's token after reuse: err = %v, want unauthorized", err)
	}
}

func TestRefreshExpired(t *testing.T) {
	t.Parallel()
	s := newServices(t)
	s.register(t, "old@example.com")
	ctx := context.Background()

	in, err := s.auth.Login(ctx, "old@example.com", password)
	if err != nil {
		t.Fatal(err)
	}
	tokens := in.Tokens
	s.db.Model(&models.RefreshToken{}).Where("1 = 1").Update("expires_at", time.Now().Add(-time.Second))

	if _, err := s.auth.Refresh(ctx, tokens.RefreshToken); code(err) != apperror.CodeUnauthorized {
		t.Errorf("err = %v, want unauthorized", err)
	}
}

func TestVerifyDevice(t *testing.T) {
	t.Parallel()
	s := newServices(t)
	ctx := context.Background()
	alice := s.register(t, "alice@example.com")
	bob := s.register(t, "bob@example.com")

	deviceID := uuid.New()
	if _, _, err := s.devices.Create(ctx, alice.UserID, dto.CreateDeviceInput{ID: deviceID, Name: "laptop"}); err != nil {
		t.Fatal(err)
	}

	if err := s.devices.VerifyDevice(ctx, alice.UserID, deviceID); err != nil {
		t.Errorf("own device: %v", err)
	}
	var d models.Device
	s.db.First(&d, "id = ?", deviceID)
	if d.LastSeenAt == nil {
		t.Error("VerifyDevice didn't set last_seen_at")
	}

	// Unknown and foreign devices are indistinguishable.
	if err := s.devices.VerifyDevice(ctx, bob.UserID, deviceID); code(err) != apperror.CodeDeviceNotOwned {
		t.Errorf("other user's device: err = %v, want device_not_owned", err)
	}
	if err := s.devices.VerifyDevice(ctx, alice.UserID, uuid.New()); code(err) != apperror.CodeDeviceNotOwned {
		t.Errorf("unknown device: err = %v, want device_not_owned", err)
	}

	if err := s.devices.Revoke(ctx, alice.UserID, deviceID); err != nil {
		t.Fatal(err)
	}
	if err := s.devices.VerifyDevice(ctx, alice.UserID, deviceID); code(err) != apperror.CodeDeviceRevoked {
		t.Errorf("revoked device: err = %v, want device_revoked", err)
	}
}

func TestLibraryRole(t *testing.T) {
	t.Parallel()
	s := newServices(t)
	ctx := context.Background()
	alice := s.register(t, "alice@example.com")
	bob := s.register(t, "bob@example.com")

	role, err := s.libraries.LibraryRole(ctx, alice.UserID, alice.DefaultLibraryID)
	if err != nil || role != models.RoleOwner {
		t.Errorf("owner: role %q, err %v", role, err)
	}
	if _, err := s.libraries.LibraryRole(ctx, bob.UserID, alice.DefaultLibraryID); code(err) != apperror.CodeNotFound {
		t.Errorf("non-member: err = %v, want not_found", err)
	}
}
