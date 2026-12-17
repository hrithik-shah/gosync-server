package service

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/config"
	"gosync/internal/merkle"
	"gosync/internal/models"
)

type LibraryService struct {
	db    *gorm.DB
	quota int64
}

// NewLibraryService reports quota as every library's quota_bytes (0 =
// unlimited).
func NewLibraryService(db *gorm.DB, quota int64) *LibraryService {
	return &LibraryService{db: db, quota: quota}
}

type libraryRow struct {
	ID              uuid.UUID
	Name            string
	EventSeq        int64
	MinRetainedSeq  int64
	CreatedAt       time.Time
	Role            models.Role
	RootDirectoryID uuid.UUID
	RootHash        string
	BytesUsed       int64
	Size            int64
	FileCount       int64
	OwnerID         uuid.UUID
	OwnerName       string
	OwnerEmail      string
	MemberCount     int64
}

// The library's root hash and size are its root directory's. Its owner
// is the earliest owner membership.
const libraryQuery = `
SELECT l.id, l.name, l.event_seq, l.min_retained_seq, l.bytes_used, l.created_at,
       m.role, d.id AS root_directory_id, d.merkle_hash AS root_hash, d.size, d.file_count,
       o.id AS owner_id, o.name AS owner_name, o.email AS owner_email,
       (SELECT count(*) FROM library_members mm WHERE mm.library_id = l.id) AS member_count
FROM libraries l
JOIN library_members m ON m.library_id = l.id AND m.user_id = @user
JOIN directories d ON d.library_id = l.id AND d.parent_id IS NULL
LEFT JOIN LATERAL (
	SELECT u.id, u.name, u.email FROM library_members om JOIN users u ON u.id = om.user_id
	WHERE om.library_id = l.id AND om.role = 'owner'
	ORDER BY om.created_at, om.user_id LIMIT 1
) o ON true`

// List returns the libraries the user is a member of, oldest first.
func (s *LibraryService) List(ctx context.Context, userID uuid.UUID) ([]dto.Library, error) {
	var rows []libraryRow
	err := s.db.WithContext(ctx).
		Raw(libraryQuery+` ORDER BY l.created_at, l.id`, map[string]any{"user": userID}).
		Scan(&rows).Error
	if err != nil {
		return nil, apperror.Internal("failed to list libraries", err)
	}

	out := make([]dto.Library, len(rows))
	for i, r := range rows {
		out[i] = r.toDTO(s.quota)
	}
	if err := withLibraryTags(s.db.WithContext(ctx), out); err != nil {
		return nil, apperror.Internal("failed to list libraries", err)
	}
	return out, nil
}

// Get returns one library. A library the user isn't a member of is
// reported as not found, so its existence isn't revealed.
func (s *LibraryService) Get(ctx context.Context, userID, libraryID uuid.UUID) (dto.Library, error) {
	return s.get(s.db.WithContext(ctx), userID, libraryID)
}

func (s *LibraryService) get(db *gorm.DB, userID, libraryID uuid.UUID) (dto.Library, error) {
	var rows []libraryRow
	err := db.Raw(libraryQuery+` WHERE l.id = @library`, map[string]any{"user": userID, "library": libraryID}).
		Scan(&rows).Error
	if err != nil {
		return dto.Library{}, apperror.Internal("failed to get library", err)
	}
	if len(rows) == 0 {
		return dto.Library{}, apperror.NotFound("library not found")
	}
	out := []dto.Library{rows[0].toDTO(s.quota)}
	if err := withLibraryTags(db, out); err != nil {
		return dto.Library{}, apperror.Internal("failed to get library", err)
	}
	return out[0], nil
}

// LibraryRole returns the user's role in the library, or a not-found
// error if they have none. A disabled account has none anywhere, which
// also ends its download links and watch streams. It implements
// middleware.LibraryAuthorizer.
func (s *LibraryService) LibraryRole(ctx context.Context, userID, libraryID uuid.UUID) (models.Role, error) {
	var roles []models.Role
	err := s.db.WithContext(ctx).Raw(`
		SELECT m.role FROM library_members m JOIN users u ON u.id = m.user_id
		WHERE m.library_id = ? AND m.user_id = ? AND u.disabled_at IS NULL`, libraryID, userID).
		Scan(&roles).Error
	if err != nil {
		return "", apperror.Internal("failed to look up library membership", err)
	}
	if len(roles) == 0 {
		return "", apperror.NotFound("library not found")
	}
	return roles[0], nil
}

// ── managing libraries (PROTOCOL.md §16) ──

// validateLibraryName checks a library's name: 1–255 bytes of UTF-8
// after trimming, with no control characters. Unlike an item's name it
// may contain "/": it's never part of a path.
func validateLibraryName(name string) (string, error) {
	name = strings.TrimSpace(name)
	invalid := func(msg, rule string) (string, error) {
		return "", apperror.InvalidName(msg).WithDetail("field", "name").WithDetail("rule", rule)
	}
	switch {
	case name == "":
		return invalid("name must not be empty", "required")
	case len(name) > config.MaxNameBytes:
		return invalid("name must be at most 255 bytes", "max_bytes")
	case !utf8.ValidString(name):
		return invalid("name must be valid UTF-8", "utf8")
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return invalid("name must not contain control characters", "chars")
	}
	return name, nil
}

