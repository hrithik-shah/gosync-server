package indexer

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Limits on documents, which are zip files of XML: what a crafted file
// can make the indexer do.
const (
	maxZipEntries = 20_000
	maxParts      = 5_000
	maxPartBytes  = 512 << 20 // read from one part, however large it claims to be
)

// readZip reads an Office Open XML, OpenDocument or EPUB file. Other zip
// files are archives, which the indexer doesn't open.
func (x *Extractor) readZip(ctx context.Context, file string) (Result, error) {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return Result{}, &Unreadable{Format: "zip", Err: err}
	}
	defer zr.Close()
	if len(zr.File) > maxZipEntries {
		return Result{}, &Unreadable{Format: "zip", Err: fmt.Errorf("%d entries", len(zr.File))}
	}
	doc := zipDoc{files: map[string]*zip.File{}, ctx: ctx, w: newTextWriter(x.MaxText)}
	for _, f := range zr.File {
		doc.files[f.Name] = f
	}
	format := doc.format()
	var read func() error
	switch format {
	case "docx":
		read = doc.docx
	case "xlsx":
		read = doc.xlsx
	case "pptx":
		read = doc.pptx
	case "odt", "ods", "odp":
		read = doc.odf
	case "epub":
		read = doc.epub
	default:
		return Result{}, &Skipped{Format: "zip", Reason: ReasonUnsupported}
	}
	if err := read(); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, &Unreadable{Format: format, Err: err}
	}
	return Result{Format: format, Text: clean(doc.w.b.String(), x.MaxText)}, nil
}

type zipDoc struct {
	files map[string]*zip.File
	ctx   context.Context
	w     *textWriter
	parts int
}

var odfTypes = map[string]string{
	"application/vnd.oasis.opendocument.text":                  "odt",
	"application/vnd.oasis.opendocument.text-template":         "odt",
	"application/vnd.oasis.opendocument.spreadsheet":           "ods",
	"application/vnd.oasis.opendocument.spreadsheet-template":  "ods",
	"application/vnd.oasis.opendocument.presentation":          "odp",
	"application/vnd.oasis.opendocument.presentation-template": "odp",
}

// format says what kind of document the zip file is, or "".
func (d *zipDoc) format() string {
	if f := d.files["mimetype"]; f != nil {
		var mt []byte
		_ = d.read(f, func(r io.Reader) error {
			var err error
			mt, err = io.ReadAll(io.LimitReader(r, 200))
			return err
		})
		t := strings.TrimSpace(string(mt))
		if t == "application/epub+zip" {
			return "epub"
		}
		if f := odfTypes[t]; f != "" {
			return f
		}
	}
	switch {
	case d.files["word/document.xml"] != nil:
		return "docx"
	case d.files["xl/workbook.xml"] != nil:
		return "xlsx"
	case d.files["ppt/presentation.xml"] != nil:
		return "pptx"
	}
	return ""
}

// read opens a part, at most maxPartBytes of it, unless the time is up or
// the text is complete.
func (d *zipDoc) read(f *zip.File, fn func(io.Reader) error) error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	if d.parts++; d.parts > maxParts {
		return fmt.Errorf("more than %d parts", maxParts)
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	return fn(io.LimitReader(rc, maxPartBytes))
}

// walk reads a part's text by its rules; a missing part has none.
func (d *zipDoc) walk(name string, rules xmlRules) error {
	f := d.files[name]
	if f == nil || d.w.Full() {
		return nil
	}
	return d.read(f, func(r io.Reader) error { return walkXML(d.ctx, r, rules, d.w) })
}

// numbered lists the parts named prefix + a number + suffix, in number
// order: slide1.xml, slide2.xml, … slide10.xml.
func (d *zipDoc) numbered(prefix, suffix string) []string {
	type part struct {
		name string
		n    int
	}
	var parts []part
	for name := range d.files {
		if num, ok := strings.CutPrefix(name, prefix); ok {
			if num, ok = strings.CutSuffix(num, suffix); ok {
				if n, err := strconv.Atoi(num); err == nil {
					parts = append(parts, part{name, n})
				}
			}
		}
	}
	slices.SortFunc(parts, func(a, b part) int { return a.n - b.n })
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = p.name
	}
	return names
}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// Word: the body, then headers, footers, notes and comments.
func (d *zipDoc) docx() error {
	rules := xmlRules{text: set("t"), breaks: set("p", "br", "cr", "tr"), spaces: set("tab", "tc")}
	parts := []string{"word/document.xml"}
	for _, kind := range []string{"header", "footer"} {
		parts = append(parts, d.numbered("word/"+kind, ".xml")...)
	}
	parts = append(parts, "word/footnotes.xml", "word/endnotes.xml", "word/comments.xml")
	for _, p := range parts {
		if err := d.walk(p, rules); err != nil {
			return err
		}
	}
	return nil
}

