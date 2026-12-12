package router_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/router"
	"gosync/internal/testutil"
)

func sessionCookie(t *testing.T, resp *testutil.Response) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: resp.Header}).Cookies() {
		if c.Name == "gosync_refresh" {
			return c
		}
	}
	t.Fatalf("no gosync_refresh cookie in %v", resp.Header.Values("Set-Cookie"))
	return nil
}

func withCookie(value string) map[string]string {
	return map[string]string{"Cookie": "gosync_refresh=" + value}
}

func TestBrowserSessions(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	u := srv.SignUp(t, "browser@example.com")
	login := func() (*testutil.Response, payload.AuthResponse) {
		t.Helper()
		resp := srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/login",
			Body: map[string]any{"email": "browser@example.com", "password": testutil.Password, "refresh_in_cookie": true}}).Want(t, 200)
		var tokens payload.AuthResponse
		resp.JSON(t, &tokens)
		return resp, tokens
	}
	refresh := func(cookie string) *testutil.Response {
		t.Helper()
		return srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh", Body: map[string]any{}, Headers: withCookie(cookie)})
	}

	resp, tokens := login()
	c1 := sessionCookie(t, resp)
	if tokens.AccessToken == "" || tokens.RefreshToken != "" || bytes.Contains(resp.Body, []byte("refresh_token")) {
		t.Errorf("cookie login body = %s; want an access token and no refresh token", resp.Body)
	}
	if !c1.HttpOnly || !c1.Secure || c1.SameSite != http.SameSiteStrictMode || c1.Path != "/api/v1/auth" ||
		c1.MaxAge != int((24*time.Hour).Seconds()) || c1.Value == "" {
		t.Errorf("session cookie = %+v", c1)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	// A reload: refresh from the cookie alone.
	resp = refresh(c1.Value).Want(t, 200)
	c2 := sessionCookie(t, resp)
	resp.JSON(t, &tokens)
	if c2.Value == c1.Value || tokens.RefreshToken != "" {
		t.Errorf("refresh: cookie rotated %v, body refresh token %q", c2.Value != c1.Value, tokens.RefreshToken)
	}
	srv.API.Do(testutil.Request{Method: "GET", Path: "/libraries", Token: tokens.AccessToken}).Want(t, 200)

	t.Run("no cookie", func(t *testing.T) {
		e := srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh", Body: map[string]any{}}).Expect(t, 401, "unauthorized")
		if e.Details["reason"] != "missing_token" {
			t.Errorf("details = %v", e.Details)
		}
	})

	t.Run("logout clears and revokes", func(t *testing.T) {
		resp, tokens := login()
		c := sessionCookie(t, resp)
		resp = srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/logout", Body: map[string]any{},
			Token: tokens.AccessToken, Headers: withCookie(c.Value)}).Want(t, 204)
		if cleared := sessionCookie(t, resp); cleared.MaxAge >= 0 || cleared.Value != "" {
			t.Errorf("logout cookie = %+v; want it cleared", cleared)
		}
		refresh(c.Value).Expect(t, 401, "unauthorized")
	})

	t.Run("native clients are unchanged", func(t *testing.T) {
		resp := srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/login",
			Body: map[string]any{"email": "browser@example.com", "password": testutil.Password}}).Want(t, 200)
		var native payload.AuthResponse
		resp.JSON(t, &native)
		if native.RefreshToken == "" || len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("native login: refresh token %q, Set-Cookie %v", native.RefreshToken, resp.Header.Values("Set-Cookie"))
		}
		resp = srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/refresh",
			Body: map[string]string{"refresh_token": native.RefreshToken}}).Want(t, 200)
		if len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Error("body refresh set a cookie")
		}
	})

	t.Run("JSON must be declared as JSON", func(t *testing.T) {
		// A cross-site form can post this body as text/plain without a
		// preflight; it must not log anyone in.
		resp := srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/login", ContentType: "text/plain", Invalid: true,
			Body: `{"email":"browser@example.com","password":"` + testutil.Password + `","refresh_in_cookie":true}`})
		e := resp.Expect(t, 400, "invalid_request")
		if e.Details["rule"] != "media_type" || len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("details %v, Set-Cookie %v", e.Details, resp.Header.Values("Set-Cookie"))
		}
	})

	// Last: reuse revokes every session of the user.
	t.Run("reusing a rotated cookie", func(t *testing.T) {
		resp := refresh(c1.Value)
		resp.Expect(t, 401, "unauthorized")
		if cleared := sessionCookie(t, resp); cleared.MaxAge >= 0 {
			t.Errorf("rejected cookie not cleared: %+v", cleared)
		}
		refresh(c2.Value).Expect(t, 401, "unauthorized")
	})
	_ = u
}

func TestInsecureCookiesOption(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, func(d *router.Deps) { d.InsecureCookies = true })
	srv.SignUp(t, "http@example.com")
	resp := srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/login",
		Body: map[string]any{"email": "http@example.com", "password": testutil.Password, "refresh_in_cookie": true}}).Want(t, 200)
	if c := sessionCookie(t, resp); c.Secure || !c.HttpOnly {
		t.Errorf("cookie = %+v; want HttpOnly without Secure", c)
	}
}

