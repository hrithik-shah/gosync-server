package service

import (
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// A library's storage counts against its owner of record: its earliest
// owner, the one libraries show as their owner (PROTOCOL.md §18.3). A
// user's usage is the total bytes_used of the libraries they are the
// owner of record of, and their quota caps it.

// ownerOf is SQL for the owner of record of the library whose ID is the
// SQL expression lib.
func ownerOf(lib string) string {
	return fmt.Sprintf(`(SELECT om.user_id FROM library_members om
		WHERE om.library_id = %s AND om.role = 'owner'
		ORDER BY om.created_at, om.user_id LIMIT 1)`, lib)
}

// usageSQL is a user's usage, for the user whose ID is the SQL expression
// u.id.
var usageSQL = `(SELECT COALESCE(sum(ul.bytes_used), 0)::bigint FROM libraries ul
	WHERE ul.id IN (SELECT library_id FROM library_members WHERE user_id = u.id AND role = 'owner')
	AND ` + ownerOf("ul.id") + ` = u.id)`

// ownerQuota is the account a library's storage counts against.
type ownerQuota struct {
	Owner uuid.UUID
	Quota int64 // effective: the account's own, or the default; 0 = unlimited
	Used  int64
}

// libraryOwnerQuota returns the owner of record of the library, their
// effective quota, and their usage. ok is false for a library without an
// owner, which only a library being deleted has.
func libraryOwnerQuota(db *gorm.DB, libraryID uuid.UUID, defaultQuota int64) (q ownerQuota, ok bool, err error) {
	var rows []ownerQuota
	err = db.Raw(`
		SELECT u.id AS owner, COALESCE(u.quota_bytes, @def) AS quota, `+usageSQL+` AS used
		FROM users u WHERE u.id = `+ownerOf("@lib"),
		map[string]any{"lib": libraryID, "def": defaultQuota}).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return ownerQuota{}, false, err
	}
	return rows[0], true, nil
}

// lockOwnerQuota serializes uploads that count against one account, in
// whichever of their libraries, for the rest of the transaction. It's an
// advisory lock, not the user's row: uploads already hold their library's
// row lock, and deleting a library locks the user's row first, so taking
// both rows here could deadlock with it.
func lockOwnerQuota(tx *gorm.DB, owner uuid.UUID) error {
	return tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('gosync-owner-quota:' || ?::text, 0))`, owner).Error
}
