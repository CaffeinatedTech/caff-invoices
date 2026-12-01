package banking

// Tests for the guards that run *before* the PDF library is allowed to inflate and
// interpret a page's content stream: the shape of /Contents, the size of what it
// decodes to, and the deadline around the whole walk.
//
// These are the two blockers in docs/reviews/M14-review.md, P-F1 and P-F2, and they
// share one root cause: every other bound in this package (maxPageGlyphs,
// maxPageTextBytes, maxPDFPages) is applied to the *result* of the library's work, so
// none of them can stop the work itself. The tests below therefore assert on cost and
// on the clock, not only on the error, because "an error came back eventually" is
// exactly what the unfixed code did after burning a core for a minute.
//
// Every document here is constructed in the test. Nothing reads a real statement.

import (
	"bytes"
	"compress/zlib"
	"encoding/ascii85"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// guardTestDeadline is how long a test waits for Parse before declaring a hang. It is
// shorter than maxParseTime on purpose: a regression to the old code loops for ever, so
// the assertion must trip *fast*, and a value comfortably above the deadline the parser
// itself enforces (5s) would make the suite slow without testing anything extra.
const guardTestDeadline = 15 * time.Second

// parseWithDeadline runs Parse with a hard upper bound and reports how long it took.
//
// It is the P-F1 regression guard's whole point: without it a regression hangs the test
// binary until -timeout kills the run, and the failure reads as "the suite timed out"
// rather than "the /Contents guard is gone". With it, the failure is an assertion.
func parseWithDeadline(t *testing.T, raw []byte) (*Statement, error, time.Duration) {
	t.Helper()
	type result struct {
		st  *Statement
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		// A panic other than the parser's own refusal would otherwise crash the test
		// process from a goroutine, hiding the cause.
		defer func() {
			if r := recover(); r != nil {
				done <- result{err: fmt.Errorf("Parse panicked: %v", r)}
			}
		}()
		st, err := Parse(raw)
		done <- result{st: st, err: err}
	}()
	select {
	case r := <-done:
		return r.st, r.err, time.Since(start)
	case <-time.After(guardTestDeadline):
		t.Fatalf("Parse still running after %v on a %d-byte document: the unbounded-work defect is back",
			guardTestDeadline, len(raw))
		return nil, nil, 0
	}
}

// cyclicContentsPDF is the exact shape docs/reviews/M14-review.md P-F1 reproduced: a
// 437-byte document whose page names itself as its own /Contents.
//
// It is built longhand rather than through the fixture writer because the fixture
// writer always emits a real content stream; the defect needs the page dictionary to
// point somewhere that is not a stream. /Contents names are the parameter so one
// helper covers the page, the catalog, the pages node, a dict, a name, a number, null
// and an array that mixes a good stream with a bad element.
func selfReferentialContentsPDF(contents string, extraObjects ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [4 0 R] /Count 1 >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] " +
			"/Resources << /Font << /F1 3 0 R >> >> /Contents " + contents + " >>",
	}
	objs = append(objs, extraObjects...)

	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n", len(objs)+1)
	b.WriteString("0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// contentStreamObject is one uncompressed content stream object, ready to be named by
// /Contents. It is a separate object so a page can name it by reference.
func contentStreamObject(operators string) string {
	return fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(operators), operators)
}

// TestASelfReferentialContentsIsRefusedFast is the P-F1 regression test, and the
// headline availability guarantee of this package.
//
// Before the guard, `parseWithDeadline` would have timed out: the library's
// page.Content() -> readContent -> Interpret -> buffer.reload loop never returns,
// because a /Contents that is not a stream yields a reader that fails with a non-EOF
// error, which the lexer treats as a newline and re-reads for ever. Nothing panics, so
// Parse's recover cannot help. The fix refuses the page's structure before Content() is
// called, so this returns an *IntegrityError naming the page in microseconds.
//
// The assertion is deliberately threefold — it returns at all, it returns quickly, and
// it returns a refusal that names the page — because the failure modes differ: a hang,
// a slow refusal, and a refusal for the wrong reason (a parse that got as far as the
// library and gave up with "no transactions found" would pass a bare err != nil).
func TestASelfReferentialContentsIsRefusedFast(t *testing.T) {
	for _, tc := range []struct {
		name     string
		contents string
		// objects supplies the object table: the page is 4, the catalog 1, the pages
		// node 2, the font 3.
		objects []string
	}{
		{
			// The review's exact reproduction: 437 bytes, /Contents 4 0 R, page 4 is
			// itself.
			name:     "the page itself",
			contents: "4 0 R",
		},
		{
			name:     "the catalog",
			contents: "1 0 R",
		},
		{
			name:     "the pages node",
			contents: "2 0 R",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := selfReferentialContentsPDF(tc.contents, tc.objects...)
			if len(raw) > 700 {
				t.Fatalf("the fixture grew to %d bytes; it is meant to be a tiny upload", len(raw))
			}

			st, err, elapsed := parseWithDeadline(t, raw)
			if st != nil {
				t.Fatalf("Parse() returned a statement for a document whose /Contents is %s", tc.contents)
			}
			if err == nil {
				t.Fatalf("Parse() accepted a document whose /Contents is %s", tc.contents)
			}
			var ie *IntegrityError
			if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
				t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
			}
			if !strings.Contains(err.Error(), "Page 1") {
				t.Errorf("the refusal does not name the page: %v", err)
			}
			if elapsed > time.Second {
				t.Errorf("refusing the %d-byte document took %v; it must be refused before the library reads it", len(raw), elapsed)
			}
			t.Logf("refused in %v on %d bytes: %v", elapsed, len(raw), err)
		})
	}
}

