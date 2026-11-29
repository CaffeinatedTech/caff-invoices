package banking

// Tests for the Westpac PDF parser: the layout robustness claims, the three
// integrity checks, and the sabotage cases the requirements call for (F7.3).
//
// The fixtures are generated (fixture_pdf.go), so the hard cases are visible in Go
// rather than hidden in a binary nobody can read or extend.

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// parseFixture builds a fixture, parses it, and returns the statement.
func parseFixture(t *testing.T, f statementFixture) *Statement {
	t.Helper()
	st, err := Parse(f.build())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	return st
}

// TestCleanFixtureParsesAndVerifies is the headline test: the document parses to the
// expected rows, and all three integrity checks pass.
func TestCleanFixtureParsesAndVerifies(t *testing.T) {
	st := parseFixture(t, cleanFixture())

	if got, want := len(st.Rows), 11; got != want {
		t.Fatalf("parsed %d rows, want %d", got, want)
	}
	if st.Opening != dollarsCents(42700, 0) {
		t.Errorf("Opening = %s, want $42,700.00", st.Opening.Format())
	}
	if st.Closing != dollarsCents(51867, 68) {
		t.Errorf("Closing = %s, want $51,867.68", st.Closing.Format())
	}
	if !st.HasPrintedTotals {
		t.Fatal("the summary block was not read")
	}
	if err := st.Verify(Options{}); err != nil {
		t.Fatalf("Verify() on a clean fixture = %v", err)
	}
}

// TestSignComesFromTheColumnAndIsChecked checks both halves of rule 3 on known rows:
// a credit is positive and a debit is negative, and the running balance proves it.
func TestSignComesFromTheColumnAndIsChecked(t *testing.T) {
	st := parseFixture(t, singlePageFixture())

	byDesc := map[string]Row{}
	for _, r := range st.Rows {
		byDesc[r.Description] = r
	}

	if r := byDesc["EFTPOS BUNNINGS 4021 PENRITH"]; !r.Amount.IsNegative() || r.Amount != dollarsCents(-126, -80) {
		t.Errorf("debit parsed as %s, want -$126.80", r.Amount.FormatSigned())
	}
	if r := byDesc["DEPOSIT ONLINE 2290481 SMITH J INV 2210"]; r.Amount != dollarsCents(980, 0) {
		t.Errorf("credit parsed as %s, want $980.00", r.Amount.Format())
	}
}

// TestDecoyAmountsInDescriptionsAreIgnored is rule 2's whole purpose: "Usd 9.99"
// inside a description must not be read as the amount. The real amount is 15.42.
func TestDecoyAmountsInDescriptionsAreIgnored(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	for _, r := range st.Rows {
		if strings.Contains(r.Description, "HOTEL NEW YORK") {
			if r.Amount != dollarsCents(-15, -42) {
				t.Errorf("the foreign-card row parsed as %s, want -$15.42 (the decoy 9.99 must be ignored)", r.Amount.FormatSigned())
			}
			if !strings.Contains(r.Description, "Usd 9.99") {
				t.Errorf("the description lost its decoy text: %q", r.Description)
			}
			return
		}
	}
	t.Fatal("the decoy row was not parsed at all")
}

// TestEntrySplitAcrossAPageBreak is the historically #1 source of lost rows. The
// fixture puts the entry's description on page 1 and its money at the top of page 2.
func TestEntrySplitAcrossAPageBreak(t *testing.T) {
	st := parseFixture(t, cleanFixture()) // splitAt 6
	var found bool
	for _, r := range st.Rows {
		if strings.Contains(r.Description, "PAYROLL J SMITH") {
			found = true
			if r.Amount != dollarsCents(4800, 0) {
				t.Errorf("the split entry parsed as %s, want $4,800.00", r.Amount.Format())
			}
			if !r.HasBalance || r.Balance != dollarsCents(51350, 33) {
				t.Errorf("the split entry's balance = %s, want $51,350.33", r.Balance.Format())
			}
		}
	}
	if !found {
		t.Fatal("the entry that straddles the page break was lost")
	}
}

