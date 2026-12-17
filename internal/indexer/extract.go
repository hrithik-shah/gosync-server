// Package indexer reads the text of stored files, so search can look
// inside them (api/PROTOCOL.md §20.3). cmd/indexer runs it.
package indexer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Extractor reads text out of a file's content.
type Extractor struct {
	MaxFileSize int64  // the largest PDF or document read; text files are read in part
	MaxText     int    // the most text kept, in bytes
	PDFToText   string // the pdftotext command; "" reads no PDFs
	TempDir     string // where PDFs and documents are written while they're read; "" is the system's
}

// Result is a file's text, and what it was read as.
type Result struct {
	Format string // text, markup, pdf, docx, xlsx, pptx, odt, ods, odp or epub
	Text   string
	Note   string // something worth knowing, such as a PDF with no text
}

// Skipped means the content isn't something the extractor reads: an
// image, an archive, a file too large. It isn't tried again.
type Skipped struct {
	Format string // what it seems to be: a format above, or a media type
	Reason string
}

func (e *Skipped) Error() string { return e.Format + ": " + e.Reason }

// Unreadable means the content is in a format the extractor reads but
// couldn't be read: damaged, encrypted or malformed. Trying again won't
// help.
type Unreadable struct {
	Format string
	Err    error
}

func (e *Unreadable) Error() string { return e.Format + ": " + e.Err.Error() }
func (e *Unreadable) Unwrap() error { return e.Err }

// Reasons for skipping, which the indexer matches on.
const (
	ReasonNoPDFReader = "PDFs aren't read: pdftotext isn't installed"
	ReasonTooLarge    = "larger than INDEX_MAX_FILE_SIZE"
	ReasonUnsupported = "not a format the indexer reads"
)

const sniffSize = 8 << 10

// Extract reads the text of content of size bytes named name, from src.
// Errors other than *Skipped and *Unreadable come from reading src, or
// from ctx, and are worth retrying.
func (x *Extractor) Extract(ctx context.Context, name string, size int64, src io.ReadSeeker) (Result, error) {
	head := make([]byte, min(sniffSize, size))
	if _, err := io.ReadFull(src, head); err != nil {
		return Result{}, err
	}
	format := sniff(head, name)
	switch format {
	case "text", "markup":
		return x.readText(src, format, name)
	case "pdf", "zip":
		if size > x.MaxFileSize {
			return Result{}, &Skipped{Format: format, Reason: ReasonTooLarge}
		}
		if format == "pdf" && x.PDFToText == "" {
			return Result{}, &Skipped{Format: "pdf", Reason: ReasonNoPDFReader}
		}
		path, err := x.spool(src, size)
		if err != nil {
			return Result{}, err
		}
		defer os.Remove(path)
		if format == "pdf" {
			return x.readPDF(ctx, path)
		}
		return x.readZip(ctx, path)
	}
	return Result{}, &Skipped{Format: format, Reason: ReasonUnsupported}
}

// sniff says what content is from its first bytes, and its name.
func sniff(head []byte, name string) string {
	switch {
	case bytes.Contains(head[:min(len(head), 1024)], []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return "zip"
	case isText(head):
		ext := extension(name)
		if markupExts[ext] || xmlExts[ext] || looksLikeMarkup(head) {
			return "markup"
		}
		return "text"
	}
	if t, _, err := mime.ParseMediaType(http.DetectContentType(head)); err == nil && t != "application/octet-stream" {
		return t
	}
	return "binary"
}

func extension(name string) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return strings.ToLower(name[i+1:])
	}
	return ""
}

var (
	markupExts = map[string]bool{"html": true, "htm": true, "xhtml": true}
	xmlExts    = map[string]bool{"xml": true, "svg": true, "rss": true, "atom": true, "plist": true, "kml": true, "gpx": true}
)

func looksLikeMarkup(head []byte) bool {
	h := bytes.ToLower(bytes.TrimLeft(bytes.TrimPrefix(head, utf8BOM), " \t\r\n"))
	return bytes.HasPrefix(h, []byte("<!doctype html")) || bytes.HasPrefix(h, []byte("<html")) || bytes.HasPrefix(h, []byte("<?xml"))
}