// TestAContentsThatIsNotAStreamIsRefused is the sabotage matrix from the brief: every
// shape a /Contents may take that is not a stream or an array of streams.
//
// The array case is the interesting one and is called out separately. The library
// already special-cases an array (page.go:760: "the /Content may contain an array of refs
// this leads to an endless loop") but only for the array itself; a *good* stream
// followed by a bad element still hangs, which is why the guard checks every element.
func TestAContentsThatIsNotAStreamIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		contents string
		objects  []string
	}{
		{name: "a dictionary", contents: "<< /Length 0 >>"},
		{name: "a name", contents: "/Foo"},
		{name: "a number", contents: "42"},
		{name: "null", contents: "null"},
		{name: "an empty array", contents: "[]"},
		{
			// The array the library's own bugfix does not cover: one real stream, then
			// the page itself.
			name:     "an array with a good stream and a bad element",
			contents: "[5 0 R 4 0 R]",
			objects:  []string{contentStreamObject("BT /F1 10 Tf 40 800 Td (hello) Tj ET")},
		},
		{
			name:     "an array of a stream and a name",
			contents: "[5 0 R /Foo]",
			objects:  []string{contentStreamObject("BT /F1 10 Tf 40 800 Td (hello) Tj ET")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := selfReferentialContentsPDF(tc.contents, tc.objects...)

			st, err, elapsed := parseWithDeadline(t, raw)
			if st != nil || err == nil {
				t.Fatalf("Parse() = (%v, %v), want a refusal for /Contents = %s", st, err, tc.contents)
			}
			var ie *IntegrityError
			if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
				t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
			}
			if elapsed > time.Second {
				t.Errorf("refusing /Contents = %s took %v", tc.contents, elapsed)
			}
		})
	}
}

// TestAContentsArrayOfStreamsStillParses is the positive control for the array case: a
// legitimate document may split its content across several streams, and refusing that
// would be a worse bug than the hang it fixes. The fixture writer emits a single stream
// per page, so this builds the array by hand — two halves of one page's operators.
func TestAContentsArrayOfStreamsStillParses(t *testing.T) {
	// One statement row drawn across two streams: the text positioning and the text
	// itself are split, which is what a concatenated stream must tolerate.
	first := "BT /F1 10 Tf 40 800 Td"
	second := "(01/08/26 SOMETHING HAPPENED 100.00) Tj ET"
	raw := selfReferentialContentsPDF("[5 0 R 6 0 R]",
		contentStreamObject(first),
		contentStreamObject(second),
	)

	doc, err := openPDF(raw)
	if err != nil {
		t.Fatalf("openPDF() error = %v", err)
	}
	pages, err := doc.pages()
	if err != nil {
		t.Fatalf("pages() refused a document whose /Contents is an array of real streams: %v", err)
	}
	if len(pages) != 1 {
		t.Fatalf("pages() returned %d pages, want 1", len(pages))
	}
	if len(pages[0].rows) != 1 {
		t.Fatalf("the two-stream page produced %d rows, want 1: %+v", len(pages[0].rows), pages[0].rows)
	}
	if got := pages[0].rows[0].text(); !strings.Contains(got, "SOMETHING HAPPENED") {
		t.Errorf("the row from the second stream reads %q", got)
	}
}

// TestABlankPageIsNotAFailure is the other side of the structural guard: a page with no
// /Contents at all is a blank page, not a malformed one, and a statement set can
// legitimately contain a cover sheet. It must produce no rows rather than a refusal, and
// it must do so without handing a null value to the library.
func TestABlankPageIsNotAFailure(t *testing.T) {
	// No /Contents key at all.
	raw := selfReferentialContentsPDF("")
	// The helper writes the key, so build the page dictionary without it here.
	raw = blankPagePDF(t)

	doc, err := openPDF(raw)
	if err != nil {
		t.Fatalf("openPDF() error = %v", err)
	}
	pages, err := doc.pages()
	if err != nil {
		t.Fatalf("a page with no /Contents was refused: %v", err)
	}
	if len(pages) != 1 || len(pages[0].rows) != 0 {
		t.Fatalf("a blank page produced %d pages / %d rows, want 1 / 0", len(pages), len(pages[0].rows))
	}
}

