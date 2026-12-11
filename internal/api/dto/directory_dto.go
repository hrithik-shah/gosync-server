package dto

import (
	"gosync/internal/models"
	"time"
)

type DirectoryDTO struct {
	DirectoryID       string
	VersionID         string
	Name              string
	ParentDirectoryID string
	Hash              string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func ToDirectoryDTO(d *models.DirectoryVersion) DirectoryDTO {
	return DirectoryDTO{
		DirectoryID:       d.ID.String(),
		VersionID:         d.ID.String(),
		Name:              d.Name,
		ParentDirectoryID: d.ParentDirectoryVersionID.String(),
		Hash:              d.MerkleHash,
		CreatedAt:         d.CreatedAt,
		UpdatedAt:         d.Directory.CreatedAt,
	}
}