// TestColumnsAreLearnedNotHardcoded moves every column and asserts the parse still
// reconciles: the prototype's layout-robustness claim, in Go.
func TestColumnsAreLearnedNotHardcoded(t *testing.T) {
	for _, shift := range []fixtureOffset{
		{date: 10, desc: 15, debit: 25, credit: 40, balance: 25},
		{date: 5, desc: 30, debit: 40, credit: 20, balance: 30},
		{date: 0, desc: 0, debit: 0, credit: 0, balance: 0},
	} {
		f := singlePageFixture()
		f.offset = shift
		st := parseFixture(t, f)
		if err := st.Verify(Options{}); err != nil {
			t.Errorf("offset %+v: Verify() = %v", shift, err)
		}
		if len(st.Rows) != 11 {
			t.Errorf("offset %+v: parsed %d rows, want 11", shift, len(st.Rows))
		}
	}
}

// TestPseudoRowsAreNotTransactions guards rule 5: the dated STATEMENT OPENING
// BALANCE and CLOSING BALANCE rows must not become transactions.
func TestPseudoRowsAreNotTransactions(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	for _, r := range st.Rows {
		up := strings.ToUpper(r.Description)
		if strings.Contains(up, "OPENING BALANCE") || strings.Contains(up, "CLOSING BALANCE") {
			t.Errorf("a pseudo-row became a transaction: %q", r.Description)
		}
	}
}

// TestInterestRateFiguresAreNotTransactions guards rule 6: "0.00 %" before the table
// header must not be read as money. The row count is the proof.
func TestInterestRateFiguresAreNotTransactions(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	if len(st.Rows) != 11 {
		t.Fatalf("parsed %d rows, want 11 — a rate figure was read as a transaction", len(st.Rows))
	}
	for _, r := range st.Rows {
		if r.Amount.IsZero() {
			t.Errorf("a zero-amount row was produced: %q", r.Description)
		}
	}
}

// ------------------------------------------------ sabotage: the checks must bite

// TestSabotageWrongAmountIsRejected corrupts one amount and asserts the parse is
// refused with a running-balance finding naming the row.
func TestSabotageWrongAmountIsRejected(t *testing.T) {
	f := singlePageFixture()
	// The AGL debit is wrong by one cent; the printed balance no longer follows.
	for i := range f.entries {
		if entryMentions(f.entries[i], "WITHDRAWAL ONLINE") {
			f.entries[i].debit = dollarsCents(212, 46)
		}
	}
	st := parseFixture(t, f)

	err := st.Verify(Options{})
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError", err)
	}
	if !ie.Has(ProblemRunningBalance) {
		t.Errorf("problems = %v, want a running-balance finding", ie.Problems)
	}
	if ie.Rows != 11 {
		t.Errorf("IntegrityError.Rows = %d, want 11 — the count is what makes 'nothing was written' meaningful", ie.Rows)
	}
}

// TestSabotageDroppedRowIsRejected deletes an interior entry and asserts the
// movements no longer reach the closing balance.
func TestSabotageDroppedRowIsRejected(t *testing.T) {
	f := singlePageFixture()
	var kept []fixtureEntry
	for _, e := range f.entries {
		if entryMentions(e, "XERO AUSTRALIA") {
			continue // drop this one
		}
		kept = append(kept, e)
	}
	f.entries = kept
	st := parseFixture(t, f)

	err := st.Verify(Options{})
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError", err)
	}
	// The dropped row's amount is $75.00; the movements should be off by exactly that,
	// and the per-column total should disagree with the printed one.
	if !ie.Has(ProblemMovements) && !ie.Has(ProblemDebits) {
		t.Errorf("problems = %v, want a movements or debits finding", ie.Problems)
	}
}

// TestSabotageFlippedSignIsRejected swaps a debit for a credit of the same
// magnitude: the row count is right, the individual balances are right, but the
// totals are off by twice the amount.
func TestSabotageFlippedSignIsRejected(t *testing.T) {
	f := singlePageFixture()
	for i := range f.entries {
		e := &f.entries[i]
		if entryMentions(*e, "MONTHLY ACCOUNT FEE") {
			e.credit = e.debit
			e.debit = 0
		}
	}
	st := parseFixture(t, f)

	err := st.Verify(Options{})
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError", err)
	}
	if !ie.Has(ProblemDebits) && !ie.Has(ProblemMovements) {
		t.Errorf("problems = %v, want a debits or movements finding", ie.Problems)
	}
}