var (
	utf8BOM    = []byte{0xEF, 0xBB, 0xBF}
	utf16LEBOM = []byte{0xFF, 0xFE}
	utf16BEBOM = []byte{0xFE, 0xFF}
)

// isText reports whether bytes look like text: no NULs (unless it's
// UTF-16 with a byte-order mark) and few control characters.
func isText(b []byte) bool {
	if bytes.HasPrefix(b, utf16LEBOM) || bytes.HasPrefix(b, utf16BEBOM) {
		return true
	}
	controls := 0
	for _, c := range b {
		switch {
		case c == 0:
			return false
		case c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f' && c != '\v' && c != 0x1b, c == 0x7f:
			controls++
		}
	}
	return controls*20 <= len(b)
}

// readText reads the start of a text or markup file.
func (x *Extractor) readText(src io.ReadSeeker, format, name string) (Result, error) {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return Result{}, err
	}
	limit := int64(x.MaxText) + utf8.UTFMax
	if format == "markup" {
		limit *= 4 // tags take room
	}
	raw, err := io.ReadAll(io.LimitReader(src, limit))
	if err != nil {
		return Result{}, err
	}
	text := decode(raw)
	if format == "markup" {
		text = stripMarkup(text, xmlExts[extension(name)])
	}
	return Result{Format: format, Text: clean(text, x.MaxText)}, nil
}

// decode turns bytes into text: UTF-8, UTF-16 with a byte-order mark, or
// else Windows-1252, which covers Latin-1.
func decode(b []byte) string {
	switch {
	case bytes.HasPrefix(b, utf8BOM):
		b = b[len(utf8BOM):]
	case bytes.HasPrefix(b, utf16LEBOM), bytes.HasPrefix(b, utf16BEBOM):
		be := b[0] == 0xFE
		b = b[2:]
		u := make([]uint16, len(b)/2)
		for i := range u {
			if be {
				u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
			} else {
				u[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
			}
		}
		return string(utf16.Decode(u))
	}
	// A rune cut off at the end of what was read doesn't make it not UTF-8.
	whole := b
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				whole = b[:len(b)-i]
			}
			break
		}
	}
	if utf8.Valid(whole) {
		return string(whole)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		if c >= 0x80 && c < 0xA0 {
			sb.WriteRune(cp1252[c-0x80])
		} else {
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

// cp1252 is what Windows-1252 has where Latin-1 has control characters.
var cp1252 = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

// clean tidies text for the index and its snippets: no control
// characters, one space between words, one line break between lines,
// and at most max bytes, cut between characters.
func clean(s string, max int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(min(len(s), max))
	space, newlines := false, 0
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == 0x2028 || r == 0x2029:
			newlines++
			continue
		case unicode.IsSpace(r):
			space = true
			continue
		case r == utf8.RuneError || r == 0xFEFF || unicode.IsControl(r):
			continue
		}
		sep := ""
		if b.Len() > 0 {
			switch {
			case newlines > 0:
				sep = "\n"
			case space:
				sep = " "
			}
		}
		space, newlines = false, 0
		if b.Len()+len(sep)+utf8.RuneLen(r) > max {
			break
		}
		b.WriteString(sep)
		b.WriteRune(r)
	}
	return b.String()
}

// spool copies the content to a temporary file, for formats read with
// random access or by another program.
func (x *Extractor) spool(src io.ReadSeeker, size int64) (string, error) {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(x.TempDir, "gosync-index-*")
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(src, size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("content ended after %d of %d bytes: %w", n, size, io.ErrUnexpectedEOF)
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// textWriter collects text up to a limit. Readers stop once it's full.
type textWriter struct {
	b     strings.Builder
	limit int
}

func newTextWriter(maxText int) *textWriter {
	// Room for what cleaning takes out: runs of spaces, blank lines.
	return &textWriter{limit: 2*maxText + utf8.UTFMax}
}

func (w *textWriter) Full() bool { return w.b.Len() >= w.limit }

func (w *textWriter) Text(s string) {
	if room := w.limit - w.b.Len(); room > 0 {
		if len(s) > room {
			s = s[:room]
		}
		w.b.WriteString(s)
	}
}

func (w *textWriter) Break() { w.Text("\n") }
func (w *textWriter) Space() { w.Text(" ") }
