package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	c := Defaults
	c.jwtSecret = "a-secret-that-is-long-enough-for-hs256!!"
	return c
}

func TestValidateForServer(t *testing.T) {
	if err := validConfig().ValidateForServer(); err != nil {
		t.Fatalf("rejected a valid config: %v", err)
	}

	tests := []struct {
		name string
		edit func(*Config)
	}{
		{"empty JWT secret", func(c *Config) { c.jwtSecret = "" }},
		{"zero access TTL", func(c *Config) { c.accessTokenTimeout = 0 }},
		{"refresh TTL no longer than access TTL", func(c *Config) { c.refreshTokenTimeout = c.accessTokenTimeout }},
		{"bad log level", func(c *Config) { c.logLevel = "loud" }},
		{"bad log format", func(c *Config) { c.logFormat = "xml" }},
		{"unknown storage backend", func(c *Config) { c.storageBackend = "ftp" }},
		{"s3 without bucket", func(c *Config) {
			c.storageBackend, c.s3Endpoint, c.s3AccessKeyID, c.s3SecretAccessKey = "s3", "http://s3:3900", "k", "s"
		}},
		{"s3 endpoint without scheme", func(c *Config) {
			c.storageBackend, c.s3Endpoint, c.s3Bucket, c.s3AccessKeyID, c.s3SecretAccessKey = "s3", "s3:3900", "b", "k", "s"
		}},
		{"s3 bucket listed twice", func(c *Config) {
			setS3(c, "gosync,gosync-2", "gosync")
		}},
		{"s3 bucket with a bad name", func(c *Config) { setS3(c, "gosync,Bad_Bucket", "") }},
		{"zero max file size", func(c *Config) { c.maxFileSize = 0 }},
		{"negative quota", func(c *Config) { c.libraryQuota = -1 }},
		{"zero blob GC grace", func(c *Config) { c.blobGCGrace = 0 }},
		{"zero download link TTL", func(c *Config) { c.downloadLinkTTL = 0 }},
		{"download links valid for days", func(c *Config) { c.downloadLinkTTL = 72 * time.Hour }},
		{"APNs key without its ID", func(c *Config) { c.apnsKey, c.apnsTeamID, c.apnsTopic = "pem", "T", "app" }},
		{"APNs topic without a key", func(c *Config) { c.apnsTopic = "app" }},
		{"zero push interval", func(c *Config) { c.pushInterval = 0 }},
		{"SMTP without a sender", func(c *Config) { setSMTP(c); c.smtpFrom = "" }},
		{"SMTP sender that isn't an address", func(c *Config) { setSMTP(c); c.smtpFrom = "gosync" }},
		{"SMTP without the web UI's address", func(c *Config) { setSMTP(c); c.publicURL = "" }},
		{"web UI address without a scheme", func(c *Config) { setSMTP(c); c.publicURL = "gosync.example.com" }},
		{"unknown SMTP TLS mode", func(c *Config) { setSMTP(c); c.smtpTLS = "ssl" }},
		{"SMTP port out of range", func(c *Config) { setSMTP(c); c.smtpPort = 70000 }},
		{"SMTP username without password", func(c *Config) { setSMTP(c); c.smtpPassword = "" }},
		{"SMTP and a mail directory", func(c *Config) { setSMTP(c); c.mailDir = "/tmp/mail" }},
		{"mail directory without the web UI's address", func(c *Config) { c.mailDir = "/tmp/mail" }},
		{"sign-in codes without email", func(c *Config) { c.requireTwoFactor = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.edit(&c)
			if err := c.ValidateForServer(); err == nil {
				t.Error("accepted an invalid config")
			}
		})
	}
}

func TestDatabaseURLEscapesCredentials(t *testing.T) {
	c := Defaults
	c.postgresUser = "app"
	c.postgresPassword = "p@ss word/:?"
	c.postgresDb = "sync"

	got := c.DatabaseURL()
	if strings.Contains(got, "p@ss word") {
		t.Errorf("password not escaped: %s", got)
	}
	if !strings.HasPrefix(got, "postgres://app:") || !strings.HasSuffix(got, "@localhost:5432/sync?sslmode=disable") {
		t.Errorf("unexpected URL: %s", got)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"0": 0, "1024": 1024, "10GiB": 10 << 30, "10 gib": 10 << 30, "5MB": 5_000_000,
		"1.5KiB": 1536, "2TB": 2e12, "7B": 7,
	} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "GiB", "-1", "10 parsecs", "1e3", "99999999999TiB"} {
		if got, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) = %d, want an error", in, got)
		}
	}
}

func setSMTP(c *Config) {
	c.smtpHost, c.smtpFrom, c.publicURL = "smtp.example.com", "gosync <noreply@example.com>", "https://gosync.example.com"
	c.smtpUsername, c.smtpPassword = "mailer", "secret"
}

