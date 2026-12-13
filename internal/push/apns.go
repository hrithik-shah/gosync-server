// Package push sends the Apple Push Notification service (APNs) pushes
// that tell an iPhone its library changed (PROTOCOL.md §15). A push
// carries no content: the device syncs when it arrives.
package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// APNs servers.
const (
	ProductionURL = "https://api.push.apple.com"
	SandboxURL    = "https://api.sandbox.push.apple.com"
)

// Token kinds, by what the push wakes.
const (
	// KindFileProvider is a PushKit File Provider token: the system wakes
	// the File Provider extension, which syncs, without opening the app.
	KindFileProvider = "fileprovider"
	// KindApp is a remote-notification token: a silent push to the app.
	KindApp = "app"
)

// Environments: a token works only with the APNs servers of the
// environment it was issued for. Development builds get sandbox tokens.
const (
	EnvSandbox    = "sandbox"
	EnvProduction = "production"
)

// WorkingSet is the File Provider container a push signals: the set of
// items the system keeps current.
const WorkingSet = "NSFileProviderWorkingSetContainerItemIdentifier"

// bearerLifetime is how long one provider token is used. APNs rejects
// tokens older than an hour, and refreshing more often than every 20
// minutes.
const bearerLifetime = 40 * time.Minute

// Config is an APNs provider: a token-signing key (.p8) from the Apple
// developer account, and the app it pushes to.
type Config struct {
	KeyPEM []byte // the .p8 file's contents
	KeyID  string
	TeamID string
	Topic  string // the iOS app's bundle ID

	// Server overrides, for tests. Empty means Apple's.
	ProductionURL string
	SandboxURL    string
	HTTPClient    *http.Client
}

// Notification tells one device that a library's head_seq advanced.
type Notification struct {
	Kind        string
	Token       string
	Environment string
	LibraryID   uuid.UUID
	HeadSeq     int64
}

// Error is APNs refusing a push.
type Error struct {
	Status     int
	Reason     string // from the response body, e.g. "BadDeviceToken"
	RetryAfter time.Duration
}

func (e *Error) Error() string { return fmt.Sprintf("apns: %d %s", e.Status, e.Reason) }

// TokenGone reports that the device token will never work again for this
// app: the app was removed, or the token is wrong or for another app.
func (e *Error) TokenGone() bool {
	switch {
	case e.Status == http.StatusGone:
		return true
	case e.Status == http.StatusBadRequest:
		return e.Reason == "BadDeviceToken" || e.Reason == "DeviceTokenNotForTopic"
	}
	return false
}

// Retryable reports a failure that may pass later: too many requests, a
// server error, or a stale provider token (Send makes a new one).
func (e *Error) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500 ||
		(e.Status == http.StatusForbidden && e.Reason == "ExpiredProviderToken")
}

// Client sends pushes over HTTP/2 with token-based authentication.
type Client struct {
	cfg  Config
	key  *ecdsa.PrivateKey
	http *http.Client
	now  func() time.Time

	mu       sync.Mutex
	bearer   string
	issuedAt time.Time
}

// New checks cfg and parses its key.
func New(cfg Config) (*Client, error) {
	if cfg.KeyID == "" || cfg.TeamID == "" || cfg.Topic == "" {
		return nil, errors.New("apns: key ID, team ID and topic are required")
	}
	key, err := ParseKey(cfg.KeyPEM)
	if err != nil {
		return nil, err
	}
	if cfg.ProductionURL == "" {
		cfg.ProductionURL = ProductionURL
	}
	if cfg.SandboxURL == "" {
		cfg.SandboxURL = SandboxURL
	}
	hc := cfg.HTTPClient
	if hc == nil {
		// Go speaks HTTP/2 to https servers by itself, as APNs requires.
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{cfg: cfg, key: key, http: hc, now: time.Now}, nil
}

// ParseKey reads an APNs signing key: a PEM "PRIVATE KEY" (PKCS #8)
// holding a P-256 ECDSA key, as Apple's .p8 files do.
func ParseKey(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("apns: key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("apns: key: %w", err)
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok || ec.Curve.Params().Name != "P-256" {
		return nil, errors.New("apns: key is not a P-256 ECDSA key")
	}
	return ec, nil
}

// Send delivers one push. It returns an *Error when APNs refuses it.
func (c *Client) Send(ctx context.Context, n Notification) error {
	base := c.cfg.ProductionURL
	if n.Environment == EnvSandbox {
		base = c.cfg.SandboxURL
	}
	topic, pushType, priority, body, err := c.message(n)
	if err != nil {
		return err
	}
	bearer, err := c.bearerToken(false)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/3/device/"+n.Token, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("authorization", "bearer "+bearer)
	req.Header.Set("apns-topic", topic)
	req.Header.Set("apns-push-type", pushType)
	req.Header.Set("apns-priority", priority)
	// A device that's off for a while gets the push when it's back, within
	// an hour; after that it will sync on its own schedule anyway.
	req.Header.Set("apns-expiration", strconv.FormatInt(c.now().Add(time.Hour).Unix(), 10))
	req.Header.Set("content-type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	var out struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out)
	e := &Error{Status: resp.StatusCode, Reason: out.Reason}
	if s, err := strconv.Atoi(resp.Header.Get("retry-after")); err == nil {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	if e.Status == http.StatusForbidden && (e.Reason == "ExpiredProviderToken" || e.Reason == "InvalidProviderToken") {
		_, _ = c.bearerToken(true)
	}
	return e
}

// message builds a push for n's kind.
func (c *Client) message(n Notification) (topic, pushType, priority string, body []byte, err error) {
	switch n.Kind {
	case KindFileProvider:
		// The system signals the domain's working set, and the extension
		// fetches the changes. The domain is the library.
		body, err = json.Marshal(map[string]string{
			"container-identifier": WorkingSet,
			"domain":               n.LibraryID.String(),
		})
		return c.cfg.Topic + ".pushkit.fileprovider", "fileprovider", "10", body, err
	case KindApp:
		body, err = json.Marshal(map[string]any{
			"aps":        map[string]int{"content-available": 1},
			"library_id": n.LibraryID.String(),
			"head_seq":   n.HeadSeq,
		})
		// Background pushes must be priority 5.
		return c.cfg.Topic, "background", "5", body, err
	}
	return "", "", "", nil, fmt.Errorf("apns: unknown token kind %q", n.Kind)
}

// bearerToken returns the provider token, making a new one when the
// current one is old, or when force is set.
func (c *Client) bearerToken(force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !force && c.bearer != "" && now.Sub(c.issuedAt) < bearerLifetime {
		return c.bearer, nil
	}
	t := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": c.cfg.TeamID, "iat": now.Unix()})
	t.Header["kid"] = c.cfg.KeyID
	s, err := t.SignedString(c.key)
	if err != nil {
		return "", fmt.Errorf("apns: signing provider token: %w", err)
	}
	c.bearer, c.issuedAt = s, now
	return s, nil
}

// ValidToken reports whether s looks like an APNs device token: hex, at
// most 200 bytes.
func ValidToken(s string) bool {
	if len(s) < 16 || len(s) > 400 || len(s)%2 != 0 {
		return false
	}
	return strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}
