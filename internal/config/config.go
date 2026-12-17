// Package config loads the server's configuration from the environment
// (and an optional .env file, which never overrides real variables).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"gosync/internal/utils/timeutil"
)

type Config struct {
	port        string
	environment string
	logLevel    string
	logFormat   string

	accessTokenTimeout  time.Duration
	refreshTokenTimeout time.Duration
	jwtSecret           string

	eventRetentionCount int64
	eventRetentionAge   time.Duration
	eventPruneInterval  time.Duration

	storageBackend    string // local or s3
	storageDir        string
	s3Endpoint        string // URL; the scheme picks TLS
	s3Region          string
	s3Bucket          string
	s3ReadOnlyBuckets string
	s3AccessKeyID     string
	s3SecretAccessKey string
	s3Prefix          string

	maxFileSize  int64
	libraryQuota int64 // 0 = unlimited
	userQuota    int64 // default per-user quota (PROTOCOL.md §18.3); 0 = unlimited

	openRegistration bool          // anyone may sign up; otherwise only by invitation (§18.4)
	invitationTTL    time.Duration // how long an invitation link works

	// Email (PROTOCOL.md §18.5): sign-up links, confirming addresses and
	// sign-in codes. Off unless SMTP_HOST or MAIL_DIR is set.
	smtpHost         string
	smtpPort         int
	smtpUsername     string
	smtpPassword     string
	smtpFrom         string // an address, with an optional name: gosync <noreply@example.com>
	smtpTLS          string // starttls, tls or none
	mailDir          string // write emails here instead of sending them (development, tests)
	publicURL        string // the web UI's address, for links in emails
	requireTwoFactor bool   // every sign-in needs an emailed code
	blobGCGrace      time.Duration
	blobGCInterval   time.Duration

	minVersionInterval    time.Duration // 0 = no limit
	maxSquashWindow       time.Duration
	contentVerifyInterval time.Duration
	contentVerifyRate     int64 // bytes per second; 0 = unlimited

	cookieSecure    bool
	downloadLinkTTL time.Duration
	trustedProxies  []string // IPs, CIDR ranges or hostnames

	apnsKey          string // PEM; from APNS_KEY, or read from APNS_KEY_FILE
	apnsKeyID        string
	apnsTeamID       string
	apnsTopic        string
	pushInterval     time.Duration
	pushPollInterval time.Duration

	// The indexer (cmd/indexer), which reads files' text for search
	// (PROTOCOL.md §20.3).
	indexWorkers       int
	indexPollInterval  time.Duration
	indexSweepInterval time.Duration
	indexMaxFileSize   int64 // largest PDF or document read
	indexMaxText       int64 // most text kept of one file
	indexTimeout       time.Duration
	indexPDFToText     string // the pdftotext command; "" reads no PDFs

	postgresHost     string
	postgresPort     string
	postgresUser     string
	postgresPassword string
	postgresDb       string
	postgresSslmode  string
}

func (c Config) Port() string        { return c.port }
func (c Config) Environment() string { return c.environment }
func (c Config) LogLevel() string    { return c.logLevel }
func (c Config) LogFormat() string   { return c.logFormat }

func (c Config) AccessTokenTimeout() time.Duration  { return c.accessTokenTimeout }
func (c Config) RefreshTokenTimeout() time.Duration { return c.refreshTokenTimeout }
func (c Config) JWTSecret() string                  { return c.jwtSecret }

// Events are pruned only when they are both beyond the newest
// EventRetentionCount and older than EventRetentionAge (PROTOCOL.md §3.4).
func (c Config) EventRetentionCount() int64        { return c.eventRetentionCount }
func (c Config) EventRetentionAge() time.Duration  { return c.eventRetentionAge }
func (c Config) EventPruneInterval() time.Duration { return c.eventPruneInterval }

func (c Config) StorageBackend() string { return c.storageBackend }
func (c Config) StorageDir() string     { return c.storageDir }
func (c Config) S3Endpoint() string     { return c.s3Endpoint }
func (c Config) S3Region() string       { return c.s3Region }
func (c Config) S3Bucket() string       { return c.s3Bucket }

// S3Buckets lists the buckets new content is spread over (S3_BUCKET, a
// comma-separated list), and S3ReadOnlyBuckets those still read from but
// no longer written to.
func (c Config) S3Buckets() []string         { return splitList(c.s3Bucket) }
func (c Config) S3ReadOnlyBuckets() []string { return splitList(c.s3ReadOnlyBuckets) }

