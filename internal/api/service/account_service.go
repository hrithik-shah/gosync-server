package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/models"
)

// AccountService serves the signed-in user's own account (PROTOCOL.md
// §18.1) and the account check every authenticated request makes.
type AccountService struct {
	db           *gorm.DB
	defaultQuota int64 // USER_QUOTA; 0 = unlimited
}

func NewAccountService(db *gorm.DB, defaultQuota int64) *AccountService {
	return &AccountService{db: db, defaultQuota: defaultQuota}
}

// AccountStatus implements middleware.AccountChecker. ok is false for an
// account that no longer exists.
func (s *AccountService) AccountStatus(ctx context.Context, userID uuid.UUID) (middleware.AccountStatus, bool, error) {
	var rows []struct {
		Role       models.UserRole
		DisabledAt *time.Time
	}
	err := s.db.WithContext(ctx).Raw(`SELECT role, disabled_at FROM users WHERE id = ?`, userID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return middleware.AccountStatus{}, false, err
	}
	return middleware.AccountStatus{Role: rows[0].Role, Disabled: rows[0].DisabledAt != nil}, true, nil
}

// Get returns the user's account with their storage quota and usage.
func (s *AccountService) Get(ctx context.Context, userID uuid.UUID) (dto.Account, error) {
	var rows []dto.Account
	err := s.db.WithContext(ctx).Raw(`
		SELECT u.id, u.name, u.email, u.role, u.created_at, u.two_factor,
		       COALESCE(u.quota_bytes, @def) AS quota_bytes, `+usageSQL+` AS used_bytes
		FROM users u WHERE u.id = @user`,
		map[string]any{"user": userID, "def": s.defaultQuota}).Scan(&rows).Error
	if err != nil {
		return dto.Account{}, apperror.Internal("failed to read account", err)
	}
	if len(rows) == 0 {
		return dto.Account{}, apperror.NotFound("account not found")
	}
	a := rows[0]
	a.CreatedAt = a.CreatedAt.UTC()
	return a, nil
}
