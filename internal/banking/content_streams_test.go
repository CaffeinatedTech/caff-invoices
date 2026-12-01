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
// It checks the fixture's own described shape (a real stream per page) against the guard
// directly, so a bound that is too tight fails here rather than in a web test.
func TestTheCommittedFixtureStillPassesEveryGuard(t *testing.T) {
	for _, f := range []struct {
		name string
		raw  []byte
	}{{"clean fixture", cleanFixture().build()}, {"single page fixture", singlePageFixture().build()}} {
		doc, err := openPDF(f.raw)
		if err != nil {
			t.Fatalf("%s: openPDF() error = %v", f.name, err)
		}
		leaves, err := doc.pageLeaves()
		if err != nil {
			t.Fatalf("%s: pageLeaves() error = %v", f.name, err)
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
			for i, s := range streams {
				if got := decodedContentBytes(s); got > maxPageContentBytes {
					t.Fatalf("%s: page %d stream %d decodes to %d bytes, over the %d-byte bound",
						f.name, n, i, got, maxPageContentBytes)
				}
			}
		}
	}
}