func splitList(v string) []string {
	var out []string
	for _, e := range strings.Split(v, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}
func (c Config) S3AccessKeyID() string     { return c.s3AccessKeyID }
func (c Config) S3SecretAccessKey() string { return c.s3SecretAccessKey }
func (c Config) S3Prefix() string          { return c.s3Prefix }

func (c Config) MaxFileSize() int64  { return c.maxFileSize }
func (c Config) LibraryQuota() int64 { return c.libraryQuota }
func (c Config) UserQuota() int64    { return c.userQuota }

// OpenRegistration lets anyone who can reach the server sign up. Off, the
// default, accounts come only from admins: invitations or creating them.
func (c Config) OpenRegistration() bool { return c.openRegistration }

// EmailEnabled reports whether the server sends email (SMTP_HOST), or
// writes it to MAIL_DIR. Off, there are no sign-up links, addresses aren't
// confirmed and sign-in codes can't be used (PROTOCOL.md §18.5).
func (c Config) EmailEnabled() bool     { return c.smtpHost != "" || c.mailDir != "" }
func (c Config) SMTPHost() string       { return c.smtpHost }
func (c Config) SMTPPort() int          { return c.smtpPort }
func (c Config) SMTPUsername() string   { return c.smtpUsername }
func (c Config) SMTPPassword() string   { return c.smtpPassword }
func (c Config) SMTPFrom() string       { return c.smtpFrom }
func (c Config) SMTPTLS() string        { return c.smtpTLS }
func (c Config) MailDir() string        { return c.mailDir }
func (c Config) PublicURL() string      { return strings.TrimRight(c.publicURL, "/") }
func (c Config) RequireTwoFactor() bool { return c.requireTwoFactor }

func (c Config) InvitationTTL() time.Duration  { return c.invitationTTL }
func (c Config) BlobGCGrace() time.Duration    { return c.blobGCGrace }
func (c Config) BlobGCInterval() time.Duration { return c.blobGCInterval }

func (c Config) MinVersionInterval() time.Duration    { return c.minVersionInterval }
func (c Config) MaxSquashWindow() time.Duration       { return c.maxSquashWindow }
func (c Config) ContentVerifyInterval() time.Duration { return c.contentVerifyInterval }
func (c Config) ContentVerifyRate() int64             { return c.contentVerifyRate }

// CookieSecure sets the Secure flag on the browser session cookie. Only
// turn it off to serve browsers over plain HTTP other than localhost.
func (c Config) CookieSecure() bool             { return c.cookieSecure }
func (c Config) DownloadLinkTTL() time.Duration { return c.downloadLinkTTL }
func (c Config) TrustedProxies() []string       { return c.trustedProxies }

// PushEnabled reports whether APNs is configured (APNS_KEY or
// APNS_KEY_FILE). Without it, tokens are stored and no push is sent.
func (c Config) PushEnabled() bool               { return c.apnsKey != "" }
func (c Config) APNSKey() []byte                 { return []byte(c.apnsKey) }
func (c Config) APNSKeyID() string               { return c.apnsKeyID }
func (c Config) APNSTeamID() string              { return c.apnsTeamID }
func (c Config) APNSTopic() string               { return c.apnsTopic }
func (c Config) PushInterval() time.Duration     { return c.pushInterval }
func (c Config) PushPollInterval() time.Duration { return c.pushPollInterval }

func (c Config) IndexWorkers() int                 { return c.indexWorkers }
func (c Config) IndexPollInterval() time.Duration  { return c.indexPollInterval }
func (c Config) IndexSweepInterval() time.Duration { return c.indexSweepInterval }
func (c Config) IndexMaxFileSize() int64           { return c.indexMaxFileSize }
func (c Config) IndexMaxText() int64               { return c.indexMaxText }
func (c Config) IndexTimeout() time.Duration       { return c.indexTimeout }

// IndexPDFToText is the command that reads PDFs' text, or "" for none.
func (c Config) IndexPDFToText() string { return c.indexPDFToText }

func (c Config) PostgresHost() string     { return c.postgresHost }
func (c Config) PostgresPort() string     { return c.postgresPort }
func (c Config) PostgresUser() string     { return c.postgresUser }
func (c Config) PostgresPassword() string { return c.postgresPassword }
func (c Config) PostgresDb() string       { return c.postgresDb }
func (c Config) PostgresSslmode() string  { return c.postgresSslmode }

// DatabaseURL returns a postgres:// connection URL, with the user and
// password escaped so special characters in them are safe.
func (c Config) DatabaseURL() string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.postgresUser, c.postgresPassword),
		Host:     c.postgresHost + ":" + c.postgresPort,
		Path:     "/" + c.postgresDb,
		RawQuery: url.Values{"sslmode": {c.postgresSslmode}}.Encode(),
	}
	return u.String()
}

