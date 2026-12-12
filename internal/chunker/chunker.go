// Package chunker implements gosync-fastcdc-v1, the content-defined
// chunking every gosync client uses to split files (api/PROTOCOL.md §13).
//
// It is FastCDC with normalized chunking over a 32-bit gear hash. All
// parameters are fixed, so every implementation cuts a file at exactly
// the same places and identical content is stored once. The shared test
// vectors in api/testdata/cdc_vectors.json pin the behaviour.
//
// The server never chunks. This package is the reference implementation:
// it generates the test vectors and drives the reference client.
package chunker

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
)

const (
	// Scheme names this algorithm and its parameters. Changing anything
	// below is a new scheme.
	Scheme = "gosync-fastcdc-v1"

	MinSize = 256 << 10 // no chunk but a file's last is shorter
	AvgSize = 1 << 20   // where the cut condition loosens
	MaxSize = 4 << 20   // no chunk is longer

	// MaskS applies before AvgSize (22 bits: cuts are rare), MaskL after
	// it (18 bits: cuts are common). Both are the hash's high bits, which
	// depend on the most input.
	MaskS uint32 = (1<<22 - 1) << 10
	MaskL uint32 = (1<<18 - 1) << 14

	gearSeed = "gosync-cdc-v1"
)

// Gear is the gear table: entry i is the first 4 bytes, big-endian, of
// SHA-256("gosync-cdc-v1" || byte(i)).
var Gear = func() (g [256]uint32) {
	for i := range g {
		sum := sha256.Sum256(append([]byte(gearSeed), byte(i)))
		g[i] = binary.BigEndian.Uint32(sum[:4])
	}
	return g
}()

// Cut returns the length of the chunk that starts data. data must hold
// everything left of the file, or at least MaxSize bytes of it.
//
// The hash starts at zero at offset MinSize: the first MinSize bytes of a
// chunk are never examined.
func Cut(data []byte) int {
	n := len(data)
	if n <= MinSize {
		return n
	}
	if n > MaxSize {
		n = MaxSize
	}
	normal := min(n, AvgSize)
	var h uint32
	i := MinSize
	for ; i < normal; i++ {
		h = h<<1 + Gear[data[i]]
		if h&MaskS == 0 {
			return i + 1
		}
	}
	for ; i < n; i++ {
		h = h<<1 + Gear[data[i]]
		if h&MaskL == 0 {
			return i + 1
		}
	}
	return n
}

// Chunk is one piece of a stream.
type Chunk struct {
	Offset int64
	Data   []byte // valid until the next call to Next
}

// Chunker splits a stream into chunks.
type Chunker struct {
	r   io.Reader
	buf []byte
	beg int // start of unconsumed data in buf
	end int // end of data in buf
	off int64
	eof bool
}

// New returns a Chunker reading r.
func New(r io.Reader) *Chunker {
	return &Chunker{r: r, buf: make([]byte, 2*MaxSize)}
}

// Next returns the next chunk, or io.EOF after the last. An empty stream
// has no chunks.
func (c *Chunker) Next() (Chunk, error) {
	if err := c.fill(); err != nil {
		return Chunk{}, err
	}
	if c.beg == c.end {
		return Chunk{}, io.EOF
	}
	n := Cut(c.buf[c.beg:c.end])
	ch := Chunk{Offset: c.off, Data: c.buf[c.beg : c.beg+n]}
	c.beg += n
	c.off += int64(n)
	return ch, nil
}

// fill makes sure at least MaxSize bytes are buffered, unless the stream
// ends first.
func (c *Chunker) fill() error {
	if c.eof || c.end-c.beg >= MaxSize {
		return nil
	}
	if c.beg > 0 {
		c.end = copy(c.buf, c.buf[c.beg:c.end])
		c.beg = 0
	}
	for c.end < len(c.buf) && c.end < MaxSize {
		n, err := c.r.Read(c.buf[c.end:])
		c.end += n
		if errors.Is(err, io.EOF) {
			c.eof = true
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Ref names one chunk of a file, as a version's chunk list does.
type Ref struct {
	Hash   [32]byte
	Offset int64
	Size   int64
}

// Split chunks data in memory and hashes each chunk.
func Split(data []byte) []Ref {
	var refs []Ref
	for off := 0; off < len(data); {
		n := Cut(data[off:])
		refs = append(refs, Ref{Hash: sha256.Sum256(data[off : off+n]), Offset: int64(off), Size: int64(n)})
		off += n
	}
	return refs
}
