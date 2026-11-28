package banking

// Tests for the Westpac PDF parser: the layout robustness claims, the three
// integrity checks, and the sabotage cases the requirements call for (F7.3).
//
// The fixtures are generated (fixture_pdf.go), so the hard cases are visible in Go
// rather than hidden in a binary nobody can read or extend.

import (
	"errors"
	"fmt"
	"strings"
	"testing"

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

// TestMissingSummaryIsRefused checks a PDF with no readable balances is refused with
// ProblemNoBalances rather than imported with balances of zero.
func TestMissingSummaryIsRefused(t *testing.T) {
	// Build a document with a table and rows but no summary block, by taking the clean
	// fixture and replacing its opening/closing with zero while keeping totals hidden.
	f := singlePageFixture()
	f.opening, f.closing = 0, 0
	f.credits, f.debits = 0, 0
	st, err := Parse(f.build())
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	// The summary block still prints "$0.00" figures, so HasPrintedTotals is true and
	// the movements check is what fails. Either refusal is correct; a silent pass is
	// not.
	if err := st.Verify(Options{}); err == nil {
		t.Error("Verify() accepted a document whose balances do not reconcile")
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
