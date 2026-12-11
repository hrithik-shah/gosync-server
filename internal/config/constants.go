package config

const (
	MaxFileMemory     = 32 << 20 // 32MB in-memory threshold for multipart form parsing
	MaxEventLimit     = 15
	DefaultEventLimit = 10
)

const (
	// MaxRequestBodyBytes caps JSON request bodies. Phase 1 requests are
	// metadata only; Phase 2 upload routes will set their own, larger limit.
	MaxRequestBodyBytes = 1 << 20 // 1 MiB

	// Login, register and refresh are limited per client IP to slow
	// password guessing: a burst of AuthRateLimitBurst, refilled at
	// AuthRateLimitPerMinute.
	AuthRateLimitBurst     = 10
	AuthRateLimitPerMinute = 10

	// MinJWTSecretBytes is the recommended minimum HS256 secret length.
	MinJWTSecretBytes = 32
)