func TestEmailSettings(t *testing.T) {
	if Defaults.EmailEnabled() || Defaults.SMTPPort() != 587 || Defaults.SMTPTLS() != "starttls" || Defaults.RequireTwoFactor() {
		t.Errorf("defaults: email %v, port %d, tls %q", Defaults.EmailEnabled(), Defaults.SMTPPort(), Defaults.SMTPTLS())
	}
	for _, edit := range []func(*Config){
		setSMTP,
		func(c *Config) { setSMTP(c); c.smtpUsername, c.smtpPassword = "", "" }, // a relay that needs no login
		func(c *Config) { setSMTP(c); c.requireTwoFactor = true },
		func(c *Config) { c.mailDir, c.publicURL = "/tmp/mail", "http://localhost:8000" },
	} {
		c := validConfig()
		edit(&c)
		if err := c.ValidateForServer(); err != nil {
			t.Errorf("rejected a valid config: %v", err)
		}
	}

	t.Setenv("SMTP_HOST", "smtp.example.com")
	t.Setenv("SMTP_PORT", "465")
	t.Setenv("SMTP_TLS", "TLS")
	t.Setenv("SMTP_USERNAME", "mailer")
	t.Setenv("SMTP_PASSWORD", "secret")
	t.Setenv("SMTP_FROM", "gosync <noreply@example.com>")
	t.Setenv("PUBLIC_URL", "https://gosync.example.com/")
	t.Setenv("REQUIRE_TWO_FACTOR", "true")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	c := Get()
	if !c.EmailEnabled() || c.SMTPPort() != 465 || c.SMTPTLS() != "tls" || c.SMTPUsername() != "mailer" ||
		c.PublicURL() != "https://gosync.example.com" || !c.RequireTwoFactor() {
		t.Errorf("loaded %+v", c)
	}
	t.Setenv("SMTP_PORT", "submission")
	if err := Load(); err == nil {
		t.Error("accepted SMTP_PORT=submission")
	}
	t.Setenv("SMTP_PORT", "")
	t.Setenv("REQUIRE_TWO_FACTOR", "maybe")
	if err := Load(); err == nil {
		t.Error("accepted REQUIRE_TWO_FACTOR=maybe")
	}
}

func TestLoadBrowserSettings(t *testing.T) {
	t.Setenv("COOKIE_SECURE", "false")
	t.Setenv("DOWNLOAD_LINK_TTL", "5m")
	t.Setenv("TRUSTED_PROXIES", " web, 10.0.0.0/8 ,,")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	c := Get()
	if c.CookieSecure() || c.DownloadLinkTTL() != 5*time.Minute {
		t.Errorf("cookie secure %v, link TTL %v", c.CookieSecure(), c.DownloadLinkTTL())
	}
	if got := strings.Join(c.TrustedProxies(), "|"); got != "web|10.0.0.0/8" {
		t.Errorf("trusted proxies = %q", got)
	}

	t.Setenv("COOKIE_SECURE", "sometimes")
	if err := Load(); err == nil {
		t.Error("accepted COOKIE_SECURE=sometimes")
	}
}

func TestBrowserDefaults(t *testing.T) {
	if !Defaults.CookieSecure() || Defaults.DownloadLinkTTL() != 10*time.Minute || len(Defaults.TrustedProxies()) != 0 {
		t.Errorf("defaults: secure %v, TTL %v, proxies %v", Defaults.CookieSecure(), Defaults.DownloadLinkTTL(), Defaults.TrustedProxies())
	}
}

func TestTokenLifetimes(t *testing.T) {
	if Defaults.AccessTokenTimeout() != 3*time.Hour || Defaults.RefreshTokenTimeout() != 7*24*time.Hour {
		t.Errorf("defaults: access %v, refresh %v; want 3h and 7d", Defaults.AccessTokenTimeout(), Defaults.RefreshTokenTimeout())
	}

	t.Setenv("ACCESS_TOKEN_TIMEOUT", "90m")
	t.Setenv("REFRESH_TOKEN_TIMEOUT", "30d")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if c := Get(); c.AccessTokenTimeout() != 90*time.Minute || c.RefreshTokenTimeout() != 30*24*time.Hour {
		t.Errorf("from env: access %v, refresh %v; want 90m and 30d", c.AccessTokenTimeout(), c.RefreshTokenTimeout())
	}
}

func setS3(c *Config, buckets, readOnly string) {
	c.storageBackend, c.s3Endpoint, c.s3AccessKeyID, c.s3SecretAccessKey = "s3", "http://s3:3900", "k", "s"
	c.s3Bucket, c.s3ReadOnlyBuckets = buckets, readOnly
}

