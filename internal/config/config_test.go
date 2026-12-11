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
