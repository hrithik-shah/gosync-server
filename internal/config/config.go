package config

import (
	"errors"
	"gosync/internal/utils/timeutil"
	"log/slog"
	"os"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	port        string
	environment string
	logLevel    string

	accessTokenTimeout  time.Duration
	refreshTokenTimeout time.Duration
	jwtSecret           string

	postgresHost     string
	postgresPort     string
	postgresUser     string
	postgresPassword string
	postgresDb       string
	postgresSslmode  string
}

func (c *Config) Port() string        { return c.port }
func (c *Config) Environment() string { return c.environment }
func (c *Config) LogLevel() string    { return c.logLevel }

func (c *Config) AccessTokenTimeout() time.Duration  { return c.accessTokenTimeout }
func (c *Config) RefreshTokenTimeout() time.Duration { return c.refreshTokenTimeout }
func (c *Config) JWTSecret() string                  { return c.jwtSecret }

func (c *Config) PostgresHost() string     { return c.postgresHost }
func (c *Config) PostgresPort() string     { return c.postgresPort }
func (c *Config) PostgresUser() string     { return c.postgresUser }
func (c *Config) PostgresPassword() string { return c.postgresPassword }
func (c *Config) PostgresDb() string       { return c.postgresDb }
func (c *Config) PostgresSslmode() string  { return c.postgresSslmode }

var globalCfg Config

func Load() error {
	globalCfg = Defaults

	godotenv.Load() // optional .env, ignore if missing

	if v := os.Getenv("APP_PORT"); v != "" {
		globalCfg.port = v
	}
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		globalCfg.logLevel = v
	}

	if v := os.Getenv("ACCESS_TOKEN_TIMEOUT"); v != "" {
		d, err := timeutil.ParseDuration(v)
		if err != nil {
			return err
		}
		globalCfg.accessTokenTimeout = d
	}
	if v := os.Getenv("REFRESH_TOKEN_TIMEOUT"); v != "" {
		d, err := timeutil.ParseDuration(v)
		if err != nil {
			return err
		}
		globalCfg.refreshTokenTimeout = d
	}
	if v := os.Getenv("JWT_SECRET"); v != "" {
		globalCfg.jwtSecret = v
	}

	if v := os.Getenv("POSTGRES_HOST"); v != "" {
		globalCfg.postgresHost = v
	}
	if v := os.Getenv("POSTGRES_PORT"); v != "" {
		globalCfg.postgresPort = v
	}
	if v := os.Getenv("POSTGRES_USER"); v != "" {
		globalCfg.postgresUser = v
	}
	if v := os.Getenv("POSTGRES_PASSWORD"); v != "" {
		globalCfg.postgresPassword = v
	}
	if v := os.Getenv("POSTGRES_DB"); v != "" {
		globalCfg.postgresDb = v
	}
	if v := os.Getenv("POSTGRES_SSLMODE"); v != "" {
		globalCfg.postgresSslmode = v
	}

	return validate(globalCfg)
}

// validate rejects configurations the server must not run with.
func validate(c Config) error {
	// An empty HMAC key makes access tokens forgeable by anyone.
	if c.jwtSecret == "" {
		return errors.New("JWT_SECRET must be set")
	}
	if len(c.jwtSecret) < MinJWTSecretBytes {
		slog.Warn("JWT_SECRET is shorter than recommended; use at least 32 random bytes",
			"length", len(c.jwtSecret))
	}
	return nil
}

func Get() Config {
	return globalCfg
}
