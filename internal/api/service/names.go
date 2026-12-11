package service

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"gosync/internal/api/apperror"
	"gosync/internal/config"
)

// validateName enforces PROTOCOL.md §1: NFC UTF-8, 1–255 bytes, no "/"
// or NUL, not "." or "..". Names that aren't NFC are rejected rather than
// normalized, so a client that forgot to normalize finds out instead of
// silently disagreeing with the server about its own file's name.
func validateName(name string) error {
	invalid := func(msg, rule string) error {
		return apperror.InvalidName(msg).WithDetail("field", "name").WithDetail("rule", rule)
	}
	switch {
	case name == "":
		return invalid("name must not be empty", "required")
	case len(name) > config.MaxNameBytes:
		return invalid("name must be at most 255 bytes", "max_bytes")
	case !utf8.ValidString(name):
		return invalid("name must be valid UTF-8", "utf8")
	case strings.ContainsAny(name, "/\x00"):
		return invalid(`name must not contain "/" or NUL`, "chars")
	case name == "." || name == "..":
		return invalid(`name must not be "." or ".."`, "reserved")
	case !norm.NFC.IsNormalString(name):
		return invalid("name must be NFC-normalized", "nfc")
	}
	return nil
}

// Pagination cursors are opaque to clients: base64url of a small JSON
// object.

func encodeCursor(v any) *string {
	data, _ := json.Marshal(v)
	s := base64.RawURLEncoding.EncodeToString(data)
	return &s
}

func decodeCursor(s string, v any) error {
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(data, v)
	}
	if err != nil {
		return apperror.BadRequest("invalid cursor").WithDetail("field", "cursor").WithDetail("rule", "format")
	}
	return nil
}
