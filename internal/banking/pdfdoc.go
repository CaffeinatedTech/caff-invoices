package banking

// The geometry layer: turning a PDF page into visual rows of words, and turning a
// header row into money columns.
//
// This is the part the prototype proved and the part every other rule depends on,
// so it is kept apart from the Westpac-specific parse. It knows nothing about
// Westpac except the three column names, which are the words a bank prints above
// its money columns.
//
// Why coordinates and not text: a statement's font is not monospace, so
// pdftotext-style fixed-width output drifts. The prototype's measurements are in
// docs/research/bank-statement-parsing.md §6 — a table row's cells arrive as
// separate drawn runs, and the only stable anchor is where each glyph was drawn.
//
// Why words and not glyphs: a money figure is drawn as one run per character in
// some PDFs and as one run for the whole figure in others. Clustering glyphs by
// horizontal gap reconstructs the token either way, which is why the same code
// reads the real statement and a generated fixture.
//
// The two tolerances are derived from the page's own font size rather than
// hardcoded in points. The PDF library reports coordinates in a scaled user space
// whose factor is not fixed (a 595pt page arrives as ~8260 units in one document
// and 595 in another), so a tolerance in points would be wrong on one of them. An
// em is an em in any scale.

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dslipak/pdf"
)

const (
	// maxPageGlyphs bounds the number of drawn text runs a single page may contain. A dense
	// statement page draws a few hundred; ten thousand is two orders of magnitude of headroom
	// and still small enough that the row clustering below stays fast.
	maxPageGlyphs = 10_000
	// maxPageTextBytes bounds the characters a page may carry. A statement page is a few
	// kilobytes of text; 256 KiB is generous for a dense A4 table and refuses the sizes a
	// decompression bomb produces.
	maxPageTextBytes = 256 << 10
	// maxPageContentBytes bounds a page's content stream as *decoded* — the bytes the PDF
	// library inflates, lexes and interprets before a single glyph exists. The two bounds
	// above are applied to the result of that work, so they cannot stop it: measured in
	// docs/reviews/M14-review.md P-F2, an 8,859-byte upload whose stream inflated to
	// 3.4 MB cost 93 MiB of allocation before maxPageGlyphs fired, a 2.6 MB upload cost
	// 15.7 GB and 68 s, and the 8 MiB upload cap is no help because the deflate ratio, not
	// the wire size, is the amplifier.
	//
	// 1 MiB cannot refuse a real statement page. The committed synthetic statement's three
	// content streams are 3,954, 2,396 and 5,510 bytes *decoded*; a 40-page / 800-row
	// synthetic statement is 4,765 bytes of content per page; and the real eStatement is the
	// same order. A page dense enough to reach maxPageGlyphs (10,000 text runs) costs 34–91
	// bytes of operators per run in statement shape — the minimum is what a bare
	// `BT /F1 8 Tf x y Td (…) Tj ET` costs with a two-character string, and a full
	// `q … cm BT … Tm … Tj ET Q` form with a description-length string measures 91 B — so
	// 10,000 runs is 0.34–0.87 MiB. The two bounds therefore do *not* agree: the 1 MiB bound
	// binds first, above roughly 31,000 minimal runs (or ~11,500 at the 91 B end). That is
	// fine, and it is why the constant does not change: a real statement page is 2.4–5.5 KB
	// of content, so 1 MiB is 190–400× headroom, and a page that exceeds it is not a
	// statement whatever its run count. Refusing it here costs nothing legitimate.
	// (docs/reviews/M14-review.md F3, and round 2's F6: earlier versions of this comment
	// claimed the bounds agree at ~300 KiB, or that the minimal run is 53 B, and both were
	// wrong by the measurements above.)
	maxPageContentBytes = 1 << 20
	// maxStreamColumns bounds a /DecodeParms /Columns value. The PNG predictor's row
	// buffers are the one place a *filter parameter* — a number the uploader writes — is
	// turned into an allocation inside the library, before any bound of ours can see the
	// bytes: read.go's applyFilter does `make([]byte, 1+columns)` twice, so a 519-byte
	// upload declaring Columns 8589934592 allocated 16 GiB (docs/reviews/M14-review.md
	// round 2, F3).
	//
	// 64 KiB is generous rather than tight, because the legitimate use of a predictor is an
	// image, and an image is not something this parser reads. A statement's *content* stream
	// never carries one: the fixture and the real eStatement are plain FlateDecode, and a
	// re-saved document might add `/Predictor 12` at most. At the bound the two row buffers
	// cost 128 KiB, which is the same order as one page's content — bounded, and small
	// enough that a page cannot be made expensive with a filter parameter.
	maxStreamColumns = 64 << 10
)

// glyph is one drawn text run, in the page's own coordinate space. Y grows
// upward, so a row higher on the page has a larger Y.
type glyph struct {
	text   string
	x0, x1 float64
	y      float64
}

// word is a run of glyphs with no significant gap between them. x1 is the right
// edge, which is what money columns are matched on.
type word struct {
	text   string
	x0, x1 float64
}

// textRow is one visual line: words left to right, all at the same baseline.
type textRow struct {
	y     float64
	words []word
}

// text joins the row's words with single spaces. It is what the summary and
// header readers scan, and it is only ever used for text matching — never for
// column assignment, which uses word edges.
func (r textRow) text() string {
	var b strings.Builder
	for i, w := range r.words {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w.text)
	}
	return b.String()
}

// pdfPage is one page's rows in reading order (top to bottom).
type pdfPage struct {
	number int
	rows   []textRow
}

