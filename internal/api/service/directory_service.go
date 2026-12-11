package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"gosync/internal/api/repository"
	"gosync/internal/models"

	"github.com/google/uuid"
)

// CalculateMerkleHash calculates the Merkle hash from the supplied directory
// name, child directories and files.
func CalculateMerkleHash(
	name string,
	children []*models.Directory,
	files []*models.File,
) string {

	sort.Slice(children, func(i, j int) bool {
		return children[i].Name < children[j].Name
	})

	sort.Slice(files, func(i, j int) bool {
		return files[i].Name < files[j].Name
	})

	input := name

	for _, child := range children {
		input += child.MerkleHash
	}

	for _, file := range files {
		input += file.CurrentVersion.ContentHash
	}

	hash := sha256.Sum256([]byte(input))
	return hex.EncodeToString(hash[:])
}

// UpdateAncestorMerkleHashes recalculates the Merkle hash of a directory and
// all of its ancestors. Must be called inside an existing transaction.
func UpdateAncestorMerkleHashes(
	ctx context.Context,
	tx *repository.Query,
	directoryID uuid.UUID,
) error {

	currentID := directoryID

	for {
		directory, err := tx.Directory.WithContext(ctx).
			Where(tx.Directory.ID.Eq(currentID)).
			First()
		if err != nil {
			return err
		}

		children, err := tx.Directory.WithContext(ctx).
			Where(tx.Directory.ParentID.Eq(currentID)).
			Order(tx.Directory.Name).
			Find()
		if err != nil {
			return err
		}

		files, err := tx.File.WithContext(ctx).
			Where(tx.File.DirectoryID.Eq(currentID)).
			Order(tx.File.Name).
			Find()
		if err != nil {
			return err
		}

		// Populate CurrentVersion for each file.
		for _, file := range files {
			version, err := tx.FileVersion.WithContext(ctx).
				Where(tx.FileVersion.ID.Eq(file.CurrentVersionID)).
				First()
			if err != nil {
				return err
			}

			file.CurrentVersion = *version
		}

		hash := CalculateMerkleHash(
			directory.Name,
			children,
			files,
		)

		if _, err := tx.Directory.WithContext(ctx).
			Where(tx.Directory.ID.Eq(currentID)).
			Update(tx.Directory.MerkleHash, hash); err != nil {
			return err
		}

		if directory.ParentID == nil {
			break
		}

		currentID = *directory.ParentID
	}

	return nil
}
