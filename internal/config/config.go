// Package config loads the server's configuration from the environment
// (and an optional .env file, which never overrides real variables).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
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
	if _, err := ParseLogLevel(c.logLevel); err != nil {
		return err
	}
	if f := strings.ToLower(c.logFormat); f != "text" && f != "json" {
		return fmt.Errorf("LOG_FORMAT must be text or json, got %q", c.logFormat)
	}
	if c.eventRetentionCount < 1 || c.eventRetentionAge <= 0 || c.eventPruneInterval <= 0 {
		return errors.New("EVENT_RETENTION_COUNT, EVENT_RETENTION_AGE and EVENT_PRUNE_INTERVAL must be positive")
	}
	return nil
}

// ParseLogLevel parses LOG_LEVEL (debug, info, warn or error).
func ParseLogLevel(s string) (slog.Level, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(s)); err != nil {
		return 0, fmt.Errorf("LOG_LEVEL must be debug, info, warn or error, got %q", s)
	}
	return level, nil
}