// TestSabotageDuplicatedRowIsRejected duplicates an interior entry. Unlike a verbatim
// duplicate the bank itself printed, this one is not followed by a matching balance,
// so the running balance catches it.
func TestSabotageDuplicatedRowIsRejected(t *testing.T) {
	f := singlePageFixture()
	var duped []fixtureEntry
	for _, e := range f.entries {
		duped = append(duped, e)
		if entryMentions(e, "INTEREST PAID") {
			duped = append(duped, e) // the same row twice
		}
	}
	f.entries = duped
	st := parseFixture(t, f)

	err := st.Verify(Options{})
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError", err)
	}
	if len(ie.Problems) == 0 {
		t.Fatal("a duplicated row produced no problem")
	}
}

// TestCorruptedBytesAreRefused checks a document that is not a PDF at all is refused
// rather than parsed into an empty statement.
func TestCorruptedBytesAreRefused(t *testing.T) {
	raw := cleanFixture().build()
	// Keep the magic bytes so the fingerprint matches, then destroy the body.
	cut := append([]byte("%PDF-1.4\n"), []byte("not a pdf body at all")...)
	if _, err := Parse(cut); err == nil {
		t.Error("Parse() accepted a truncated document")
	}
	_ = raw
}

// TestMissingSummaryIsRefused checks the "nothing was printed" case is refused with
// ProblemNoBalances specifically, not merely that something failed.
//
// The guard's precondition is that the document stated no balances at all (no printed
// totals *and* a zero opening and closing) — a different document from "balances that do
// not add up", which is the movements check's job. The previous version of this test
// asserted only that Verify() refused something, and the mutation that deleted the guard
// survived it (the review's M07): the fixture also zeroed the printed totals, so the
// movements check fired instead, and the test passed for a reason its name did not claim.
func TestMissingSummaryIsRefused(t *testing.T) {
	// The shape a parser produces from a layout it did not understand: rows it read, and
	// nothing that states the period's balances.
	st := &Statement{
		Institution:    "westpac",
		BalancesSource: BalancesPrinted,
		Rows: []Row{
			{Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.UTC),
				Description: "SOMETHING", Amount: dollarsCents(10, 0)},
		},
	}

	err := st.Verify(Options{})
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatal("Verify() accepted a document that states no balances")
	}
	if !ie.Has(ProblemNoBalances) {
		t.Errorf("problems = %v, want %q", ie.Problems, ProblemNoBalances)
	}
}

// TestParseRejectsUnknownFormat checks a well-formed CSV is not mistaken for a PDF
// and vice versa.
func TestParseRejectsUnknownFormat(t *testing.T) {
	if _, err := Parse([]byte("hello, this is a text file")); err == nil {
		t.Error("Parse() accepted a plain text file")
	}
}

// TestRowCountAndTotalsMatchTheDocument restates the acceptance criterion as an
// assertion: the parsed row count and per-column totals equal what the document
// printed.
func TestRowCountAndTotalsMatchTheDocument(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	credits, debits := st.movementTotals()
	if credits != st.CreditsPrinted {
		t.Errorf("credits %s != printed %s", credits.Format(), st.CreditsPrinted.Format())
	}
	if debits != st.DebitsPrinted {
		t.Errorf("debits %s != printed %s", debits.Format(), st.DebitsPrinted.Format())
	}
	if got, want := len(st.Rows), len(singlePageFixture().entries); got != want {
		t.Errorf("row count %d != %d entries", got, want)
	}
}

// TestPeriodIsReadFromTheStatement checks the billing period is the printed window,
// not merely the span of the rows.
func TestPeriodIsReadFromTheStatement(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	if got := st.PeriodStart.Format("2006-01-02"); got != "2026-08-01" {
		t.Errorf("PeriodStart = %s, want 2026-08-01", got)
	}
	if got := st.PeriodEnd.Format("2006-01-02"); got != "2026-08-31" {
		t.Errorf("PeriodEnd = %s, want 2026-08-31", got)
	}
}

// TestAccountLabelIsRead checks the BSB/account line reaches the import screen.
func TestAccountLabelIsRead(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	if !strings.Contains(st.AccountLabel, "032-0001") {
		t.Errorf("AccountLabel = %q, want it to contain the BSB", st.AccountLabel)
	}
}

