package indexer

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func newExtractor() *Extractor {
	pdf, _ := exec.LookPath("pdftotext")
	return &Extractor{MaxFileSize: 10 << 20, MaxText: 1 << 20, PDFToText: pdf, TempDir: ""}
}

func extract(t *testing.T, x *Extractor, name string, data []byte) (Result, error) {
	t.Helper()
	return x.Extract(context.Background(), name, int64(len(data)), bytes.NewReader(data))
}

func wantText(t *testing.T, x *Extractor, name string, data []byte, format, text string) {
	t.Helper()
	res, err := extract(t, x, name, data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.Format != format || res.Text != text {
		t.Fatalf("%s: got %s %q, want %s %q", name, res.Format, res.Text, format, text)
	}
}

// zipOf makes a zip file of name, content pairs, in order.
func zipOf(t *testing.T, parts ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < len(parts); i += 2 {
		w, err := zw.Create(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(parts[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestText(t *testing.T) {
	x := newExtractor()
	wantText(t, x, "notes.md", []byte("# Plan\r\n\r\n\r\n\r\n- one\t\ttwo   three\r\n\x07bell\n"), "text",
		"# Plan\n- one two three\nbell")
	wantText(t, x, "empty.txt", nil, "text", "")
	// UTF-16 with a byte-order mark, and Windows-1252.
	wantText(t, x, "le.txt", []byte{0xFF, 0xFE, 'h', 0, 'i', 0, ' ', 0, 0xE9, 0}, "text", "hi é")
	wantText(t, x, "be.txt", []byte{0xFE, 0xFF, 0, 'o', 0, 'k'}, "text", "ok")
	wantText(t, x, "old.txt", []byte("caf\xe9 \x93quoted\x94 \x80"), "text", "café “quoted” €")
	wantText(t, x, "bom.txt", []byte("\xEF\xBB\xBFwith a BOM"), "text", "with a BOM")

	// Text is kept up to MaxText, cut between characters.
	small := &Extractor{MaxFileSize: 1 << 20, MaxText: 1000}
	res, err := extract(t, small, "long.txt", []byte(strings.Repeat("é", 5000)))
	if err != nil || len(res.Text) > 1000 || len(res.Text) < 990 || !utf8.ValidString(res.Text) {
		t.Fatalf("long text: %d bytes, %v", len(res.Text), err)
	}
	// A file far longer than that is read only in part.
	big := []byte(strings.Repeat("word ", 1<<20))
	res, err = extract(t, small, "huge.log", big)
	if err != nil || len(res.Text) != 999 {
		t.Fatalf("huge text: %d bytes, %v", len(res.Text), err)
	}
}

func TestMarkup(t *testing.T) {
	x := newExtractor()
	wantText(t, x, "page.html", []byte(`<!DOCTYPE html><html><head><title>The title</title>
		<style>body { color: red }</style><script>var x = "<p>no</p>";</script></head>
		<body><!-- a comment --><h1>Heading</h1><p>One <b>bo</b>ld &amp; &eacute;t&eacute;</p><div>Two</div></body></html>`),
		"markup", "The title\nHeading\nOne bold & été\nTwo")
	// Sniffed without the extension, too.
	wantText(t, x, "page", []byte("<html><body><p>Hi</p></body></html>"), "markup", "Hi")
	// In XML, elements are separate words.
	wantText(t, x, "data.xml", []byte(`<?xml version="1.0"?><r><a>alpha</a><b>beta</b></r>`), "markup", "alpha beta")
}

func TestSkipped(t *testing.T) {
	x := newExtractor()
	for _, c := range []struct {
		name, format, reason string
		data                 []byte
	}{
		{"photo.png", "image/png", ReasonUnsupported, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")},
		{"blob.bin", "binary", ReasonUnsupported, []byte{1, 2, 0, 3, 4, 0, 0, 5}},
		{"archive.zip", "zip", ReasonUnsupported, zipOf(t, "a.txt", "text in an archive")},
	} {
		_, err := extract(t, x, c.name, c.data)
		var s *Skipped
		if !errors.As(err, &s) || s.Format != c.format || s.Reason != c.reason {
			t.Fatalf("%s: got %v, want skipped %s: %s", c.name, err, c.format, c.reason)
		}
	}

	noPDF := &Extractor{MaxFileSize: 1 << 20, MaxText: 1 << 10}
	var s *Skipped
	if _, err := extract(t, noPDF, "a.pdf", []byte("%PDF-1.4\n...")); !errors.As(err, &s) || s.Reason != ReasonNoPDFReader {
		t.Fatalf("PDF without pdftotext: %v", err)
	}
	tiny := &Extractor{MaxFileSize: 100, MaxText: 1 << 10}
	if _, err := extract(t, tiny, "a.docx", zipOf(t, "word/document.xml", strings.Repeat("x", 500))); !errors.As(err, &s) || s.Reason != ReasonTooLarge {
		t.Fatalf("large document: %v", err)
	}
}

func TestUnreadable(t *testing.T) {
	x := newExtractor()
	var u *Unreadable
	if _, err := extract(t, x, "bad.docx", []byte("PK\x03\x04 not really a zip file")); !errors.As(err, &u) || u.Format != "zip" {
		t.Fatalf("damaged zip: %v", err)
	}
	broken := zipOf(t, "word/document.xml", `<w:document><w:body><w:p><w:t>cut off`)
	if _, err := extract(t, x, "cut.docx", broken); !errors.As(err, &u) || u.Format != "docx" {
		t.Fatalf("malformed XML: %v", err)
	}
}

const w = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

func TestDocx(t *testing.T) {
	doc := zipOf(t,
		"[Content_Types].xml", `<Types/>`,
		"word/document.xml", `<w:document `+w+`><w:body>
			<w:p><w:r><w:t>Quarterly</w:t></w:r><w:r><w:t xml:space="preserve"> report</w:t></w:r></w:p>
			<w:p><w:r><w:t>Name</w:t><w:tab/><w:t>Total</w:t></w:r><w:r><w:instrText>PAGE</w:instrText></w:r></w:p>
			<w:tbl><w:tr><w:tc><w:p><w:r><w:t>a1</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>b1</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
			</w:body></w:document>`,
		"word/header1.xml", `<w:hdr `+w+`><w:p><w:r><w:t>Confidential</w:t></w:r></w:p></w:hdr>`,
		"word/footnotes.xml", `<w:footnotes `+w+`><w:footnote><w:p><w:r><w:t>A footnote</w:t></w:r></w:p></w:footnote></w:footnotes>`,
	)
	wantText(t, newExtractor(), "report.docx", doc, "docx", "Quarterly report\nName Total\na1\nb1\nConfidential\nA footnote")
}

func TestXlsx(t *testing.T) {
	book := zipOf(t,
		"xl/workbook.xml", `<workbook><sheets><sheet name="Budget" sheetId="1"/><sheet name="Notes" sheetId="2"/></sheets></workbook>`,
		"xl/sharedStrings.xml", `<sst><si><t>Rent</t></si><si><r><t>Hea</t></r><r><t>ting</t></r></si></sst>`,
		"xl/worksheets/sheet1.xml", `<worksheet><sheetData><row><c t="s"><v>0</v></c><c><v>1200</v></c></row></sheetData></worksheet>`,
	)
	wantText(t, newExtractor(), "budget.xlsx", book, "xlsx", "Budget\nNotes\nRent\nHeating")

	// Text written in the sheets, as some programs do.
	inline := zipOf(t,
		"xl/workbook.xml", `<workbook><sheets><sheet name="S"/></sheets></workbook>`,
		"xl/worksheets/sheet2.xml", `<worksheet><sheetData><row><c t="inlineStr"><is><t>second</t></is></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet1.xml", `<worksheet><sheetData><row><c t="inlineStr"><is><t>first</t></is></c><c><v>7</v></c></row></sheetData></worksheet>`,
	)
	wantText(t, newExtractor(), "inline.xlsx", inline, "xlsx", "S\nfirst\nsecond")
}

func TestPptx(t *testing.T) {
	slide := func(text string) string {
		return `<p:sld><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>` + text + `</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	}
	deck := zipOf(t,
		"ppt/presentation.xml", `<p:presentation/>`,
		"ppt/slides/slide10.xml", slide("Ten"),
		"ppt/slides/slide2.xml", slide("Two"),
		"ppt/slides/slide1.xml", slide("One"),
		"ppt/notesSlides/notesSlide1.xml", slide("Say hello"),
	)
	wantText(t, newExtractor(), "deck.pptx", deck, "pptx", "One\nTwo\nTen\nSay hello")
}

func TestOpenDocument(t *testing.T) {
	odt := zipOf(t,
		"mimetype", "application/vnd.oasis.opendocument.text",
		"content.xml", `<office:document-content><office:body><office:text>
			<text:h>Minutes</text:h><text:p>Present:<text:s/>Ann<text:tab/>Bo</text:p><text:p>Line<text:line-break/>two</text:p>
			</office:text></office:body></office:document-content>`,
	)
	wantText(t, newExtractor(), "minutes.odt", odt, "odt", "Minutes\nPresent: Ann Bo\nLine\ntwo")

	ods := zipOf(t,
		"mimetype", "application/vnd.oasis.opendocument.spreadsheet",
		"content.xml", `<office:document-content><office:body><office:spreadsheet><table:table>
			<table:table-row><table:table-cell><text:p>Item</text:p></table:table-cell><table:table-cell><text:p>Cost</text:p></table:table-cell></table:table-row>
			</table:table></office:spreadsheet></office:body></office:document-content>`,
	)
	wantText(t, newExtractor(), "costs.ods", ods, "ods", "Item\nCost")
}

func TestEpub(t *testing.T) {
	page := func(title, text string) string {
		return `<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>` + title +
			`</title><style>p{}</style></head><body><h1>` + title + `</h1><p>` + text + `</p></body></html>`
	}
	book := zipOf(t,
		"mimetype", "application/epub+zip",
		"META-INF/container.xml", `<container><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OEBPS/content.opf", `<package><manifest>
			<item id="b" href="Text/b%20page.xhtml" media-type="application/xhtml+xml"/>
			<item id="a" href="Text/a.xhtml" media-type="application/xhtml+xml"/>
			</manifest><spine><itemref idref="b"/><itemref idref="a"/></spine></package>`,
		"OEBPS/Text/a.xhtml", page("Chapter two", "The end&nbsp;came."),
		"OEBPS/Text/b page.xhtml", page("Chapter one", "It began."),
	)
	wantText(t, newExtractor(), "book.epub", book, "epub", "Chapter one\nIt began.\nChapter two\nThe end came.")
}

// A document that inflates to far more than it is stops being read once
// the text is complete.
func TestZipBomb(t *testing.T) {
	var body strings.Builder
	body.WriteString(`<w:document ` + w + `><w:body><w:p><w:r><w:t>`)
	body.WriteString(strings.Repeat("aaaa ", 10<<20)) // 50 MB, a few KB compressed
	body.WriteString(`</w:t></w:r></w:p></w:body></w:document>`)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, _ := zw.CreateHeader(&zip.FileHeader{Name: "word/document.xml", Method: zip.Deflate})
	fw.Write([]byte(body.String()))
	zw.Close()
	if buf.Len() > 1<<20 {
		t.Fatalf("the test's bomb is %d bytes", buf.Len())
	}

	x := &Extractor{MaxFileSize: 10 << 20, MaxText: 4 << 10}
	start := time.Now()
	res, err := extract(t, x, "bomb.docx", buf.Bytes())
	if err != nil || len(res.Text) > 4<<10 || !strings.HasPrefix(res.Text, "aaaa aaaa") {
		t.Fatalf("bomb: %d bytes, %v", len(res.Text), err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("bomb took %s", d)
	}
}

// minimalPDF is a one-page PDF showing text, with a correct xref table.
func minimalPDF(text string) []byte {
	stream := fmt.Sprintf("BT /F1 24 Tf 72 720 Td (%s) Tj ET", text)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

func TestPDF(t *testing.T) {
	x := newExtractor()
	if x.PDFToText == "" {
		t.Skip("pdftotext isn't installed")
	}
	wantText(t, x, "letter.pdf", minimalPDF("Dear reader, hello from a PDF"), "pdf", "Dear reader, hello from a PDF")

	var u *Unreadable
	if _, err := extract(t, x, "broken.pdf", []byte("%PDF-1.4\nnot a real PDF at all")); !errors.As(err, &u) || u.Format != "pdf" {
		t.Fatalf("broken PDF: %v", err)
	}
	// Running out of time is worth another try, not a verdict.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	data := minimalPDF("late")
	if _, err := x.Extract(ctx, "late.pdf", int64(len(data)), bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestXMLLimiter(t *testing.T) {
	read := func(doc string, maxText, maxTag int) (string, bool) {
		t.Helper()
		lim := &xmlLimiter{r: strings.NewReader(doc), full: func() bool { return false }, maxText: maxText, maxTag: maxTag}
		data, err := io.ReadAll(lim)
		if err != nil {
			t.Fatal(err)
		}
		return string(data), lim.cut
	}
	// A run of text ends once it's long enough, but not inside an entity.
	if got, cut := read(`<a>aaaaaaaa&amp;bbbbbbbb</a>`, 10, 100); got != `<a>aaaaaaaa&amp;` || !cut {
		t.Fatalf("text run: %q, %v", got, cut)
	}
	// So does a tag too long.
	if got, cut := read(`<a>text</a><b x="`+strings.Repeat("y", 500)+`">more</b>`, 1000, 100); len(got) > 120 || !strings.HasPrefix(got, "<a>text</a><b") || !cut {
		t.Fatalf("long tag: %q, %v", got, cut)
	}
	// Anything shorter passes whole.
	doc := `<a b="c &gt; d">x &lt; y</a>`
	if got, cut := read(doc, 100, 100); got != doc || cut {
		t.Fatalf("short: %q, %v", got, cut)
	}

	// A document with a run of text longer than the text kept is read up to
	// where it's complete, with its entities whole.
	x := &Extractor{MaxFileSize: 10 << 20, MaxText: 1 << 10}
	run := strings.Repeat("a &amp; b ", 2000)
	res, err := extract(t, x, "run.docx", zipOf(t, "word/document.xml",
		`<w:document `+w+`><w:body><w:p><w:r><w:t>`+run+`</w:t></w:r></w:p></w:body></w:document>`))
	if err != nil || len(res.Text) < 1000 || !strings.HasPrefix(res.Text, "a & b a & b") {
		t.Fatalf("long run: %d bytes, %v", len(res.Text), err)
	}
}