// glyphRows groups a page's glyphs into visual rows and words.
//
// Row clustering: the tolerance is a small fraction of the page's largest font.
// Glyphs on one visual line share an exact baseline in every statement measured
// (delta 0), while adjacent lines are at least one leading apart, so a tight
// tolerance is both safe and scale-independent. A generous one merges a heading
// with the line beneath it, which is how "Account Name" ends up glued to
// "Westpac Business One".
//
// Word clustering: split where the horizontal gap exceeds a small fraction of an
// em. Inter-letter gaps are zero for a drawn run and a fraction of a point for
// positioned glyphs, while a word space is a quarter of an em or more. Explicit
// space glyphs are dropped and act as separators, so both ways of drawing a space
// produce the same word boundaries.
func glyphRows(page pdf.Page, number int, budget *decodeBudget) ([]textRow, error) {
	// The content streams are checked *before* page.Content() is called, because
	// Content() is where the library inflates the stream, lexes it and materialises every
	// glyph. Everything below this point — the glyph bound, the text bound, the geometry —
	// only ever sees the result of that work, which is why none of them can stop it.
	//
	// glyphRows is the only function that calls Content(), so this is the one gate that
	// every page has to pass; a future caller cannot reach the library without it.
	//
	// budget is the *document's* decode allowance, not this page's. Charging per page alone
	// let a 61 KB upload declare 200 pages of 16 fonts at ~0.8 MiB each — 165 MiB of decode
	// and 1065 MB allocated in 2 s, every page individually inside its own 1 MiB bound
	// (docs/reviews/M14-review-round3.md, measured). The allowance is therefore shared by
	// every page, so the cost of a document is bounded by the document, exactly like the
	// page walk and the glyph count are.
	streams, err := contentStreams(page, number, budget)
	if err != nil {
		return nil, err
	}
	// Content() also runs the same library lexer over every font's /ToUnicode stream, via
	// charmapEncoding -> readCmap -> Interpret, so those streams are a second way into the
	// same endless loop. They pass the identical gate, one line above, before Content().
	if err := guardFontStreams(page, number, budget); err != nil {
		return nil, err
	}
	if len(streams) == 0 {
		// A page with no content carries no rows. It must not fall through to Content(),
		// which loops for ever on a null /Contents: the library's lexer asks its reader
		// for a byte, gets a non-EOF error, and treats it as a newline — so it fills a
		// page with text that never ends.
		return nil, nil
	}

	texts := page.Content().Text
	if len(texts) == 0 {
		return nil, nil
	}
	// A page's text is bounded before it is turned into strings and rows.
	//
	// This is the mitigation F7.10's comment claims but did not have: the PDF library inflates
	// content streams with no size limit, so a small upload becomes an arbitrarily large glyph
	// list (measured: a 4 KB upload expanded to 1 MiB of text and cost 458 GB of allocation
	// over two minutes, because glyphs were joined with `+=` and rows were copied). The upload
	// cap bounds bytes on the wire, not this. Refusing a page that claims more text than a
	// statement could hold turns an out-of-memory into a parse error the owner can read.
	if len(texts) > maxPageGlyphs {
		return nil, fmt.Errorf("banking: this page draws %d text runs, which is more than a statement can contain (%d)",
			len(texts), maxPageGlyphs)
	}
	total := 0
	for _, t := range texts {
		total += len(t.S)
		if total > maxPageTextBytes {
			return nil, fmt.Errorf("banking: this page's text is larger than a statement can contain (%d bytes)", maxPageTextBytes)
		}
	}

	var maxSize float64
	for _, t := range texts {
		if t.FontSize > maxSize {
			maxSize = t.FontSize
		}
	}
	if maxSize <= 0 {
		// A page with no usable font metric cannot be parsed by geometry. Fall back to
		// a nominal em so the tolerance is still sane rather than zero.
		maxSize = 10
	}
	yTol := 0.05 * maxSize // baseline jitter only
	xTol := 0.15 * maxSize // an inter-word space is ~0.25em

	glyphs := make([]glyph, 0, len(texts))
	for _, t := range texts {
		if t.S == "" || t.S == "\n" {
			continue
		}
		glyphs = append(glyphs, glyph{text: t.S, x0: t.X, x1: t.X + t.W, y: t.Y})
	}
	if len(glyphs) == 0 {
		return nil, nil
	}
	// Top of the page first. The library's Y grows upward, so descending Y is
	// reading order; X ascending within a line is left to right.
	sort.SliceStable(glyphs, func(i, j int) bool {
		if glyphs[i].y != glyphs[j].y {
			return glyphs[i].y > glyphs[j].y
		}
		return glyphs[i].x0 < glyphs[j].x0
	})

	var rows []textRow
	var current []glyph
	flush := func() {
		if len(current) == 0 {
			return
		}
		if r, ok := buildRow(current, xTol); ok {
			rows = append(rows, r)
		}
		current = nil
	}
	for _, g := range glyphs {
		if len(current) > 0 && abs(g.y-current[0].y) > yTol {
			flush()
		}
		current = append(current, g)
	}
	flush()
	return rows, nil
}