// blankPagePDF is a one-page document whose page dictionary names no /Contents.
func blankPagePDF(t *testing.T) []byte {
	t.Helper()
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << >> >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n", len(objs)+1)
	b.WriteString("0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// deflatedBombPDF builds a document whose single content stream is genuinely deflated
// and inflates to far more than a statement page could hold: `draws` copies of a `Tj`.
//
// Uncompressed, the operators would be larger than the upload cap. Deflated, the same
// document is a few kilobytes on the wire and megabytes after inflation, which is
// exactly the asymmetry docs/reviews/M14-review.md P-F2 measured: the 8 MiB upload cap
// bounds the wire, and the deflate ratio is the amplifier.
func deflatedBombPDF(t *testing.T, draws int) []byte {
	t.Helper()
	var operators strings.Builder
	operators.WriteString("BT /F1 10 Tf\n")
	for i := 0; i < draws; i++ {
		operators.WriteString("72 700 Td (A) Tj\n")
	}
	operators.WriteString("ET\n")

	var deflated bytes.Buffer
	zw := zlib.NewWriter(&deflated)
	if _, err := zw.Write([]byte(operators.String())); err != nil {
		t.Fatalf("deflate the content stream: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close the deflate stream: %v", err)
	}
	if deflated.Len() >= len(operators.String()) {
		t.Fatalf("the fixture is not a bomb: %d bytes deflated from %d", deflated.Len(), operators.Len())
	}

	header := fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n", deflated.Len())
	full := make([]byte, 0, len(header)+deflated.Len()+len("\nendstream"))
	full = append(full, header...)
	full = append(full, deflated.Bytes()...)
	full = append(full, []byte("\nendstream")...)

	return selfReferentialContentsPDF("5 0 R", string(full))
}

// costSample is what one parse cost: wall time and bytes allocated.
type costSample struct {
	elapsed  time.Duration
	alloc    uint64
	upload   int
	inflated int
}

// measureParse runs one parse and reports its time and allocation.
//
// TotalAlloc is the right counter here, not HeapAlloc: the defect is that the library
// materialises every glyph of an arbitrarily large stream and then throws it away, so the
// cost is paid in churn rather than in retained memory — the review's measurements are
// TotalAlloc deltas for the same reason.
func measureParse(t *testing.T, raw []byte) (error, costSample) {
	t.Helper()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	start := time.Now()
	_, err := Parse(raw)
	elapsed := time.Since(start)

	runtime.ReadMemStats(&after)
	return err, costSample{elapsed: elapsed, alloc: after.TotalAlloc - before.TotalAlloc, upload: len(raw)}
}

// TestADeflatedBombIsRefusedBeforeItIsInflated is the P-F2 regression test.
//
// The defect was not that the bomb was accepted — maxPageGlyphs refused it — but that the
// refusal came *after* the library had inflated the stream and materialised every glyph.
// Measured by the review: a 2.6 MB upload cost 15.7 GB and 67.9 s; an 8,859-byte upload
// cost 93 MiB. A test that only asserted "an error" would have passed against the broken
// code, so this asserts the two things the fix changes: the refusal names the size bound
// (not the glyph bound downstream), and the parse is cheap in both time and allocation.
func TestADeflatedBombIsRefusedBeforeItIsInflated(t *testing.T) {
	const (
		// 8 MiB of inflated operators is ~280,000 draws: far past any statement page and
		// well past maxPageContentBytes, while still compressing to a few tens of KB.
		draws = 280_000
		// The review measured 93 MiB of allocation for a 3.4 MB inflation. Refusing before
		// inflating should cost a fraction of the upload plus one capped inflate, so 16 MiB
		// is a generous ceiling that the unfixed code exceeds by an order of magnitude.
		maxAlloc = 16 << 20
		maxTime  = 5 * time.Second
	)
	raw := deflatedBombPDF(t, draws)
	if len(raw) > maxStatementBytesForTest {
		t.Fatalf("the fixture is %d bytes, larger than the upload cap; it must fit the wire", len(raw))
	}

	err, cost := measureParse(t, raw)
	if err == nil {
		t.Fatal("Parse() accepted a decompression bomb")
	}
	// The reason matters. The glyph bound also refuses this document, but only after the
	// whole stream is inflated; the fix must be what refuses it, so the message has to be
	// the content-size refusal, not "more than a statement can contain".
	var ie *IntegrityError
	if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
		t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
	}
	if strings.Contains(err.Error(), "text runs") {
		t.Fatalf("refused by the glyph bound, so the stream was inflated first: %v", err)
	}
	if !strings.Contains(err.Error(), "more content than a statement page can hold") {
		t.Fatalf("refused for the wrong reason, so the size bound is not what stopped it: %v", err)
	}
	if cost.elapsed > maxTime {
		t.Errorf("refusing the bomb took %v; it must be refused before the stream is inflated", cost.elapsed)
	}
	if cost.alloc > maxAlloc {
		t.Errorf("refusing the bomb allocated %d MiB; the ceiling is %d MiB (the unfixed path cost 93 MiB for a smaller bomb)",
			cost.alloc>>20, maxAlloc>>20)
	}
	t.Logf("refused in %v, allocating %d KiB, from a %d-byte upload",
		cost.elapsed, cost.alloc>>10, cost.upload)
}

// maxStatementBytesForTest mirrors internal/web's upload cap (8 MiB) so this package's
// fixtures cannot silently outgrow what the route would accept. The web package owns the
// real constant; this is the number the parser is promised.
const maxStatementBytesForTest = 8 << 20

// TestAnOversizedUncompressedContentStreamIsRefused covers the same bound on a stream
// that is not compressed. A plain 2 MiB content stream is inside the 8 MiB upload cap and
// would be inflated by nobody, but it still has to be refused before the library lexes
// it, because lexing is the cost, not inflating.
func TestAnOversizedUncompressedContentStreamIsRefused(t *testing.T) {
	// A single huge Tj string: valid PDF, no repetition, larger than the page bound.
	big := "(" + strings.Repeat("A", 2<<20) + ") Tj"
	raw := selfReferentialContentsPDF("5 0 R", contentStreamObject(big))
	if len(raw) > maxStatementBytesForTest {
		t.Fatalf("the fixture is %d bytes, larger than the upload cap", len(raw))
	}

	err, cost := measureParse(t, raw)
	if err == nil {
		t.Fatal("Parse() accepted a page whose content stream is 2 MiB")
	}
	if !strings.Contains(err.Error(), "more content than a statement page can hold") {
		t.Fatalf("refused for the wrong reason: %v", err)
	}
	if cost.elapsed > 5*time.Second {
		t.Errorf("refusing a 2 MiB content stream took %v", cost.elapsed)
	}
}

// TestAnUnsupportedContentFilterIsARefusalNotAPanic pins the filter guard, which is the
// other way a content stream can reach a library panic. The library panics on an unknown
// filter ("unknown filter " in read.go) and on an unknown predictor; Parse recovers, so
// the old behaviour was a refusal with a generic message. The guard makes it a refusal
// that names the page and the filter, before anything is decoded.
func TestAnUnsupportedContentFilterIsARefusalNotAPanic(t *testing.T) {
	for _, filter := range []string{"/LZWDecode", "/RunLengthDecode", "[/FlateDecode /LZWDecode]"} {
		t.Run(filter, func(t *testing.T) {
			stream := contentStreamObject("BT /F1 10 Tf 40 800 Td (hello) Tj ET")
			// Put the filter on the stream object's dictionary.
			stream = strings.Replace(stream, "<< /Length", "<< /Filter "+filter+" /Length", 1)
			raw := selfReferentialContentsPDF("5 0 R", stream)

			_, err, elapsed := parseWithDeadline(t, raw)
			if err == nil {
				t.Fatalf("Parse() accepted a content stream compressed with %s", filter)
			}
			var ie *IntegrityError
			if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
				t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
			}
			if !strings.Contains(err.Error(), "Page 1") {
				t.Errorf("the refusal does not name the page: %v", err)
			}
			if elapsed > time.Second {
				t.Errorf("refusing %s took %v", filter, elapsed)
			}
		})
	}
}

