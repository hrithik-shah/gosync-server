package controller

import (
	"net/http"
	"time"

	"gosync/internal/api/payload"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/chunker"
	"gosync/internal/config"
	"gosync/internal/merkle"
)

type MetaController struct {
	maxFileSize        int64
	minVersionInterval time.Duration
	maxSquashWindow    time.Duration
	openRegistration   bool
	email              bool
	twoFactorRequired  bool
}

// SignUp is how people get accounts and sign in, as /meta/protocol
// reports it (PROTOCOL.md §18.4–18.6).
type SignUp struct {
	Open, Email, TwoFactorRequired bool
}

func NewMetaController(maxFileSize int64, minVersionInterval, maxSquashWindow time.Duration, signUp SignUp) *MetaController {
	return &MetaController{maxFileSize: maxFileSize, minVersionInterval: minVersionInterval,
		maxSquashWindow: maxSquashWindow, openRegistration: signUp.Open,
		email: signUp.Email, twoFactorRequired: signUp.TwoFactorRequired}
}

// Protocol handles GET /meta/protocol: the constants clients must agree
// with (api/PROTOCOL.md §8).
func (c *MetaController) Protocol(w http.ResponseWriter, r *http.Request) error {
	return httputil.WriteJSON(w, http.StatusOK, payload.ProtocolInfo{
		APIVersion:           config.APIVersion,
		MerkleScheme:         merkle.Scheme,
		EmptyDirectoryHash:   merkle.EmptyDirHash.String(),
		MaxEventPage:         config.MaxEventPage,
		MaxTreeBatch:         config.MaxTreeBatch,
		EventReplayThreshold: config.EventReplayThreshold,
		MaxFileSize:          c.maxFileSize,
		MaxMissingBatch:      config.MaxMissingBatch,
		MaxTagBytes:          config.MaxTagBytes,
		MaxTags:              config.MaxTags,

		ChunkScheme:            chunker.Scheme,
		ChunkMinSize:           chunker.MinSize,
		ChunkAvgSize:           chunker.AvgSize,
		ChunkMaxSize:           chunker.MaxSize,
		MinVersionIntervalMs:   c.minVersionInterval.Milliseconds(),
		MaxSquashWindowSeconds: int64(c.maxSquashWindow / time.Second),
		OpenRegistration:       c.openRegistration,
		Email:                  c.email,
		TwoFactorRequired:      c.twoFactorRequired,
	})
}