var globalCfg Config

// Load reads the configuration into the global Config returned by Get.
// It doesn't validate it: the migrate and gen commands need only the
// database settings. The server calls ValidateForServer.
func Load() error {
	cfg := Defaults

	_ = godotenv.Load() // optional .env; real environment variables win

	str := func(key string, dst *string) {
		if v := os.Getenv(key); v != "" {
			*dst = v
		}
	}
	dur := func(key string, dst *time.Duration) error {
		v := os.Getenv(key)
		if v == "" {
			return nil
		}
		d, err := timeutil.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		*dst = d
		return nil
	}

	str("APP_PORT", &cfg.port)
	str("APP_ENV", &cfg.environment)
	str("LOG_LEVEL", &cfg.logLevel)
	str("LOG_FORMAT", &cfg.logFormat)

	if err := dur("ACCESS_TOKEN_TIMEOUT", &cfg.accessTokenTimeout); err != nil {
		return err
	}
	if err := dur("REFRESH_TOKEN_TIMEOUT", &cfg.refreshTokenTimeout); err != nil {
		return err
	}
	str("JWT_SECRET", &cfg.jwtSecret)

	if v := os.Getenv("EVENT_RETENTION_COUNT"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("EVENT_RETENTION_COUNT: %w", err)
		}
		cfg.eventRetentionCount = n
	}
	if err := dur("EVENT_RETENTION_AGE", &cfg.eventRetentionAge); err != nil {
		return err
	}
	if err := dur("EVENT_PRUNE_INTERVAL", &cfg.eventPruneInterval); err != nil {
		return err
	}

	size := func(key string, dst *int64) error {
		v := os.Getenv(key)
		if v == "" {
			return nil
		}
		n, err := ParseSize(v)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		*dst = n
		return nil
	}
	str("STORAGE_BACKEND", &cfg.storageBackend)
	str("STORAGE_DIR", &cfg.storageDir)
	str("S3_ENDPOINT", &cfg.s3Endpoint)
	str("S3_REGION", &cfg.s3Region)
	str("S3_BUCKET", &cfg.s3Bucket)
	str("S3_READONLY_BUCKETS", &cfg.s3ReadOnlyBuckets)
	str("S3_ACCESS_KEY_ID", &cfg.s3AccessKeyID)
	str("S3_SECRET_ACCESS_KEY", &cfg.s3SecretAccessKey)
	str("S3_PREFIX", &cfg.s3Prefix)
	if err := size("MAX_FILE_SIZE", &cfg.maxFileSize); err != nil {
		return err
	}
	if err := size("LIBRARY_QUOTA", &cfg.libraryQuota); err != nil {
		return err
	}
	if err := size("USER_QUOTA", &cfg.userQuota); err != nil {
		return err
	}
	if err := dur("BLOB_GC_GRACE", &cfg.blobGCGrace); err != nil {
		return err
	}
	if err := dur("BLOB_GC_INTERVAL", &cfg.blobGCInterval); err != nil {
		return err
	}
	if err := dur("MIN_VERSION_INTERVAL", &cfg.minVersionInterval); err != nil {
		return err
	}
	if err := dur("MAX_SQUASH_WINDOW", &cfg.maxSquashWindow); err != nil {
		return err
	}
	if err := dur("CONTENT_VERIFY_INTERVAL", &cfg.contentVerifyInterval); err != nil {
		return err
	}
	if err := size("CONTENT_VERIFY_RATE", &cfg.contentVerifyRate); err != nil {
		return err
	}

	if v := os.Getenv("OPEN_REGISTRATION"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("OPEN_REGISTRATION must be true or false, got %q", v)
		}
		cfg.openRegistration = b
	}
	if err := dur("INVITATION_TTL", &cfg.invitationTTL); err != nil {
		return err
	}

	str("SMTP_HOST", &cfg.smtpHost)
	if v := os.Getenv("SMTP_PORT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("SMTP_PORT: %w", err)
		}
		cfg.smtpPort = n
	}
	str("SMTP_USERNAME", &cfg.smtpUsername)
	str("SMTP_PASSWORD", &cfg.smtpPassword)
	str("SMTP_FROM", &cfg.smtpFrom)
	str("SMTP_TLS", &cfg.smtpTLS)
	cfg.smtpTLS = strings.ToLower(cfg.smtpTLS)
	str("MAIL_DIR", &cfg.mailDir)
	str("PUBLIC_URL", &cfg.publicURL)
	if v := os.Getenv("REQUIRE_TWO_FACTOR"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("REQUIRE_TWO_FACTOR must be true or false, got %q", v)
		}
		cfg.requireTwoFactor = b
	}

	if v := os.Getenv("COOKIE_SECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("COOKIE_SECURE must be true or false, got %q", v)
		}
		cfg.cookieSecure = b
	}
	if err := dur("DOWNLOAD_LINK_TTL", &cfg.downloadLinkTTL); err != nil {
		return err
	}
	if v := os.Getenv("TRUSTED_PROXIES"); v != "" {
		cfg.trustedProxies = nil
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				cfg.trustedProxies = append(cfg.trustedProxies, e)
			}
		}
	}

	// The key's PEM may come with its line breaks written as \n, so it
	// fits on one line of an env file.
	if v := os.Getenv("APNS_KEY"); v != "" {
		cfg.apnsKey = strings.ReplaceAll(v, `\n`, "\n")
	} else if path := os.Getenv("APNS_KEY_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("APNS_KEY_FILE: %w", err)
		}
		cfg.apnsKey = string(b)
	}
	str("APNS_KEY_ID", &cfg.apnsKeyID)
	str("APNS_TEAM_ID", &cfg.apnsTeamID)
	str("APNS_TOPIC", &cfg.apnsTopic)
	if err := dur("PUSH_INTERVAL", &cfg.pushInterval); err != nil {
		return err
	}
	if err := dur("PUSH_POLL_INTERVAL", &cfg.pushPollInterval); err != nil {
		return err
	}

	if v := os.Getenv("INDEX_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("INDEX_WORKERS: %w", err)
		}
		cfg.indexWorkers = n
	}
	if err := dur("INDEX_POLL_INTERVAL", &cfg.indexPollInterval); err != nil {
		return err
	}
	if err := dur("INDEX_SWEEP_INTERVAL", &cfg.indexSweepInterval); err != nil {
		return err
	}
	if err := size("INDEX_MAX_FILE_SIZE", &cfg.indexMaxFileSize); err != nil {
		return err
	}
	if err := size("INDEX_MAX_TEXT", &cfg.indexMaxText); err != nil {
		return err
	}
	if err := dur("INDEX_TIMEOUT", &cfg.indexTimeout); err != nil {
		return err
	}
	if v, ok := os.LookupEnv("INDEX_PDFTOTEXT"); ok {
		cfg.indexPDFToText = strings.TrimSpace(v)
		if strings.EqualFold(cfg.indexPDFToText, "none") {
			cfg.indexPDFToText = ""
		}
	}

	str("POSTGRES_HOST", &cfg.postgresHost)
	str("POSTGRES_PORT", &cfg.postgresPort)
	str("POSTGRES_USER", &cfg.postgresUser)
	str("POSTGRES_PASSWORD", &cfg.postgresPassword)
	str("POSTGRES_DB", &cfg.postgresDb)
	str("POSTGRES_SSLMODE", &cfg.postgresSslmode)

	globalCfg = cfg
	return nil
}