// TestTheCommittedFixtureStillPassesEveryGuard is the positive control for the whole
// file: the bounds are useless if they refuse the document the system is built to read.
// It checks the fixtures' own described shape (a real stream per page) stream by stream
// against every guard — decode, delimiter balance and the size bound — so a guard that is
// too tight fails here rather than in a web test.
//
// The sabotaged fixture is included on purpose: it is a *correctly shaped* document with
// one wrong amount, and the parser must refuse it on its arithmetic (Verify), never on its
// structure. A structural guard that refused it here would turn a clean "your debits do
// not add up" into "the PDF is malformed".
//
// docs/reviews/M14-review.md F3's note applies: the real Westpac eStatement is gitignored
// and was NOT opened, so every claim about real documents here rests on these synthetic
// fixtures being faithful to it (docs/research/bank-statement-parsing.md §6).
func TestTheCommittedFixtureStillPassesEveryGuard(t *testing.T) {
	for _, f := range []struct {
		name string
		raw  []byte
	}{
		{"clean fixture", cleanFixture().build()},
		{"single page fixture", singlePageFixture().build()},
		{"sabotaged fixture", SabotagedFixturePDFForTest(t)},
		{"40 page 800 row statement", denseStatementPDF(40)},
	} {
		doc, err := openPDF(f.raw)
		if err != nil {
			t.Fatalf("%s: openPDF() error = %v", f.name, err)
		}
		leaves, err := doc.pageLeaves()
		if err != nil {
			t.Fatalf("%s: pageLeaves() error = %v", f.name, err)
		}
		if len(leaves) == 0 {
			t.Fatalf("%s: no pages", f.name)
		}
		for _, n := range leaves {
			page := doc.r.Page(n)
			streams, err := contentStreams(page, n)
			if err != nil {
				t.Fatalf("%s: page %d was refused by the content guard: %v", f.name, n, err)
			}
			if len(streams) == 0 {
				t.Fatalf("%s: page %d produced no content streams", f.name, n)
			}
			total := 0
			for i, s := range streams {
				decoded, err := decodedContent(s, n)
				if err != nil {
					t.Fatalf("%s: page %d stream %d was refused by the decode guard: %v", f.name, n, i, err)
				}
				if unbalancedDelimiter(decoded) {
					t.Fatalf("%s: page %d stream %d was refused by the delimiter guard on an honest document", f.name, n, i)
				}
				total += len(decoded)
			}
			if total > maxPageContentBytes {
				t.Fatalf("%s: page %d decodes to %d bytes, over the %d-byte bound",
					f.name, n, total, maxPageContentBytes)
			}
		}
	}
}