// contentStreams returns the streams a page's /Contents names, having refused anything
// the geometry layer cannot read safely.
//
// It is the first of four lines between an upload and an unbounded loop in the library,
// and it applies the first three; the fourth is the page walk's deadline in westpac_pdf.go.
// In order:
//
//  1. the *shape* of /Contents — must be a stream or a non-empty array of streams;
//  2. the *filter* — must be one the library implements, or it panics;
//  3. the *stream itself* — must decode cleanly (corruptedContent) and must not leave a
//     delimiter open (malformedContent), because either one strands the lexer;
//  4. the *deadline* — maxParseTime, the net under the other three.
//
// A statement page names one stream, or an array of streams, and nothing else. Every
// other shape is untrusted structure rather than a document, and the library mishandles
// all of them: page.go:760 acknowledges one endless-loop variant of /Contents (an array
// of references) and fixes only that one. Measured here: /Contents naming the page
// itself, the catalog, the pages node, a dictionary, a name, an integer or an empty
// array each made Content() spin for ever on a 435-byte upload, because readContent gets
// a reader that fails with "stream not present" and the lexer re-reads a fabricated
// newline without ever seeing EOF. Nothing panics, so Parse's recover cannot help.
//
// The refusal names the page, because the owner sees this sentence in place of an
// import: "page 2 could not be read" is actionable, a stack trace is not.
//
// A blank page returns no streams rather than an error: a cover sheet or a separator page
// is a legitimate document, and the movement and total checks are what catch a statement
// whose real rows went missing. A page that names /Contents as null, or as an empty
// array, is not blank — it is malformed — and both are refused.
func contentStreams(page pdf.Page, number int, budget *decodeBudget) ([]pdf.Value, error) {
	contents := page.V.Key("Contents")
	var streams []pdf.Value
	switch contents.Kind() {
	case pdf.Null:
		// A page that does not name /Contents at all is blank, and a blank page is a
		// legitimate document (a cover sheet), so it carries no rows rather than
		// failing. A page that names it as null is malformed, not blank: the two are
		// indistinguishable through Key() — both read as a null Value — so the key list
		// is what tells them apart.
		if slices.Contains(page.V.Keys(), "Contents") {
			return nil, notATextStream(number)
		}
		return nil, nil
	case pdf.Stream:
		streams = []pdf.Value{contents}
	case pdf.Array:
		if contents.Len() == 0 {
			// An array that names no stream is not a blank page — a blank page omits the
			// key — it is a page claiming content it does not have, and it is the empty
			// array the library loops on. Refuse it rather than treating it as blank.
			return nil, notATextStream(number)
		}
		streams = make([]pdf.Value, 0, contents.Len())
		for i := 0; i < contents.Len(); i++ {
			streams = append(streams, contents.Index(i))
		}
	default:
		return nil, notATextStream(number)
	}

	guard := pageStreamGuard{number: number, budget: budget}
	for _, s := range streams {
		if s.Kind() != pdf.Stream {
			return nil, notATextStream(number)
		}
		if err := guard.check(s, contentStream); err != nil {
			return nil, err
		}
	}
	return streams, nil
}

// The streams the PDF library interprets on our behalf, and therefore the streams that
// must pass the gate below before Content() can be called. This list is the whole of it,
// and it is written down because the last two rounds of review each found a stream that
// everyone had forgotten:
//
//   - /Contents, one stream or an array of them, lexed by page.Content() ->
//     readContent -> Interpret. Guarded by contentStreams.
//   - each font's /ToUnicode, lexed by readCmap -> Interpret, reached from Content() the
//     moment a `Tf` operator selects a font whose /Encoding is /Identity-H or absent, or
//     whose /Encoding is a dictionary. Guarded by guardFontStreams. This is the one a
//     real-world document has (anything re-saved or "printed to PDF" embeds subset fonts
//     with a /ToUnicode), and it hung for 5 s on an 801-byte upload before it was guarded.
//
// What is NOT on the list, and why: /XObject images are never handed to Interpret by
// this library — page.readContent ignores the `Do` operator entirely, so an image stream
// is never inflated, never lexed and never a hang. If a future library version (or a
// future caller) starts interpreting another stream, it must be added here and passed
// through pageStreamGuard.check, which is the one gate.

// streamSubject names a guarded stream in a refusal sentence, so the owner reads which
// part of the page failed rather than a generic "malformed".
type streamSubject string

const (
	contentStream   streamSubject = "content"
	toUnicodeStream streamSubject = "font character map"
	maxPageFonts                  = 16
)

// pageStreamGuard applies every check this package has to the streams the library will
// interpret, and charges what they decode to against one page-sized budget.
//
// It is a *single* gate on purpose: /Contents and each font's /ToUnicode take the same
// path (checkStreamFilter, decodedContent, unbalancedDelimiter, the size bound), so a
// fix to one cannot miss the other, and a stream device added in future has one obvious
// place to be routed through. Each kind gets its own instance, so a page cannot spend
// another kind's budget.
type pageStreamGuard struct {
	number  int
	decoded int
	// budget is the document's remaining decode allowance. It is shared by every guard on
	// every page, so a document's total decode work cannot exceed maxContentBytes even when
	// each page is individually within its own page bound.
	budget *decodeBudget
}

// decodeBudget is how many decoded content bytes one *document* may cost.
//
// It exists because a per-page bound is not a document bound. Measured at the previous
// revision: a 61 KB upload declaring 200 pages of 16 fonts at ~0.8 MiB of /ToUnicode each
// decoded 165 MiB and allocated 1065 MB in 2.0 s, while every page stayed inside its own
// 1 MiB allowance — a 14,000:1 amplification that also broke Q4 (40 pages under 2 s). The
// page walk is already bounded per document (maxPDFPages) and so is the glyph count, so the
// decode was the one dimension still charged per page.
//
// The allowance is deliberately generous but not unlimited. A real page of a bank statement
// decodes to a few kilobytes of content: measured on this project's synthetic statement, 5 KB
// per page, and a dense 40-page/800-row document is 5,011 bytes per page. Even the densest
// legitimate page that stays inside maxPageGlyphs (10,000 runs at ~17 B/run, the bare form)
// is ~170 KB, so 200 such pages would be ~34 MB. 16 MB is therefore still ~15× a real 200-page
// document and ~470× the ordinary case, while keeping the refusal itself cheap: decoding it
// costs tens of MB rather than hundreds.
const maxContentBytes = 16 << 20

// decodeBudget is a pointer so every guard on every page charges the same total.
type decodeBudget struct{ used int }

// charge adds n decoded bytes to the document's total, reporting whether it still fits.
func (b *decodeBudget) charge(n int) bool {
	b.used += n
	return b.used <= maxContentBytes
}

