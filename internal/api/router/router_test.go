package router_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/api"
	"gosync/internal/api/payload"
	"gosync/internal/api/router"
	"gosync/internal/api/utils/jwtutil"
	"gosync/internal/config"
	"gosync/internal/merkle"
	"gosync/internal/testutil"
)

const testJWTSecret = testutil.JWTSecret

type env struct {
	db  *gorm.DB
	api *testutil.APIClient
	srv *testutil.Server
}

func newEnv(t *testing.T, opts ...func(*router.Deps)) *env {
	t.Helper()
	s := testutil.NewServer(t, opts...)
	return &env{db: s.DB, api: s.API, srv: s}
}

type user struct {
	ID        string
	LibraryID string
	Access    string
	Refresh   string
}

const password = "correct horse battery"

// signUp registers and logs in a user.
func (e *env) signUp(t *testing.T, email string) user {
	t.Helper()
	e.api.Do(testutil.Request{Method: "POST", Path: "/auth/register",
		Body: map[string]string{"email": email, "password": password, "name": "Test User"},
	}).Expect(t, 201, "")

	resp := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/login",
		Body: map[string]string{"email": email, "password": password}})
	resp.Expect(t, 200, "")
	var tokens payload.AuthResponse
	resp.JSON(t, &tokens)

	libs := e.api.Do(testutil.Request{Method: "GET", Path: "/libraries", Token: tokens.AccessToken})
	var list payload.ListLibrariesResponse
	libs.JSON(t, &list)
	if len(list.Libraries) != 1 {
		t.Fatalf("new user has %d libraries, want 1", len(list.Libraries))
	}
	sub, err := jwtutil.Decode(tokens.AccessToken, testJWTSecret)
	if err != nil {
		t.Fatalf("decoding access token: %v", err)
	}
	return user{ID: sub.String(), LibraryID: list.Libraries[0].ID, Access: tokens.AccessToken, Refresh: tokens.RefreshToken}
}

func TestRegister(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	resp := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/register",
		Body: map[string]string{"email": "Alice@Example.com", "password": password, "name": "Alice"}})
	resp.Expect(t, 201, "")
	var reg payload.RegisterResponse
	resp.JSON(t, &reg)

	t.Run("email is case-insensitive", func(t *testing.T) {
		e.api.Do(testutil.Request{Method: "POST", Path: "/auth/register",
			Body: map[string]string{"email": "alice@example.COM", "password": password, "name": "Alice 2"},
		}).Expect(t, 409, "email_taken")
	})

	t.Run("default library", func(t *testing.T) {
		login := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/login",
			Body: map[string]string{"email": "alice@example.com", "password": password}})
		login.Expect(t, 200, "")
		var tokens payload.AuthResponse
		login.JSON(t, &tokens)

		var list payload.ListLibrariesResponse
		e.api.Do(testutil.Request{Method: "GET", Path: "/libraries", Token: tokens.AccessToken}).JSON(t, &list)
		if len(list.Libraries) != 1 {
			t.Fatalf("got %d libraries, want 1", len(list.Libraries))
		}
		lib := list.Libraries[0]
		if lib.ID != reg.DefaultLibraryID || lib.Role != "owner" || lib.Name != config.DefaultLibraryName {
			t.Errorf("library = %+v, want id %s, role owner, name %q", lib, reg.DefaultLibraryID, config.DefaultLibraryName)
		}
		if lib.HeadSeq != 0 || lib.MinRetainedSeq != 1 || lib.RootHash != merkle.EmptyDirHash.String() {
			t.Errorf("new library = %+v, want head_seq 0, min_retained_seq 1, empty root hash", lib)
		}
	})

	for name, tc := range map[string]struct {
		body    map[string]string
		invalid bool // breaks the schema, not just a server-side rule
		field   string
		rule    string
	}{
		"short password":     {map[string]string{"email": "b@example.com", "password": "short", "name": "B"}, true, "password", "min"},
		"bad email":          {map[string]string{"email": "not-an-email", "password": password, "name": "B"}, true, "email", "email"},
		"missing name":       {map[string]string{"email": "b@example.com", "password": password}, true, "name", "required"},
		"password too long":  {map[string]string{"email": "b@example.com", "password": strings.Repeat("a", 73), "name": "B"}, true, "password", "max"},
		"password >72 bytes": {map[string]string{"email": "b@example.com", "password": strings.Repeat("é", 40), "name": "B"}, false, "password", "max_bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			e := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/register", Body: tc.body, Invalid: tc.invalid}).
				Expect(t, 400, "invalid_request")
			if e.Details["field"] != tc.field || e.Details["rule"] != tc.rule {
				t.Errorf("details = %v, want field %q rule %q", e.Details, tc.field, tc.rule)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.signUp(t, "carol@example.com")

	for name, body := range map[string]map[string]string{
		"wrong password": {"email": "carol@example.com", "password": "wrong password"},
		"unknown email":  {"email": "nobody@example.com", "password": password},
	} {
		t.Run(name, func(t *testing.T) {
			resp := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/login", Body: body})
			err := resp.Expect(t, 401, "unauthorized")
			if err.Details["reason"] != "invalid_credentials" {
				t.Errorf("reason = %v, want invalid_credentials", err.Details["reason"])
			}
			if resp.Header.Get("WWW-Authenticate") == "" {
				t.Error("missing WWW-Authenticate header")
			}
		})
	}

	t.Run("expires_in is the access-token lifetime", func(t *testing.T) {
		resp := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/login",
			Body: map[string]string{"email": "CAROL@example.com", "password": password}})
		resp.Expect(t, 200, "")
		var tokens payload.AuthResponse
		resp.JSON(t, &tokens)
		if tokens.ExpiresIn != 900 {
			t.Errorf("expires_in = %d, want 900", tokens.ExpiresIn)
		}
	})
}