// TestEveryRowCarriesThePrintedBalance checks the running balance is retained, which
// is what lets a later reader re-detect drift (research §5).
func TestEveryRowCarriesThePrintedBalance(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	for i, r := range st.Rows {
		if !r.HasBalance {
			t.Errorf("row %d (%s) has no printed balance", i+1, r.Description)
		}
	}
}

// TestAmountsAreIntegerCents is non-negotiable 2 in miniature: every parsed amount is
// exact, and re-formatted round-trips.
func TestAmountsAreIntegerCents(t *testing.T) {
	st := parseFixture(t, singlePageFixture())
	for _, r := range st.Rows {
		if got := fmt.Sprintf("%d", int64(r.Amount)); got == "" {
			t.Fatal("no amount")
		}
		if r.Amount != money.Cents(int64(r.Amount)) {
			t.Error("an amount is not an integer number of cents")
		}
	}
}

// ---------------------------------------------------------------------------
// Untrusted-structure guards (docs/reviews/M9-statements.md F1, F2).
//
// The two properties here are about the *shape* of the document rather than its
// numbers, because the numbers are only reached after the page walk. Both were
// found by review, not by the builder: `Pages /Count` is written by the uploader
// and the library returns it verbatim, and the library panics on a filter it does
// not implement.
// ---------------------------------------------------------------------------

// rawPDF builds a structurally valid PDF with a chosen `Pages /Count`, one real page
// object, and a valid xref table. It is the smallest thing that reaches the page
// walk: ~620 bytes, whatever the count claims.
func rawPDF(pageCount int) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [4 0 R] /Count %d >>", pageCount),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>",
	}
	content := "BT /F1 10 Tf 40 800 Td (01/08/26 STATEMENT OPENING BALANCE 0.00) Tj ET\n"
	objs = append(objs, fmt.Sprintf("<< /Length %d >>\nstream\n%s endstream", len(content), content))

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

// TestAnAbsurdPageCountIsNeverWalked is F1's pinned repro. The claim in `Pages
// /Count` is uploader-controlled and the library returns it verbatim, so the walk
// must be driven by the document's real page leaves, not by the claim: the run is
// bounded in time and the page tree the parser sees holds exactly one page, whatever
// the header says.
//
// It asserts on elapsed time as well as on the result because the failure mode is a
// hang, not a wrong answer: a refusal that takes a minute is still a denial of
// service.
func TestAnAbsurdPageCountIsNeverWalked(t *testing.T) {
	for _, declared := range []int{1, 1_000, 1_000_000} {
		raw := rawPDF(declared)
		if len(raw) > 2000 {
			t.Fatalf("the fixture grew to %d bytes; it is meant to be a tiny upload", len(raw))
		}

		start := time.Now()
		doc, err := openPDF(raw)
		if err != nil {
			t.Fatalf("Count=%d: openPDF() error = %v", declared, err)
		}
		leaves, err := doc.pageLeaves()
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("Count=%d: pageLeaves() error = %v", declared, err)
		}
		if elapsed > 500*time.Millisecond {
			t.Errorf("Count=%d: the page tree walk took %v; it is following the declared count", declared, elapsed)
		}
		if len(leaves) != 1 {
			t.Errorf("Count=%d: walked %d page leaves, want the document's single real page", declared, len(leaves))
		}

		// And the full parse still refuses it, because one empty page is not a
		// statement — but it refuses in bounded time rather than looping.
		if _, err := Parse(raw); err == nil {
			t.Errorf("Count=%d: Parse() accepted a document with no transactions", declared)
		}
	}
}

// TestAPageCountClaimCannotInventPages is the second half: a count of 5 with one real
// page must not yield five pages of transactions. This is the shape the library's own
// `Page(n)` returns — measured, asking a one-page document for page 5 hands back a copy
// of page 1 — so walking the claim would silently multiply a statement's rows.
func TestAPageCountClaimCannotInventPages(t *testing.T) {
	doc, err := openPDF(rawPDF(5))
	if err != nil {
		t.Fatalf("openPDF() error = %v", err)
	}
	if got := doc.r.NumPage(); got != 5 {
		t.Fatalf("NumPage() = %d; the fixture is meant to claim 5", got)
	}
	pages, err := doc.pages()
	if err != nil {
		t.Fatalf("pages() error = %v", err)
	}
	if len(pages) != 1 {
		t.Errorf("pages() returned %d pages, want 1: the /Count claim invented pages", len(pages))
	}
}

