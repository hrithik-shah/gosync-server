// Package pushtest is a fake APNs server for tests.
package pushtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"gosync/internal/push"
)

const (
	KeyID  = "TESTKEY123"
	TeamID = "TESTTEAM12"
	Topic  = "dev.gosync.test"
)

// Push is one push the fake accepted.
type Push struct {
	Token    string
	Proto    string // must be HTTP/2.0
	Topic    string
	PushType string
	Priority string
	Body     map[string]any
	Issuer   string // the provider token's iss
}

// Server answers like APNs: it checks the provider token against its key
// and records each push.
type Server struct {
	*httptest.Server
	KeyPEM []byte

	key *ecdsa.PrivateKey

	mu     sync.Mutex
	pushes []Push
	// respond, when set, answers a token with a status and reason instead
	// of 200.
	respond func(token string) (int, string)
}

// New starts a fake APNs server over HTTP/2 with TLS, closed when t ends.
func New(t testing.TB) *Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{key: key, KeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// Config is a provider for this server: both environments point at it.
func (s *Server) Config() push.Config {
	return push.Config{
		KeyPEM: s.KeyPEM, KeyID: KeyID, TeamID: TeamID, Topic: Topic,
		ProductionURL: s.URL, SandboxURL: s.URL, HTTPClient: s.Client(),
	}
}

// Client is a push client for this server.
func (s *Server) NewClient(t testing.TB) *push.Client {
	t.Helper()
	c, err := push.New(s.Config())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Respond makes the server answer with f's status and reason; a status of
// 200 accepts the push.
func (s *Server) Respond(f func(token string) (status int, reason string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.respond = f
}

// Pushes returns the pushes accepted so far.
func (s *Server) Pushes() []Push {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Push(nil), s.pushes...)
}

// Reset forgets the pushes accepted so far.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushes = nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, reason string) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"reason": reason})
	}
	token, ok := strings.CutPrefix(r.URL.Path, "/3/device/")
	if r.Method != http.MethodPost || !ok {
		fail(http.StatusNotFound, "BadPath")
		return
	}
	bearer, ok := strings.CutPrefix(r.Header.Get("authorization"), "bearer ")
	if !ok {
		fail(http.StatusForbidden, "MissingProviderToken")
		return
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(bearer, claims, func(t *jwt.Token) (any, error) {
		return &s.key.PublicKey, nil
	}, jwt.WithValidMethods([]string{"ES256"}))
	if err != nil || parsed.Header["kid"] != KeyID {
		fail(http.StatusForbidden, "InvalidProviderToken")
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(http.StatusBadRequest, "PayloadEmpty")
		return
	}

	s.mu.Lock()
	respond := s.respond
	s.mu.Unlock()
	if respond != nil {
		if status, reason := respond(token); status != http.StatusOK {
			fail(status, reason)
			return
		}
	}
	iss, _ := claims["iss"].(string)
	s.mu.Lock()
	s.pushes = append(s.pushes, Push{
		Token: token, Proto: r.Proto, Topic: r.Header.Get("apns-topic"), PushType: r.Header.Get("apns-push-type"),
		Priority: r.Header.Get("apns-priority"), Body: body, Issuer: iss,
	})
	s.mu.Unlock()
	w.Header().Set("apns-id", "00000000-0000-0000-0000-000000000000")
	w.WriteHeader(http.StatusOK)
}