func TestRefreshAndLogout(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	u := e.signUp(t, "dave@example.com")

	refresh := func(token string) *testutil.Response {
		return e.api.Do(testutil.Request{Method: "POST", Path: "/auth/refresh", Body: map[string]string{"refresh_token": token}})
	}

	resp := refresh(u.Refresh)
	resp.Expect(t, 200, "")
	var rotated payload.AuthResponse
	resp.JSON(t, &rotated)
	if rotated.RefreshToken == u.Refresh {
		t.Fatal("refresh returned the same refresh token")
	}
	e.api.Do(testutil.Request{Method: "GET", Path: "/libraries", Token: rotated.AccessToken}).Expect(t, 200, "")

	// Reusing the rotated-out token revokes every refresh token of the user.
	refresh(u.Refresh).Expect(t, 401, "unauthorized")
	refresh(rotated.RefreshToken).Expect(t, 401, "unauthorized")

	refresh("not-a-real-token").Expect(t, 401, "unauthorized")

	t.Run("logout", func(t *testing.T) {
		login := e.api.Do(testutil.Request{Method: "POST", Path: "/auth/login",
			Body: map[string]string{"email": "dave@example.com", "password": password}})
		var tokens payload.AuthResponse
		login.JSON(t, &tokens)

		logout := testutil.Request{Method: "POST", Path: "/auth/logout", Token: tokens.AccessToken,
			Body: map[string]string{"refresh_token": tokens.RefreshToken}}
		e.api.Do(logout).Expect(t, 204, "")
		e.api.Do(logout).Expect(t, 204, "") // idempotent
		refresh(tokens.RefreshToken).Expect(t, 401, "unauthorized")

		logout.Token = ""
		err := e.api.Do(logout).Expect(t, 401, "unauthorized")
		if err.Details["reason"] != "missing_token" {
			t.Errorf("reason = %v, want missing_token", err.Details["reason"])
		}
	})
}

func TestAccessTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	u := e.signUp(t, "erin@example.com")
	id := uuid.MustParse(u.ID)

	expired, _ := jwtutil.Encode(id, testJWTSecret, -time.Hour)
	wrongKey, _ := jwtutil.Encode(id, "some-other-secret-that-is-32-bytes!!", time.Hour)

	for name, tc := range map[string]struct{ token, reason string }{
		"expired":    {expired, "token_expired"},
		"wrong key":  {wrongKey, "invalid_token"},
		"garbage":    {"abc.def.ghi", "invalid_token"},
		"no token":   {"", "missing_token"},
		"valid user": {u.Access, ""},
	} {
		t.Run(name, func(t *testing.T) {
			resp := e.api.Do(testutil.Request{Method: "GET", Path: "/devices", Token: tc.token})
			if tc.reason == "" {
				resp.Expect(t, 200, "")
				return
			}
			if err := resp.Expect(t, 401, "unauthorized"); err.Details["reason"] != tc.reason {
				t.Errorf("reason = %v, want %s", err.Details["reason"], tc.reason)
			}
		})
	}
}

func TestDevices(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alice := e.signUp(t, "alice@example.com")
	bob := e.signUp(t, "bob@example.com")

	deviceID := uuid.NewString()
	create := testutil.Request{Method: "POST", Path: "/devices", Token: alice.Access,
		Body: map[string]string{"id": deviceID, "name": "Laptop"}}

	resp := e.api.Do(create)
	resp.Expect(t, 201, "")
	var dev payload.DeviceInfo
	resp.JSON(t, &dev)
	if dev.ID != deviceID || dev.Platform != "other" || dev.RevokedAt != nil || len(dev.SyncStates) != 0 {
		t.Errorf("created device = %+v", dev)
	}

	t.Run("create is idempotent", func(t *testing.T) {
		e.api.Do(create).Expect(t, 200, "")
	})
	t.Run("same id, different body", func(t *testing.T) {
		e.api.Do(testutil.Request{Method: "POST", Path: "/devices", Token: alice.Access,
			Body: map[string]string{"id": deviceID, "name": "Phone"}}).Expect(t, 409, "id_conflict")
	})
	t.Run("same id, other user", func(t *testing.T) {
		e.api.Do(testutil.Request{Method: "POST", Path: "/devices", Token: bob.Access,
			Body: map[string]string{"id": deviceID, "name": "Laptop"}}).Expect(t, 409, "id_conflict")
	})
	t.Run("list only shows own devices", func(t *testing.T) {
		var list payload.ListDevicesResponse
		e.api.Do(testutil.Request{Method: "GET", Path: "/devices", Token: alice.Access}).JSON(t, &list)
		if len(list.Devices) != 1 || list.Devices[0].ID != deviceID {
			t.Errorf("alice's devices = %+v", list.Devices)
		}
		e.api.Do(testutil.Request{Method: "GET", Path: "/devices", Token: bob.Access}).JSON(t, &list)
		if len(list.Devices) != 0 {
			t.Errorf("bob sees %d devices, want 0", len(list.Devices))
		}
	})
	t.Run("other user's device is not found", func(t *testing.T) {
		e.api.Do(testutil.Request{Method: "GET", Path: "/devices/" + deviceID, Token: bob.Access}).Expect(t, 404, "not_found")
		e.api.Do(testutil.Request{Method: "DELETE", Path: "/devices/" + deviceID, Token: bob.Access}).Expect(t, 404, "not_found")
	})
	t.Run("malformed id", func(t *testing.T) {
		e.api.Do(testutil.Request{Method: "GET", Path: "/devices/not-a-uuid", Token: alice.Access, Invalid: true}).
			Expect(t, 400, "invalid_request")
	})

	syncState := func(token, libraryID string, acked int64) testutil.Request {
		return testutil.Request{Method: "PUT", Path: "/devices/" + deviceID + "/sync-state", Token: token,
			Body: map[string]any{"library_id": libraryID, "acked_seq": acked, "root_hash": merkle.EmptyDirHash.String()}}
	}

	t.Run("sync state", func(t *testing.T) {
		e.api.Do(syncState(alice.Access, alice.LibraryID, 0)).Expect(t, 204, "")
		e.api.Do(syncState(alice.Access, alice.LibraryID, 0)).Expect(t, 204, "") // upsert

		var got payload.DeviceInfo
		e.api.Do(testutil.Request{Method: "GET", Path: "/devices/" + deviceID, Token: alice.Access}).JSON(t, &got)
		if len(got.SyncStates) != 1 || got.SyncStates[0].LibraryID != alice.LibraryID || got.LastSeenAt == nil {
			t.Errorf("device after sync-state = %+v", got)
		}

		err := e.api.Do(syncState(alice.Access, alice.LibraryID, 5)).Expect(t, 400, "invalid_request")
		if err.Details["field"] != "acked_seq" {
			t.Errorf("details = %v, want field acked_seq", err.Details)
		}
		e.api.Do(syncState(alice.Access, bob.LibraryID, 0)).Expect(t, 404, "not_found")
		e.api.Do(syncState(bob.Access, bob.LibraryID, 0)).Expect(t, 404, "not_found")

		missing := syncState(alice.Access, alice.LibraryID, 0)
		missing.Body = map[string]any{"library_id": alice.LibraryID, "root_hash": merkle.EmptyDirHash.String()}
		missing.Invalid = true
		if err := e.api.Do(missing).Expect(t, 400, "invalid_request"); err.Details["field"] != "acked_seq" || err.Details["rule"] != "required" {
			t.Errorf("details = %v, want acked_seq/required", err.Details)
		}
	})

	t.Run("revoke", func(t *testing.T) {
		revoke := testutil.Request{Method: "DELETE", Path: "/devices/" + deviceID, Token: alice.Access}
		e.api.Do(revoke).Expect(t, 204, "")
		e.api.Do(revoke).Expect(t, 204, "")

		var got payload.DeviceInfo
		e.api.Do(testutil.Request{Method: "GET", Path: "/devices/" + deviceID, Token: alice.Access}).JSON(t, &got)
		if got.RevokedAt == nil {
			t.Error("revoked_at not set")
		}
		e.api.Do(syncState(alice.Access, alice.LibraryID, 0)).Expect(t, 403, "device_revoked")
	})
}