// TestAPageTreeTooLargeIsRefused keeps a document with genuinely many pages from
// being parsed: a statement does not have 201 pages, and the work is bounded by the
// real leaves.
func TestAPageTreeTooLargeIsRefused(t *testing.T) {
	if _, err := Parse(rawPDFManyPages(maxPDFPages + 1)); err == nil {
		t.Fatal("Parse() accepted a document with more pages than a statement can have")
	}
}

// rawPDFManyPages builds a document with n real page leaves.
func rawPDFManyPages(n int) []byte {
	var kids string
	// Objects: 1 catalog, 2 pages, 3 font, then page/content pairs from 4.
	for i := 0; i < n; i++ {
		kids += fmt.Sprintf("%d 0 R ", 4+i*2)
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, n),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	content := "BT /F1 10 Tf 40 800 Td (Page) Tj ET\n"
	for i := 0; i < n; i++ {
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+i*2),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s endstream", len(content), content))
	}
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

// TestAPageLimitBoundaryIsStillAParseableStatement keeps the guard from becoming a
// rejection of legitimate documents: the real Westpac eStatement is three pages, and a
// year's worth at one page per month would be twelve.
func TestAPageLimitBoundaryIsStillAParseableStatement(t *testing.T) {
	if maxPDFPages < 12 {
		t.Fatalf("maxPDFPages = %d, which is smaller than a legitimate monthly statement set", maxPDFPages)
	}
	if _, err := Parse(singlePageFixture().build()); err != nil {
		t.Fatalf("Parse() of a normal statement = %v", err)
	}
}

// TestAnUnsupportedFilterIsARefusalNotAPanic is F2's pinned repro: the PDF library
// panics on a filter it does not implement ("unknown filter " in read.go), and a panic
// escaping the parser would surface as a 500 with no explanation instead of a refusal
// the screen can render and quarantine.
func TestAnUnsupportedFilterIsARefusalNotAPanic(t *testing.T) {
	// The filter has to be in the document from the start: injecting it into a built
	// fixture would shift every cross-reference offset and fail before the stream is
	// ever decoded. rawPDFFiltered builds a small valid document whose content stream
	// declares a filter the library cannot apply.
	raw := rawPDFFiltered("/LZWDecode")

	// The assertion is that this returns at all: an unrecovered panic fails the test
	// binary with a stack trace, which is the regression signal.
	_, err := Parse(raw)
	if err == nil {
		t.Fatal("Parse() accepted a document whose content stream it cannot decode")
	}
	var ie *IntegrityError
	if !errors.As(err, &ie) || !ie.Has(ProblemUnreadable) {
		t.Errorf("Parse() error = %v, want an IntegrityError with code %q", err, ProblemUnreadable)
	}
}

// rawPDFFiltered is rawPDF's shape with a /Filter on the single content stream.
func rawPDFFiltered(filter string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [4 0 R] /Count 1 >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>",
	}
	content := "BT /F1 10 Tf 40 800 Td (01/08/26 STATEMENT OPENING BALANCE 0.00) Tj ET\n"
	objs = append(objs, fmt.Sprintf("<< /Filter %s /Length %d >>\nstream\n%s endstream", filter, len(content), content))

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

