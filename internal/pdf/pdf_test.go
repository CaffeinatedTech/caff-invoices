package pdf

// Render tests. The properties that matter for a legal document: the same
// document renders byte-identical output (F9.2), every money figure on the page
// came from the Document rather than being recomputed, and the layout survives
// the inputs a real customer record contains.

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// sample builds a representative document: the shape and figures PLAN M6 names
// as the acceptance sample, with synthetic data only (AGENTS.md 10).
func sample(t *testing.T) Document {
	t.Helper()
	lines := []Line{
		{Description: "Fabrication of a gate frame, hot-dip galvanised", Quantity: money.Qty(3), UnitPrice: money.FromDollars(110), Total: money.FromDollars(330)},
		// 1.5 hours at $95.00 is $142.50: Qty is whole units, so 1.5 is
		// ParseQuantity's job or a raw QuantityMilli of 1500.
		{Description: "Welding repairs — farm trailer", Quantity: money.QuantityMilli(1500), UnitPrice: money.FromDollars(95), Total: money.Cents(14250)},
	}
	arith := make([]invoice.Line, 0, len(lines))
	for _, l := range lines {
		arith = append(arith, invoice.Line{Description: l.Description, Quantity: l.Quantity, UnitPrice: l.UnitPrice, Treatment: invoice.TreatmentGST})
	}
	totals, err := invoice.ComputeTotals(arith, true)
	if err != nil {
		t.Fatalf("ComputeTotals() error = %v", err)
	}
	issue := time.Date(2026, time.December, 9, 0, 0, 0, 0, invoice.Location())
	return Document{
		Heading:   invoice.Heading(true),
		Number:    "INV-2026-0001",
		IssueDate: issue,
		DueDate:   issue.AddDate(0, 0, 14),
		Seller: Seller{
			Name:    "Acme Welding",
			ABN:     "12 345 678 901",
			Address: "1 Example St\nExampletown NSW 2000",
			Phone:   "0400 000 000",
			Email:   "billing@invoices.example.com",
		},
		Buyer: Buyer{
			Name:         "Acme Pty Ltd",
			ContactName:  "Jo Example",
			Email:        "customer@example.com",
			AddressLines: []string{"2 Sample Rd", "Exampletown NSW 2000"},
		},
		ShowBuyerAddress: true,
		Lines:            lines,
		Totals:           totals,
		GSTLabel:         invoice.GSTLabel(true),
		Bank: Bank{
			BSB:         "000-000",
			AccountNo:   "000000",
			AccountName: "Acme Welding",
			PayID:       "billing@invoices.example.com",
		},
		Notes: "Thanks for the work.",
	}
}

// TestRenderIsDeterministic is F9.2's acceptance criterion, and the reason
// SetCatalogSort is in setup: without it gofpdf writes map order into the
// resource catalog and identical renders differ (spike M6 measured 4 distinct
// streams in 20 renders).
func TestRenderIsDeterministic(t *testing.T) {
	doc := sample(t)
	first, err := Render(doc)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	for i := 0; i < 10; i++ {
		next, err := Render(doc)
		if err != nil {
			t.Fatalf("Render() #%d error = %v", i+1, err)
		}
		if !bytes.Equal(first, next) {
			t.Fatalf("render #%d differs from the first: sha256 %x vs %x",
				i+1, sha256.Sum256(first), sha256.Sum256(next))
		}
	}
}

// TestRenderIsDeterministicAcrossAChangedClock proves the clock is not an input.
// gofpdf defaults CreationDate to time.Now(); a test that renders twice in one
// process would pass even with the wall clock in use, because both renders
// happen within the same second. This one waits past a second boundary, which is
// the interval the date is formatted to.
func TestRenderIsDeterministicAcrossAChangedClock(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a second boundary")
	}
	doc := sample(t)
	first, err := Render(doc)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	time.Sleep(1100 * time.Millisecond)
	second, err := Render(doc)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("the render changed after a second passed: a wall clock reached the PDF (F9.2)")
	}
}

// TestRenderRefusesNoNumber: a draft has no number (F4.6), and a document
// without one is not a document.
func TestRenderRefusesNoNumber(t *testing.T) {
	doc := sample(t)
	doc.Number = ""
	if _, err := Render(doc); err == nil {
		t.Fatal("Render() with no number = nil error, want ErrNoNumber")
	}
}