// check runs the three structural checks and the size bound on one stream.
func (g *pageStreamGuard) check(s pdf.Value, what streamSubject) error {
	if err := checkStreamFilter(s, g.number, what); err != nil {
		return err
	}
	decoded, err := decodedContent(s, g.number, what, g.budget)
	if err != nil {
		return err
	}
	g.decoded += len(decoded)
	// The size is judged before the delimiters, and deliberately: decodedContent stops
	// at the cap, so a stream over the bound is one we have only seen a prefix of, and a
	// prefix that ends mid-string is not evidence that the document is unbalanced. Calling
	// it malformed would be a false accusation about bytes we chose to throw away — and a
	// refusal for the wrong reason is what this test suite treats as a defect.
	if g.decoded > maxPageContentBytes {
		return contentTooLarge(g.number, what)
	}
	// The page bound above is about one page; this is about the whole document, so 200
	// pages of individually-legal streams cannot add up to an unmetered amount of work.
	if g.budget != nil && !g.budget.charge(len(decoded)) {
		return documentTooLarge(g.number, what)
	}
	scan := scanStream(decoded)
	if scan.openDelimiter {
		return malformedContent(g.number, what)
	}
	if scan.strandingImage {
		return unreadableInlineImage(g.number, what)
	}
	return nil
}

// guardFontStreams runs every font's /ToUnicode stream that Content() will interpret
// through the same gate as /Contents.
//
// This is the blocker docs/reviews/M14-review.md round 2 F1 reproduced: /Contents was
// guarded, /ToUnicode was not, and the library lexes it with the same lexer from the same
// Content() call. A truncated /ToUnicode therefore hung exactly as a truncated /Contents
// did — measured at f7fccae on an 801-byte document: 5.0 s, 1337 MB allocated, one spinning
// goroutine abandoned by the deadline; the same document with an honest /Length refused in
// 0.3 ms. The shape is not exotic: any document that embeds subset fonts carries /ToUnicode.
//
// Fonts are enumerated through page.Fonts(), which reads the page's (inherited) /Resources
// /Font dictionary. Only a stream value needs guarding: charmapEncoding calls readCmap only
// when /ToUnicode is a stream, and any other kind selects a byte or dictionary encoder that
// interprets nothing. The count is bounded because the dictionary is uploader-written: a
// statement page uses one to three fonts, and sixteen leaves room for a decorative header
// without letting a page multiply 1 MiB of decode per font.
func guardFontStreams(page pdf.Page, number int, budget *decodeBudget) error {
	names := page.Fonts()
	if len(names) == 0 {
		return nil
	}
	// Sorted by the library, so the refusal is deterministic for a given document.
	if len(names) > maxPageFonts {
		return tooManyFonts(number, len(names))
	}
	guard := pageStreamGuard{number: number, budget: budget}
	for _, name := range names {
		// Font() reads the same dictionary Fonts() listed, so a name that vanished
		// between the two calls resolves to a null value and is skipped.
		toUnicode := page.Font(name).V.Key("ToUnicode")
		if toUnicode.Kind() != pdf.Stream {
			continue
		}
		if err := guard.check(toUnicode, toUnicodeStream); err != nil {
			return err
		}
	}
	return nil
}

// decodedContent returns a content stream's decoded bytes, stopping at
// maxPageContentBytes+1 so a bomb costs one capped inflate instead of an unbounded one,
// and refuses the stream if it does not decode.
//
// A decode error has three possible consequences in the library, not two, and the third
// is why this returned no error before (docs/reviews/M14-review.md P-F1 residual):
//
//  1. a panic, which Parse recovers into a refusal — the shape checkContentFilter relies
//     on;
//  2. a stream that decodes to nothing useful, which produces no text; or
//  3. an *unbounded loop*. The library's lexer sets its eof flag only on io.EOF; a
//     truncated zlib stream returns io.ErrUnexpectedEOF, which is not io.EOF, so eof is
//     never set, readToken treats the read error as a newline and Interpret fabricates
//     tokens for ever. Nothing panics, so the recover never sees it, and no bound in this
//     package is reached because Content() never returns. Measured at 70777f6: a 635-byte
//     upload whose /Length was one byte short ran for ever (5.0 s, 1.5 GB allocated,
//     then abandoned by the page-walk deadline) and leaked a spinning goroutine per
//     attempt; the same document with an honest /Length was refused in 0.3 ms.
//
// So the error is the whole point of the decode, not a by-product of the measurement.
// It is safe to judge the stream by *our* decode because the library's own decode is the
// same bytes through the same filters on the same Value — there is nothing left that
// could turn a clean decode here into a failing one there.
//
// io.Copy never returns io.EOF — it treats it as the end of a clean copy — so any non-nil
// error here means the stream is genuinely broken, not merely ended.
//
// The bytes are returned rather than discarded because a clean decode is not by itself
// enough: unbalancedDelimiter judges the operators, which is the other half of the class.
// Holding one page's content costs at most maxPageContentBytes (1 MiB); measured, a
// two-page statement retains 3.9 KB at a time and a 40-page / 800-row document peaks at
// 4.8 KB, so the memory is a rounding error next to the library's own glyph list.
//
// The caller judges the size before the delimiters, because the returned slice is a
// *prefix* once the cap is hit: see contentStreams.
func decodedContent(s pdf.Value, number int, what streamSubject, budget *decodeBudget) ([]byte, error) {
	r := s.Reader()
	defer r.Close()
	// capacity is the cap plus one, not the /Length: a bomb declares a small length and
	// inflates to the bound.
	//
	// The read is capped by what the *document* has left, not by the page bound alone, so the
	// last stream of an over-budget document costs the remainder rather than another full
	// 1 MiB. Without this the bound stops the work only after the next stream has been read
	// and thrown away — the same "bound applied after the work" mistake this file exists to
	// correct, one level up (measured: 638 ms and 376 MB to refuse a 61 KB upload, against
	// 12 ms and 6 MB with the remaining allowance as the cap).
	limit := int64(maxPageContentBytes) + 1
	if budget != nil {
		// +1 rather than the exact remainder, because "over the budget by even one byte" is
		// what makes the charge fail; asking for exactly the remainder would report a stream
		// that hits the limit exactly as within it, and the next stream would pay.
		if left := int64(maxContentBytes-budget.used) + 1; left < limit {
			limit = left
		}
		if limit < 1 {
			// The budget is already spent: one byte is enough to prove there is more to read,
			// and it keeps the refusal to a single read rather than a whole stream.
			limit = 1
		}
	}
	buf := bytes.NewBuffer(make([]byte, 0, 4096))
	if _, err := io.Copy(buf, io.LimitReader(r, limit)); err != nil {
		return nil, corruptedStream(number, what)
	}
	return buf.Bytes(), nil
}