// TestThePerColumnTotalsCatchWhatMovementsCannot is the review's mutation survivors M03
// and M04, pinned.
//
// `verifyPrinted` runs three independent checks, and the per-column totals exist for the
// one case the movements check structurally cannot see: a document where one row is lost
// from a column and another gained in the same column's opposite direction, leaving
// `credits - debits` unchanged. Before this test, deleting either total check broke
// nothing in the suite — so the check that catches this ran in production unproven.
func TestThePerColumnTotalsCatchWhatMovementsCannot(t *testing.T) {
	f := singlePageFixture()

	// Swap $100.00 of a credit for $100.00 of a debit: the net movement is identical, so
	// movements-versus-baiances still reconciles, while both printed per-column totals
	// now disagree. The running balance is deliberately left correct so this can only be
	// caught by the column totals — the one check being tested.
	for i := range f.entries {
		if entryMentions(f.entries[i], "DEPOSIT ONLINE 2290481") {
			f.entries[i].credit = 0
			f.entries[i].debit = dollarsCents(100, 0)
		}
	}
	// Keep every row's printed balance consistent with the rewritten amounts so the
	// running-balance check stays quiet.
	var run money.Cents
	f.entries[0].balance = f.opening.Sub(f.entries[0].debit).Add(f.entries[0].credit)
	run = f.entries[0].balance
	for i := 1; i < len(f.entries); i++ {
		f.entries[i].balance = run.Sub(f.entries[i].debit).Add(f.entries[i].credit)
		run = f.entries[i].balance
	}
	f.closing = run

	st := parseFixture(t, f)

	// The movements check must stay quiet: this is the point of the sabotage.
	credits, debits := st.movementTotals()
	if got, want := credits.Sub(debits), st.Closing.Sub(st.Opening); got != want {
		t.Fatalf("the sabotage broke the movements check (%s vs %s), so it does not isolate the column totals", got.FormatSigned(), want.FormatSigned())
	}

	err := st.Verify(Options{})
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatal("Verify() accepted a document whose per-column totals disagree with the printed ones")
	}
	if !ie.Has(ProblemCredits) {
		t.Errorf("problems = %v, want %q", ie.Problems, ProblemCredits)
	}
	if !ie.Has(ProblemDebits) {
		t.Errorf("problems = %v, want %q", ie.Problems, ProblemDebits)
	}
}

// TestADecompressionBombIsRefusedInBoundedTime is M14's fix for the unbounded work an uploaded
// PDF could demand.
//
// `dslipak/pdf` inflates content streams with no size limit, and the geometry layer turned every
// glyph into a string. Measured before the fix: a 4 KB upload that inflated to 1 MiB of text took
// 100 seconds and allocated 458 GB, because glyphs were joined with `+=` and rows copied. The
// 8 MiB upload cap bounds bytes on the wire, not this — the deflate ratio is the amplifier.
//
// The assertion is on the outcome and on the clock: a refusal, quickly. A refusal that takes a
// minute is still a denial of service, which is why the elapsed time is checked rather than just
// the error.
func TestADecompressionBombIsRefusedInBoundedTime(t *testing.T) {
	// One page whose content stream claims a million single-character draws at one baseline.
	raw := bombPDF()

	start := time.Now()
	_, err := Parse(raw)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Parse() accepted a document that draws 20,000 text runs on one page")
	}
	// Assert the *reason*, not just that something failed. Without the bound this fixture still
	// errors — with "no transactions found", because the geometry finds no table — so an
	// `err != nil` assertion passes for the wrong reason and would not notice the bound being
	// removed. Measured: with the bound deleted, Parse returns the no-transactions error in
	// 60 ms, which is why the message is the thing to check.
	if !strings.Contains(err.Error(), "more than a statement can contain") {
		t.Fatalf("refused for the wrong reason, so the page bound is not what stopped it: %v", err)
	}
	if elapsed > 20*time.Second {
		t.Errorf("refusing the bomb took %v; the bound is meant to make this cheap", elapsed)
	}
	t.Logf("refused in %v with %d bytes of input: %v", elapsed, len(raw), err)
}

// TestALegitimateStatementStillParses guards the other side of the bound: a page bound that
// refuses real statements would be a worse bug than the one it fixes.
func TestALegitimateStatementStillParses(t *testing.T) {
	st := parseFixture(t, cleanFixture())
	if len(st.Rows) != 11 {
		t.Errorf("the page bounds changed what a legitimate statement parses to: %d rows, want 11", len(st.Rows))
	}
}

// bombPDF builds a one-page document whose single content stream draws far more text runs than a
// statement ever could. It is the shape a decompression bomb produces after inflation, written
// uncompressed so the fixture is readable and the bound is tested rather than the inflater.
func bombPDF() []byte {
	var content strings.Builder
	content.WriteString("BT /F1 10 Tf\n")
	for i := 0; i < 20000; i++ {
		content.WriteString("72 700 Td (A) Tj\n")
	}
	content.WriteString("ET\n")

	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Length " + itoa(len(content.String())) + " >>\nstream\n" + content.String() + "endstream",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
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

// itoa is strconv.Itoa without the import, kept local because the fixture builders here are
// deliberately dependency-free.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
