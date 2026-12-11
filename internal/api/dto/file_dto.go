package dto

import (
	"gosync/internal/models"
	"time"
)

type FileDTO struct {
	FileID      string
	VersionID   string
	Name        string
	DirectoryID string
	Hash        string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func ToFileDTO(f *models.FileVersion) FileDTO {
	return FileDTO{
		FileID:      f.FileID.String(),
		VersionID:   f.ID.String(),
		Name:        f.Name,
		DirectoryID: f.DirectoryVersionID.String(),
		Hash:        f.ContentHash,
		CreatedAt:   f.File.CreatedAt,
		UpdatedAt:   f.CreatedAt,
	}
}