func Get() Config {
	return globalCfg
}

// ValidateForServer rejects configurations the API server must not run
// with.
func (c Config) ValidateForServer() error {
	// An empty HMAC key makes access tokens forgeable by anyone.
	if c.jwtSecret == "" {
		return errors.New("JWT_SECRET must be set")
	}
	if len(c.jwtSecret) < MinJWTSecretBytes {
		slog.Warn("JWT_SECRET is shorter than recommended; use at least 32 random bytes",
			"length", len(c.jwtSecret))
	}
	if c.accessTokenTimeout <= 0 || c.refreshTokenTimeout <= 0 {
		return errors.New("ACCESS_TOKEN_TIMEOUT and REFRESH_TOKEN_TIMEOUT must be positive")
	}
	if c.refreshTokenTimeout <= c.accessTokenTimeout {
		return errors.New("REFRESH_TOKEN_TIMEOUT must be longer than ACCESS_TOKEN_TIMEOUT")
	}
	if _, err := ParseLogLevel(c.logLevel); err != nil {
		return err
	}
	if f := strings.ToLower(c.logFormat); f != "text" && f != "json" {
		return fmt.Errorf("LOG_FORMAT must be text or json, got %q", c.logFormat)
	}
	if c.eventRetentionCount < 1 || c.eventRetentionAge <= 0 || c.eventPruneInterval <= 0 {
		return errors.New("EVENT_RETENTION_COUNT, EVENT_RETENTION_AGE and EVENT_PRUNE_INTERVAL must be positive")
	}
	if err := c.validateStorage(); err != nil {
		return err
	}
	if c.maxFileSize <= 0 || c.libraryQuota < 0 || c.userQuota < 0 {
		return errors.New("MAX_FILE_SIZE must be positive, and LIBRARY_QUOTA and USER_QUOTA must not be negative")
	}
	if c.blobGCGrace <= 0 || c.blobGCInterval <= 0 {
		return errors.New("BLOB_GC_GRACE and BLOB_GC_INTERVAL must be positive")
	}
	if c.minVersionInterval < 0 || c.maxSquashWindow <= 0 {
		return errors.New("MIN_VERSION_INTERVAL must not be negative and MAX_SQUASH_WINDOW must be positive")
	}
	if c.contentVerifyInterval <= 0 || c.contentVerifyRate < 0 {
		return errors.New("CONTENT_VERIFY_INTERVAL must be positive and CONTENT_VERIFY_RATE must not be negative")
	}
	if c.invitationTTL < time.Hour || c.invitationTTL > 90*24*time.Hour {
		return errors.New("INVITATION_TTL must be between 1h and 2160h (90 days)")
	}
	if err := c.ValidateEmail(); err != nil {
		return err
	}
	if c.downloadLinkTTL <= 0 || c.downloadLinkTTL > 24*time.Hour {
		return errors.New("DOWNLOAD_LINK_TTL must be positive and at most 24h")
	}
	if c.apnsKey != "" && (c.apnsKeyID == "" || c.apnsTeamID == "" || c.apnsTopic == "") {
		return errors.New("APNS_KEY_ID, APNS_TEAM_ID and APNS_TOPIC must be set with APNS_KEY or APNS_KEY_FILE")
	}
	if c.apnsKey == "" && (c.apnsKeyID != "" || c.apnsTeamID != "" || c.apnsTopic != "") {
		return errors.New("APNS_KEY or APNS_KEY_FILE must be set with APNS_KEY_ID, APNS_TEAM_ID and APNS_TOPIC")
	}
	if c.pushInterval <= 0 || c.pushPollInterval <= 0 {
		return errors.New("PUSH_INTERVAL and PUSH_POLL_INTERVAL must be positive")
	}
	return nil
}

