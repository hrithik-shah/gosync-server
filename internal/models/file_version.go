package models

import (
	"time"

	"github.com/google/uuid"
)

type FileVersion struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`

	FileID uuid.UUID `gorm:"type:uuid;not null;index"`

	DirectoryVersionID uuid.UUID `gorm:"type:uuid;not null;index"`

	Name string `gorm:"not null"`

	// Path/key in filesystem or MinIO
	StorageKey string `gorm:"not null"`
	SizeBytes  int64  `gorm:"not null"`

	ContentHash string `gorm:"not null"`

	CreatedAt time.Time `gorm:"autoCreateTime;not null"`

	File             File             `gorm:"foreignKey:FileID;constraint:fk_file_versions_file,deferrable:initially deferred"`
	DirectoryVersion DirectoryVersion `gorm:"foreignKey:DirectoryVersionID;constraint:fk_file_versions_directory_version,deferrable:initially deferred"`

	ParentRelations []FileVersionParent `gorm:"foreignKey:VersionID"`
	ChildRelations  []FileVersionParent `gorm:"foreignKey:ParentID"`
}

type FileVersionParent struct {
	VersionID uuid.UUID `gorm:"type:uuid;primaryKey"`
	ParentID  uuid.UUID `gorm:"type:uuid;primaryKey"`

	Version FileVersion `gorm:"foreignKey:VersionID;constraint:fk_file_version_parents_version,deferrable:initially deferred"`
	Parent  FileVersion `gorm:"foreignKey:ParentID;constraint:fk_file_version_parents_parent,deferrable:initially deferred"`
}

func (FileVersion) ForeignKeys() []string {
	return []string{"File", "DirectoryVersion"}
}

func (FileVersionParent) ForeignKeys() []string {
	return []string{"Version", "Parent"}
}