func TestS3BucketLists(t *testing.T) {
	c := validConfig()
	setS3(&c, " gosync , gosync-2,,", "gosync-old")
	if err := c.ValidateForServer(); err != nil {
		t.Fatalf("rejected a bucket pool: %v", err)
	}
	if got := c.S3Buckets(); len(got) != 2 || got[0] != "gosync" || got[1] != "gosync-2" {
		t.Errorf("S3Buckets() = %q", got)
	}
	if got := c.S3ReadOnlyBuckets(); len(got) != 1 || got[0] != "gosync-old" {
		t.Errorf("S3ReadOnlyBuckets() = %q", got)
	}
}

func TestLoadPushSettings(t *testing.T) {
	if Defaults.PushEnabled() || Defaults.PushInterval() != 5*time.Second || Defaults.PushPollInterval() != time.Second {
		t.Errorf("defaults: enabled %v, interval %v, poll %v", Defaults.PushEnabled(), Defaults.PushInterval(), Defaults.PushPollInterval())
	}
	// A key on one line, its line breaks written as \n.
	t.Setenv("APNS_KEY", `-----BEGIN PRIVATE KEY-----\nABC\n-----END PRIVATE KEY-----`)
	t.Setenv("APNS_KEY_ID", "KEY")
	t.Setenv("APNS_TEAM_ID", "TEAM")
	t.Setenv("APNS_TOPIC", "dev.gosync.app")
	t.Setenv("PUSH_INTERVAL", "10s")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	c := Get()
	if !c.PushEnabled() || string(c.APNSKey()) != "-----BEGIN PRIVATE KEY-----\nABC\n-----END PRIVATE KEY-----" ||
		c.PushInterval() != 10*time.Second {
		t.Errorf("key %q, interval %v", c.APNSKey(), c.PushInterval())
	}

	file := t.TempDir() + "/AuthKey.p8"
	if err := os.WriteFile(file, []byte("from a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APNS_KEY", "")
	t.Setenv("APNS_KEY_FILE", file)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := string(Get().APNSKey()); got != "from a file" {
		t.Errorf("key from APNS_KEY_FILE = %q", got)
	}
	t.Setenv("APNS_KEY_FILE", file+".missing")
	if err := Load(); err == nil {
		t.Error("accepted a missing APNS_KEY_FILE")
	}
}

func TestIndexerSettings(t *testing.T) {
	// The indexer needs no JWT secret: it serves nothing.
	if err := Defaults.ValidateForIndexer(); err != nil {
		t.Fatalf("rejected the defaults: %v", err)
	}
	if Defaults.IndexWorkers() != 2 || Defaults.IndexMaxText() != 1<<20 || Defaults.IndexMaxFileSize() != 100<<20 ||
		Defaults.IndexPDFToText() != "pdftotext" || Defaults.IndexTimeout() != 2*time.Minute {
		t.Errorf("unexpected defaults")
	}
	tests := []struct {
		name string
		edit func(*Config)
	}{
		{"no workers", func(c *Config) { c.indexWorkers = 0 }},
		{"too many workers", func(c *Config) { c.indexWorkers = 65 }},
		{"zero poll interval", func(c *Config) { c.indexPollInterval = 0 }},
		{"zero sweep interval", func(c *Config) { c.indexSweepInterval = 0 }},
		{"zero timeout", func(c *Config) { c.indexTimeout = 0 }},
		{"zero max file size", func(c *Config) { c.indexMaxFileSize = 0 }},
		{"too little text", func(c *Config) { c.indexMaxText = 100 }},
		{"too much text", func(c *Config) { c.indexMaxText = MaxIndexText + 1 }},
		{"unknown storage backend", func(c *Config) { c.storageBackend = "ftp" }},
		{"bad log level", func(c *Config) { c.logLevel = "loud" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Defaults
			tt.edit(&c)
			if err := c.ValidateForIndexer(); err == nil {
				t.Error("accepted an invalid config")
			}
		})
	}

	t.Setenv("INDEX_WORKERS", "4")
	t.Setenv("INDEX_MAX_TEXT", "2MiB")
	t.Setenv("INDEX_MAX_FILE_SIZE", "1GiB")
	t.Setenv("INDEX_TIMEOUT", "30s")
	t.Setenv("INDEX_PDFTOTEXT", "none")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	c := Get()
	if c.IndexWorkers() != 4 || c.IndexMaxText() != 2<<20 || c.IndexMaxFileSize() != 1<<30 || c.IndexTimeout() != 30*time.Second ||
		c.IndexPDFToText() != "" {
		t.Errorf("loaded %d workers, %d text, %d file size, %v, %q", c.IndexWorkers(), c.IndexMaxText(), c.IndexMaxFileSize(),
			c.IndexTimeout(), c.IndexPDFToText())
	}
	t.Setenv("INDEX_WORKERS", "many")
	if err := Load(); err == nil {
		t.Error("loaded INDEX_WORKERS=many")
	}
}