// unbalancedDelimiter reports whether a decoded content stream leaves a delimiter open:
// a `(` literal string, a `<` hex string, a `<<` dictionary or a `[` array with no match
// before the end of the stream.
//
// Why this exists. The truncation fix above catches a stream that does not decode, but the
// library has a *second* way into the same endless loop and it needs a stream that decodes
// perfectly: readLiteralString, readHexString, readName and readByte all loop calling
// readByte(), which returns '\n' for ever once reload() has failed. Any construct whose
// terminator never arrives therefore spins on fabricated newlines, and Interpret's
// `tok == io.EOF` break is unreachable because the buffer never reports EOF. Measured on a
// 544-byte document whose whole content stream is `(`: no return in 3 s, and through the
// real parser the page-walk deadline fires at 5.0 s having allocated 1.79 GB, leaving a
// goroutine still allocating 448 MB per 500 ms after the handler returned. A stray *close*
// delimiter (`) (`), an unterminated hex string (`<41`), dict (`<< /A 1`) and array
// (`[1 2`) all hang the same way, and all 8 shapes hang with the stream deflated, so the
// decode check cannot see them.
//
// Why it is safe to be the judge. This is a second, private lexer, so it is written to fail
// only in the direction that is already broken: it refuses on a *definite* imbalance of the
// four constructs whose unterminated form loops, and everything it does not fully
// understand — braces, comments, name tokens, operators, anything else — it ignores. An
// exotic construct it misreads leaves the document reaching the deadline net, which is
// exactly what shipped before; it cannot refuse a document on a guess. Backslash escapes
// inside a literal string are honoured (a `\)` does not close it) and `%` comments are
// skipped, because both appear in real content streams.
//
// ponytail: this scanner can disagree with the library on a construct neither anticipated,
// and the failure mode is a refused statement import — safe for the data (nothing is
// written, F7.3) and visible to the owner with a page number, but an import they have to
// work around. The ceiling is that we are modelling the library's lexer instead of owning
// it. The upgrade path is to stop calling Content() altogether and read only the text
// operators this parser needs (`BT`/`ET`, `Tf`, `Td`/`Tm`, `Tj`/`TJ`), which would delete
// both the dependence on the library's recovery behaviour and this scanner with it.
func unbalancedDelimiter(b []byte) bool { return scanStream(b).openDelimiter }

// scanStream is the one pass over a decoded stream, producing both verdicts the delimiter
// guard needs: whether a delimiter is left open, and whether an inline image carries data
// that strands the library's lexer.
//
// The second verdict exists because the library reads an inline image's binary payload as
// ordinary tokens — its lexer has no idea what BI/ID/EI mean. So a payload byte can start a
// construct the lexer never closes, and the endless loop is reached from *inside the
// payload*. Measured on a statement page with a 3-byte image payload: `(` did not return in
// 3 s, `<<` did not return in 3 s, while `[`, a single `<` and `[[` all returned in under
// 300 µs. Checking for the two that strand it keeps the balanced payloads the delimiter
// scan used to refuse, and refuses the ones that would otherwise hang.
type streamScan struct {
	openDelimiter bool
	// strandingImage reports an inline image whose data contains a byte sequence the
	// library's lexer opens and cannot close.
	strandingImage bool
}

func scanStream(b []byte) streamScan {
	var (
		literal int // depth of `(` nesting
		hex     bool
		dict    int
		array   int
		image   bool // between a top-level BI and the EI that ends its data
		v       streamScan
	)
	for i := 0; i < len(b); i++ {
		c := b[i]
		if literal > 0 {
			switch c {
			case '\\':
				// A backslash escapes the next byte, so `\)` is content, not a close.
				// An escape at the very end is itself suspicious, but it cannot be told
				// apart from a `\` that the lexer would also swallow, so it is left to the
				// deadline rather than guessed at here.
				i++
			case '(':
				literal++
			case ')':
				literal--
			}
			continue
		}
		if hex {
			if c == '>' {
				hex = false
			}
			continue
		}
		if isRegularByte(c) {
			// A keyword or a number. Only two matter here: BI opens an inline
			// image's header and ID starts its binary data.
			start := i
			for i < len(b) && isRegularByte(b[i]) {
				i++
			}
			switch string(b[start:i]) {
			case "BI":
				image = true
			case "ID":
				if image {
					// An inline image's payload is arbitrary binary, so a byte like
					// 0x5b (`[`) inside it is data, not an unmatched array — scanning
					// it as an operator refused documents that parsed before the
					// delimiter guard existed (measured: 90% of 1 KiB high-entropy
					// payloads). Skip the payload and judge it by the one rule that
					// matters: does it contain a construct the library cannot close?
					//
					// If EI never appears the stream cannot be delimited, so the scan
					// declines to judge it at all and the deadline net catches it.
					// That is the fail-open direction, which is where this guard
					// belongs.
					end, ok := skipInlineImageData(b, i)
					if !ok {
						return v
					}
					if imageDataStrands(b[i:end]) {
						v.strandingImage = true
					}
					i = end
					image = false
				}
			}
			i-- // the loop's i++ steps past the token
			continue
		}
		switch c {
		case '%':
			// A comment runs to end of line, and a `(` inside one is not a delimiter.
			for i < len(b) && b[i] != '\n' && b[i] != '\r' {
				i++
			}
		case '(':
			literal = 1
		case '<':
			if i+1 < len(b) && b[i+1] == '<' {
				dict++
				i++
			} else {
				hex = true
			}
		case '>':
			if i+1 < len(b) && b[i+1] == '>' {
				if dict > 0 {
					dict--
				}
				i++
			}
		case '[':
			array++
		case ']':
			if array > 0 {
				array--
			}
		}
	}
	v.openDelimiter = literal > 0 || hex || dict > 0 || array > 0
	return v
}

