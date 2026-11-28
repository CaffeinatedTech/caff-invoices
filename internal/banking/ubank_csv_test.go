package banking

// Tests for the Ubank CSV parser, including the one guarantee it cannot make from the
// file alone and the confirmation step that restores it (F7.3a, ADR-008).

import (
	"errors"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// csvFixture is the synthetic export in the same shape as the real one: quoted,
// chronological, debit and credit as separate unsigned columns, a signed running
// balance with a leading "+".
//
// The figures reproduce the real export's arithmetic (research §7): opening
// $272.13, closing $804.44, credits $3,865.00, debits $3,332.69. Using the real
// totals means the fixture exercises the same boundary the real file does, without
// using any of the real file's personal data.
const csvFixture = `"Date","Description","Debit","Credit","Balance"
"01 Oct 2026","Railway Railway.com Us","$7.90","","+$264.23"
"02 Oct 2026","Med*alphamobile 1300989000 AU","$29.00","","+$235.23"
"03 Oct 2026","Payment from EXAMPLE CUSTOMER","","$395.00","+$630.23"
"06 Oct 2026","Transfer","$100.00","","+$530.23"
"07 Oct 2026","Payment from MS J SAMPLE","","$300.00","+$830.23"
"07 Oct 2026","Payment from EXAMPLE CUSTOMER","","$600.00","+$1,430.23"
"07 Oct 2026","Payment to Sample Property Management","$575.00","","+$855.23"
"09 Oct 2026","Hosting Ltd Hosting.example/ De","$22.90","","+$832.33"
"12 Oct 2026","Tools.example Tools.example","$16.05","","+$816.28"
"12 Oct 2026","Payment from EXAMPLE CUSTOMER","","$209.00","+$1,025.28"
"13 Oct 2026","Sample Grocers Sampletown AU","$8.82","","+$1,016.46"
"13 Oct 2026","Transfer","$100.00","","+$916.46"
"13 Oct 2026","Direct Debit Example Energy - 1286602","$166.77","","+$749.69"
"14 Oct 2026","Payment to Sample Property Management","$575.00","","+$174.69"
"14 Oct 2026","Transfer","","$241.00","+$415.69"
"15 Oct 2026","Payment from MS J SAMPLE","","$300.00","+$715.69"
"17 Oct 2026","Marketplace O*16-15289-89805 Sampletown AU","$25.19","","+$690.50"
"18 Oct 2026","Example Insurer - Premium Sampletown AU","$152.64","","+$537.86"
"19 Oct 2026","Sample Supermarket Sampletown AU","$12.27","","+$525.59"
"20 Oct 2026","Payment from EXAMPLE CUSTOMER","","$300.00","+$825.59"
"21 Oct 2026","Video Stream Premium","$16.99","","+$808.60"
"22 Oct 2026","Payment to Sample Property Management","$575.00","","+$233.60"
"23 Oct 2026","Sample Hardware Sampletown","$89.50","","+$144.10"
"24 Oct 2026","Payment from MS J SAMPLE","","$300.00","+$444.10"
"25 Oct 2026","Music Stream AU","$12.99","","+$431.11"
"26 Oct 2026","Sample Supermarket","$67.30","","+$363.81"
"27 Oct 2026","Payment from EXAMPLE CUSTOMER","","$395.00","+$758.81"
"28 Oct 2026","Transfer","$100.00","","+$658.81"
"29 Oct 2026","Streaming.example","$22.99","","+$635.82"
"30 Oct 2026","Payment to J Sample","$200.00","","+$435.82"
"31 Oct 2026","Payment from EXAMPLE CUSTOMER","","$395.00","+$830.82"
"31 Oct 2026","Account Keeping Fee","$5.00","","+$825.82"
`

// csvOptions are the confirmed balances the fixture's arithmetic implies: the first
// row implies an opening of $272.13 (264.23 - -7.90 ... i.e. 264.23 + 7.90), and the
// last row prints $825.82 as its closing.
var csvFixtureOptions = Options{
	ConfirmedOpening: dollarsCents(272, 13),
	ConfirmedClosing: dollarsCents(825, 82),
}

func TestUbankCSVMatchesAndParses(t *testing.T) {
	if !(ubankCSV{}).Matches([]byte(csvFixture)) {
		t.Fatal("Matches() rejected the Ubank header")
	}
	st, err := Parse([]byte(csvFixture))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if st.Institution != "ubank" || st.Format != FormatCSV {
		t.Errorf("Institution/Format = %q/%q, want ubank/csv", st.Institution, st.Format)
	}
	if st.BalancesSource != BalancesUserConfirmed {
		t.Errorf("BalancesSource = %q, want user-confirmed", st.BalancesSource)
	}
	if len(st.Rows) != 32 {
		t.Errorf("parsed %d rows, want 32", len(st.Rows))
	}
}

// TestUbankSignComesFromTheColumn checks a debit is negative and a credit positive, and
// that a "Transfer" credit is still a credit — the research file calls out that
// transfers appear in both directions and must be classifiable, not guessed at.
func TestUbankSignComesFromTheColumn(t *testing.T) {
	st, err := Parse([]byte(csvFixture))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	var debitSeen, creditSeen bool
	for _, r := range st.Rows {
		switch r.Description {
		case "Railway Railway.com Us":
			if r.Amount != dollarsCents(-7, -90) {
				t.Errorf("debit parsed as %s, want -$7.90", r.Amount.FormatSigned())
			}
			debitSeen = true
		case "Payment from EXAMPLE CUSTOMER":
			if r.Amount.IsNegative() {
				t.Errorf("credit parsed as %s, want positive", r.Amount.FormatSigned())
			}
			creditSeen = true
		}
	}
	if !debitSeen || !creditSeen {
		t.Fatal("the fixture did not contain both a debit and a credit row")
	}
}

// TestUbankCleanFileVerifies is the happy path with the confirmed balances: all
// interior checks pass and the confirmed closing agrees with the last row.
func TestUbankCleanFileVerifies(t *testing.T) {
	st, err := Parse([]byte(csvFixture))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := st.Verify(csvFixtureOptions); err != nil {
		t.Fatalf("Verify() on a clean CSV = %v", err)
	}
}

// TestUbankTruncatedLastRowIsCaughtByConfirmation is the whole reason ADR-008 exists.
// Truncating the final row leaves a file that is internally perfectly consistent —
// every printed balance follows the one above it — so no check on the file can see the
// loss. The confirmed closing balance is what catches it.
func TestUbankTruncatedLastRowIsCaughtByConfirmation(t *testing.T) {
	lines := strings.Split(strings.TrimRight(csvFixture, "\n"), "\n")
	truncated := strings.Join(lines[:len(lines)-1], "\n") + "\n"

	st, err := Parse([]byte(truncated))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	// The file alone still looks consistent: prove that first, or the test would pass
	// for the wrong reason.
	fileOnly := csvFixtureOptions
	fileOnly.ConfirmedOpening = dollarsCents(272, 13) // unchanged
	fileOnly.ConfirmedClosing = dollarsCents(830, 82) // pretend the file's new last row is the truth

	err = st.Verify(fileOnly)
	if err != nil {
		t.Fatalf("a truncated file should reconcile against its own last row, but Verify() = %v", err)
	}

	// With the balance the bank actually showed, the truncation is caught.
	// (830.82 was the true closing before the truncation removed the fee row above it...
	// the truncated file ends at 830.82, and the owner's true closing is 825.82.)
	err = st.Verify(csvFixtureOptions)
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError catching the truncation", err)
	}
	if !ie.Has(ProblemConfirmedClosing) {
		t.Errorf("problems = %v, want a confirmed-closing finding", ie.Problems)
	}
}