// denseStatementPDF builds a statement-shaped document with `pages` pages of twenty
// transaction rows each, using the fixture writer's column geometry, so its content stream
// is a real page's size rather than a toy one. It is the positive control that matters most
// for the content bound: if 1 MiB were going to refuse a real page, it would refuse this.
//
// The arithmetic is deliberately absent (no summary block), so the document parses but does
// not Verify. These tests only care about the structural guards, and a refused Verify is
// what a caller would see for a document with no balances rather than a malformed one.
func denseStatementPDF(pages int) []byte {
	b := newPDF()
	for p := 0; p < pages; p++ {
		y := topY
		b.text(colDate, y, 11, "Westpac Banking Corporation")
		y -= 14
		b.text(colDate, y, 8, "BSB 032-0001   ACCOUNT NUMBER 123456   STATEMENT NUMBER 42")
		y -= leading
		b.text(colDate, y, 8, "Statement period  01 August 2026 to 31 August 2026")
		y -= 2 * leading
		b.text(colDate, y, fontSize, "DATE")
		b.text(colDesc, y, fontSize, "TRANSACTION DESCRIPTION")
		b.textRight(colDebit, y, fontSize, "DEBIT")
		b.textRight(colCredit, y, fontSize, "CREDIT")
		b.textRight(colBalance, y, fontSize, "BALANCE")
		y -= leading
		for i := 0; i < 20; i++ {
			b.text(colDate, y, fontSize, "01/08/26")
			b.text(colDesc, y, fontSize, "EFTPOS BUNNINGS 4021 PENRITH")
			b.textRight(colDebit, y, fontSize, "126.80")
			b.textRight(colBalance, y, fontSize, "42573.20")
			y -= leading
		}
		b.newPage()
	}
	return b.bytes()
}

// statementPageOperators is one page's operators in the fixture's own column geometry: a
// table header, one transaction row, and the summary figures that make it a *complete*
// statement, so a document built from it parses to a real row rather than to "no
// transactions found". That distinction is what lets the positive controls assert identical
// rows instead of merely "no error".
//
// It draws through the fixture's own pdfBuilder rather than a helper written here, so this
// file introduces no coordinate type of its own: internal/money's float scan reads test files
// too, and rightly, because a float in a test is a float someone copies. The coordinates come
// from fixture_pdf.go, which the scan already lists as geometry.
func statementPageOperators() string {
	b := newPDF()
	y := topY
	b.text(colDate, y, 8, "BSB 032-0001   ACCOUNT NUMBER 123456   STATEMENT NUMBER 42")
	y -= leading
	b.text(colDate, y, 8, "Statement period  01 August 2026 to 31 August 2026")
	y -= 2 * leading
	b.text(colDate, y, 9, "SUMMARY")
	y -= leading
	b.text(colDate, y, fontSize, "Opening balance")
	b.textRight(colBalance, y, fontSize, "$42,573.20")
	y -= 2 * leading
	b.text(colDate, y, fontSize, "DATE")
	b.text(colDesc, y, fontSize, "TRANSACTION DESCRIPTION")
	b.textRight(colDebit, y, fontSize, "DEBIT")
	b.textRight(colCredit, y, fontSize, "CREDIT")
	b.textRight(colBalance, y, fontSize, "BALANCE")
	y -= leading
	b.text(colDate, y, fontSize, "01/08/26")
	b.text(colDesc, y, fontSize, "EFTPOS BUNNINGS 4021 PENRITH")
	b.textRight(colDebit, y, fontSize, "126.80")
	b.textRight(colBalance, y, fontSize, "42573.20")
	return b.cur.String()
}

// deflate compresses operators the way a statement's content stream is compressed.
func deflate(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatalf("deflate: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("deflate close: %v", err)
	}
	return buf.Bytes()
}

// ascii85Encode encodes operators as an ASCII85 content stream body.
func ascii85Encode(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := ascii85.NewEncoder(&buf)
	if _, err := enc.Write([]byte(s)); err != nil {
		t.Fatalf("ascii85: %v", err)
	}
	if err := enc.Close(); err != nil {
		t.Fatalf("ascii85 close: %v", err)
	}
	return buf.Bytes()
}

// filteredStreamObject renders one content-stream object with an explicit filter and a
// declared /Length, so a test can lie about the length independently of the bytes.
func filteredStreamObject(filter string, declared int, data []byte) string {
	return fmt.Sprintf("<< /Filter %s /Length %d >>\nstream\n%s\nendstream", filter, declared, data)
}

