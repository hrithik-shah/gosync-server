package service

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/database"
	"gosync/internal/models"
)

// AdminService is what admins do (PROTOCOL.md §18.2): manage accounts
// and their quotas, and see and delete libraries. Admins see a library's
// metadata (its name, people and totals), never its files: nothing here
// reads the tree, and admin rights grant no library access.
type AdminService struct {
	db           *gorm.DB
	auth         *AuthService
	libraries    *LibraryService
	defaultQuota int64 // USER_QUOTA; 0 = unlimited
	now          func() time.Time
}

func NewAdminService(db *gorm.DB, auth *AuthService, libraries *LibraryService, defaultQuota int64) *AdminService {
	return &AdminService{db: db, auth: auth, libraries: libraries, defaultQuota: defaultQuota,
		now: func() time.Time { return time.Now().UTC() }}
}

// likePattern matches q anywhere, with LIKE's wildcards in q escaped.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.TrimSpace(q)) + "%"
}

// ── accounts ──

var adminUserQuery = `
SELECT u.id, u.name, u.email, u.role, u.quota_bytes, u.disabled_at, u.created_at, u.two_factor,
       u.email_verified_at IS NOT NULL AS email_verified,
       (SELECT ec.email FROM email_confirmations ec
        WHERE ec.user_id = u.id AND ec.email <> u.email AND ec.expires_at > now()
        ORDER BY ec.created_at DESC LIMIT 1) AS pending_email,
       COALESCE(u.quota_bytes, @def) AS effective_quota_bytes, ` + usageSQL + ` AS used_bytes,
       (SELECT count(*) FROM library_members lm WHERE lm.user_id = u.id) AS library_count
FROM users u`

const userFilter = ` WHERE (@q = '' OR u.email ILIKE @pat OR u.name ILIKE @pat)`

func (s *AdminService) userArgs(extra map[string]any) map[string]any {
	args := map[string]any{"def": s.defaultQuota}
	for k, v := range extra {
		args[k] = v
	}
	return args
}

func fixUser(u dto.AdminUser) dto.AdminUser {
	u.CreatedAt = u.CreatedAt.UTC()
	if u.DisabledAt != nil {
		t := u.DisabledAt.UTC()
		u.DisabledAt = &t
	}
	return u
}

// Users lists accounts by email, with the total that match.
func (s *AdminService) Users(ctx context.Context, p dto.Page) ([]dto.AdminUser, int64, error) {
	q := strings.TrimSpace(p.Query)
	args := s.userArgs(map[string]any{"q": q, "pat": likePattern(q), "limit": p.Limit, "offset": p.Offset})
	db := s.db.WithContext(ctx)
	var total int64
	if err := db.Raw(`SELECT count(*) FROM users u`+userFilter, args).Scan(&total).Error; err != nil {
		return nil, 0, apperror.Internal("failed to count users", err)
	}
	var rows []dto.AdminUser
	err := db.Raw(adminUserQuery+userFilter+` ORDER BY u.email LIMIT @limit OFFSET @offset`, args).Scan(&rows).Error
	if err != nil {
		return nil, 0, apperror.Internal("failed to list users", err)
	}
	for i := range rows {
		rows[i] = fixUser(rows[i])
	}
	return rows, total, nil
}

// User returns one account.
func (s *AdminService) User(ctx context.Context, id uuid.UUID) (dto.AdminUser, error) {
	return s.user(s.db.WithContext(ctx), id)
}

func (s *AdminService) user(db *gorm.DB, id uuid.UUID) (dto.AdminUser, error) {
	var rows []dto.AdminUser
	if err := db.Raw(adminUserQuery+` WHERE u.id = @id`, s.userArgs(map[string]any{"id": id})).Scan(&rows).Error; err != nil {
		return dto.AdminUser{}, apperror.Internal("failed to read user", err)
	}
	if len(rows) == 0 {
		return dto.AdminUser{}, apperror.NotFound("user not found")
	}
	return fixUser(rows[0]), nil
}

