package config

import "time"

const (
	// MaxRequestBodyBytes caps JSON request bodies. Content uploads raise
	// their own limit to MAX_FILE_SIZE.
	MaxRequestBodyBytes = 1 << 20 // 1 MiB

	// TransferIdleTimeout cuts off an upload or download that makes no
	// progress for this long (PROTOCOL.md §8).
	TransferIdleTimeout = 60 * time.Second

	// Login and register are limited per client IP to slow password
	// guessing: a burst of AuthRateLimitBurst, refilled at
	// AuthRateLimitPerMinute.
	AuthRateLimitBurst     = 10
	AuthRateLimitPerMinute = 10

	// Refresh has its own, looser per-IP limit. Refresh tokens can't be
	// guessed, so this only guards against floods; it must not share
	// login's budget, because a browser refreshes on every page load and
	// would otherwise be locked out by ordinary reloads.
	RefreshRateLimitBurst     = 60
	RefreshRateLimitPerMinute = 60

	// MinJWTSecretBytes is the recommended minimum HS256 secret length.
	MinJWTSecretBytes = 32

	// DefaultLibraryName names the library created at registration.
	DefaultLibraryName = "My Library"

	// AddMemberBurst and AddMemberPerMinute limit adding library members
	// by email, per user (PROTOCOL.md §16): each try tells whether an
	// account has that email.
	AddMemberBurst     = 20
	AddMemberPerMinute = 10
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
	// MaxTagBytes caps one tag, and MaxTags the tags on one library,
	// directory or file (PROTOCOL.md §19).
	MaxTagBytes = 64
	MaxTags     = 32

	DefaultChildrenPage = 200
	MaxChildrenPage     = 1000
	DefaultVersionPage  = 100
	MaxVersionPage      = 500
	DefaultStarsPage    = 200
	MaxStarsPage        = 1000
	DefaultSearchPage   = 50
	MaxSearchPage       = 200

	// Search (PROTOCOL.md §20): the longest query, the most tags it can
	// filter by, and how far it pages.
	MaxSearchQueryBytes = 200
	MaxSearchTags       = 10
	MaxSearchResults    = 1000
	// Files whose text matches are ranked by relevance only up to this
	// many; more come by name.
	MaxRankedContent = 1000

	// The most text INDEX_MAX_TEXT may keep of one file.
	MaxIndexText = 8 << 20

	// MaxMissingBatch caps the hashes in one POST /blobs/missing.
	MaxMissingBatch = 1000
)