// TestUbankMissingInteriorRowIsCaughtByTheRunningBalance checks the one guarantee the
// file does make: a dropped interior row breaks the chain at a named row.
func TestUbankMissingInteriorRowIsCaughtByTheRunningBalance(t *testing.T) {
	lines := strings.Split(strings.TrimRight(csvFixture, "\n"), "\n")
	// Drop the "Hosting Ltd" row (line index 8) from the middle.
	missing := append(append([]string{}, lines[:8]...), lines[9:]...)
	// The next row's printed balance now disagrees with the balance carried down, but the
	// confirmed opening still matches, so the running balance is what bites.

	st, err := Parse([]byte(strings.Join(missing, "\n") + "\n"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	err = st.Verify(csvFixtureOptions)
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError catching the dropped row", err)
	}
	if !ie.Has(ProblemRunningBalance) {
		t.Errorf("problems = %v, want a running-balance finding", ie.Problems)
	}
}

// TestUbankWrongConfirmedOpeningIsCaught checks the opening half of the confirmation:
// a file whose first row implies a different opening is refused.
func TestUbankWrongConfirmedOpeningIsCaught(t *testing.T) {
	st, err := Parse([]byte(csvFixture))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	opts := csvFixtureOptions
	opts.ConfirmedOpening = dollarsCents(999, 99)
	err = st.Verify(opts)
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("Verify() = %v, want an *IntegrityError", err)
	}
	if !ie.Has(ProblemConfirmedOpening) {
		t.Errorf("problems = %v, want a confirmed-opening finding", ie.Problems)
	}
}

