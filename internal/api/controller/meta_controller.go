package controller

import (
	"net/http"

	"gosync/internal/api/payload"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/config"
	"gosync/internal/merkle"
)

type MetaController struct {
	maxFileSize int64
}

func NewMetaController(maxFileSize int64) *MetaController {
	return &MetaController{maxFileSize: maxFileSize}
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
	})
}
