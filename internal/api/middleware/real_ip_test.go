package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestClientIP(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"10.0.0.2", "172.20.0.0/16", " "})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"direct client", "203.0.113.7:5000", nil, "203.0.113.7"},
		{"direct client can't claim another address", "203.0.113.7:5000", []string{"198.51.100.1"}, "203.0.113.7"},
		{"through a trusted proxy", "10.0.0.2:4000", []string{"198.51.100.1"}, "198.51.100.1"},
		{"client-written entries left of the proxy's are ignored", "10.0.0.2:4000", []string{"1.2.3.4, 198.51.100.1"}, "198.51.100.1"},
		{"several trusted hops", "10.0.0.2:4000", []string{"198.51.100.1, 172.20.5.5"}, "198.51.100.1"},
		{"split across headers", "10.0.0.2:4000", []string{"1.2.3.4", "198.51.100.1"}, "198.51.100.1"},
		{"only trusted hops", "10.0.0.2:4000", []string{"172.20.1.1"}, "172.20.1.1"},
		{"trusted proxy without the header", "10.0.0.2:4000", nil, "10.0.0.2"},
		{"garbage stops the walk", "10.0.0.2:4000", []string{"198.51.100.1, not-an-ip"}, "10.0.0.2"},
		{"port in an entry", "10.0.0.2:4000", []string{"198.51.100.1:1234"}, "198.51.100.1"},
		{"IPv6", "[2001:db8::5]:4000", []string{"198.51.100.1"}, "2001:db8::5"},
		{"IPv4-mapped peer", "[::ffff:10.0.0.2]:4000", []string{"198.51.100.1"}, "198.51.100.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			var got string
			RealIP(trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = ClientIP(r) })).
				ServeHTTP(httptest.NewRecorder(), r)
			if got != tc.want {
				t.Errorf("ClientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNoTrustedProxies(t *testing.T) {
	var none *TrustedProxies // TRUSTED_PROXIES unset
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.2:4000"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	if got := clientAddr(r, none); got != "10.0.0.2" {
		t.Errorf("clientAddr = %q, want the peer", got)
	}
}

func TestTrustedProxyHostnames(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"localhost"})
	if err != nil {
		t.Fatal(err)
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	if trusted.Trusts(loopback) {
		t.Fatal("trusted before resolving")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	trusted.Resolve(ctx, time.Hour)
	if !trusted.Trusts(loopback) {
		t.Error("localhost's address isn't trusted after resolving")
	}
	if trusted.Trusts(netip.MustParseAddr("203.0.113.7")) {
		t.Error("an unrelated address is trusted")
	}
}

func TestParseTrustedProxiesRejects(t *testing.T) {
	for _, bad := range []string{"10.0.0.0/33", "not a host", "-bad.example", "10.0.0.1:80"} {
		if _, err := ParseTrustedProxies([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestLoggedPathRedactsDownloadTokens(t *testing.T) {
	if got := loggedPath("/api/v1/downloads/eyJhbGciOi.secret.sig"); got != "/api/v1/downloads/[redacted]" {
		t.Errorf("loggedPath = %q", got)
	}
	if got := loggedPath("/api/v1/libraries"); got != "/api/v1/libraries" {
		t.Errorf("loggedPath = %q", got)
	}
}
