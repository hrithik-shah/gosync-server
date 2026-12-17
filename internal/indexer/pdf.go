package indexer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"unicode/utf8"
)

// readPDF reads a PDF's text with poppler's pdftotext, in its own
// process: a damaged or crafted PDF can crash it, or run it out of time,
// without harming the indexer.
func (x *Extractor) readPDF(ctx context.Context, file string) (Result, error) {
	cmd := exec.CommandContext(ctx, x.PDFToText, "-q", "-enc", "UTF-8", "-nopgbrk", "-eol", "unix", file, "-")
	var stderr limitedBuffer
	stderr.limit = 2 << 10
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return Result{}, &Skipped{Format: "pdf", Reason: ReasonNoPDFReader}
		}
		return Result{}, err
	}
	// Read what's kept, and stop it there: a long PDF needn't be read to
	// its end.
	raw, readErr := io.ReadAll(io.LimitReader(stdout, int64(2*x.MaxText+utf8.UTFMax)))
	cut := len(raw) >= 2*x.MaxText
	if cut {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return Result{}, fmt.Errorf("pdftotext: %w", ctx.Err())
	}
	if readErr != nil {
		return Result{}, readErr
	}
	if waitErr != nil && !cut {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		return Result{}, &Unreadable{Format: "pdf", Err: fmt.Errorf("pdftotext: %s", msg)}
	}
	res := Result{Format: "pdf", Text: clean(decode(raw), x.MaxText)}
	if res.Text == "" {
		res.Note = "no text: scanned pages or pictures"
	}
	return res, nil
}

// limitedBuffer keeps the first limit bytes written to it.
type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