// ascii85DanglingCut returns the smallest number of trailing bytes whose removal leaves an
// ASCII85 body ending in a single-character group — the only truncation the decoder reports
// as illegal data. Returning 0 is impossible for a non-empty body (five consecutive lengths
// cannot all be legal), but it would make the test fail loudly rather than silently test
// nothing.
func ascii85DanglingCut(b []byte) int {
	for cut := 1; cut < 5; cut++ {
		if (len(b)-cut)%5 == 1 {
			return cut
		}
	}
	return 1
}

// TestATruncatedContentStreamIsRefusedFast is the P-F1 residual regression test, and the
// reason this file exists in its present shape.
//
// Commit 03e4c56 refused a /Contents that is not a stream, which closed the shapes the first
// review found. It did not close the class: a /Contents that *is* a stream, but a broken one,
// went through decodedContentBytes, which discarded the decode error. The comment there
// listed two outcomes for a broken stream — a recovered panic, or no text — and there is a
// third: the library's lexer sets its eof flag only on io.EOF, a truncated zlib stream
// returns io.ErrUnexpectedEOF, which is not io.EOF, so eof is never set, readToken treats the
// read error as a newline and Interpret fabricates tokens for ever. Nothing panics, so the
// recover never sees it, and no bound in this package fires because Content() never returns.
//
// Measured at 70777f6 on the 635-byte document below with /Length one byte short: never
// returned (5.0 s, 1.54 GB allocated, then abandoned by the page-walk deadline) and leaked a
// spinning goroutine. The same document with an honest /Length was refused in 0.26 ms.
//
// The assertion is threefold — it returns, it returns in well under a second, and it returns
// a page-naming refusal — because the failure modes differ: a hang, a slow refusal, and a
// refusal for the wrong reason (a document that reached the library and gave up with "no
// transactions found" would pass a bare err != nil, and would have burned the core first).
func TestATruncatedContentStreamIsRefusedFast(t *testing.T) {
	operators := statementPageOperators()
	deflated := deflate(t, operators)
	half := deflated[:len(deflated)/2]
	flipped := append([]byte(nil), deflated...)
	flipped[len(flipped)/2] ^= 0xff
	a85 := ascii85Encode(t, operators)

	for _, tc := range []struct {
		name string
		// stream is the whole content-stream object, because the defect is in the bytes.
		stream string
		// wantDetail is a phrase from the refusal the owner should read. The two differ
		// because a stream that stops early and one that is opened and never closed are
		// different sentences, and asserting on the right one proves which guard fired.
		wantDetail string
	}{
		{
			// /Length one byte short of the real deflate stream: the library's section
			// reader stops before the final block, zlib returns io.ErrUnexpectedEOF, and
			// this is exactly what a truncated download of a real statement produces.
			name:       "/Length one byte short",
			stream:     filteredStreamObject("/FlateDecode", len(deflated)-1, deflated),
			wantDetail: "damaged",
		},
		{
			// The deflate stream cut in half: the first block decodes, the stream does not
			// end, and the same non-EOF error is what strands the lexer.
			name:       "deflate stream cut in half",
			stream:     filteredStreamObject("/FlateDecode", len(half), half),
			wantDetail: "damaged",
		},
		{
			// One flipped byte in the middle: the Adler-32 trailer no longer matches, which
			// is a decode error rather than a short read. A file that was corrupted on the
			// wire rather than truncated looks exactly like this.
			name:       "one byte flipped in the deflate stream",
			stream:     filteredStreamObject("/FlateDecode", len(flipped), flipped),
			wantDetail: "damaged",
		},
		{
			// An ASCII85 body cut so the last group is a single dangling character, which is
			// the one truncation ascii85 reports as illegal data (a trailing group of 2–4
			// characters is legal; of 1 is not). The cut is computed rather than hardcoded so
			// it stays correct if the fixture's operators change.
			//
			// The boundary is worth stating: a cut that leaves a legal partial group decodes
			// to fewer bytes with no error, so this guard cannot see it. That document reaches
			// the operators and is refused by "no transactions found" in microseconds, or by
			// the delimiter guard if the cut lands mid-string — both tested below. Neither is
			// a hang, so the guarantee holds either way; what differs is the sentence.
			name:       "ASCII85 stream truncated",
			stream:     filteredStreamObject("/ASCII85Decode", len(a85)-ascii85DanglingCut(a85), a85[:len(a85)-ascii85DanglingCut(a85)]),
			wantDetail: "damaged",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := selfReferentialContentsPDF("5 0 R", tc.stream)
			if len(raw) > 2048 {
				t.Fatalf("the fixture grew to %d bytes; it is meant to be a tiny upload", len(raw))
			}

			st, err, elapsed := parseWithDeadline(t, raw)
			if st != nil {
				t.Fatalf("Parse() returned a statement for a truncated content stream")
			}
			if err == nil {
				t.Fatal("Parse() accepted a truncated content stream")
			}
			var ie *IntegrityError
			if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
				t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
			}
			if !strings.Contains(err.Error(), "Page 1") {
				t.Errorf("the refusal does not name the page: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantDetail) {
				t.Errorf("the refusal does not say what is wrong (%q): %v", tc.wantDetail, err)
			}
			// Well under a second, not merely "returned": the unfixed code spent 5 s here and
			// would spend it again, so a threshold near the deadline would pass a regression.
			if elapsed > 250*time.Millisecond {
				t.Errorf("refusing the %d-byte document took %v; it must be refused before the library reads it", len(raw), elapsed)
			}
			t.Logf("refused in %v on %d bytes: %v", elapsed, len(raw), err)
		})
	}
}

