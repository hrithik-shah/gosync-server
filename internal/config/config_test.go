package config

import (
	"strings"
	"testing"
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
		{"bad log level", func(c *Config) { c.logLevel = "loud" }},
		{"bad log format", func(c *Config) { c.logFormat = "xml" }},
		{"unknown storage backend", func(c *Config) { c.storageBackend = "ftp" }},
		{"s3 without bucket", func(c *Config) {
			c.storageBackend, c.s3Endpoint, c.s3AccessKeyID, c.s3SecretAccessKey = "s3", "http://s3:3900", "k", "s"
		}},
		{"s3 endpoint without scheme", func(c *Config) {
			c.storageBackend, c.s3Endpoint, c.s3Bucket, c.s3AccessKeyID, c.s3SecretAccessKey = "s3", "s3:3900", "b", "k", "s"
		}},
		{"zero max file size", func(c *Config) { c.maxFileSize = 0 }},
		{"negative quota", func(c *Config) { c.libraryQuota = -1 }},
		{"zero blob GC grace", func(c *Config) { c.blobGCGrace = 0 }},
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
