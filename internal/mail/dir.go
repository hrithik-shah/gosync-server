package mail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"time"
)

// Dir writes each email to a file in a directory instead of sending it
// (MAIL_DIR), so development setups and tests can follow its links and
// read its codes. Files are named by when they were written, so they sort
// oldest first, and hold From, To and Subject lines, a blank line and the
// text, unencoded.
type Dir struct {
	dir  string
	from *mail.Address
	now  func() time.Time
}

func NewDir(dir, from string) (*Dir, error) {
	addr, err := mail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("sender %q: %w", from, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Dir{dir: dir, from: addr, now: time.Now}, nil
}

func (d *Dir) Send(_ context.Context, m Message) error {
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("recipient %q: %w", m.To, err)
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%s.txt", d.now().UnixNano(), hex.EncodeToString(suffix))
	text := "From: " + d.from.String() + "\nTo: " + to.Address + "\nSubject: " + m.Subject + "\n\n" + m.Body
	// Written aside and renamed, so a reader never sees half a message.
	tmp := filepath.Join(d.dir, "."+name)
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d.dir, name))
}
