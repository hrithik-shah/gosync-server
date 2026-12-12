package storage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// A Placer chooses the key a new object is stored under. Pool is one:
// the key it returns names the store that holds the object.
type Placer interface {
	Place(contentHash, key string) string
}

// Member is one store in a Pool.
type Member struct {
	Name     string // e.g. the bucket name: letters, digits, . and -
	Store    Storage
	Writable bool // false: a store being drained, still read and deleted from
}

// Pool spreads objects over several stores, such as S3 buckets, so
// storage can grow by adding stores without moving what's there. A
// pooled key is "store/<name>/<key>": every object remembers its store,
// whatever later changes to the pool. New objects go to a writable store
// picked by rendezvous hashing on their content hash, so adding a store
// moves only new writes onto it. Keys without the "store/" prefix (from
// before pooling) belong to the first member.
type Pool struct {
	members []Member
	byName  map[string]Storage
	write   []string
}

const poolPrefix = "store/"

var memberName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,61}[a-z0-9]$`)

func NewPool(members []Member) (*Pool, error) {
	p := &Pool{members: members, byName: map[string]Storage{}}
	for _, m := range members {
		if !memberName.MatchString(m.Name) {
			return nil, fmt.Errorf("storage: invalid store name %q", m.Name)
		}
		if _, dup := p.byName[m.Name]; dup {
			return nil, fmt.Errorf("storage: store %q listed twice", m.Name)
		}
		p.byName[m.Name] = m.Store
		if m.Writable {
			p.write = append(p.write, m.Name)
		}
	}
	if len(p.write) == 0 {
		return nil, errors.New("storage: no writable store")
	}
	return p, nil
}

// Place picks the store for an object with this content and returns its
// pooled key.
func (p *Pool) Place(contentHash, key string) string {
	best, bestScore := p.write[0], uint64(0)
	for _, name := range p.write {
		sum := sha256.Sum256([]byte(name + "\x00" + contentHash))
		if score := binary.BigEndian.Uint64(sum[:8]); score >= bestScore {
			best, bestScore = name, score
		}
	}
	return poolPrefix + best + "/" + key
}

// Legacy names the store that holds keys from before pooling.
func (p *Pool) Legacy() string { return p.members[0].Name }

// LegacyPrefix is what turns a pre-pooling key into a pooled one.
func (p *Pool) LegacyPrefix() string { return poolPrefix + p.Legacy() + "/" }

func (p *Pool) resolve(key string) (Storage, string, error) {
	rest, ok := strings.CutPrefix(key, poolPrefix)
	if !ok {
		return p.members[0].Store, key, nil
	}
	name, inner, ok := strings.Cut(rest, "/")
	if !ok {
		return nil, "", fmt.Errorf("storage: invalid key %q", key)
	}
	s, ok := p.byName[name]
	if !ok {
		return nil, "", fmt.Errorf("storage: key %q names store %q, which isn't configured", key, name)
	}
	return s, inner, nil
}

func (p *Pool) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	s, inner, err := p.resolve(key)
	if err != nil {
		return err
	}
	return s.Put(ctx, inner, r, size)
}

func (p *Pool) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	s, inner, err := p.resolve(key)
	if err != nil {
		return nil, err
	}
	return s.Open(ctx, inner, offset, length)
}

func (p *Pool) Delete(ctx context.Context, key string) error {
	s, inner, err := p.resolve(key)
	if err != nil {
		return err
	}
	return s.Delete(ctx, inner)
}

// Ping checks every store.
func (p *Pool) Ping(ctx context.Context) error {
	var errs []error
	for _, m := range p.members {
		if err := m.Store.Ping(ctx); err != nil {
			errs = append(errs, fmt.Errorf("store %s: %w", m.Name, err))
		}
	}
	return errors.Join(errs...)
}
