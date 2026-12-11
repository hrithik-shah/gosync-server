package models

import (
	"time"

	"github.com/google/uuid"
)

type Directory struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`

	UserID uuid.UUID `gorm:"type:uuid;not null"`

	CreatedAt time.Time `gorm:"autoCreateTime;not null"`
	DeletedAt *time.Time

	User User `gorm:"foreignKey:UserID;constraint:fk_directories_user,deferrable:initially deferred"`
}

func (Directory) ForeignKeys() []string {
	return []string{"User"}
}
