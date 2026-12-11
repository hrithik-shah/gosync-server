package storage

import (
	"errors"
	"io"
)

type Storage struct {
	// Add fields for the Garage struct here
}

func NewStorage() *Storage {
	return &Storage{
		// Initialize fields for the Garage struct here
	}
}

func (s *Storage) StoreFile(key string, data io.Reader) (size int64, err error) {
	// Implement the logic to store data in the garage
	return 0, errors.New("Not implemented")
}

func (s *Storage) RetrieveFile(key string) (data io.ReadCloser, err error) {
	// Implement the logic to retrieve data from the garage
	return nil, errors.New("Not implemented")
}

func (s *Storage) DeleteFile(key string) error {
	// Implement the logic to delete data from the garage
	return errors.New("Not implemented")
}