// CreateUser creates an account with its default library, as
// registering does.
func (s *AdminService) CreateUser(ctx context.Context, in dto.NewUser) (dto.AdminUser, error) {
	if in.Role == "" {
		in.Role = models.UserRoleUser
	}
	reg, err := s.auth.createAccount(ctx, in.RegisterInput, in.Role, in.QuotaBytes, true)
	if err != nil {
		return dto.AdminUser{}, err
	}
	return s.User(ctx, reg.UserID)
}

// lockAdmins locks the active admins, which serializes changes that could
// leave none, and returns them.
func lockAdmins(tx *gorm.DB) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := tx.Raw(`SELECT id FROM users WHERE role = 'admin' AND disabled_at IS NULL ORDER BY id FOR NO KEY UPDATE`).
		Scan(&ids).Error
	return ids, err
}

// keepsAnAdmin refuses, with last_admin, a change that would leave no
// active admin once target stops being one.
func keepsAnAdmin(tx *gorm.DB, target uuid.UUID) error {
	admins, err := lockAdmins(tx)
	if err != nil {
		return err
	}
	for _, id := range admins {
		if id != target {
			return nil
		}
	}
	return apperror.LastAdmin()
}

// UpdateUser changes an account. actor is the admin making the change,
// who can't disable their own account; no change may leave the server
// without an active admin. Disabling an account or setting its password
// ends its sessions. Where the server has email, a new address takes the
// old one's place only once a link emailed to it is opened (PROTOCOL.md
// §18.5); without, at once.
func (s *AdminService) UpdateUser(ctx context.Context, actor, id uuid.UUID, p dto.UserPatch) (dto.AdminUser, error) {
	if p.Disabled != nil && *p.Disabled && actor == id {
		return dto.AdminUser{}, apperror.OwnAccount()
	}
	updates := map[string]any{}
	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if name == "" {
			return dto.AdminUser{}, apperror.BadRequest("name must not be empty").
				WithDetail("field", "name").WithDetail("rule", "required")
		}
		updates["name"] = name
	}
	email := s.auth.Email()
	if p.TwoFactor != nil {
		if *p.TwoFactor && !email.Enabled() {
			return dto.AdminUser{}, apperror.EmailDisabled()
		}
		updates["two_factor"] = *p.TwoFactor
	}
	if p.Password != nil {
		hash, err := s.auth.hashPassword(*p.Password)
		if err != nil {
			return dto.AdminUser{}, err
		}
		updates["password_hash"] = hash
	}
	if p.Role != nil {
		updates["role"] = *p.Role
	}
	if p.SetQuota {
		updates["quota_bytes"] = p.QuotaBytes
	}
	demotes := p.Role != nil && *p.Role != models.UserRoleAdmin
	disables := p.Disabled != nil && *p.Disabled
	endSessions := disables || p.Password != nil

	var out dto.AdminUser
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if demotes || disables {
			if err := keepsAnAdmin(tx, id); err != nil {
				return err
			}
		}
		var current []models.User
		if err := tx.Raw(`SELECT * FROM users WHERE id = ? FOR NO KEY UPDATE`, id).Scan(&current).Error; err != nil {
			return err
		}
		if len(current) == 0 {
			return apperror.NotFound("user not found")
		}
		if p.Email != nil {
			if err := s.changeEmail(ctx, tx, current[0], normalizeEmail(*p.Email), updates); err != nil {
				return err
			}
		}
		if p.Disabled != nil {
			switch {
			case *p.Disabled && current[0].DisabledAt == nil:
				updates["disabled_at"] = s.now()
			case !*p.Disabled:
				updates["disabled_at"] = nil
			}
		}
		if len(updates) > 0 {
			updates["updated_at"] = s.now()
			if err := tx.Table("users").Where("id = ?", id).Updates(updates).Error; err != nil {
				if database.IsUniqueViolation(err, "users_email_key") {
					return apperror.EmailTaken()
				}
				return err
			}
		}
		if endSessions {
			// Deleted, not revoked: the account's other devices will still
			// present theirs, and a revoked token presented again counts as
			// stolen, which would end the session just started with the new
			// password too.
			if err := tx.Exec(`DELETE FROM refresh_tokens WHERE user_id = ?`, id).Error; err != nil {
				return err
			}
		}
		var err error
		out, err = s.user(tx, id)
		return err
	})
	if err != nil {
		return dto.AdminUser{}, wrapInternal(err, "failed to update user")
	}
	return out, nil
}