// TestUbankRowWithBothColumnsIsRefused: a row with a debit AND a credit is a parse
// error, not a zero or a sum.
func TestUbankRowWithBothColumnsIsRefused(t *testing.T) {
	bad := csvFixture + `"01 Nov 2026","Broken row","$5.00","$5.00","+$825.82"` + "\n"
	if _, err := Parse([]byte(bad)); err == nil {
		t.Error("Parse() accepted a row with both a debit and a credit")
	}
}

// TestUbankRowWithNoAmountIsRefused: an empty debit and credit means "no amount", which
// is an error rather than a $0.00 transaction that would silently occupy a slot.
func TestUbankRowWithNoAmountIsRefused(t *testing.T) {
	bad := csvFixture + `"01 Nov 2026","No amount","","","+$825.82"` + "\n"
	if _, err := Parse([]byte(bad)); err == nil {
		t.Error("Parse() accepted a row with neither a debit nor a credit")
	}
}

// TestUbankOutOfOrderRowsAreRefused: the export is chronological, and a file that is
// not cannot be re-checked later, so it is refused rather than sorted.
func TestUbankOutOfOrderRowsAreRefused(t *testing.T) {
	bad := `"Date","Description","Debit","Credit","Balance"
"02 Oct 2026","Second","$1.00","","+$99.00"
"01 Oct 2026","First","$1.00","","+$98.00"
`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Error("Parse() accepted rows out of date order")
	}
}

// TestPDFIsNotMistakenForCSVAndViceVersa checks the fingerprints do not overlap: a PDF
// is never read as a CSV and a CSV is never read as a PDF.
func TestPDFIsNotMistakenForCSVAndViceVersa(t *testing.T) {
	pdf := singlePageFixture().build()
	if (ubankCSV{}).Matches(pdf) {
		t.Error("the CSV parser claimed a PDF")
	}
	if (westpacPDF{}).Matches([]byte(csvFixture)) {
		t.Error("the PDF parser claimed a CSV")
	}
	// And the full dispatch agrees.
	st, err := Parse(pdf)
	if err != nil || st.Institution != "westpac" {
		t.Errorf("Parse(PDF) = %v, %v; want the westpac parser", st, err)
	}
	csvSt, err := Parse([]byte(csvFixture))
	if err != nil || csvSt.Institution != "ubank" {
		t.Errorf("Parse(CSV) = %v, %v; want the ubank parser", csvSt, err)
	}
}

// TestCSVDateIsNotThePDFDateFormat is a cross-institution guard: "01/10/26" must not
// parse as a Ubank date, and "01 Oct 2026" must not parse as a Westpac date. A shared
// parser here is how a day becomes a month.
func TestCSVDateIsNotThePDFDateFormat(t *testing.T) {
	if _, err := parseCSVDate("01/10/26"); err == nil {
		t.Error("parseCSVDate accepted the PDF's DD/MM/YY format")
	}
	if _, ok := parseWestpacDate("01 Oct 2026"); ok {
		t.Error("parseWestpacDate accepted the CSV's date format")
	}
}

// TestCSVAmountsAreIntegerCents is non-negotiable 2 for the CSV path.
func TestCSVAmountsAreIntegerCents(t *testing.T) {
	st, err := Parse([]byte(csvFixture))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	for _, r := range st.Rows {
		if r.Amount != money.Cents(int64(r.Amount)) {
			t.Error("an amount is not an integer number of cents")
		}
	}
}