// imageDataStrands reports whether an inline image's payload carries a construct the
// library's lexer opens and cannot close *within the payload*: an unbalanced `(` literal
// string or `<<` dictionary.
//
// Those two are the measured hangs, and they are the only two. A lone `<` (a hex string) and
// a `[` (an array) are closed by the end of the stream, so the library returns; refusing
// payloads containing them was the false refusal this fixes. A *balanced* `(ab)` is likewise
// fine — the payload is read as tokens, and tokens that close are harmless — so the test is
// balance, not the presence of a byte.
func imageDataStrands(data []byte) bool {
	var (
		literal int
		dict    int
	)
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '\\':
			i++ // an escape inside a literal string swallows the next byte
		case '(':
			literal++
		case ')':
			if literal > 0 {
				literal--
			}
		case '<':
			if i+1 < len(data) && data[i+1] == '<' {
				dict++
				i++
			}
		case '>':
			if i+1 < len(data) && data[i+1] == '>' && dict > 0 {
				dict--
				i++
			}
		}
	}
	return literal > 0 || dict > 0
}

// skipInlineImageData returns the index of the I in the EI that ends an inline image's
// data, given the index just past the ID keyword.
//
// The spec's rule is one whitespace byte after ID, then the data, then EI delimited by
// whitespace (or the end of the stream). The search therefore looks for
// whitespace + "EI" + whitespace-or-end, which is what every reader does: EI cannot be
// located exactly in binary data, so the delimiter rule is the only anchor there is.
// ok is false when no terminator is found, and the caller then declines to judge the
// stream at all rather than refuse a document on a guess.
func skipInlineImageData(b []byte, i int) (end int, ok bool) {
	for ; i+2 < len(b); i++ {
		if isPDFSpace(b[i]) && b[i+1] == 'E' && b[i+2] == 'I' &&
			(i+3 >= len(b) || isPDFSpace(b[i+3])) {
			return i + 2, true
		}
	}
	return 0, false
}

// isRegularByte reports a byte that is part of a keyword or number: not whitespace and not
// one of the PDF delimiters.
func isRegularByte(c byte) bool {
	if isPDFSpace(c) {
		return false
	}
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return false
	}
	return true
}

// isPDFSpace reports the six whitespace bytes of PDF 32000-1:2008 §7.2.2.
func isPDFSpace(c byte) bool {
	switch c {
	case 0x00, '\t', '\n', 0x0c, '\r', ' ':
		return true
	}
	return false
}

// checkStreamFilter refuses a stream the library would panic on or would allocate from a
// filter parameter before reading a single byte.
//
// read.go's applyFilter panics on any name it does not implement ("unknown filter") and
// prints before panicking on an unknown predictor. Parse recovers those, so they are a
// refusal rather than a crash, but a page-naming refusal is what the owner can act on.
//
// /DecodeParms is also judged here, and that is the second half of the guard: the PNG
// predictor's row buffers are sized from an uploader-written integer *inside* applyFilter
// (`pngUpReader{r: zr, hist: make([]byte, 1+columns), tmp: make([]byte, 1+columns)}`), so
// the allocation happens before io.LimitReader can bound anything downstream. Measured at
// f7fccae: a 519-byte upload declaring `/Columns 8589934592` allocated 16387 MB; the same
// document at `/Columns 1000` allocated 0.1 MB. docs/reviews/M14-review.md round 2, F3.
func checkStreamFilter(s pdf.Value, number int, what streamSubject) error {
	filter := s.Key("Filter")
	parms := s.Key("DecodeParms")
	switch filter.Kind() {
	case pdf.Null:
		// No filter means no DecodeParms applies: the library reads the bytes verbatim.
		return nil
	case pdf.Name:
		if err := checkFilterName(filter.Name(), number, what); err != nil {
			return err
		}
		return checkDecodeParms(parms, number, what)
	case pdf.Array:
		for i := 0; i < filter.Len(); i++ {
			name := filter.Index(i)
			if name.Kind() != pdf.Name {
				return unsupportedStreamFilter(number, what, name.String())
			}
			if err := checkFilterName(name.Name(), number, what); err != nil {
				return err
			}
			// A /DecodeParms array is parallel to /Filter: entry i belongs to filter i.
			entry := parms
			if parms.Kind() == pdf.Array {
				entry = parms.Index(i)
			}
			if err := checkDecodeParms(entry, number, what); err != nil {
				return err
			}
		}
		return nil
	default:
		return unsupportedStreamFilter(number, what, filter.String())
	}
}

// checkFilterName accepts the two filters a statement page uses. A bank's content stream
// is FlateDecode; ASCII85Decode is the other one the library implements. A /ToUnicode CMap
// is FlateDecode or plain; the allow-list is the same because it is the library's
// implementation that decides what is safe to hand it.
func checkFilterName(name string, number int, what streamSubject) error {
	switch name {
	case "FlateDecode", "ASCII85Decode":
		return nil
	}
	return unsupportedStreamFilter(number, what, "/"+name)
}

// checkDecodeParms refuses a filter parameter set the library would allocate or panic on.
//
// Only FlateDecode has parameters the library acts on: /Predictor (where only 12, PNG Up,
// is implemented and everything else panics) and /Columns (the row width that sizes two
// buffers). ASCII85Decode panics if it is given any parameters at all, so a non-null
// /DecodeParms alongside it is refused here rather than reaching that panic.
//
// The bounds: a statement page uses no predictor, so any predictor is already unusual, and
// PNG Up over a bounded column count is the most this parser will accept. maxStreamColumns
// is 64 KiB, which costs 128 KiB of row buffers — see its comment for why that is generous
// rather than tight.
func checkDecodeParms(parms pdf.Value, number int, what streamSubject) error {
	switch parms.Kind() {
	case pdf.Null:
		return nil
	case pdf.Dict:
		predictor := parms.Key("Predictor")
		if predictor.Kind() != pdf.Null && predictor.Int64() != 12 {
			return unsupportedPredictor(number, what, predictor.Int64())
		}
		columns := parms.Key("Columns")
		if columns.Kind() != pdf.Null {
			if c := columns.Int64(); c < 0 || c > maxStreamColumns {
				return columnsTooWide(number, what, c)
			}
		}
		return nil
	default:
		return unsupportedDecodeParms(number, what, parms.String())
	}
}