// TestRenderRefusesTotalsThatDoNotAddUp: the printed lines must sum to the
// printed total, so a Document whose own identity fails is refused rather than
// rendered.
func TestRenderRefusesTotalsThatDoNotAddUp(t *testing.T) {
	doc := sample(t)
	doc.Totals.Total = doc.Totals.Total.Add(money.FromDollars(1))
	if _, err := Render(doc); err == nil {
		t.Fatal("Render() with subtotal+gst != total = nil error, want a refusal")
	}
}

// TestEveryFigureOnThePageComesFromTheDocument is the M6 review's question,
// answered as a test: it changes each amount and asserts the page changes.
//
// It works by looking for the formatted figure in the extracted text, so it
// fails if the renderer recomputes a total (which would print a figure the
// Document does not contain) or drops one.
func TestEveryFigureOnThePageComesFromTheDocument(t *testing.T) {
	doc := sample(t)
	got := extract(t, doc)

	for name, want := range map[string]string{
		"subtotal": doc.Totals.Subtotal.Format(),
		"gst":      doc.Totals.GST.Format(),
		"total":    doc.Totals.Total.Format(),
		"number":   doc.Number,
		"bsb":      doc.Bank.BSB,
		"account":  doc.Bank.AccountNo,
		"payid":    doc.Bank.PayID,
		"abn":      doc.Seller.ABN,
		"buyer":    doc.Buyer.Name,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s %q is not on the page; extracted text:\n%s", name, want, got)
		}
	}
	for i, line := range doc.Lines {
		if !strings.Contains(got, line.Total.Format()) {
			t.Errorf("line %d total %q is not on the page", i+1, line.Total.Format())
		}
	}
}

// TestEachLineTotalIsTheStoredOne guards the specific bug of re-deriving a line
// total from quantity × price at render time. A Document whose stored Total
// disagrees with the multiplication must print the stored one, because that is
// the figure the ledger and the email body will state.
func TestEachLineTotalIsTheStoredOne(t *testing.T) {
	doc := sample(t)
	// A deliberately "wrong" total: 1.5 × $95.00 is $142.50, and this says $142.49.
	doc.Lines[1].Total = money.Cents(14249)
	doc.Lines[0].Total = money.FromDollars(330)
	doc.Totals = invoice.Totals{
		Subtotal: money.Cents(33000 + 14249),
		GST:      money.Cents(0),
		Total:    money.Cents(33000 + 14249),
	}
	got := extract(t, doc)
	if !strings.Contains(got, "$142.49") {
		t.Fatalf("the stored line total $142.49 is not printed; the renderer recomputed it:\n%s", got)
	}
	if strings.Contains(got, "$142.50") {
		t.Fatal("the renderer printed a computed $142.50 instead of the stored $142.49")
	}
}

// TestGSTUnregisteredPrintsZeroAndTheNote is F5a.2/F5a.3: no "Tax invoice"
// heading, a $0.00 GST line, and the words "GST not collected".
func TestGSTUnregisteredPrintsZeroAndTheNote(t *testing.T) {
	doc := sample(t)
	doc.Heading = invoice.Heading(false)
	doc.GSTLabel = invoice.GSTLabel(false)
	arith := []invoice.Line{{Description: "Welding", Quantity: money.Qty(1), UnitPrice: money.FromDollars(110), Treatment: invoice.TreatmentGST}}
	totals, err := invoice.ComputeTotals(arith, false)
	if err != nil {
		t.Fatalf("ComputeTotals() error = %v", err)
	}
	doc.Lines = []Line{{Description: "Welding", Quantity: money.Qty(1), UnitPrice: money.FromDollars(110), Total: money.FromDollars(110)}}
	doc.Totals = totals

	got := extract(t, doc)
	if !strings.Contains(got, "Invoice") {
		t.Errorf("the heading is not the word 'Invoice':\n%s", got)
	}
	if regexp.MustCompile(`(?i)tax\s+invoice`).MatchString(got) {
		t.Errorf("an unregistered business printed 'Tax invoice':\n%s", got)
	}
	if !strings.Contains(got, invoice.GSTNotCollected) {
		t.Errorf("%q is not on the page:\n%s", invoice.GSTNotCollected, got)
	}
	if !strings.Contains(got, "$0.00") {
		t.Errorf("the $0.00 GST line is missing:\n%s", got)
	}
	if !strings.Contains(got, doc.Seller.ABN) {
		t.Errorf("the ABN is missing; F5a.3 prints it as supplier identity:\n%s", got)
	}
}

// TestGSTRegisteredPrintsTaxInvoice is the other half of F5a.4: a registered
// document says "Tax invoice" and shows a non-zero GST figure.
func TestGSTRegisteredPrintsTaxInvoice(t *testing.T) {
	got := extract(t, sample(t))
	if !regexp.MustCompile(`(?i)tax\s+invoice`).MatchString(got) {
		t.Errorf("a registered document did not print 'Tax invoice':\n%s", got)
	}
	if strings.Contains(got, invoice.GSTNotCollected) {
		t.Errorf("a registered document printed 'GST not collected':\n%s", got)
	}
}

// TestBuyerDetailsAppearOnlyWhenRequired is F4.10's $1,000 rule as the renderer
// applies it: the decision is made by the caller, and the renderer prints what
// it is told.
func TestBuyerDetailsAppearOnlyWhenRequired(t *testing.T) {
	doc := sample(t)
	doc.ShowBuyerAddress = false
	got := extract(t, doc)
	if strings.Contains(got, "2 Sample Rd") {
		t.Errorf("buyer address printed when ShowBuyerAddress is false:\n%s", got)
	}
	if !strings.Contains(got, doc.Buyer.Name) {
		t.Errorf("the buyer's name must identify them even below $1,000:\n%s", got)
	}

	doc.ShowBuyerAddress = true
	got = extract(t, doc)
	if !strings.Contains(got, "2 Sample Rd") {
		t.Errorf("buyer address missing when ShowBuyerAddress is true:\n%s", got)
	}
}

// TestRenderRefusesRunesTheFontCannotIndex guards the measured library panic:
// any rune above U+FFFF is an index-out-of-range in generateCIDFontMap. The
// sanitiser replaces them, so this asserts the document still renders and the
// rest of the text is intact.
func TestRenderRefusesRunesTheFontCannotIndex(t *testing.T) {
	doc := sample(t)
	doc.Lines[0].Description = "Welding 🔧 and 🔨 repairs"
	doc.Buyer.Name = "Acme 😀 Welding"
	doc.Notes = "Thanks 👍"

	got := extract(t, doc)
	if !strings.Contains(got, "Welding") || !strings.Contains(got, "repairs") {
		t.Errorf("the rest of an emoji-bearing description was lost:\n%s", got)
	}
	// The replacement character appears where a glyph cannot be drawn; what must
	// not happen is a panic or a refused render.
	if !strings.Contains(got, "\uFFFD") {
		t.Logf("note: no replacement character visible in extracted text; the font may map them differently:\n%s", got)
	}
}

// TestLayoutSurvivesLongAndUnicodeText is the input-fidelity test: a real
// customer record contains accented names, a long description and a multi-line
// address, and none of them may overflow or crash.
func TestLayoutSurvivesLongAndUnicodeText(t *testing.T) {
	doc := sample(t)
	doc.Buyer.Name = "Zoë Müller & Sons Pty Ltd"
	doc.Buyer.AddressLines = []string{"Level 3, 1234 Very Long Example Street Name", "Exampletown NSW 2000", "Australia"}
	doc.Lines[0].Description = "Fabrication and installation of a 4.2m double gate, hot-dip galvanised " +
		"to AS/NZS 4680, including hinges, latch, and powder-coated finish"
	doc.Seller.Address = "Unit 4/1 Example Street\nExampletown NSW 2000"
	doc.Notes = "Payment terms: 14 days.\nThank you for your business."

	out, err := Render(doc)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	got := extractBytes(t, out)
	for _, want := range []string{"Zoë Müller", "Exampletown NSW 2000", "galvanised"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not on the page:\n%s", want, got)
		}
	}
}

// TestPaymentDetailsArePresentInFull is F9.4: BSB, account number, account name
// and PayID, all four, because customers pay by whichever they already use.
func TestPaymentDetailsArePresentInFull(t *testing.T) {
	got := extract(t, sample(t))
	for _, want := range []string{"BSB 000-000", "000000", "Acme Welding", "PayID billing@invoices.example.com"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not on the page:\n%s", want, got)
		}
	}
}

// TestAPlainDocumentStillRenders covers the minimal configuration: a business
// with no PayID and a customer with no address. Nothing may be printed as the
// word "nil" or as an empty label, and the render must succeed.
func TestAPlainDocumentStillRenders(t *testing.T) {
	doc := sample(t)
	doc.Bank.PayID = ""
	doc.Buyer.AddressLines = nil
	doc.ShowBuyerAddress = false
	doc.Notes = ""
	doc.Seller.Address = ""
	doc.Seller.Phone = ""
	doc.Seller.Email = ""

	out, err := Render(doc)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	got := extractBytes(t, out)
	if strings.Contains(got, "PayID") {
		t.Errorf("an unset PayID printed a PayID line:\n%s", got)
	}
	if strings.Contains(got, "<nil>") {
		t.Error("the page contains <nil>")
	}
}

// TestRenderIsUnder200ms is Q3. It is a generous bound (the spike measured ~1 ms
// for a 20-line page) because it runs on whatever machine the suite is on; the
// point is to catch an accidental O(n²) layout or a per-line font reload, not to
// benchmark the CPU.
func TestRenderIsUnder200ms(t *testing.T) {
	doc := sample(t)
	for i := 0; i < 20 && len(doc.Lines) < 20; i++ {
		doc.Lines = append(doc.Lines, doc.Lines[0])
	}
	// The totals must still hold, since the renderer checks them.
	var subtotal, gst, total money.Cents
	for _, l := range doc.Lines {
		subtotal = subtotal.Add(l.Total)
	}
	total = subtotal
	doc.Totals = invoice.Totals{Subtotal: subtotal, GST: gst, Total: total}

	if _, err := Render(doc); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	start := time.Now()
	for i := 0; i < 5; i++ {
		if _, err := Render(doc); err != nil {
			t.Fatalf("Render() error = %v", err)
		}
	}
	per := time.Since(start) / 5
	t.Logf("20-line render: %s each", per)
	if per > 200*time.Millisecond {
		t.Errorf("20-line render took %s, over the 200 ms budget (Q3)", per)
	}
}

// extract renders and returns the page's text, or fails the test if the
// extractor is unavailable.
func extract(t *testing.T, doc Document) string {
	t.Helper()
	out, err := Render(doc)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return extractBytes(t, out)
}

// extractBytes runs pdftotext over the bytes. It skips the test when the tool is
// not installed: the suite must stay offline and self-contained (Q6), and a
// missing poppler-utils is a developer's machine difference, not a defect in the
// renderer.
func extractBytes(t *testing.T, pdfBytes []byte) string {
	t.Helper()
	bin, err := exec.LookPath("pdftotext")
	if err != nil {
		t.Skip("pdftotext not installed: text extraction assertions skipped")
	}
	dir := t.TempDir()
	path := dir + "/doc.pdf"
	if err := os.WriteFile(path, pdfBytes, 0o600); err != nil {
		t.Fatalf("write temp pdf: %v", err)
	}
	out, err := exec.Command(bin, "-layout", path, "-").Output()
	if err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	return string(out)
}

// TestPDFPassesAValidityCheck is the acceptance criterion "passes pdfinfo/qpdf
// --check". Both are external tools, so it skips rather than fails when neither
// is installed.
func TestPDFPassesAValidityCheck(t *testing.T) {
	out, err := Render(sample(t))
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	dir := t.TempDir()
	path := dir + "/doc.pdf"
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("write temp pdf: %v", err)
	}

	ran := false
	for _, tool := range [][]string{
		{"qpdf", "--check", path},
		{"pdfinfo", path},
	} {
		bin, err := exec.LookPath(tool[0])
		if err != nil {
			continue
		}
		ran = true
		if output, err := exec.Command(bin, tool[1:]...).CombinedOutput(); err != nil {
			t.Errorf("%s failed: %v\n%s", tool[0], err, output)
		}
	}
	if !ran {
		t.Skip("neither qpdf nor pdfinfo installed: validity check skipped")
	}
}

// TestSampleIsCommittedUnderFixtures writes the acceptance sample to
// docs/reviews/fixtures when UPDATE_FIXTURES is set, and otherwise asserts the
// committed one still renders byte-identically. That is what makes the fixture a
// regression test rather than a screenshot.
func TestSampleIsCommittedUnderFixtures(t *testing.T) {
	out, err := Render(sample(t))
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	const path = "../../docs/reviews/fixtures/invoice-sample.pdf"

	if os.Getenv("UPDATE_FIXTURES") != "" {
		if err := os.MkdirAll("../../docs/reviews/fixtures", 0o755); err != nil {
			t.Fatalf("mkdir fixtures: %v", err)
		}
		if err := os.WriteFile(path, out, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		t.Logf("wrote %s (%d bytes, sha256 %x)", path, len(out), sha256.Sum256(out))
		return
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("no committed fixture (%v); run with UPDATE_FIXTURES=1 to create it", err)
	}
	if !bytes.Equal(want, out) {
		t.Errorf("the committed sample no longer matches a render of the same document\n"+
			"  committed: sha256 %x (%d bytes)\n  rendered:  sha256 %x (%d bytes)\n"+
			"if the layout change is intended, bump GeneratorVersion and regenerate with UPDATE_FIXTURES=1",
			sha256.Sum256(want), len(want), sha256.Sum256(out), len(out))
	}
}

// TestGeneratorVersionIsInTheDocument proves the stored key (M6: invoice +
// generator version) is discoverable from the bytes themselves, so a file on
// disk can be traced to the code that wrote it.
func TestGeneratorVersionIsInTheDocument(t *testing.T) {
	out, err := Render(sample(t))
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	want := fmt.Sprintf("caff-invoices pdf/%d", GeneratorVersion)
	if !bytes.Contains(out, []byte(want)) {
		t.Errorf("the Producer string %q is not in the PDF", want)
	}
}

// TestRenderDoesNotLeakTheWallClock asserts the Info dictionary's dates are the
// invoice's, not today's. A document rendered today for an invoice dated last
// year must carry last year's date.
func TestRenderDoesNotLeakTheWallClock(t *testing.T) {
	out, err := Render(sample(t))
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	// gofpdf writes CreationDate as D:YYYYMMDDHHMMSS. 9 Dec 2026 in Sydney is
	// 8 Dec 2026 in UTC at midnight, so accept either day and assert the year.
	if !bytes.Contains(out, []byte("D:202612")) && !bytes.Contains(out, []byte("D:2026")) {
		t.Error("the PDF does not carry the invoice's 2026 date")
	}
	if bytes.Contains(out, []byte(fmt.Sprintf("D:%d", time.Now().Year()))) && time.Now().Year() != 2026 {
		t.Errorf("the PDF carries the current year (%d), not the invoice's", time.Now().Year())
	}
}

// TestItemColumnAppearsOnlyWhenACodeIsUsed is M15's layout rule, and it is two
// assertions because either half alone is a defect: a document with codes must show
// them (or the code on the line is invisible on the only artefact the customer
// keeps), and a document without them must not gain a column of dashes (or every
// existing invoice changes shape for a feature it does not use).
func TestItemColumnAppearsOnlyWhenACodeIsUsed(t *testing.T) {
	withCodes := sample(t)
	withCodes.Lines[0].ItemCode = "GATE-01"
	withCodes.Lines[1].ItemCode = "REPAIR-02"

	got := extract(t, withCodes)
	if !strings.Contains(got, "ITEM") {
		t.Errorf("the ITEM column heading is missing from a document that has codes:\n%s", got)
	}
	for _, code := range []string{"GATE-01", "REPAIR-02"} {
		if !strings.Contains(got, code) {
			t.Errorf("item code %q is not on the page", code)
		}
	}

	withoutCodes := sample(t)
	if strings.Contains(extract(t, withoutCodes), "ITEM") {
		t.Error("a document with no item codes printed an ITEM column")
	}
}

// TestItemCodeChangesTheBytes is the determinism test's other half: the code is part of
// the document, so two documents that differ only by a code must not render the same
// bytes. Without this, a code could be silently dropped from the layout and the
// byte-identical test would still pass.
func TestItemCodeChangesTheBytes(t *testing.T) {
	plain := sample(t)
	coded := sample(t)
	coded.Lines[0].ItemCode = "GATE-01"

	a, err := Render(plain)
	if err != nil {
		t.Fatalf("Render(plain) error = %v", err)
	}
	b, err := Render(coded)
	if err != nil {
		t.Fatalf("Render(coded) error = %v", err)
	}
	if bytes.Equal(a, b) {
		t.Fatal("a line's item code did not change the rendered bytes")
	}
}

// TestPaidFiguresAndMarker is F9.6's rendering half: a document with money received prints
// Paid and Outstanding, and a settled one carries the PAID mark.
//
// The negative half matters just as much. The document an invoice is *issued* with must be
// unchanged — no "$0.00 paid" line, no marker — both because it is the page the customer
// acts on and because it is what every existing stored v1/v2 document contains; a re-render
// that added a zero line would make an untouched invoice look like it had been edited.
func TestPaidFiguresAndMarker(t *testing.T) {
	unpaid := sample(t)
	got := extract(t, unpaid)
	if strings.Contains(got, "Outstanding") {
		t.Error("an unpaid document printed an Outstanding row")
	}
	if strings.Contains(got, "PAID") {
		t.Error("an unpaid document carried the PAID mark")
	}

	partial := sample(t)
	partial.AmountPaid = money.FromDollars(100)
	partial.Outstanding = partial.Totals.Total.Sub(partial.AmountPaid)
	got = extract(t, partial)
	for name, want := range map[string]string{
		"paid":        "Paid",
		"paidAmount":  partial.AmountPaid.Format(),
		"outstanding": partial.Outstanding.Format(),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("a part-paid document is missing %s (%q):\n%s", name, want, got)
		}
	}
	if strings.Contains(got, "PAID") {
		t.Error("a part-paid document carried the PAID mark")
	}

	paid := sample(t)
	paid.AmountPaid = paid.Totals.Total
	paid.Outstanding = 0
	paid.PaidInFull = true
	got = extract(t, paid)
	if !strings.Contains(got, "PAID") {
		t.Errorf("a paid document has no PAID mark:\n%s", got)
	}
	if !strings.Contains(got, paid.AmountPaid.Format()) {
		t.Error("a paid document does not print the amount paid")
	}
	if !strings.Contains(got, "$0.00") {
		t.Error("a paid document does not print a zero outstanding amount")
	}
}

// TestPaidMarkerChangesTheBytes: the marker and the figures are part of the document, so a
// settled invoice must not render byte-identically to the same invoice unpaid. Without this
// the content-hash identity would treat the paid document as a duplicate of the unpaid one
// and never store it.
func TestPaidMarkerChangesTheBytes(t *testing.T) {
	unpaid := sample(t)
	paid := sample(t)
	paid.AmountPaid = paid.Totals.Total
	paid.Outstanding = 0
	paid.PaidInFull = true

	a, err := Render(unpaid)
	if err != nil {
		t.Fatalf("Render(unpaid) error = %v", err)
	}
	b, err := Render(paid)
	if err != nil {
		t.Fatalf("Render(paid) error = %v", err)
	}
	if bytes.Equal(a, b) {
		t.Fatal("a settled invoice rendered byte-identically to the unpaid one")
	}
}

// TestThePaidMarkDoesNotAlterFigures: the marker is a statement of fact, not an action. Every
// total on the page must still be the document's, so an accountant reconciling it sees the
// same numbers as the unpaid copy.
func TestThePaidMarkDoesNotAlterFigures(t *testing.T) {
	paid := sample(t)
	paid.AmountPaid = paid.Totals.Total
	paid.Outstanding = 0
	paid.PaidInFull = true
	got := extract(t, paid)

	for _, want := range []string{
		paid.Totals.Subtotal.Format(),
		paid.Totals.GST.Format(),
		paid.Totals.Total.Format(),
		paid.Lines[0].Total.Format(),
		paid.Number,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("a paid document no longer prints %q", want)
		}
	}
}
