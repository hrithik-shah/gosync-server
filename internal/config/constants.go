package config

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

	// DefaultLibraryName names the library created at registration.
	DefaultLibraryName = "My Library"
)

// Protocol constants served at GET /meta/protocol (api/PROTOCOL.md §8).
const (
	APIVersion           = "1"
	MerkleScheme         = "gosync-merkle-v1"
	DefaultEventPage     = 500
	MaxEventPage         = 1000
	MaxTreeBatch         = 100
	EventReplayThreshold = 5000
)