// changeEmail gives the account a new address: at once on a server
// without email, an admin vouching for it; with email, once a link
// emailed to it is opened. Sending in the transaction means a failure
// changes nothing.
func (s *AdminService) changeEmail(ctx context.Context, tx *gorm.DB, current models.User, to string, updates map[string]any) error {
	if to == current.Email {
		return nil
	}
	mailer := s.auth.Email()
	if !mailer.Enabled() {
		updates["email"] = to
		updates["email_verified_at"] = s.now()
		return nil
	}
	var taken bool
	if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM users WHERE email = ?)`, to).Scan(&taken).Error; err != nil {
		return err
	}
	if taken {
		return apperror.EmailTaken()
	}
	token, err := upsertConfirmation(tx, current.ID, to, s.now())
	if err != nil {
		return err
	}
	return mailer.sendConfirm(ctx, to, token, true)
}

// DeleteUser deletes an account. Its libraries with no other member are
// deleted; those it was the only owner of pass to the member with the
// highest role who joined first. actor can't delete their own account.
func (s *AdminService) DeleteUser(ctx context.Context, actor, id uuid.UUID) (dto.UserDeletion, error) {
	if actor == id {
		return dto.UserDeletion{}, apperror.OwnAccount()
	}
	var out dto.UserDeletion
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := keepsAnAdmin(tx, id); err != nil {
			return err
		}
		var found []uuid.UUID
		if err := tx.Raw(`SELECT id FROM users WHERE id = ? FOR NO KEY UPDATE`, id).Scan(&found).Error; err != nil {
			return err
		}
		if len(found) == 0 {
			return apperror.NotFound("user not found")
		}

		var libraries []uuid.UUID
		if err := tx.Raw(`SELECT library_id FROM library_members WHERE user_id = ? ORDER BY library_id`, id).
			Scan(&libraries).Error; err != nil {
			return err
		}
		for _, lib := range libraries {
			if err := lockMembers(tx, lib); err != nil {
				return err
			}
			var counts struct {
				Members, Owners int64
				Owner           bool
			}
			if err := tx.Raw(`
				SELECT count(*) AS members, count(*) FILTER (WHERE role = 'owner') AS owners,
				       bool_or(user_id = @user AND role = 'owner') AS owner
				FROM library_members WHERE library_id = @lib`,
				map[string]any{"lib": lib, "user": id}).Scan(&counts).Error; err != nil {
				return err
			}
			switch {
			case counts.Members == 1:
				if err := tx.Exec(`DELETE FROM libraries WHERE id = ?`, lib).Error; err != nil {
					return err
				}
				out.DeletedLibraries++
			case counts.Owner && counts.Owners == 1:
				if err := tx.Exec(`
					UPDATE library_members SET role = 'owner'
					WHERE library_id = @lib AND user_id = (
						SELECT user_id FROM library_members WHERE library_id = @lib AND user_id <> @user
						ORDER BY CASE role WHEN 'writer' THEN 0 ELSE 1 END, created_at, user_id LIMIT 1)`,
					map[string]any{"lib": lib, "user": id}).Error; err != nil {
					return err
				}
				out.TransferredLibraries++
			}
		}
		// The rest goes with the account: memberships, stars, devices and
		// their sync state, and refresh tokens.
		return tx.Exec(`DELETE FROM users WHERE id = ?`, id).Error
	})
	if err != nil {
		return dto.UserDeletion{}, wrapInternal(err, "failed to delete user")
	}
	return out, nil
}

// ── libraries ──

type adminLibraryRow struct {
	ID          uuid.UUID
	Name        string
	BytesUsed   int64
	CreatedAt   time.Time
	Size        int64
	FileCount   int64
	OwnerID     *uuid.UUID
	OwnerName   string
	OwnerEmail  string
	MemberCount int64
}

const adminLibraryQuery = `
SELECT l.id, l.name, l.bytes_used, l.created_at, d.size, d.file_count,
       o.id AS owner_id, o.name AS owner_name, o.email AS owner_email,
       (SELECT count(*) FROM library_members mm WHERE mm.library_id = l.id) AS member_count