// ValidateForIndexer rejects configurations the indexer must not run
// with: it needs the database, content storage and its own settings.
func (c Config) ValidateForIndexer() error {
	if _, err := ParseLogLevel(c.logLevel); err != nil {
		return err
	}
	if f := strings.ToLower(c.logFormat); f != "text" && f != "json" {
		return fmt.Errorf("LOG_FORMAT must be text or json, got %q", c.logFormat)
	}
	if err := c.validateStorage(); err != nil {
		return err
	}
	if c.indexWorkers < 1 || c.indexWorkers > 64 {
		return errors.New("INDEX_WORKERS must be between 1 and 64")
	}
	if c.indexPollInterval <= 0 || c.indexSweepInterval <= 0 || c.indexTimeout <= 0 {
		return errors.New("INDEX_POLL_INTERVAL, INDEX_SWEEP_INTERVAL and INDEX_TIMEOUT must be positive")
	}
	if c.indexMaxFileSize <= 0 {
		return errors.New("INDEX_MAX_FILE_SIZE must be positive")
	}
	// A tsvector holds at most 1 MB; the indexer shortens text that makes
	// a longer one, but past a few MB that's only work.
	if c.indexMaxText < 1<<10 || c.indexMaxText > MaxIndexText {
		return fmt.Errorf("INDEX_MAX_TEXT must be between 1KiB and %dMiB", MaxIndexText>>20)
	}
	return nil
}