// Create makes a library owned by userID, with its empty root directory.
func (s *LibraryService) Create(ctx context.Context, userID uuid.UUID, name string) (dto.Library, error) {
	name, err := validateLibraryName(name)
	if err != nil {
		return dto.Library{}, err
	}
	var out dto.Library
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lib, err := createLibrary(tx, userID, name)
		if err != nil {
			return err
		}
		out, err = s.get(tx, userID, lib)
		return err
	})
	if err != nil {
		return dto.Library{}, wrapInternal(err, "failed to create library")
	}
	return out, nil
}

// createLibrary inserts a library, its owner's membership and its empty
// root directory. Registration uses it for the first library.
func createLibrary(tx *gorm.DB, owner uuid.UUID, name string) (uuid.UUID, error) {
	lib := models.Library{ID: uuid.New(), Name: name, EventSeq: 0, MinRetainedSeq: 1}
	if err := tx.Create(&lib).Error; err != nil {
		return uuid.Nil, err
	}
	if err := tx.Create(&models.LibraryMember{LibraryID: lib.ID, UserID: owner, Role: models.RoleOwner}).Error; err != nil {
		return uuid.Nil, err
	}
	root := models.Directory{ID: uuid.New(), LibraryID: lib.ID, MerkleHash: merkle.EmptyDirHash.String()}
	return lib.ID, tx.Create(&root).Error
}

// Rename renames a library. The caller must be an owner (the route
// checks).
func (s *LibraryService) Rename(ctx context.Context, userID, libraryID uuid.UUID, name string) (dto.Library, error) {
	name, err := validateLibraryName(name)
	if err != nil {
		return dto.Library{}, err
	}
	if err := s.db.WithContext(ctx).Exec(`UPDATE libraries SET name = ? WHERE id = ?`, name, libraryID).Error; err != nil {
		return dto.Library{}, apperror.Internal("failed to rename library", err)
	}
	return s.Get(ctx, userID, libraryID)
}

// Delete deletes a library and everything in it, for every member. The
// caller must be an owner (the route checks) and must keep another
// library of their own: every account has one. Content no library holds
// any more goes with the next garbage collection (§10.4).
func (s *LibraryService) Delete(ctx context.Context, userID, libraryID uuid.UUID) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The user's lock serializes their deletes, so two at once can't
		// each leave the other as the last library and remove both.
		if err := tx.Exec(`SELECT 1 FROM users WHERE id = ? FOR UPDATE`, userID).Error; err != nil {
			return err
		}
		var others int64
		if err := tx.Raw(`
			SELECT count(*) FROM library_members WHERE user_id = ? AND role = 'owner' AND library_id <> ?`,
			userID, libraryID).Scan(&others).Error; err != nil {
			return err
		}
		if others == 0 {
			return apperror.LastLibrary()
		}
		return tx.Exec(`DELETE FROM libraries WHERE id = ?`, libraryID).Error
	})
	if err != nil {
		return wrapInternal(err, "failed to delete library")
	}
	return nil
}

// ── members ──

type memberRow struct {
	UserID    uuid.UUID
	Name      string
	Email     string
	Role      models.Role
	CreatedAt time.Time
}

func (r memberRow) toDTO() dto.Member {
	return dto.Member{
		User:      dto.UserSummary{ID: r.UserID, Name: r.Name, Email: r.Email},
		Role:      r.Role,
		CreatedAt: r.CreatedAt.UTC(),
	}
}

const memberQuery = `
SELECT m.user_id, u.name, u.email, m.role, m.created_at
FROM library_members m JOIN users u ON u.id = m.user_id
WHERE m.library_id = @library`

// Members lists who can use the library: owners first, then writers and
// readers, each by name.
func (s *LibraryService) Members(ctx context.Context, libraryID uuid.UUID) ([]dto.Member, error) {
	var rows []memberRow
	err := s.db.WithContext(ctx).Raw(memberQuery+`
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'writer' THEN 1 ELSE 2 END, lower(u.name), u.email`,
		map[string]any{"library": libraryID}).Scan(&rows).Error
	if err != nil {
		return nil, apperror.Internal("failed to list members", err)
	}
	out := make([]dto.Member, len(rows))
	for i, r := range rows {
		out[i] = r.toDTO()
	}
	return out, nil
}

func (s *LibraryService) member(db *gorm.DB, libraryID, userID uuid.UUID) (*dto.Member, error) {
	var rows []memberRow
	err := db.Raw(memberQuery+` AND m.user_id = @user`, map[string]any{"library": libraryID, "user": userID}).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	m := rows[0].toDTO()
	return &m, nil
}

