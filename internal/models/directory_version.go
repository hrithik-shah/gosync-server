package models

import (
	"time"

	"github.com/google/uuid"
)

type DirectoryVersion struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`

	DirectoryID uuid.UUID `gorm:"type:uuid;not null;index"`

	// Parent directory
	// NULL means root directory
	ParentDirectoryVersionID *uuid.UUID `gorm:"type:uuid"`

	Name string `gorm:"not null"`

	// Path/key in filesystem or MinIO
	StorageKey string `gorm:"not null"`
	SizeBytes  int64  `gorm:"not null"`

	MerkleHash string `gorm:"not null"`

	CreatedAt time.Time `gorm:"autoCreateTime;not null"`

	Directory Directory `gorm:"foreignKey:DirectoryID;constraint:fk_directory_versions_directory,deferrable:initially deferred"`

	ParentDirectoryVersion *DirectoryVersion  `gorm:"foreignKey:ParentDirectoryVersionID;constraint:fk_directory_versions_parent_directory_version,deferrable:initially deferred"`
	FileVersions           []FileVersion      `gorm:"foreignKey:DirectoryVersionID"`
	ChildrenDirectories    []DirectoryVersion `gorm:"foreignKey:ParentDirectoryVersionID"`

	ParentRelations []DirectoryVersionParent `gorm:"foreignKey:VersionID"`
	ChildRelations  []DirectoryVersionParent `gorm:"foreignKey:ParentID"`
}

type DirectoryVersionParent struct {
	VersionID uuid.UUID `gorm:"type:uuid;primaryKey"`
	ParentID  uuid.UUID `gorm:"type:uuid;primaryKey"`

	Version DirectoryVersion `gorm:"foreignKey:VersionID;constraint:fk_directory_version_parents_version,deferrable:initially deferred"`
	Parent  DirectoryVersion `gorm:"foreignKey:ParentID;constraint:fk_directory_version_parents_parent,deferrable:initially deferred"`
}

func (DirectoryVersion) ForeignKeys() []string {
	return []string{"Directory", "ParentDirectoryVersion"}
}

func (DirectoryVersionParent) ForeignKeys() []string {
	return []string{"Version", "Parent"}
}