// TestAContentStreamThatDoesNotEndCleanlyIsRefusedAtThePage is the multi-stream case: a page
// that names twenty streams and has a truncated one last must be refused once, naming the
// page, rather than either hanging twenty times or being read after the good streams.
//
// Twenty is not arbitrary: it is the shape that makes the leak multiplicative. Each stream
// the library inflates and interprets is a separate chance to strand the lexer, so a single
// uploaded document was able to leave twenty spinning goroutines.
func TestAContentStreamThatDoesNotEndCleanlyIsRefusedAtThePage(t *testing.T) {
	operators := statementPageOperators()
	deflated := deflate(t, operators)
	half := deflated[:len(deflated)/2]

	streams := make([]string, 0, 20)
	refs := ""
	for i := 0; i < 20; i++ {
		streams = append(streams, filteredStreamObject("/FlateDecode", len(half), half))
		refs += fmt.Sprintf("%d 0 R ", 5+i)
	}
	raw := selfReferentialContentsPDF("["+refs+"]", streams...)

	before, after := runtime.NumGoroutine(), 0
	st, err, elapsed := parseWithDeadline(t, raw)
	// Settle: a leaked parse goroutine may or may not have been started by the time Parse
	// returned, and this is a one-shot assertion rather than a race detector.
	time.Sleep(50 * time.Millisecond)
	after = runtime.NumGoroutine()

	if st != nil || err == nil {
		t.Fatalf("Parse() = (%v, %v), want a refusal for a page of 20 truncated streams", st, err)
	}
	var ie *IntegrityError
	if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
		t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
	}
	if !strings.Contains(err.Error(), "Page 1") {
		t.Errorf("the refusal does not name the page: %v", err)
	}
	if n := strings.Count(err.Error(), "damaged"); n != 1 {
		t.Errorf("the refusal reports %d problems; the first broken stream is the refusal", n)
	}
	if elapsed > 250*time.Millisecond {
		t.Errorf("refusing a page of 20 truncated streams took %v", elapsed)
	}
	if after > before {
		t.Errorf("goroutines went %d -> %d: a refused parse left a goroutine behind", before, after)
	}
	t.Logf("refused 20 truncated streams in %v on %d bytes, goroutines %d -> %d", elapsed, len(raw), before, after)
}

// TestAnHonestLengthStillParsesToTheSameRows is the positive control the whole fix stands or
// falls on, and it pins the *asymmetry* that is the actual finding:
//
//   - /Length SHORT truncates the library's section reader, the decode fails with a non-EOF
//     error, and that is the endless loop. Refused.
//   - /Length LONG is harmless: zlib terminates at the deflate end marker and ignores the
//     extra bytes, so the decode succeeds and the document reads normally. Refused would be a
//     false refusal, which is a bug in its own right — a real writer that declares a
//     pessimistic /Length must still import.
//
// So this asserts the honest document parses to the expected row AND that a /Length declared
// 1 and 64 bytes too long parses to the identical rows. Both were measured: 288 µs and 440 µs
// respectively, against the same 288 µs for the honest length.
func TestAnHonestLengthStillParsesToTheSameRows(t *testing.T) {
	operators := statementPageOperators()
	deflated := deflate(t, operators)

	// want is what the honest document must produce. Asserting the parse happened at all is
	// what makes this a control rather than a tautology: a guard that refused everything
	// would fail here.
	want := []string{"EFTPOS BUNNINGS 4021 PENRITH"}

	for _, tc := range []struct {
		name     string
		declared int
	}{
		{name: "honest /Length", declared: len(deflated)},
		{name: "/Length one byte long", declared: len(deflated) + 1},
		{name: "/Length 64 bytes long", declared: len(deflated) + 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := selfReferentialContentsPDF("5 0 R", filteredStreamObject("/FlateDecode", tc.declared, deflated))

			st, err, elapsed := parseWithDeadline(t, raw)
			if err != nil {
				t.Fatalf("Parse() refused a document with a sound deflate stream (/Length %d, stream %d bytes): %v",
					tc.declared, len(deflated), err)
			}
			if elapsed > 250*time.Millisecond {
				t.Errorf("parsing the %d-byte document took %v", len(raw), elapsed)
			}
			if len(st.Rows) != len(want) {
				t.Fatalf("parsed %d rows, want %d: %+v", len(st.Rows), len(want), st.Rows)
			}
			for i, w := range want {
				if !strings.Contains(st.Rows[i].Description, w) {
					t.Errorf("row %d reads %q, want it to contain %q", i+1, st.Rows[i].Description, w)
				}
			}
		})
	}
}