func TestLibraries(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alice := e.signUp(t, "alice@example.com")
	bob := e.signUp(t, "bob@example.com")

	resp := e.api.Do(testutil.Request{Method: "GET", Path: "/libraries/" + alice.LibraryID, Token: alice.Access})
	resp.Expect(t, 200, "")
	var lib payload.LibraryInfo
	resp.JSON(t, &lib)
	if lib.ID != alice.LibraryID || lib.Role != "owner" {
		t.Errorf("library = %+v", lib)
	}

	e.api.Do(testutil.Request{Method: "GET", Path: "/libraries/" + alice.LibraryID, Token: bob.Access}).Expect(t, 404, "not_found")
	e.api.Do(testutil.Request{Method: "GET", Path: "/libraries/" + uuid.NewString(), Token: alice.Access}).Expect(t, 404, "not_found")
	e.api.Do(testutil.Request{Method: "GET", Path: "/libraries/nope", Token: alice.Access, Invalid: true}).Expect(t, 400, "invalid_request")
}

func TestMetaProtocol(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	resp := e.api.Do(testutil.Request{Method: "GET", Path: "/meta/protocol"})
	resp.Expect(t, 200, "")
	var p payload.ProtocolInfo
	resp.JSON(t, &p)
	if p.MerkleScheme != merkle.Scheme || p.EmptyDirectoryHash != merkle.EmptyDirHash.String() || p.MaxEventPage != config.MaxEventPage {
		t.Errorf("protocol = %+v", p)
	}
}

func TestOperationalEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, path := range []string{"/health", "/ready", "/swagger/index.html"} {
		if resp := e.api.Raw("GET", path, nil, nil); resp.Status != 200 {
			t.Errorf("GET %s = %d, want 200", path, resp.Status)
		}
	}
	if resp := e.api.Raw("GET", "/openapi.yaml", nil, nil); resp.Status != 200 || !bytes.Equal(resp.Body, api.OpenAPI) {
		t.Errorf("GET /openapi.yaml = %d, %d bytes; want the embedded contract", resp.Status, len(resp.Body))
	}
}

