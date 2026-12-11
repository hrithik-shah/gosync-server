package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/repository"
	"gosync/internal/database"
	"gosync/internal/models"
	"gosync/internal/storage"
)

type FileService struct {
	query   *repository.Query
	storage storage.Storage
}

func NewFileService(q *repository.Query, store storage.Storage) *FileService {
	return &FileService{query: q, storage: store}
}

// Upload creates a new file record with an initial version, storing the
// content bytes via the storage backend.
func (s *FileService) Upload(ctx context.Context, userID, directoryVersionID uuid.UUID, name string, content io.Reader) (dto.FileDTO, error) {

	// Ownership check on the target directory
	_, err := repository.Directory.WithContext(ctx).
		Where(repository.Directory.ID.Eq(directoryVersionID), repository.Directory.UserID.Eq(userID)).
		First()
	if err != nil {
		if database.IsNotFoundError(err) {
			return dto.FileDTO{}, apperror.NotFound("directory not found")
		}
		return dto.FileDTO{}, apperror.Internal("failed to look up directory", err)
	}

	// Confirm that the user does not already have a file with the same name in the target directory
	existingFile, err := repository.File.WithContext(ctx).
		Where(repository.File.DirectoryID.Eq(directoryID), repository.File.UserID.Eq(userID), repository.File.Name.Eq(name)).
		First()
	if err != nil && !database.IsNotFoundError(err) {
		return dto.FileDTO{}, apperror.Internal("failed to check for existing file", err)
	}
	if existingFile != nil {
		return dto.FileDTO{}, apperror.Conflict("a file with this name already exists in this directory")
	}

	// upload the file content to the storage backend while calculating its SHA256 hash
	fileID := uuid.New()
	versionID := uuid.New()
	storageKey := fmt.Sprintf("%s/%s", fileID, versionID)

	hasher := sha256.New()

	_, err = hasher.Write([]byte(name))
	if err != nil {
		return dto.FileDTO{}, apperror.Internal("failed to hash file name", err)
	}

	size, err := s.storage.StoreFile(storageKey, io.TeeReader(content, hasher))
	if err != nil {
		return dto.FileDTO{}, apperror.Internal("failed to store file content", err)
	}

	contentHash := hex.EncodeToString(hasher.Sum(nil))

	file := &models.File{
		ID:     fileID,
		UserID: userID,
	}

	// Use a transaction to ensure that the file, its initial version, and event are created atomically
	err = repository.Q.Transaction(func(tx *repository.Query) error {
		txCtx := tx.WithContext(ctx)

		// Create the file record
		if err := txCtx.File.Create(file); err != nil {
			if database.IsUniqueViolation(err) {
				return apperror.Conflict("a file with this name already exists in this directory")
			}
			return err
		}

		// Create the initial file version
		version := &models.FileVersion{
			ID:            versionID,
			FileID:        fileID,
			DirectoryID:   directoryID,
			Name:          name,
			VersionNumber: 1,
			StorageKey:    storageKey,
			SizeBytes:     size,
			ContentHash:   contentHash,
		}
		if err := txCtx.FileVersion.Create(version); err != nil {
			return err
		}

		if _, err := txCtx.File.Where(tx.File.ID.Eq(fileID)).
			Update(tx.File.CurrentVersionID, versionID); err != nil {
			return err
		}
		file.CurrentVersion = version

		// TODO: Update the Merkle hash of the parent directory and its ancestors

		// Create an event for the file creation
		event := &models.Event{
			Type:        models.EventTypeCreate,
			UserID:      userID,
			FileID:      &fileID,
			DirectoryID: &directoryID,
		}
		if err := txCtx.Event.Create(event); err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		_ = s.storage.DeleteFile(storageKey)
		var appErr *apperror.AppError
		if errors.As(err, &appErr) {
			return dto.FileDTO{}, appErr
		}
		return dto.FileDTO{}, apperror.Internal("failed to create file", err)
	}

	return dto.ToFileDTO(file), nil
}

func (s *FileService) GetMetadata(ctx context.Context, userID uuid.UUID, fileID uuid.UUID) (dto.FileDTO, error) {
	file, err := repository.File.WithContext(ctx).
		Where(repository.File.ID.Eq(fileID), repository.File.UserID.Eq(userID)).
		First()
	if err != nil {
		if database.IsNotFoundError(err) {
			return dto.FileDTO{}, apperror.NotFound("file not found")
		}
		return dto.FileDTO{}, apperror.Internal("failed to look up file", err)
	}

	return dto.ToFileDTO(file), nil
}

func (s *FileService) UpdateMetadata(ctx context.Context, userID uuid.UUID, fileID uuid.UUID, newName string) error {
	// TODO: Implement the logic to update the file's metadata, including name changes, and handle versioning if necessary.

	return nil
}