// TestAContentStreamWithAnUnclosedDelimiterIsRefusedFast is the second half of the P-F1
// class, and the half the decode check cannot see.
//
// A stream that decodes *cleanly* can still strand the lexer: readLiteralString,
// readHexString, readName and readByte all loop calling readByte(), which returns '\n' for
// ever once reload() has failed, so a construct whose terminator never arrives spins on
// fabricated newlines and Interpret's `tok == io.EOF` break is unreachable. Measured here on
// a 544-byte document whose entire content stream is `(`: no return in 3 s, and through the
// real parser the page-walk deadline fired at 5.0 s having allocated 1.79 GB, leaving a
// goroutine still allocating 448 MB per 500 ms after the handler returned. Deflating the same
// operators changes nothing — the decode is clean — which is why this is a separate guard.
//
// Both directions are asserted. Every shape that hangs must be refused, naming the page, in
// well under a second; and every honest or merely odd shape that does *not* hang must still
// be read, because the guard is a second private lexer and a false refusal would block a
// legitimate import (AGENTS.md: an obvious mistake in front of a customer is worse than a
// slower feature).
func TestAContentStreamWithAnUnclosedDelimiterIsRefusedFast(t *testing.T) {
	for _, tc := range []struct {
		name string
		ops  string
	}{
		{name: "a literal string", ops: "BT (abc"},
		{name: "a lone open paren", ops: "("},
		{name: "a hex string", ops: "BT <41"},
		{name: "a dictionary", ops: "BT << /A 1"},
		{name: "an array", ops: "BT [1 2"},
		{name: "an escaped close after an open paren", ops: `BT (abc`},
		{name: "a stray close paren before an open one", ops: "BT ) (abc"},
		{name: "a literal string in a real statement line", ops: "BT /F1 10 Tf 48 760 Td (01/08/26 SOMETHING 100.00 Tj ET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Once plain, once deflated: the decode result is identical, so a decode-based
			// guard would pass the deflated form and hang. This is the case that proves the
			// delimiter guard is doing work the decode guard cannot.
			for _, compressed := range []bool{false, true} {
				var stream string
				if compressed {
					d := deflate(t, tc.ops)
					stream = filteredStreamObject("/FlateDecode", len(d), d)
				} else {
					stream = contentStreamObject(tc.ops)
				}
				raw := selfReferentialContentsPDF("5 0 R", stream)

				_, err, elapsed := parseWithDeadline(t, raw)
				if err == nil {
					t.Fatalf("Parse() accepted a content stream with an unclosed delimiter (compressed=%v): %q", compressed, tc.ops)
				}
				var ie *IntegrityError
				if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
					t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
				}
				if !strings.Contains(err.Error(), "Page 1") {
					t.Errorf("the refusal does not name the page: %v", err)
				}
				if !strings.Contains(err.Error(), "malformed") {
					t.Errorf("refused for the wrong reason, so the delimiter guard is not what stopped it: %v", err)
				}
				if elapsed > 250*time.Millisecond {
					t.Errorf("refusing an unclosed delimiter took %v (compressed=%v)", elapsed, compressed)
				}
			}
		})
	}
}

// TestBalancedButUnusualOperatorsStillParse is the positive control for the delimiter guard:
// the eight shapes above hang, and these do not. They are the shapes a guard written a little
// too eagerly would refuse — escapes, nesting, comments containing a delimiter, the other
// delimiter kinds — and each must reach the parser and be read.
//
// The assertion is that the *structure* is not what refused the document. These fixtures
// carry no transactions, so the expected error is the "no transactions found" one; what
// matters is that it is not a page-naming structural refusal, and that it arrives in
// microseconds rather than never.
func TestBalancedButUnusualOperatorsStillParse(t *testing.T) {
	for _, tc := range []struct {
		name string
		ops  string
	}{
		{name: "a balanced literal string", ops: "BT (abc) Tj ET"},
		{name: "a nested and balanced literal string", ops: "BT (a(b)c) Tj ET"},
		{name: "an escaped close paren inside a string", ops: `BT (a\)b) Tj ET`},
		{name: "an escaped open paren inside a string", ops: `BT (a\(b) Tj ET`},
		{name: "a comment containing an open paren", ops: "BT % (unclosed\n1 0 0 1 0 0 cm ET"},
		{name: "a comment at end of file", ops: "BT % (unclosed"},
		{name: "a balanced hex string", ops: "BT <414243> Tj ET"},
		{name: "a balanced dictionary", ops: "BT << /A 1 >> ET"},
		{name: "a balanced array", ops: "BT [1 2] ET"},
		{name: "a balanced brace block", ops: "BT {1} ET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := selfReferentialContentsPDF("5 0 R", contentStreamObject(tc.ops))

			st, err, elapsed := parseWithDeadline(t, raw)
			if st != nil {
				t.Fatalf("a page of operators produced a statement")
			}
			var ie *IntegrityError
			if errors.As(err, &ie) {
				t.Fatalf("the guard refused a balanced document: %v", err)
			}
			if elapsed > 250*time.Millisecond {
				t.Errorf("reading %q took %v", tc.ops, elapsed)
			}
		})
	}
}