// The refusals below are the whole vocabulary a page's structure can produce. Each names
// the page, and each that can be about a font's character map as well as the content says
// which of the two it is: "the font character map" tells the owner the document is
// readable but this parser cannot read it, which is different advice from "download it
// again".
func notATextStream(number int) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code:   ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF has a content entry that is not a text stream, so its transactions cannot be read.", number),
	}}}
}

func contentTooLarge(number int, what streamSubject) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF has more content than a statement page can hold in its %s (over %d bytes), so it was not read.",
			number, what, maxPageContentBytes),
	}}}
}

// documentTooLarge is the whole-document decode refusal. It names the document rather than a
// page because no single page is at fault: every page was inside its own bound and their sum
// was not. A real statement never reaches this — 200 pages of a dense statement decode to
// about 1 MB, against a 64 MB allowance — so reaching it means the upload declared far more
// text than the document can hold.
func documentTooLarge(number int, what streamSubject) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("This PDF holds more text than a statement can contain (over %d MB by page %d, its %s), so it was not read.",
			maxContentBytes>>20, number, what),
	}}}
}

func unsupportedStreamFilter(number int, what streamSubject, filter string) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF compresses its %s with %s, which this parser does not read.",
			number, what, filter),
	}}}
}

func unsupportedPredictor(number int, what streamSubject, predictor int64) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF stores its %s with the %d prediction rule, which this parser does not read. Re-save the statement as a plain PDF and retry.",
			number, what, predictor),
	}}}
}

func columnsTooWide(number int, what streamSubject, columns int64) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF declares its %s in %d-column rows, which is more than a statement can need (%d).",
			number, what, columns, maxStreamColumns),
	}}}
}

func unsupportedDecodeParms(number int, what streamSubject, parms string) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF carries an encoding parameter this parser does not read for its %s (%s).",
			number, what, parms),
	}}}
}

// unreadableInlineImage refuses a stream whose inline image carries data this parser cannot
// get past. It says so plainly: the document is not damaged, and telling the owner to
// download it again would be wrong advice for a parser limitation.
func unreadableInlineImage(number int, what streamSubject) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF contains an embedded image in its %s, which this parser does not read. Re-save the statement as a plain PDF and retry.",
			number, what),
	}}}
}

func tooManyFonts(number, fonts int) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF uses %d fonts, which is more than a statement page can have (%d).",
			number, fonts, maxPageFonts),
	}}}
}

// corruptedStream refuses a stream that does not decode cleanly — a truncated download of
// a real statement, a half-written file, or a byte flipped in transit. The owner sees a
// sentence that tells them to fetch the statement again rather than a retry that will fail
// the same way.
func corruptedStream(number int, what streamSubject) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF is damaged: its %s stops part-way through, so its transactions cannot be read. Download the statement again and retry.",
			number, what),
	}}}
}

// malformedContent refuses a stream whose operators are unbalanced: a string, dictionary
// or array that is opened and never closed. It is the shape that decodes cleanly and then
// strands the library's lexer, so it is refused before Content().
//
// It deliberately does not say "download the statement again": an unbalanced stream can
// also be a construct this parser's scanner misreads (see the ponytail note on
// unbalancedDelimiter), so the sentence names the limitation instead of blaming the file.
func malformedContent(number int, what streamSubject) *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code: ProblemUnreadable,
		Detail: fmt.Sprintf("Page %d of the PDF is malformed: part of its %s is opened and never closed, so its transactions cannot be read. If the file is not damaged, this is a layout this parser does not support; re-save the statement as a plain PDF and retry.",
			number, what),
	}}}
}

// buildRow clusters one baseline's glyphs into words, left to right.
func buildRow(glyphs []glyph, xTol float64) (textRow, bool) {
	sorted := make([]glyph, len(glyphs))
	copy(sorted, glyphs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].x0 < sorted[j].x0 })

	row := textRow{y: sorted[0].y}
	var (
		text   strings.Builder
		start  float64
		end    float64
		haveIn bool
	)
	endWord := func() {
		if text.Len() == 0 {
			haveIn = false
			return
		}
		row.words = append(row.words, word{text: text.String(), x0: start, x1: end})
		text.Reset()
		haveIn = false
	}
	for _, g := range sorted {
		if isSpace(g.text) {
			endWord()
			continue
		}
		if haveIn && g.x0-end > xTol {
			endWord()
		}
		if text.Len() == 0 {
			start = g.x0
			haveIn = true
		}
		text.WriteString(g.text)
		end = g.x1
	}
	endWord()
	return row, len(row.words) > 0
}

// isSpace reports a glyph that is only whitespace. It separates words but is never
// part of one: keeping it would make a money token " 1,234.56" and fail the money
// test on a trivial detail.
func isSpace(s string) bool {
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\u00a0' && r != '\u2007' && r != '\u202f' {
			return false
		}
	}
	return true
}

// moneyColumns are the right edges of the DEBIT, CREDIT and BALANCE headers.
//
// The right edge, not a band: money is right-aligned exactly at its column, so the
// test is proximity to that edge. A left-anchored band wide enough for
// "$1,234,567.00" would overlap the neighbouring column, and a shifted layout
// would then silently steal a figure — which is precisely the failure the
// prototype's sabotage tests were written to catch.
type moneyColumns struct {
	debit, credit, balance float64
	// tol is how far a figure's right edge may sit from an edge and still belong to
	// that column. It is derived from the closest pair of columns, so it can never be
	// wide enough to reach the wrong one.
	tol float64
}