// Excel: the sheets' names, then the text in the cells. Most files keep
// cells' text in sharedStrings.xml; others write it in the sheets.
func (d *zipDoc) xlsx() error {
	err := d.walk("xl/workbook.xml", xmlRules{text: set(), attrs: map[string]string{"sheet": "name"}, breaks: set("sheet")})
	if err != nil {
		return err
	}
	rules := xmlRules{text: set("t"), breaks: set("si", "is")}
	if d.files["xl/sharedStrings.xml"] != nil {
		return d.walk("xl/sharedStrings.xml", rules)
	}
	for _, p := range d.numbered("xl/worksheets/sheet", ".xml") {
		if err := d.walk(p, rules); err != nil {
			return err
		}
	}
	return nil
}

// PowerPoint: the slides in order, then the speaker notes.
func (d *zipDoc) pptx() error {
	rules := xmlRules{text: set("t"), breaks: set("p")}
	parts := append(d.numbered("ppt/slides/slide", ".xml"), d.numbered("ppt/notesSlides/notesSlide", ".xml")...)
	for _, p := range parts {
		if err := d.walk(p, rules); err != nil {
			return err
		}
		d.w.Break()
	}
	return nil
}

// OpenDocument: everything in content.xml is the document's text.
func (d *zipDoc) odf() error {
	return d.walk("content.xml", xmlRules{
		breaks: set("p", "h", "line-break", "table-row", "list-item"),
		spaces: set("s", "tab", "table-cell"),
	})
}

var epubRules = xmlRules{
	html:   true,
	skip:   set("head", "script", "style"),
	breaks: set("p", "div", "br", "li", "h1", "h2", "h3", "h4", "h5", "h6", "tr", "section", "blockquote", "pre"),
	spaces: set("td", "th"),
}

// EPUB: the book's pages in reading order, from its package file; or, if
// that can't be read, every page in name order.
func (d *zipDoc) epub() error {
	pages, err := d.epubSpine()
	if err != nil || len(pages) == 0 {
		pages = nil
		for name := range d.files {
			if ext := extension(name); ext == "xhtml" || ext == "html" || ext == "htm" {
				pages = append(pages, name)
			}
		}
		slices.Sort(pages)
	}
	for _, p := range pages {
		if err := d.walk(p, epubRules); err != nil {
			return err
		}
		d.w.Break()
	}
	return nil
}

var rootfile = regexp.MustCompile(`full-path\s*=\s*"([^"]+)"`)

func (d *zipDoc) epubSpine() ([]string, error) {
	f := d.files["META-INF/container.xml"]
	if f == nil {
		return nil, errors.New("no META-INF/container.xml")
	}
	var container []byte
	if err := d.read(f, func(r io.Reader) error {
		var err error
		container, err = io.ReadAll(io.LimitReader(r, 64<<10))
		return err
	}); err != nil {
		return nil, err
	}
	m := rootfile.FindSubmatch(container)
	if m == nil {
		return nil, errors.New("no rootfile")
	}
	opfName := string(m[1])
	opfFile := d.files[opfName]
	if opfFile == nil {
		return nil, fmt.Errorf("no %s", opfName)
	}
	var pkg struct {
		Items []struct {
			ID   string `xml:"id,attr"`
			Href string `xml:"href,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			IDRef string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}
	if err := d.read(opfFile, func(r io.Reader) error {
		return xml.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&pkg)
	}); err != nil {
		return nil, err
	}
	hrefs := map[string]string{}
	for _, it := range pkg.Items {
		hrefs[it.ID] = it.Href
	}
	var pages []string
	for _, ref := range pkg.Spine {
		href, err := url.PathUnescape(hrefs[ref.IDRef])
		if err != nil || href == "" {
			continue
		}
		pages = append(pages, path.Join(path.Dir(opfName), href))
	}
	return pages, nil
}
