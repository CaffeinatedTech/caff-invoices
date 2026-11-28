package banking

// A minimal PDF writer, so the parser's fixtures are generated rather than
// committed binaries.
//
// Why this exists at all, instead of committing a PDF:
//
//   - The real Westpac statement is gitignored because it contains a name, an
//     address, a BSB and an account number (AGENTS.md "Things that will bite you").
//     A parser tested only against it therefore cannot be tested in CI at all.
//   - A committed synthetic PDF is an opaque blob: nobody can see what makes it a
//     fixture, so nobody can extend it when a layout bug is found.
//
// Why handwritten PDF and not a library: the one library in the app renders
// invoices (internal/pdf) and does not produce a /Widths table for its font, and
// without /Widths every glyph's width reads as zero — measured, and it silently
// destroys the whole geometry approach, because a figure's right edge can no longer
// be computed. A ~120-line writer that emits a Type1 font with an explicit widths
// array is smaller than any dependency and puts the one thing that matters (real
// widths) in plain sight.
//
// The writer emits Helvetica with the AFM widths below, `Tj` runs positioned by
// `Tm`, and no compression, so a test failure can be read off the document.
import (
	"bytes"
	"fmt"
	"strconv"
)

// helveticaWidths are the AFM advance widths for Helvetica codes 32..126, in
// thousandths of an em. They are what makes a figure's right edge real.
var helveticaWidths = []int{
	278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
	1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
	333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556,
	556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584,
}

// widthOf returns the advance width of s in points at the given font size.
//
// It is the inverse of what the parser relies on: a test positions a figure so its
// right edge lands on a column, and this is how the left edge is computed. If this
// and the parser disagree, both are wrong in the same way and the test is
// worthless — which is why one test asserts the measured width of a known string
// against a third source (the library's own reading of the generated file).
func widthOf(s string, size float64) float64 {
	total := 0
	for i := 0; i < len(s); i++ {
		c := int(s[i])
		if c < 32 || c > 126 {
			c = '?'
		}
		total += helveticaWidths[c-32]
	}
	return float64(total) / 1000 * size
}

// pdfBuilder writes pages of absolutely positioned text.
type pdfBuilder struct {
	pages [][]string // each page is content-stream operators
	cur   bytes.Buffer
}

func newPDF() *pdfBuilder { return &pdfBuilder{} }

// text draws s with its left edge at x. Baseline is y, measured from the bottom.
func (b *pdfBuilder) text(x, y, size float64, s string) {
	b.cur.WriteString("BT /F1 " + trimNum(size) + " Tf " +
		trimNum(x) + " " + trimNum(y) + " Td (" + pdfEscape(s) + ") Tj ET\n")
}

// textRight draws s with its right edge at x — how a statement prints money.
func (b *pdfBuilder) textRight(x, y, size float64, s string) {
	b.text(x-widthOf(s, size), y, size, s)
}

// newPage ends the current page, if any.
func (b *pdfBuilder) newPage() {
	if b.cur.Len() > 0 {
		b.pages = append(b.pages, []string{b.cur.String()})
		b.cur.Reset()
	}
}

// bytes assembles the document.
func (b *pdfBuilder) bytes() []byte {
	b.newPage()
	if len(b.pages) == 0 {
		b.pages = append(b.pages, []string{""})
	}

	// Object 1 catalog, 2 pages tree, 3 font, then per page: page object and content.
	fontObj := 3
	firstPage := 4
	pageCount := len(b.pages)
	totalObjs := fontObj + pageCount*2
	objs := make([]string, totalObjs+1) // 1-based

	kids := ""
	for i := 0; i < pageCount; i++ {
		kids += strconv.Itoa(firstPage+i*2) + " 0 R "
	}
	objs[1] = "<< /Type /Catalog /Pages 2 0 R >>"
	objs[2] = "<< /Type /Pages /Kids [" + kids + "] /Count " + strconv.Itoa(pageCount) + " >>"
	objs[fontObj] = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 32 /LastChar " +
		strconv.Itoa(31+len(helveticaWidths)) + " /Widths " + helveticaWidthArray() + " >>"

	for i, page := range b.pages {
		pageObj := firstPage + i*2
		contentObj := pageObj + 1
		objs[pageObj] = "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] " +
			"/Resources << /Font << /F1 3 0 R >> >> /Contents " + strconv.Itoa(contentObj) + " 0 R >>"
		content := page[0]
		objs[contentObj] = "<< /Length " + strconv.Itoa(len(content)) + " >>\nstream\n" + content + "endstream"
	}

	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, totalObjs+1)
	for n := 1; n <= totalObjs; n++ {
		offsets[n] = out.Len()
		out.WriteString(strconv.Itoa(n) + " 0 obj\n" + objs[n] + "\nendobj\n")
	}
	xref := out.Len()
	out.WriteString("xref\n0 " + strconv.Itoa(totalObjs+1) + "\n")
	out.WriteString("0000000000 65535 f \n")
	for n := 1; n <= totalObjs; n++ {
		out.WriteString(fmt.Sprintf("%010d 00000 n \n", offsets[n]))
	}
	out.WriteString("trailer\n<< /Size " + strconv.Itoa(totalObjs+1) + " /Root 1 0 R >>\n")
	out.WriteString("startxref\n" + strconv.Itoa(xref) + "\n%%EOF\n")
	return out.Bytes()
}

func helveticaWidthArray() string {
	var b bytes.Buffer
	b.WriteString("[")
	for i, w := range helveticaWidths {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(strconv.Itoa(w))
	}
	b.WriteString("]")
	return b.String()
}

// pdfEscape escapes the three characters that end or nest a literal string.
func pdfEscape(s string) string {
	var b bytes.Buffer
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '(', ')':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// trimNum formats a coordinate without a trailing ".000000".
func trimNum(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }
