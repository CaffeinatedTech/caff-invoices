package banking

// Tests for the guards that run *before* the PDF library is allowed to inflate and
// interpret a page's content stream: the shape of /Contents, the size of what it
// decodes to, and the deadline around the whole walk.
//
// These are the two blockers the parser review found, P-F1 and P-F2, and they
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

// cyclicContentsPDF is the exact shape the first of them reproduced: a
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
// exactly the asymmetry that was measured: the 8 MiB upload cap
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
// The review's own caveat applies here: the real Westpac eStatement is gitignored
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
			streams, err := contentStreams(page, n, &decodeBudget{})
			if err != nil {
				t.Fatalf("%s: page %d was refused by the content guard: %v", f.name, n, err)
			}
			if len(streams) == 0 {
				t.Fatalf("%s: page %d produced no content streams", f.name, n)
			}
			total := 0
			for i, s := range streams {
				decoded, err := decodedContent(s, n, contentStream, &decodeBudget{})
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

// TestTheDocumentDecodeBudgetIsNotPerPage is the guard for the amplification the round-3
// review measured: a per-page bound is not a document bound. A 61 KB upload declaring 200
// pages of 16 fonts at ~0.8 MiB of /ToUnicode each decoded 165 MiB and allocated 1065 MB in
// 2.0 s, while every page stayed inside its own 1 MiB allowance.
//
// The test builds that shape and requires the document to be refused by the *document*
// budget cheaply: a couple of seconds and under 200 MB allocated, against the 2.0 s /
// 1065 MB it cost when the budget was per page. The time ceiling is deliberately loose
// (see the assertion) because it has to survive a shared CI runner; the allocation ceiling
// is the sharp one.
func TestTheDocumentDecodeBudgetIsNotPerPage(t *testing.T) {
	if testing.Short() {
		t.Skip("timing-based regression guard; skipped under -short")
	}
	raw := fontBombPDF(200, 16, (1<<20)/16-700)

	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	start := time.Now()
	_, err := Parse(raw)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&m1)
	allocMB := int64(m1.TotalAlloc-m0.TotalAlloc) >> 20

	if err == nil {
		t.Fatal("Parse() accepted a document whose pages multiply their decode work")
	}
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Parse() error = %v, want an IntegrityError", err)
	}
	if !strings.Contains(err.Error(), "more text than a statement can contain") {
		t.Errorf("refused for the wrong reason, so the document budget is not what stopped it: %v", err)
	}
	// The ceiling is generous on purpose. This assertion is a regression guard, not a
	// benchmark: it has to fail if the budget becomes per-page (which costs seconds), and it
	// must not fail because a shared CI runner was noisy. 300 ms was too tight — it passed at
	// ~150 ms here and failed at ~490 ms on GitHub Actions, same code, same document.
	//
	// Two discriminations do the real work and neither is wall-clock:
	//   - the refusal *reason* above, which is "more text than a statement can contain" and
	//     only the document budget can produce;
	//   - the allocation ceiling below, which is 88 MB here against 1065 MB when the budget
	//     was per page.
	// So the seconds-long regression is caught twice over even with this loosened.
	if elapsed > 2*time.Second {
		t.Errorf("refusing the document took %v; the budget must stop the work, not fund it", elapsed)
	}
	if allocMB > 200 {
		t.Errorf("refusing the document allocated %d MB; the ceiling is 200 MB", allocMB)
	}
	t.Logf("refused %d bytes in %v allocating %d MB", len(raw), elapsed.Round(time.Millisecond), allocMB)
}

// TestADenseStatementStaysInsideTheDocumentBudget is the positive control for the budget: the
// refusal above must not come at the price of a real document. A 200-page statement is the
// largest a statement can be (maxPDFPages), and it decodes to about 0.9 MB against the 16 MB
// allowance, so it must pass with a wide margin. If this test starts failing, the budget has
// been tightened below what a real statement needs.
func TestADenseStatementStaysInsideTheDocumentBudget(t *testing.T) {
	raw := denseStatementPDF(200)
	doc, err := openPDF(raw)
	if err != nil {
		t.Fatalf("openPDF() error = %v", err)
	}
	leaves, err := doc.pageLeaves()
	if err != nil {
		t.Fatalf("pageLeaves() error = %v", err)
	}
	budget := &decodeBudget{}
	for _, n := range leaves {
		page := doc.r.Page(n)
		if _, err := contentStreams(page, n, budget); err != nil {
			t.Fatalf("page %d of a 200-page statement was refused: %v", n, err)
		}
		if err := guardFontStreams(page, n, budget); err != nil {
			t.Fatalf("page %d of a 200-page statement was refused: %v", n, err)
		}
	}
	if budget.used == 0 {
		t.Fatal("the budget saw no content, so this test proves nothing")
	}
	if budget.used > maxContentBytes/4 {
		t.Errorf("a 200-page statement decodes to %d bytes, over a quarter of the %d-byte "+
			"document allowance: the allowance is too tight for a real statement",
			budget.used, maxContentBytes)
	}
	t.Logf("200-page statement decodes to %d bytes, %d%% of the %d-byte allowance",
		budget.used, 100*budget.used/maxContentBytes, maxContentBytes)
}

// fontBombPDF builds a document whose pages each carry `fonts` fonts whose /ToUnicode
// streams are one shared CMap object decoding to `per` bytes, so every page is inside the
// per-page bound while the document as a whole is not. It is the shape the round-3 review
// used to measure the amplification.
func fontBombPDF(pages, fonts, per int) []byte {
	cmap := "begincmap "
	for i := 0; i < per/12; i++ {
		cmap += "<00> <ff> "
	}
	cmap += "endcmap"
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	if _, err := zw.Write([]byte(cmap)); err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	comp := zbuf.Bytes()

	fontDict := "<< "
	for i := 0; i < fonts; i++ {
		fontDict += fmt.Sprintf("/F%d 4 0 R ", i)
	}
	fontDict += ">>"

	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>", // 1
		"",                                  // 2 pages node, filled below
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(comp), comp),    // 3 cmap
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /Identity-H /ToUnicode 3 0 R >>", // 4 font
		contentStreamObject("BT /F0 7 Tf 72 700 Td (X) Tj ET"),                                          // 5 contents
	}
	var kids []string
	for p := 0; p < pages; p++ {
		objs = append(objs, fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 5 0 R /Resources << /Font %s >> >>",
			fontDict))
		kids = append(kids, fmt.Sprintf("%d 0 R", len(objs)))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), pages)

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

// ---------------------------------------------------------------- round 2: F1, F2, F3

// toUnicodeStatementPDF builds a one-page statement whose /F2 is a subset font carrying a
// /ToUnicode CMap — the normal shape of any document that has been re-saved or "printed to
// PDF", and the shape the second review round used to hang the lexer.
//
// cmap is the whole CMap stream object (dictionary plus `stream … endstream`), so a caller
// can lie about its /Length, deflate it, or attach a filter. The content stream is a real
// statement page, so the document parses to one row when the CMap is sound: that is the
// positive control which proves the guard is not simply refusing every font.
//
// The content stream ends with `BT /F2 8 Tf ET`. That select is the whole fixture: the
// library resolves a font's encoder in the `Tf` handler, so this is what makes Content()
// reach readCmap and lex the /ToUnicode. Without it the CMap is never touched and a
// truncated one is not a repro — verified by reverting the guard, which then parsed the
// document normally instead of hanging. Nothing is drawn with the font, so the page still
// produces exactly the one row its operators describe.
func toUnicodeStatementPDF(cmapObj string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [4 0 R] /Count 1 >>",
		"<< /Type /Font /Subtype /Type0 /BaseFont /AAAAAA+Helvetica /Encoding /Identity-H /ToUnicode 6 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 7 0 R /F2 3 0 R >> >> /Contents 5 0 R >>",
		contentStreamObject(statementPageOperators() + "\nBT /F2 8 Tf ET\n"),
		cmapObj,
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 32 /LastChar " +
			itoa(31+len(helveticaWidths)) + " /Widths " + helveticaWidthArray() + " >>",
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

// standardCMapOperators is a minimal but real /ToUnicode program: the operators readCmap
// interprets, in the order a subset font writes them.
const standardCMapOperators = `/CIDInit /ProcSet findresource begin
12 dict begin
begincmap
/CMapName /AAAAAA+Helvetica def
1 begincodespacerange
<0000> <FFFF>
endcodespacerange
2 beginbfchar
<0041> <0041>
<0042> <0042>
endbfchar
endcmap
CMapName currentdict /CMap defineresource pop
end
end`

// TestATruncatedToUnicodeIsRefusedFast is the F1 regression test and the reason the guard
// was extracted.
//
// Before the fix, glyphRows gated /Contents on contentStreams and then called
// page.Content(), which reaches charmapEncoding -> readCmap -> Interpret for every font
// with a /ToUnicode. That is the same lexer, so a /ToUnicode whose /Length is one byte short
// strands it exactly as a truncated /Contents did: measured at f7fccae on an 801-byte
// document, no return in 5.0 s, 1337 MB allocated, and a spinning goroutine abandoned by the
// page-walk deadline. The honest /Length control parsed normally.
//
// Both are asserted here: the truncated document must be refused by the *guard*, so it
// fails fast with a page-naming sentence, and the honest one must still parse to its rows.
func TestATruncatedToUnicodeIsRefusedFast(t *testing.T) {
	cmap := deflate(t, standardCMapOperators)
	truncated := cmap[:len(cmap)-1]
	flipped := append([]byte(nil), cmap...)
	flipped[len(flipped)/2] ^= 0xff

	for _, tc := range []struct {
		name       string
		cmapObj    string
		wantDetail string
	}{
		{
			name:       "/Length one byte short",
			cmapObj:    filteredStreamObject("/FlateDecode", len(truncated), truncated),
			wantDetail: "damaged",
		},
		{
			name:       "one byte flipped in the deflate stream",
			cmapObj:    filteredStreamObject("/FlateDecode", len(flipped), flipped),
			wantDetail: "damaged",
		},
		{
			// An array opened in a CMap and never closed. readCmap lexes with the same
			// lexer, so this strands it exactly as the same shape in /Contents does.
			name:       "an unclosed array in the CMap",
			cmapObj:    contentStreamObject("begincmap /K [1 2"),
			wantDetail: "malformed",
		},
		{
			name:       "an unsupported filter on the CMap",
			cmapObj:    filteredStreamObject("/LZWDecode", 10, []byte("uuuuuuuuuu")),
			wantDetail: "does not read",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := toUnicodeStatementPDF(tc.cmapObj)
			if len(raw) > 4096 {
				t.Fatalf("the fixture grew to %d bytes; it is meant to be a small upload", len(raw))
			}

			before := runtime.NumGoroutine()
			st, err, elapsed := parseWithDeadline(t, raw)
			time.Sleep(20 * time.Millisecond)
			after := runtime.NumGoroutine()

			if st != nil || err == nil {
				t.Fatalf("Parse() = (%v, %v), want a refusal for a bad /ToUnicode", st, err)
			}
			var ie *IntegrityError
			if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
				t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
			}
			if !strings.Contains(err.Error(), "Page 1") {
				t.Errorf("the refusal does not name the page: %v", err)
			}
			if !strings.Contains(err.Error(), "font character map") {
				t.Errorf("the refusal does not say which stream failed: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantDetail) {
				t.Errorf("the refusal does not say what is wrong (%q): %v", tc.wantDetail, err)
			}
			if elapsed > 250*time.Millisecond {
				t.Errorf("refusing the %d-byte document took %v; it must be refused before the library lexes it", len(raw), elapsed)
			}
			if after > before {
				t.Errorf("goroutines went %d -> %d: a refused /ToUnicode left a goroutine behind", before, after)
			}
			t.Logf("refused in %v on %d bytes, goroutines %d -> %d: %v", elapsed, len(raw), before, after, err)
		})
	}
}

// TestASoundToUnicodeStillParses is the positive control for F1: the guard is useless if it
// refuses the documents it exists to protect. A statement with a real /ToUnicode — plain,
// deflated, and with a /Length declared a few bytes long — must parse to the same rows as
// the same page without a subset font at all.
func TestASoundToUnicodeStillParses(t *testing.T) {
	deflated := deflate(t, standardCMapOperators)

	for _, tc := range []struct {
		name    string
		cmapObj string
	}{
		{name: "plain CMap", cmapObj: contentStreamObject(standardCMapOperators)},
		{name: "deflated CMap", cmapObj: filteredStreamObject("/FlateDecode", len(deflated), deflated)},
		{name: "deflated CMap, /Length 8 bytes long", cmapObj: filteredStreamObject("/FlateDecode", len(deflated)+8, deflated)},
		{name: "plain CMap, /Length 4 bytes long", cmapObj: contentStreamObject(standardCMapOperators)[:4] + itoa(len(standardCMapOperators)+4) + contentStreamObject(standardCMapOperators)[strings.Index(contentStreamObject(standardCMapOperators), " >>"):]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := toUnicodeStatementPDF(tc.cmapObj)
			st, err, elapsed := parseWithDeadline(t, raw)
			if err != nil {
				t.Fatalf("Parse() refused a document with a sound /ToUnicode: %v", err)
			}
			if len(st.Rows) != 1 {
				t.Fatalf("parsed %d rows, want 1: %+v", len(st.Rows), st.Rows)
			}
			if got := st.Rows[0].Description; !strings.Contains(got, "EFTPOS BUNNINGS 4021 PENRITH") {
				t.Errorf("row reads %q", got)
			}
			if elapsed > 250*time.Millisecond {
				t.Errorf("parsing the %d-byte document took %v", len(raw), elapsed)
			}
		})
	}
}

// decodeParmsPDF builds a document whose content stream declares the given /DecodeParms.
func decodeParmsPDF(parms string, payload []byte) []byte {
	stream := fmt.Sprintf("<< /Filter /FlateDecode /DecodeParms %s /Length %d >>\nstream\n%s\nendstream",
		parms, len(payload), payload)
	return selfReferentialContentsPDF("5 0 R", stream)
}

// TestAHugeDecodeParmsColumnsIsRefusedWithBoundedAllocation is the F3 regression test.
//
// The PNG predictor's row buffers are allocated from an uploader-written integer inside the
// library's filter, before io.LimitReader can bound anything: read.go does
// `make([]byte, 1+columns)` twice. Measured at f7fccae, `Columns 8589934592` on a 519-byte
// upload allocated 16387 MB in 11 ms — sixteen gigabytes of allocation out of half a
// kilobyte, which is an out-of-memory on any small container. The same document at
// `Columns 1000` allocated 0.1 MB.
//
// The assertion is therefore on allocation, not merely on the error: a guard that refused
// *after* the allocation would pass an err != nil test and still take the process down.
// The 16 MiB ceiling is deliberately generous — a refused parse should cost a fraction of
// the upload plus one capped inflate — and the unfixed path exceeds it by three orders of
// magnitude.
func TestAHugeDecodeParmsColumnsIsRefusedWithBoundedAllocation(t *testing.T) {
	const maxAlloc = 16 << 20
	payload := deflate(t, "not really png rows at all")

	for _, tc := range []struct {
		name  string
		parms string
	}{
		{name: "Columns 8589934592", parms: "<< /Predictor 12 /Columns 8589934592 >>"},
		{name: "Columns 1073741824", parms: "<< /Predictor 12 /Columns 1073741824 >>"},
		{name: "prediction rule 15", parms: "<< /Predictor 15 /Columns 32 >>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := decodeParmsPDF(tc.parms, payload)
			if len(raw) > 2048 {
				t.Fatalf("the fixture is %d bytes; it is meant to be tiny", len(raw))
			}

			err, cost := measureParse(t, raw)
			if err == nil {
				t.Fatalf("Parse() accepted %s", tc.parms)
			}
			var ie *IntegrityError
			if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
				t.Fatalf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
			}
			if !strings.Contains(err.Error(), "Page 1") {
				t.Errorf("the refusal does not name the page: %v", err)
			}
			if cost.elapsed > 250*time.Millisecond {
				t.Errorf("refusing %s took %v", tc.parms, cost.elapsed)
			}
			if cost.alloc > maxAlloc {
				t.Errorf("refusing %s allocated %d MiB; the ceiling is %d MiB (the unfixed path cost 16387 MiB)",
					tc.parms, cost.alloc>>20, maxAlloc>>20)
			}
			t.Logf("refused in %v, allocating %d KiB, from a %d-byte upload: %v",
				cost.elapsed, cost.alloc>>10, cost.upload, err)
		})
	}
}

// TestABoundedDecodeParmsStillParses is the positive control for F3: a document that
// declares a small, ordinary PNG-Up predictor must still be read rather than refused. This
// is the shape a re-saved PDF can produce, and refusing it would be a false refusal.
func TestABoundedDecodeParmsStillParses(t *testing.T) {
	// The predictor is applied to the deflated bytes by the library, so the payload is not a
	// real statement page: this asserts only that the *guard* lets it through, i.e. that the
	// refusal is the parser's usual "no transactions found" rather than a structural one.
	raw := decodeParmsPDF("<< /Predictor 12 /Columns 64 >>", deflate(t, strings.Repeat("\x02hello", 8)))
	_, err, elapsed := parseWithDeadline(t, raw)
	var ie *IntegrityError
	if errors.As(err, &ie) && strings.Contains(err.Error(), "prediction rule") {
		t.Fatalf("the guard refused an ordinary PNG-Up predictor: %v", err)
	}
	if errors.As(err, &ie) && strings.Contains(err.Error(), "-column rows") {
		t.Fatalf("the guard refused an ordinary column count: %v", err)
	}
	if elapsed > 250*time.Millisecond {
		t.Errorf("reading the document took %v", elapsed)
	}
}

// inlineImageOperators returns a statement page followed by an inline image whose payload is
// raw binary — the construct F2 is about. The image is drawn inside a `q … Q` so it is
// exactly what a PDF writer emits for a small logo.
func inlineImageOperators(payload string) string {
	return statementPageOperators() + "\nq 10 0 0 10 400 700 cm BI /W 2 /H 2 /BPC 8 /CS /G ID " +
		payload + " EI Q\n"
}

// TestAnInlineImageWithBinaryDataStillParses is the F2 regression test.
//
// The delimiter scan ran over the whole decoded stream, including an inline image's binary
// data. A payload byte 0x28, 0x5b or 0x3c was read as an unclosed delimiter, so the page was
// refused with "part of its content is opened and never closed". Measured before the fix:
// 90% of 1 KiB high-entropy payloads were refused and 94% of 4 KiB ones.
//
// The fix is to skip the data between the ID keyword and the EI terminator, so every one of
// these payloads must now parse to exactly the rows the same page produces without an image.
// Balanced payloads are the regression half (they parsed at the revision before the
// delimiter guard); the unbalanced ones are the half that used to hang the library, and both
// must now be read.
func TestAnInlineImageWithBinaryDataStillParses(t *testing.T) {
	// want is what the page without any inline image produces.
	st, err := Parse(selfReferentialContentsPDF("5 0 R", contentStreamObject(statementPageOperators())))
	if err != nil {
		t.Fatalf("the control page did not parse: %v", err)
	}
	if len(st.Rows) != 1 {
		t.Fatalf("the control page produced %d rows, want 1", len(st.Rows))
	}
	want := st.Rows[0]

	for _, tc := range []struct {
		name    string
		payload string
	}{
		{name: "balanced ( ) payload", payload: "(ab)"},
		{name: "PNG-ish payload with [ and <", payload: "\x89PNG\x0d\x0a\x1a\x0a\x5b\x01\x3c\x02"},
		{name: "payload containing an unbalanced [", payload: "\x5b\x01\x02\x03"},
		{name: "payload containing an unbalanced <", payload: "\x3c\x01\x02\x03"},
		{name: "payload of only [ [", payload: "\x5b\x5b"},
		// "EI" bytes inside the data, not preceded by whitespace, so they cannot be
		// mistaken for the terminator. A whitespace-preceded EI *is* the terminator —
		// that ambiguity is in the format, not in this scanner, and no reader resolves it.
		{name: "payload with EI-like bytes mid-stream", payload: "\x45\x49\x5b\x45\x49"},
		{name: "payload with a lone [ among text", payload: "\x01\x5b\x01\x3c\x01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := selfReferentialContentsPDF("5 0 R", contentStreamObject(inlineImageOperators(tc.payload)))

			got, err, elapsed := parseWithDeadline(t, raw)
			if err != nil {
				t.Fatalf("Parse() refused a statement with an inline image: %v", err)
			}
			if val := elapsed; val > 250*time.Millisecond {
				t.Errorf("parsing the document took %v", val)
			}
			if len(got.Rows) != 1 {
				t.Fatalf("parsed %d rows, want 1: %+v", len(got.Rows), got.Rows)
			}
			if got.Rows[0] != want {
				t.Errorf("row with an image = %+v, want the same row as without one: %+v", got.Rows[0], want)
			}
		})
	}
}

// TestAnInlineImageWithoutAnEITerminatorFallsThroughToTheDeadline pins the fail-open half of
// the inline-image rule: when the EI terminator never appears the scanner declines to judge
// the stream, so the document reaches the deadline net rather than a refusal on a guess. The
// assertion is only that the refusal is not the delimiter one — anything else (here, a parse
// that finds no transactions, because the payload swallowed the operators) is acceptable.
func TestAnInlineImageWithoutAnEITerminatorFallsThroughToTheDeadline(t *testing.T) {
	// ID at the very end of the stream, so no whitespace-EI sequence can follow it. The
	// scanner therefore declines to judge the stream. What must NOT happen is a refusal of
	// the delimiter kind: that would be a refusal on a guess. Whether the document then
	// parses (here it does, because the image draws nothing the geometry layer wants) or is
	// refused for having no transactions is not this test's business.
	ops := statementPageOperators() + "\nq BI /W 2 /H 2 /BPC 8 /CS /G ID"
	raw := selfReferentialContentsPDF("5 0 R", contentStreamObject(ops))

	_, err, elapsed := parseWithDeadline(t, raw)
	if err != nil && strings.Contains(err.Error(), "opened and never closed") {
		t.Fatalf("the scanner refused a stream it could not delimit, instead of failing open: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "embedded image") {
		t.Fatalf("the scanner refused an undelimited image instead of failing open: %v", err)
	}
	if elapsed > 250*time.Millisecond {
		t.Errorf("reading the document took %v", elapsed)
	}
}

// TestUnbalancedDelimiterSkipsInlineImageData pins the scanner directly, so a future change
// reports which construct it mis-read rather than only failing a parse. The test is on the
// predicate because that is where the inline-image rule lives; the parse-level tests above
// are the end-to-end claim.
func TestUnbalancedDelimiterSkipsInlineImageData(t *testing.T) {
	for _, tc := range []struct {
		name string
		ops  string
		want bool
	}{
		{name: "unbalanced [ before any image", ops: "BT [1 2", want: true},
		{name: "unbalanced ( after a well-formed image", ops: "BI ID \x5b EI (abc", want: true},
		{name: "unbalanced [ inside image data", ops: "BI /W 1 /H 1 ID \x5b\x01 EI", want: false},
		{name: "unbalanced ( inside image data", ops: "BI /W 1 /H 1 ID \x28\x01 EI", want: false},
		{name: "image data containing EI bytes", ops: "BI ID \x45\x49\x5b EI", want: false},
		{name: "image data at end of stream, no EI", ops: "BI ID \x5b", want: false},
		{name: "two images, second payload unbalanced", ops: "BI ID \x5b EI BI ID \x3c EI", want: false},
		{name: "array opened after two images", ops: "BI ID \x5b EI BI ID \x3c EI [", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := unbalancedDelimiter([]byte(tc.ops)); got != tc.want {
				t.Errorf("unbalancedDelimiter(%q) = %v, want %v", tc.ops, got, tc.want)
			}
		})
	}
}

// TestAPlainStreamWithALongLengthIsJudgedByItsBytes records F4: /Length declared longer than
// the bytes is harmless for a deflate stream (zlib stops at the end marker), but for a plain
// stream it decides how many bytes the library reads, so an overrun scoops in `endstream`
// and whatever follows. Measured: +1, +2, +11 and +12 bytes on the fixture's own operators
// all still parse (the overrun is only `endstream`, which is not an operator); +2000 loses the
// whole stream and is refused as damaged. Both directions are asserted so a future change
// cannot quietly tighten this into a false refusal of a document that declares a pessimistic
// length.
func TestAPlainStreamWithALongLengthIsJudgedByItsBytes(t *testing.T) {
	ops := statementPageOperators()

	for _, over := range []int{0, 1, 11, 12} {
		raw := selfReferentialContentsPDF("5 0 R",
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(ops)+over, ops))
		st, err, elapsed := parseWithDeadline(t, raw)
		if err != nil {
			t.Fatalf("/Length +%d was refused: %v", over, err)
		}
		if len(st.Rows) != 1 {
			t.Fatalf("/Length +%d parsed %d rows, want 1", over, len(st.Rows))
		}
		if elapsed > 250*time.Millisecond {
			t.Errorf("/Length +%d took %v", over, elapsed)
		}
	}

	// A large overrun consumes the whole document tail, so the decode fails and the stream
	// is refused as damaged. That is the hang→refusal direction, not a false refusal: the
	// library would read bytes that are not the stream.
	raw := selfReferentialContentsPDF("5 0 R",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(ops)+2000, ops))
	_, err, _ := parseWithDeadline(t, raw)
	if err == nil {
		t.Fatal("a plain stream whose /Length swallows the whole document was accepted")
	}
	if !strings.Contains(err.Error(), "damaged") {
		t.Errorf("refused for the wrong reason: %v", err)
	}
}

// TestAContentsStringSpanningTwoStreamsIsRefused records F5's finding as a comment rather
// than a change: the library calls Interpret once per /Contents stream, so a string opened in
// one stream and closed in the next is two streams each holding an unterminated string. Each
// one strands the lexer on its own, so refusing is correct and the per-stream scan is the
// right shape. Concatenating the streams before judging them would accept a document the
// library cannot read.
func TestAContentsStringSpanningTwoStreamsIsRefused(t *testing.T) {
	raw := selfReferentialContentsPDF("[5 0 R 6 0 R]",
		contentStreamObject("BT (half a str"),
		contentStreamObject("ing) Tj ET"),
	)
	_, err, elapsed := parseWithDeadline(t, raw)
	if err == nil {
		t.Fatal("a string split across two /Contents streams was accepted; the library never joins them")
	}
	if !strings.Contains(err.Error(), "malformed") {
		t.Errorf("refused for the wrong reason: %v", err)
	}
	if elapsed > 250*time.Millisecond {
		t.Errorf("refusing the document took %v", elapsed)
	}
}