func TestErrorResponses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("unknown route", func(t *testing.T) {
		resp := e.api.Raw("GET", "/api/v1/nope", nil, nil)
		err := resp.Expect(t, 404, "not_found")
		if err.RequestID == "" || err.RequestID != resp.Header.Get("X-Request-ID") {
			t.Errorf("request_id %q doesn't match header %q", err.RequestID, resp.Header.Get("X-Request-ID"))
		}
	})
	t.Run("wrong method", func(t *testing.T) {
		resp := e.api.Raw("PATCH", "/api/v1/auth/login", nil, nil)
		resp.Expect(t, 405, "method_not_allowed")
		if resp.Header.Get("Allow") == "" {
			t.Error("missing Allow header")
		}
	})
	t.Run("caller request id is echoed", func(t *testing.T) {
		resp := e.api.Raw("GET", "/api/v1/meta/protocol", nil, map[string]string{"X-Request-ID": "client-abc.123"})
		if got := resp.Header.Get("X-Request-ID"); got != "client-abc.123" {
			t.Errorf("X-Request-ID = %q, want client-abc.123", got)
		}
	})
	t.Run("body too large", func(t *testing.T) {
		body := `{"email":"a@example.com","password":"` + strings.Repeat("x", config.MaxRequestBodyBytes) + `"}`
		e.api.Raw("POST", "/api/v1/auth/login", strings.NewReader(body), map[string]string{"Content-Type": "application/json"}).
			Expect(t, 413, "payload_too_large")
	})
	t.Run("malformed json", func(t *testing.T) {
		e.api.Do(testutil.Request{Method: "POST", Path: "/auth/login", Body: `{"email":`, Invalid: true}).
			Expect(t, 400, "invalid_request")
	})
}

func TestAuthRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(d *router.Deps) {
		d.AuthRateLimitBurst = 2
		d.AuthRateLimitPerMinute = 1
	})

	login := testutil.Request{Method: "POST", Path: "/auth/login",
		Body: map[string]string{"email": "nobody@example.com", "password": "whatever"}}
	e.api.Do(login).Expect(t, 401, "unauthorized")
	e.api.Do(login).Expect(t, 401, "unauthorized")

	resp := e.api.Do(login)
	resp.Expect(t, 429, "rate_limited")
	if resp.Header.Get("Retry-After") == "" {
		t.Error("missing Retry-After header")
	}

	// Only the auth endpoints are limited.
	if resp := e.api.Raw("GET", "/api/v1/meta/protocol", nil, nil); resp.Status != http.StatusOK {
		t.Errorf("meta/protocol = %d after auth limit, want 200", resp.Status)
	}
}

// Refresh has its own limit: password attempts can't use it up (a browser
// refreshes on every page load), and floods of refreshes are still cut off.
func TestRefreshRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(d *router.Deps) {
		d.AuthRateLimitBurst, d.AuthRateLimitPerMinute = 2, 1
		d.RefreshRateLimitBurst, d.RefreshRateLimitPerMinute = 3, 1
	})
	u := e.signUp(t, "erin@example.com") // uses up the login budget

	login := testutil.Request{Method: "POST", Path: "/auth/login",
		Body: map[string]string{"email": "nobody@example.com", "password": "whatever"}}
	e.api.Do(login).Expect(t, 429, "rate_limited")

	refresh := func(token string) *testutil.Response {
		return e.api.Do(testutil.Request{Method: "POST", Path: "/auth/refresh",
			Body: map[string]string{"refresh_token": token}})
	}
	token := u.Refresh
	for range 3 {
		resp := refresh(token)
		resp.Expect(t, 200, "")
		var rotated payload.AuthResponse
		resp.JSON(t, &rotated)
		token = rotated.RefreshToken
	}
	resp := refresh(token)
	resp.Expect(t, 429, "rate_limited")
	if resp.Header.Get("Retry-After") == "" {
		t.Error("missing Retry-After header")
	}
}
