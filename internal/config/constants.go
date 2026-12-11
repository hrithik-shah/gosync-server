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

	// MaxTreeEntriesPage caps the entries of one directory in one
	// /sync/tree response; larger directories are paged.
	MaxTreeEntriesPage = 5000
	// MaxVersionParents caps parent_version_ids (PROTOCOL.md §2.2).
	MaxVersionParents = 32
	// MaxNameBytes caps a file or directory name (PROTOCOL.md §1).
	MaxNameBytes = 255

	DefaultChildrenPage = 200
	MaxChildrenPage     = 1000
	DefaultVersionPage  = 100
	MaxVersionPage      = 500
)
