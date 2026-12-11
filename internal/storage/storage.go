// Package storage keeps file content as opaque objects: on local disk,
// or in any S3-compatible service such as Garage.
//
// Objects are written once and never overwritten: the caller picks a
// fresh key for every write (see api/PROTOCOL.md §10 for how blobs use
// this). Keys are slash-separated paths of letters, digits and . _ -.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// ErrNotFound means no object has the key.
var ErrNotFound = errors.New("storage: object not found")

type Storage interface {
	// Put stores exactly size bytes from r under key. It fails, storing
	// nothing readable, if r ends early.
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Open reads length bytes of the object from offset; length < 0
	// reads to the end.
	Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error)
	// Delete removes the object. Deleting a missing object is not an error.
	Delete(ctx context.Context, key string) error
	// Ping checks the storage is reachable and usable.
	Ping(ctx context.Context) error
}

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// checkKey rejects keys that aren't plain relative paths, so a key can
// never escape the local root or the S3 prefix.
func checkKey(key string) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("storage: invalid key %q", key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("storage: invalid key %q", key)
		}
	}
	return nil
}

func checkRange(offset int64) error {
	if offset < 0 {
		return fmt.Errorf("storage: negative offset %d", offset)
	}
	return nil
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }
func (emptyReader) Close() error             { return nil }
