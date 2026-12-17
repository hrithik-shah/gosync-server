package payload

type ProtocolInfo struct {
	APIVersion           string `json:"api_version"`
	MerkleScheme         string `json:"merkle_scheme"`
	EmptyDirectoryHash   string `json:"empty_directory_hash"`
	MaxEventPage         int    `json:"max_event_page"`
	MaxTreeBatch         int    `json:"max_tree_batch"`
	EventReplayThreshold int    `json:"event_replay_threshold"`
	MaxFileSize          int64  `json:"max_file_size"`
	MaxMissingBatch      int    `json:"max_missing_batch"`
	// Tags (PROTOCOL.md §19): bytes in one tag, and tags on one item.
	MaxTagBytes int `json:"max_tag_bytes"`
	MaxTags     int `json:"max_tags"`

	// Chunking and versions (PROTOCOL.md §13).
	ChunkScheme            string `json:"chunk_scheme"`
	ChunkMinSize           int    `json:"chunk_min_size"`
	ChunkAvgSize           int    `json:"chunk_avg_size"`
	ChunkMaxSize           int    `json:"chunk_max_size"`
	MinVersionIntervalMs   int64  `json:"min_version_interval_ms"`
	MaxSquashWindowSeconds int64  `json:"max_squash_window_seconds"`

	// OpenRegistration: anyone may sign up; otherwise only with an
	// invitation (PROTOCOL.md §18.4).
	OpenRegistration bool `json:"open_registration"`
	// Email: the server sends email, so signing up starts with an emailed
	// link and sign-in codes can be used (§18.5, §18.6).
	Email bool `json:"email"`
	// TwoFactorRequired: every sign-in needs an emailed code.
	TwoFactorRequired bool `json:"two_factor_required"`
}
