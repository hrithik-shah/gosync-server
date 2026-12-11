package models

import (
	"time"

	"github.com/google/uuid"
)

type File struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`

	UserID uuid.UUID `gorm:"type:uuid;not null"`

	CreatedAt time.Time `gorm:"autoCreateTime;not null"`
	DeletedAt *time.Time

	User     User          `gorm:"foreignKey:UserID;constraint:fk_files_user,deferrable:initially deferred"`
	Versions []FileVersion `gorm:"foreignKey:FileID"`
}

func (File) ForeignKeys() []string {
	return []string{"User"}
}