// lockMembers takes the library's row lock, which serializes membership
// changes: two owners demoting each other at once can't both succeed and
// leave none.
func lockMembers(tx *gorm.DB, libraryID uuid.UUID) error {
	return tx.Exec(`SELECT 1 FROM libraries WHERE id = ? FOR UPDATE`, libraryID).Error
}

func owners(tx *gorm.DB, libraryID uuid.UUID) (int64, error) {
	var n int64
	err := tx.Raw(`SELECT count(*) FROM library_members WHERE library_id = ? AND role = 'owner'`, libraryID).Scan(&n).Error
	return n, err
}

// AddMember gives the account with this email access to the library.
// The caller must be an owner (the route checks).
func (s *LibraryService) AddMember(ctx context.Context, libraryID uuid.UUID, email string, role models.Role) (dto.Member, error) {
	var out dto.Member
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockMembers(tx, libraryID); err != nil {
			return err
		}
		var users []models.User
		if err := tx.Where("email = ?", normalizeEmail(email)).Limit(1).Find(&users).Error; err != nil {
			return err
		}
		if len(users) == 0 {
			return apperror.NotFound("no account has this email").WithDetail("field", "email")
		}
		user := users[0].ID
		existing, err := s.member(tx, libraryID, user)
		if err != nil {
			return err
		}
		if existing != nil {
			return apperror.AlreadyMember(user)
		}
		if err := tx.Create(&models.LibraryMember{LibraryID: libraryID, UserID: user, Role: role}).Error; err != nil {
			return err
		}
		m, err := s.member(tx, libraryID, user)
		if err == nil {
			out = *m
		}
		return err
	})
	if err != nil {
		return dto.Member{}, wrapInternal(err, "failed to add member")
	}
	return out, nil
}

// SetRole changes a member's role. The caller must be an owner (the
// route checks). The last owner can't step down.
func (s *LibraryService) SetRole(ctx context.Context, libraryID, userID uuid.UUID, role models.Role) (dto.Member, error) {
	var out dto.Member
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockMembers(tx, libraryID); err != nil {
			return err
		}
		m, err := s.member(tx, libraryID, userID)
		if err != nil {
			return err
		}
		if m == nil {
			return apperror.NotFound("member not found")
		}
		if m.Role == models.RoleOwner && role != models.RoleOwner {
			n, err := owners(tx, libraryID)
			if err != nil {
				return err
			}
			if n == 1 {
				return apperror.LastOwner()
			}
		}
		if err := tx.Exec(`UPDATE library_members SET role = ? WHERE library_id = ? AND user_id = ?`, role, libraryID, userID).Error; err != nil {
			return err
		}
		m.Role = role
		out = *m
		return nil
	})
	if err != nil {
		return dto.Member{}, wrapInternal(err, "failed to change role")
	}
	return out, nil
}

// RemoveMember takes a user's access away. Owners can remove anyone;
// anyone can remove themselves (leave). The last owner can't go. The
// user's stars in the library, and the sync state and pending pushes of
// their devices for it, go too.
func (s *LibraryService) RemoveMember(ctx context.Context, callerID uuid.UUID, callerRole models.Role, libraryID, userID uuid.UUID) error {
	if callerID != userID && !callerRole.AtLeast(models.RoleOwner) {
		return apperror.Forbidden("only an owner can remove other members")
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockMembers(tx, libraryID); err != nil {
			return err
		}
		m, err := s.member(tx, libraryID, userID)
		if err != nil {
			return err
		}
		if m == nil {
			return apperror.NotFound("member not found")
		}
		if m.Role == models.RoleOwner {
			n, err := owners(tx, libraryID)
			if err != nil {
				return err
			}
			if n == 1 {
				return apperror.LastOwner()
			}
		}
		args := map[string]any{"library": libraryID, "user": userID}
		for _, q := range []string{
			`DELETE FROM library_members WHERE library_id = @library AND user_id = @user`,
			`DELETE FROM stars WHERE library_id = @library AND user_id = @user`,
			`DELETE FROM device_sync_states WHERE library_id = @library AND device_id IN (SELECT id FROM devices WHERE user_id = @user)`,
			`DELETE FROM push_outbox WHERE library_id = @library AND device_id IN (SELECT id FROM devices WHERE user_id = @user)`,
		} {
			if err := tx.Exec(q, args).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return wrapInternal(err, "failed to remove member")
	}
	return nil
}

func (r libraryRow) toDTO(quota int64) dto.Library {
	return dto.Library{
		ID:              r.ID,
		Name:            r.Name,
		RootDirectoryID: r.RootDirectoryID,
		Role:            r.Role,
		HeadSeq:         r.EventSeq,
		MinRetainedSeq:  r.MinRetainedSeq,
		RootHash:        r.RootHash,
		BytesUsed:       r.BytesUsed,
		QuotaBytes:      quota,
		Size:            r.Size,
		FileCount:       r.FileCount,
		Owner:           dto.UserSummary{ID: r.OwnerID, Name: r.OwnerName, Email: r.OwnerEmail},
		MemberCount:     r.MemberCount,
		CreatedAt:       r.CreatedAt.UTC(),
	}
}