FROM libraries l
JOIN directories d ON d.library_id = l.id AND d.parent_id IS NULL
LEFT JOIN LATERAL (
	SELECT u.id, u.name, u.email FROM library_members om JOIN users u ON u.id = om.user_id
	WHERE om.library_id = l.id AND om.role = 'owner'
	ORDER BY om.created_at, om.user_id LIMIT 1
) o ON true`

const libraryFilter = ` WHERE (@q = '' OR l.name ILIKE @pat OR o.email ILIKE @pat OR o.name ILIKE @pat)`

func (s *AdminService) toLibrary(r adminLibraryRow) dto.AdminLibrary {
	l := dto.AdminLibrary{
		ID: r.ID, Name: r.Name, MemberCount: r.MemberCount, Size: r.Size, FileCount: r.FileCount,
		BytesUsed: r.BytesUsed, QuotaBytes: s.libraries.quota, CreatedAt: r.CreatedAt.UTC(),
	}
	if r.OwnerID != nil {
		l.Owner = &dto.UserSummary{ID: *r.OwnerID, Name: r.OwnerName, Email: r.OwnerEmail}
	}
	return l
}

// Libraries lists every library by name, with the total that match. q
// matches the library's name or its owner's name or email.
func (s *AdminService) Libraries(ctx context.Context, p dto.Page) ([]dto.AdminLibrary, int64, error) {
	q := strings.TrimSpace(p.Query)
	args := map[string]any{"q": q, "pat": likePattern(q), "limit": p.Limit, "offset": p.Offset}
	db := s.db.WithContext(ctx)
	var total int64
	if err := db.Raw(`SELECT count(*) FROM (`+adminLibraryQuery+libraryFilter+`) t`, args).Scan(&total).Error; err != nil {
		return nil, 0, apperror.Internal("failed to count libraries", err)
	}
	var rows []adminLibraryRow
	err := db.Raw(adminLibraryQuery+libraryFilter+` ORDER BY lower(l.name), l.id LIMIT @limit OFFSET @offset`, args).
		Scan(&rows).Error
	if err != nil {
		return nil, 0, apperror.Internal("failed to list libraries", err)
	}
	out := make([]dto.AdminLibrary, len(rows))
	for i, r := range rows {
		out[i] = s.toLibrary(r)
	}
	return out, total, nil
}

// Library returns a library's metadata and its people.
func (s *AdminService) Library(ctx context.Context, id uuid.UUID) (dto.AdminLibrary, error) {
	var rows []adminLibraryRow
	if err := s.db.WithContext(ctx).Raw(adminLibraryQuery+` WHERE l.id = @id`, map[string]any{"id": id}).
		Scan(&rows).Error; err != nil {
		return dto.AdminLibrary{}, apperror.Internal("failed to read library", err)
	}
	if len(rows) == 0 {
		return dto.AdminLibrary{}, apperror.NotFound("library not found")
	}
	l := s.toLibrary(rows[0])
	members, err := s.libraries.Members(ctx, id)
	if err != nil {
		return dto.AdminLibrary{}, err
	}
	l.Members = members
	return l, nil
}

// DeleteLibrary deletes a library and everything in it. Unlike an owner
// deleting one, it may be its owners' last library.
func (s *AdminService) DeleteLibrary(ctx context.Context, id uuid.UUID) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockMembers(tx, id); err != nil {
			return err
		}
		res := tx.Exec(`DELETE FROM libraries WHERE id = ?`, id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return apperror.NotFound("library not found")
		}
		return nil
	})
	if err != nil {
		return wrapInternal(err, "failed to delete library")
	}
	return nil
}