// moneyColumnsFromRow recognises a table header and reads the column edges.
//
// All three of DEBIT, CREDIT and BALANCE must be present. DATE is not required: a
// header that lost its DATE word still describes its money columns, and refusing
// it would turn a cosmetic change into a failed import. The three words are also
// what stops a summary line ("Opening Balance", "Closing Balance") being mistaken
// for a header — those contain "balance" alone.
func moneyColumnsFromRow(row textRow) (moneyColumns, bool) {
	var c moneyColumns
	var haveDebit, haveCredit, haveBalance bool
	for _, w := range row.words {
		switch upperTrim(w.text) {
		case "DEBIT", "DEBITS":
			c.debit, haveDebit = w.x1, true
		case "CREDIT", "CREDITS":
			c.credit, haveCredit = w.x1, true
		case "BALANCE":
			c.balance, haveBalance = w.x1, true
		}
	}
	if !haveDebit || !haveCredit || !haveBalance {
		return moneyColumns{}, false
	}
	// The tolerance is 40% of the smallest gap between two money columns. On the real
	// statement the credit and balance edges are ~67 units apart and a figure lands
	// within 0.15 units of its edge, so 40% of the gap is both far wider than the
	// measurement error and far narrower than the distance to the wrong column.
	c.tol = 0.4 * minPositive(
		abs(c.credit-c.debit),
		abs(c.balance-c.credit),
		abs(c.balance-c.debit),
	)
	if c.tol <= 0 {
		return moneyColumns{}, false
	}
	return c, true
}

// classify assigns each money-shaped word in the row to the column whose right edge
// it sits on. A word whose right edge is not within tolerance of any edge is not
// returned, which is how a decoy amount inside a description ("Usd 9.99") and a
// rate table's "0.00" are both left unclaimed.
//
// The returned map's keys are "debit", "credit" and "balance". A column appears at
// most once: two figures under DEBIT on one line is not a row this parser
// understands, and taking the last rather than merging them keeps the failure
// visible in the running-balance check.
func (c moneyColumns) classify(row textRow) map[string]string {
	out := map[string]string{}
	for _, w := range row.words {
		if !looksMoney(w.text) {
			continue
		}
		name := c.nearest(w.x1)
		if name == "" {
			continue
		}
		out[name] = w.text
	}
	return out
}

// nearest names the column whose right edge w's right edge sits on, or "" when it
// sits on none.
func (c moneyColumns) nearest(x1 float64) string {
	best, bestDist := "", c.tol
	for _, cand := range []struct {
		name string
		edge float64
	}{
		{"debit", c.debit},
		{"credit", c.credit},
		{"balance", c.balance},
	} {
		if d := abs(x1 - cand.edge); d <= bestDist {
			best, bestDist = cand.name, d
		}
	}
	return best
}

// date returns the row's first word read as a DD/MM/YY date, which is how Westpac
// dates a transaction row.
func (r textRow) date() (time.Time, bool) {
	if len(r.words) == 0 {
		return time.Time{}, false
	}
	return parseWestpacDate(r.words[0].text)
}

// description returns the row's text minus the date and minus any word that was
// classified as part of a money column.
//
// Both exclusions matter. Without dropping the date, every description starts with
// "01/10/26"; without dropping the classified money, the amount and the running
// balance are glued onto the description, and a description is what the owner
// reads when deciding whether a line is business (F7.6).
func (r textRow) description(c moneyColumns, hasDate bool) string {
	out := ""
	for i, w := range r.words {
		if hasDate && i == 0 {
			continue
		}
		if looksMoney(w.text) && c.nearest(w.x1) != "" {
			continue
		}
		if out != "" {
			out += " "
		}
		out += w.text
	}
	return out
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func minPositive(vals ...float64) float64 {
	var min float64
	for _, v := range vals {
		if v <= 0 {
			continue
		}
		if min == 0 || v < min {
			min = v
		}
	}
	return min
}

// upperTrim upper-cases and trims a word for keyword comparison.
func upperTrim(s string) string {
	b := []byte(s)
	out := make([]byte, 0, len(b))
	// trim ASCII/UTF-8 spaces and zero-width or replacement glyphs the bank's fonts
	// sometimes append to a word.
	for _, r := range string(b) {
		if r == ' ' || r == '\t' || r == '\u00a0' || r == '\ufffd' || r == '\u200b' {
			continue
		}
		out = append(out, string(upperRune(r))...)
	}
	return string(out)
}

// upperRune upper-cases a single rune without importing strings' full Unicode
// tables for a three-word comparison.
func upperRune(r rune) rune {
	if r >= 'a' && r <= 'z' {
		return r - ('a' - 'A')
	}
	return r
}

// looksMoney reports whether a word is a money-shaped figure: digits and separators
// with exactly two decimal places, optionally decorated with "$", a sign or a
// stray glyph.
//
// It is deliberately shape-only. "Usd 9.99" in a description is money-shaped, and
// so is a rate table's "0.00"; the column classifier is what rejects them, because
// their right edge is not on a money column. Being strict here instead would reject
// legitimate figures on a layout that decorates them differently.
func looksMoney(tok string) bool {
	cleaned := stripToMoney(tok)
	if cleaned == "" {
		return false
	}
	dot := -1
	digits := 0
	for i := 0; i < len(cleaned); i++ {
		ch := cleaned[i]
		switch {
		case ch >= '0' && ch <= '9':
			digits++
		case ch == '.':
			if dot >= 0 {
				return false // two dots is not an amount
			}
			dot = i
		}
	}
	if dot < 0 || digits < 1 {
		return false
	}
	return len(cleaned)-dot-1 == 2
}

// stripToMoney keeps only the characters an amount can carry, which drops a trailing
// replacement glyph or a currency symbol the font could not encode.
func stripToMoney(tok string) string {
	out := make([]byte, 0, len(tok))
	for i := 0; i < len(tok); i++ {
		ch := tok[i]
		switch {
		case ch >= '0' && ch <= '9', ch == '.', ch == ',', ch == '$', ch == '+', ch == '-':
			out = append(out, ch)
		}
	}
	return string(out)
}