func (l *lib) downloadLink(fileID, versionID string) payload.DownloadLink {
	l.t.Helper()
	var link payload.DownloadLink
	l.do("POST", "/files/"+fileID+"/versions/"+versionID+"/download-link", nil).Want(l.t, 200).JSON(l.t, &link)
	return link
}

func download(srv *testutil.Server, link payload.DownloadLink, headers map[string]string) *testutil.Response {
	return srv.API.Do(testutil.Request{Method: "GET", Path: strings.TrimPrefix(link.URL, "/api/v1"), Headers: headers})
}

func TestDownloadLinks(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "links@example.com")
	content := "quarterly numbers"
	f := l.createFile(l.u.RootID, "report.txt", content)
	fid, vid := f.File.ID.String(), f.File.Heads[0].ID.String()

	link := l.downloadLink(fid, vid)
	if !strings.HasPrefix(link.URL, "/api/v1/downloads/") {
		t.Fatalf("url = %q", link.URL)
	}
	if until := time.Until(link.ExpiresAt); until < 9*time.Minute || until > 10*time.Minute {
		t.Errorf("link expires in %v, want about 10 minutes", until)
	}

	resp := download(srv, link, nil).Want(t, 200)
	if string(resp.Body) != content {
		t.Errorf("body = %q", resp.Body)
	}
	for k, want := range map[string]string{
		"Referrer-Policy": "no-referrer", "Cache-Control": "private, no-store",
		"Content-Disposition": "attachment; filename=report.txt", "X-Content-Type-Options": "nosniff",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if body := download(srv, link, map[string]string{"Range": "bytes=10-"}).Want(t, 206).Body; string(body) != "numbers" {
		t.Errorf("ranged body = %q", body)
	}

	t.Run("bad tokens", func(t *testing.T) {
		tampered := link
		tampered.URL = link.URL[:len(link.URL)-2] + "xx"
		if e := download(srv, tampered, nil).Expect(t, 401, "unauthorized"); e.Details["reason"] != "invalid_token" {
			t.Errorf("tampered: details %v", e.Details)
		}
		// An access token is not a download token.
		asAccess := payload.DownloadLink{URL: "/api/v1/downloads/" + l.u.Access}
		download(srv, asAccess, nil).Expect(t, 401, "unauthorized")
	})

	t.Run("only for the caller's library", func(t *testing.T) {
		bob := newLib(t, srv, "bob-links@example.com")
		bob.do("POST", "/files/"+fid+"/versions/"+vid+"/download-link", nil).Expect(t, 404, "not_found")
	})

	t.Run("readers, until removed", func(t *testing.T) {
		reader := newLib(t, srv, "reader-links@example.com")
		if err := srv.DB.Exec(`INSERT INTO library_members (library_id, user_id, role) VALUES (?, ?, 'reader')`,
			l.u.LibraryID, reader.u.ID).Error; err != nil {
			t.Fatal(err)
		}
		asReader := &lib{t: t, srv: srv, u: l.u, device: reader.device}
		asReader.u.Access = reader.u.Access
		rlink := asReader.downloadLink(fid, vid)
		download(srv, rlink, nil).Want(t, 200)

		if err := srv.DB.Exec(`DELETE FROM library_members WHERE library_id = ? AND user_id = ?`, l.u.LibraryID, reader.u.ID).Error; err != nil {
			t.Fatal(err)
		}
		download(srv, rlink, nil).Expect(t, 404, "not_found")
	})
}

func TestExpiredDownloadLink(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t, func(d *router.Deps) { d.DownloadLinkTTL = -time.Minute })
	l := newLib(t, srv, "expired@example.com")
	f := l.createFile(l.u.RootID, "old.txt", "old")
	link := l.downloadLink(f.File.ID.String(), f.File.Heads[0].ID.String())
	if e := download(srv, link, nil).Expect(t, 401, "unauthorized"); e.Details["reason"] != "token_expired" {
		t.Errorf("details = %v", e.Details)
	}
}

// Behind a trusted proxy each client gets its own login rate limit; an
// untrusted peer can't escape its limit by claiming other addresses.
func TestRateLimitBehindProxy(t *testing.T) {
	t.Parallel()
	attempt := func(srv *testutil.Server, client string) int {
		return srv.API.Do(testutil.Request{Method: "POST", Path: "/auth/login",
			Body:    map[string]string{"email": "nobody@example.com", "password": "wrong"},
			Headers: map[string]string{"X-Forwarded-For": client}}).Status
	}
	limits := func(d *router.Deps) { d.AuthRateLimitBurst, d.AuthRateLimitPerMinute = 2, 1 }

	trusted, err := middleware.ParseTrustedProxies([]string{"127.0.0.1", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	proxied := testutil.NewServer(t, limits, func(d *router.Deps) { d.TrustedProxies = trusted })
	attempt(proxied, "198.51.100.1")
	attempt(proxied, "198.51.100.1")
	if got := attempt(proxied, "198.51.100.1"); got != 429 {
		t.Errorf("third attempt from one client: %d, want 429", got)
	}
	if got := attempt(proxied, "198.51.100.2"); got == 429 {
		t.Error("another client behind the proxy was limited too")
	}

	direct := testutil.NewServer(t, limits)
	attempt(direct, "198.51.100.1")
	attempt(direct, "198.51.100.2")
	if got := attempt(direct, "198.51.100.3"); got != 429 {
		t.Errorf("untrusted peer escaped the limit via X-Forwarded-For: %d", got)
	}
}
