// Package merkle implements the gosync-merkle-v1 hashes defined in
// api/PROTOCOL.md §5. Clients compute the same values byte for byte, so
// any change here is a protocol change.
package merkle

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"sort"

	"github.com/google/uuid"
)

// Scheme names the hash encoding, as advertised at GET /meta/protocol.
const Scheme = "gosync-merkle-v1"

// Hash is a SHA-256 digest.
type Hash [sha256.Size]byte

// String returns the lowercase hex form used in the API.
func (h Hash) String() string { return hex.EncodeToString(h[:]) }

// ParseHash parses a 64-character lowercase hex digest.
func ParseHash(s string) (Hash, error) {
	var h Hash
	if len(s) != hex.EncodedLen(len(h)) {
		return h, fmt.Errorf("merkle: hash must be %d hex characters", hex.EncodedLen(len(h)))
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return h, fmt.Errorf("merkle: %w", err)
	}
	if h.String() != s {
		return h, fmt.Errorf("merkle: hash must be lowercase hex")
	}
	return h, nil
}

// Kind is the type byte of a directory entry.
type Kind byte

const (
	KindFile      Kind = 'F'
	KindDirectory Kind = 'D'
)

// Head is one current version of a file.
type Head struct {
	VersionID   uuid.UUID
	ContentHash Hash
}

// Entry is one live child of a directory.
type Entry struct {
	Kind Kind
	ID   uuid.UUID
	Name string // NFC UTF-8, at most 255 bytes
	Hash Hash
}

// FileHash hashes a file's current heads:
//
//	H("F" ‖ u32be(n) ‖ for each head sorted by version id: id[16] ‖ content_hash[32])
func FileHash(heads []Head) Hash {
	sorted := append([]Head(nil), heads...)
	sort.Slice(sorted, func(i, j int) bool {
		return bytes.Compare(sorted[i].VersionID[:], sorted[j].VersionID[:]) < 0
	})

	var buf bytes.Buffer
	buf.WriteByte(byte(KindFile))
	writeU32(&buf, len(sorted))
	for _, h := range sorted {
		buf.Write(h.VersionID[:])
		buf.Write(h.ContentHash[:])
	}
	return sha256.Sum256(buf.Bytes())
}

// DirHash hashes a directory's live children:
//
//	H("D" ‖ u32be(n) ‖ for each child sorted by id:
//	    kind[1] ‖ id[16] ‖ u16be(len(name)) ‖ name ‖ child_hash[32])
//
// It panics on a name longer than 65535 bytes, which input validation
// (255 bytes) rules out.
func DirHash(entries []Entry) Hash {
	sorted := append([]Entry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		return bytes.Compare(sorted[i].ID[:], sorted[j].ID[:]) < 0
	})

	var buf bytes.Buffer
	buf.WriteByte(byte(KindDirectory))
	writeU32(&buf, len(sorted))
	for _, e := range sorted {
		if len(e.Name) > math.MaxUint16 {
			panic("merkle: entry name too long")
		}
		buf.WriteByte(byte(e.Kind))
		buf.Write(e.ID[:])
		_ = binary.Write(&buf, binary.BigEndian, uint16(len(e.Name)))
		buf.WriteString(e.Name)
		buf.Write(e.Hash[:])
	}
	return sha256.Sum256(buf.Bytes())
}

// EmptyDirHash is the hash of a directory with no live children, which is
// also the root hash of a new library.
var EmptyDirHash = DirHash(nil)

func writeU32(buf *bytes.Buffer, n int) {
	if n > math.MaxUint32 {
		panic("merkle: too many entries")
	}
	_ = binary.Write(buf, binary.BigEndian, uint32(n))
}