// validateStorage checks the content storage settings.
func (c Config) validateStorage() error {
	switch c.storageBackend {
	case "local":
		if c.storageDir == "" {
			return errors.New("STORAGE_DIR must be set when STORAGE_BACKEND=local")
		}
	case "s3":
		if c.s3Endpoint == "" || c.s3Bucket == "" || c.s3AccessKeyID == "" || c.s3SecretAccessKey == "" {
			return errors.New("S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY must be set when STORAGE_BACKEND=s3")
		}
		if u, err := url.Parse(c.s3Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("S3_ENDPOINT must be an http:// or https:// URL, got %q", c.s3Endpoint)
		}
		seen := map[string]bool{}
		for _, b := range append(c.S3Buckets(), c.S3ReadOnlyBuckets()...) {
			if !bucketName.MatchString(b) {
				return fmt.Errorf("S3_BUCKET and S3_READONLY_BUCKETS: %q isn't a valid bucket name", b)
			}
			if seen[b] {
				return fmt.Errorf("S3_BUCKET and S3_READONLY_BUCKETS: bucket %q is listed twice", b)
			}
			seen[b] = true
		}
	default:
		return fmt.Errorf("STORAGE_BACKEND must be local or s3, got %q", c.storageBackend)
	}
	return nil
}

// ValidateEmail checks the email settings (SMTP_*, MAIL_DIR, PUBLIC_URL,
// REQUIRE_TWO_FACTOR).
func (c Config) ValidateEmail() error {
	if c.smtpHost != "" && c.mailDir != "" {
		return errors.New("set SMTP_HOST or MAIL_DIR, not both")
	}
	if !c.EmailEnabled() {
		if c.requireTwoFactor {
			return errors.New("REQUIRE_TWO_FACTOR needs email: set SMTP_HOST (sign-in codes are emailed)")
		}
		return nil
	}
	if c.smtpHost != "" || c.smtpFrom != "" {
		if _, err := mail.ParseAddress(c.smtpFrom); err != nil {
			return fmt.Errorf("SMTP_FROM must be an email address, like gosync <noreply@example.com>, got %q", c.smtpFrom)
		}
	}
	if c.smtpHost != "" {
		if c.smtpPort < 1 || c.smtpPort > 65535 {
			return fmt.Errorf("SMTP_PORT must be between 1 and 65535, got %d", c.smtpPort)
		}
		switch c.smtpTLS {
		case "starttls", "tls", "none":
		default:
			return fmt.Errorf("SMTP_TLS must be starttls, tls or none, got %q", c.smtpTLS)
		}
		if (c.smtpUsername == "") != (c.smtpPassword == "") {
			return errors.New("SMTP_USERNAME and SMTP_PASSWORD go together")
		}
	}
	if u, err := url.Parse(c.publicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("PUBLIC_URL must be the web UI's http:// or https:// address, for links in emails, got %q", c.publicURL)
	}
	return nil
}

// ParseSize parses a byte count: a plain integer, or a number with a unit.
// KB, MB, GB and TB are powers of 1000; KiB, MiB, GiB and TiB powers of
// 1024. Units are case-insensitive.
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	num, unit := s, ""
	if i >= 0 {
		num, unit = strings.TrimSpace(s[:i]), strings.TrimSpace(s[i:])
	}
	mult, ok := sizeUnits[strings.ToLower(unit)]
	if !ok {
		return 0, fmt.Errorf("unknown size unit %q", unit)
	}
	if !strings.Contains(num, ".") {
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil || n < 0 || (n > 0 && mult > math.MaxInt64/n) {
			return 0, fmt.Errorf("invalid size %q", s)
		}
		return n * mult, nil
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f < 0 || f*float64(mult) >= math.MaxInt64 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return int64(f * float64(mult)), nil
}

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

var sizeUnits = map[string]int64{
	"": 1, "b": 1,
	"kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
}

// ParseLogLevel parses LOG_LEVEL (debug, info, warn or error).
func ParseLogLevel(s string) (slog.Level, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(s)); err != nil {
		return 0, fmt.Errorf("LOG_LEVEL must be debug, info, warn or error, got %q", s)
	}
	return level, nil
}
