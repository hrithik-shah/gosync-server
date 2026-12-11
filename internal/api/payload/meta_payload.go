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
}
