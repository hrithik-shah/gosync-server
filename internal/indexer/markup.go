package indexer

import (
	"context"
	"encoding/xml"
	"html"
	"io"
	"regexp"
)

var (
	// What a reader never sees: scripts, styles, comments.
	hidden = regexp.MustCompile(`(?is)<script\b.*?</script\s*>|<style\b.*?</style\s*>|<!--.*?-->`)
	// Elements that start a new line.
	blockTag = regexp.MustCompile(`(?i)</?(?:p|div|br|li|dd|dt|tr|td|th|h[1-6]|table|ul|ol|section|article|header|footer|nav|aside|blockquote|pre|title|figcaption)\b[^>]*>`)
	anyTag   = regexp.MustCompile(`<[^>]*>`)
)

// stripMarkup turns HTML or XML into its text. In XML, elements are
// separated by spaces; in HTML, inline elements run together, as a
// browser shows them.
func stripMarkup(s string, isXML bool) string {
	s = hidden.ReplaceAllString(s, " ")
	s = blockTag.ReplaceAllString(s, "\n")
	sep := ""
	if isXML {
		sep = " "
	}
	s = anyTag.ReplaceAllString(s, sep)
	return html.UnescapeString(s)
}

// xmlRules say which parts of an XML document are text.
type xmlRules struct {
	text   map[string]bool   // elements whose character data is text; nil for all
	skip   map[string]bool   // elements whose content isn't
	breaks map[string]bool   // elements that end a line
	spaces map[string]bool   // elements that stand for a space, or start a cell
	attrs  map[string]string // elements with an attribute that's text, such as a sheet's name
	html   bool              // XHTML: HTML's entities, and tolerate HTML's habits
}

// walkXML writes an XML document's text, by its rules, until the
// document ends or the writer is full.
func walkXML(ctx context.Context, r io.Reader, rules xmlRules, w *textWriter) error {
	lim := &xmlLimiter{r: r, full: w.Full, maxText: w.limit, maxTag: maxTagBytes}
	d := xml.NewDecoder(lim)
	if rules.html {
		d.Strict = false
		d.AutoClose = xml.HTMLAutoClose
		d.Entity = xml.HTMLEntity
	}
	inText, skipping := 0, 0
	for tokens := 0; !w.Full(); tokens++ {
		if tokens%4096 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if lim.cut {
				return nil // as much as is kept was read
			}
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			switch {
			case rules.skip[name]:
				skipping++
			case rules.text[name]:
				inText++
			}
			if rules.spaces[name] {
				w.Space()
			}
			if attr := rules.attrs[name]; attr != "" {
				for _, a := range t.Attr {
					if a.Name.Local == attr {
						w.Text(a.Value)
					}
				}
			}
		case xml.EndElement:
			name := t.Name.Local
			switch {
			case rules.skip[name]:
				skipping = max(skipping-1, 0)
			case rules.text[name]:
				inText = max(inText-1, 0)
			}
			if rules.breaks[name] {
				w.Break()
			}
		case xml.CharData:
			if skipping == 0 && (rules.text == nil || inText > 0) {
				w.Text(string(t))
			}
		}
	}
	return nil
}

// maxTagBytes is the longest tag read, attributes and all: a picture
// embedded in a page can be long, but not longer.
const maxTagBytes = 16 << 20

// xmlLimiter ends an XML document early: once the text is complete, or
// at a run of text long enough to complete it, or at a tag too long. An
// XML decoder holds a run of text, or a tag, in memory whole, so a
// document of one long run would otherwise be read into memory whole.
type xmlLimiter struct {
	r       io.Reader
	full    func() bool
	maxText int
	maxTag  int
	cut     bool // ended early

	inTag  bool
	run    int // bytes since the last < or >
	entity int // in text, bytes since an &; 0 outside one
}

func (l *xmlLimiter) Read(p []byte) (int, error) {
	if l.cut || l.full() {
		l.cut = true
		return 0, io.EOF
	}
	n, err := l.r.Read(p)
	for i, c := range p[:n] {
		l.run++
		switch {
		case c == '<':
			l.inTag, l.run, l.entity = true, 0, 0
		case c == '>':
			l.inTag, l.run = false, 0
		case l.inTag:
			if l.run > l.maxTag {
				l.cut = true
				return i, io.EOF
			}
		default:
			// An entity cut in two is an error: end after it.
			switch {
			case c == '&':
				l.entity = 1
			case l.entity > 0 && (c == ';' || l.entity > 32):
				l.entity = 0
			case l.entity > 0:
				l.entity++
			}
			if l.run > l.maxText && l.entity == 0 {
				l.cut = true
				return i + 1, io.EOF
			}
		}
	}
	return n, err
}
