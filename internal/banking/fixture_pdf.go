package banking

// Synthetic Westpac eStatement fixtures.
//
// The shape mirrors prototype/make_fixture.py, whose synthetic document the Python
// parser was tested against, and the real statement's facts recorded in
// prototype/fixtures/README.md. Every hard case in that list is represented:
//
//   - multi-line entries, money on the last line;
//   - an entry split across a page break (its description on page 1, its money at
//     the top of page 2);
//   - decoy amounts inside description text ("Usd 9.99", "Aud $0.39");
//   - the summary block above the table, decorated with `$`/`+`/`-`;
//   - dated pseudo-rows inside the table (STATEMENT OPENING BALANCE, CLOSING
//     BALANCE);
//   - an interest-rate table with `0.00 %` figures before any transaction header;
//   - the table header printed once, on page 1.
//
// Amounts are money.Cents so the fixture cannot itself introduce a float into a
// money path (internal/money's float test scans this package).
import (
	"fmt"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// fixtureEntry is one transaction to draw: a date, description lines, and the money
// on the last line.
type fixtureEntry struct {
	date        string // DD/MM/YY as the statement prints it
	description []string
	debit       money.Cents // one of debit/credit is non-zero
	credit      money.Cents
	balance     money.Cents
}

// statementFixture is the whole document: the summary figures, and the entries in
// order.
type statementFixture struct {
	opening, credits, debits, closing money.Cents
	// period is the "01 August 2026 to 31 August 2026" line.
	period string
	// splitAt is the entry index whose description ends page 1 and whose money opens
	// page 2. Zero means "no split".
	splitAt int
	entries []fixtureEntry
	offset  fixtureOffset
}

// fixtureOffset shifts every column, to prove columns are learned rather than
// hardcoded (the prototype's layout-robustness tests).
type fixtureOffset struct {
	date, desc, debit, credit, balance float64
}

// Column positions from the synthetic prototype fixture, in points from the left.
const (
	colDate    = 40.0
	colDesc    = 145.0
	colDebit   = 420.0 // right edge
	colCredit  = 490.0 // right edge
	colBalance = 565.0 // right edge
	topY       = 758.0
	leading    = 11.0
	fontSize   = 8.0
)

// build renders the fixture to PDF bytes.
func (s statementFixture) build() []byte {
	pdf := newPDF()
	y := topY

	header := func(pageNo, total int) {
		pdf.text(colDate, y, 11, "Westpac Banking Corporation")
		y -= 14
		pdf.text(colDate, y, 7, "ABN 33 007 457 141")
		pdf.textRight(colBalance+s.offset.balance, y, 7, fmt.Sprintf("Page %d of %d", pageNo, total))
		y -= 4
		y -= leading
		pdf.text(colDate, y, 9, "BUSINESS CHEQUE ACCOUNT")
		y -= leading
		pdf.text(colDate, y, 8, "MR A SAMPLE")
		y -= leading
		pdf.text(colDate, y, 8, "1 EXAMPLE STREET")
		y -= leading
		pdf.text(colDate, y, 8, "SYDNEY NSW 2000")
		y -= leading
		y -= leading
		pdf.text(colDate, y, 8, "BSB 032-0001   ACCOUNT NUMBER 123456   STATEMENT NUMBER 42")
		y -= leading
		pdf.text(colDate, y, 8, "Statement period  "+s.period)
		y -= leading
		y -= leading
	}

	tableHeader := func() {
		pdf.text(colDate+s.offset.date, y, fontSize, "DATE")
		pdf.text(colDesc+s.offset.desc, y, fontSize, "TRANSACTION DESCRIPTION")
		pdf.textRight(colDebit+s.offset.debit, y, fontSize, "DEBIT")
		pdf.textRight(colCredit+s.offset.credit, y, fontSize, "CREDIT")
		pdf.textRight(colBalance+s.offset.balance, y, fontSize, "BALANCE")
		y -= leading
	}

	totalPages := 2
	if s.splitAt <= 0 {
		totalPages = 1
	}

	header(1, totalPages)

	// Summary above the table, decorated as the real statement prints it.
	pdf.text(colDate, y, 9, "SUMMARY")
	y -= leading
	summaryLine := func(label string, amount money.Cents, sign string) {
		pdf.text(colDate, y, fontSize, label)
		pdf.textRight(colBalance+s.offset.balance, y, fontSize, sign+"$"+magnitude(amount))
		y -= leading
	}
	summaryLine("Opening balance", s.opening, "")
	summaryLine("Total credits", s.credits, "+ ")
	summaryLine("Total debits", s.debits, "- ")
	summaryLine("Closing balance", s.closing, "+ ")
	y -= leading

	// The interest-rate table that appears before any transaction header. Its figures
	// are money-shaped and must never be read as transactions.
	pdf.text(colDate, y, 9, "INTEREST RATES (PER ANNUM) ON CREDIT BALANCES")
	y -= leading
	pdf.text(colDate, y, fontSize, "Effective Date        $0        Over $1999        Over $9999        Over $19999")
	y -= leading
	pdf.text(colDate, y, fontSize, "01 Oct 2026    0.00 %    0.00 %    0.00 %    0.00 %")
	y -= leading
	y -= leading

	pdf.text(colDate, y, 9, "ACCOUNT TRANSACTIONS")
	y -= leading
	tableHeader()

	// The dated pseudo-row that is not a transaction, printed inside the table.
	pdf.text(colDate, y, fontSize, "01/08/26")
	pdf.text(colDesc, y, fontSize, "STATEMENT OPENING BALANCE")
	pdf.textRight(colBalance+s.offset.balance, y, fontSize, s.opening.Format())
	y -= leading

	for i, e := range s.entries {
		if s.splitAt > 0 && i == s.splitAt {
			// Close page 1 after drawing this entry's description only.
			pdf.text(colDate+s.offset.date, y, fontSize, e.date)
			for j, line := range e.description {
				if j > 0 {
					y -= leading
				}
				x := colDesc
				if j == 0 {
					x = colDesc + s.offset.desc
				}
				pdf.text(x, y, fontSize, line)
			}
			pdf.newPage() // start page 2
			y = topY
			header(2, totalPages)
			tableHeader()
			// The entry's money opens page 2 with no date and no description: this is what
			// makes it a continuation rather than a new entry.
			pdf.textRight(colDebit+s.offset.debit, y, fontSize, moneyText(e.debit))
			pdf.textRight(colCredit+s.offset.credit, y, fontSize, moneyText(e.credit))
			pdf.textRight(colBalance+s.offset.balance, y, fontSize, e.balance.Format())
			y -= leading
			continue
		}
		// An ordinary entry: date and first description line, then further lines, with
		// the money on the last one.
		pdf.text(colDate+s.offset.date, y, fontSize, e.date)
		for j, line := range e.description {
			x := colDesc
			if j == 0 {
				x = colDesc + s.offset.desc
			}
			if j > 0 {
				y -= leading
			}
			pdf.text(x, y, fontSize, line)
		}
		// Money on the entry's last line.
		pdf.textRight(colDebit+s.offset.debit, y, fontSize, moneyText(e.debit))
		pdf.textRight(colCredit+s.offset.credit, y, fontSize, moneyText(e.credit))
		pdf.textRight(colBalance+s.offset.balance, y, fontSize, e.balance.Format())
		y -= leading
	}

	// The dated closing pseudo-row.
	pdf.text(colDate, y, fontSize, "31/08/26")
	pdf.text(colDesc, y, fontSize, "CLOSING BALANCE")
	pdf.textRight(colBalance+s.offset.balance, y, fontSize, s.closing.Format())
	y -= leading

	pdf.text(colDate, y, 6, "Please check all entries on this statement and promptly inform Westpac of any possible error or unauthorised transaction.")

	return pdf.bytes()
}

// moneyText prints an amount as a statement does, or "" for zero so an unused
// debit/credit column stays blank.
func moneyText(c money.Cents) string {
	if c.IsZero() {
		return ""
	}
	return c.Format()
}

// entryMentions reports whether any of an entry's description lines contains want.
// Fixtures put the merchant on the first line and a reference on the second, so
// matching only the first line silently matches nothing for the second-line cases.
func entryMentions(e fixtureEntry, want string) bool {
	for _, line := range e.description {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}

// cleanFixture is the document the tests treat as correct: the prototype's entries,
// over one page with a page-break split so both shapes are exercised.
//
// The figures are chosen so the three checks all hold exactly: opening 42,700.00,
// credits 10,732.35, debits 1,564.67, closing 51,867.68.
func cleanFixture() statementFixture {
	return statementFixture{
		opening: dollarsCents(42700, 0),
		credits: dollarsCents(10732, 35),
		debits:  dollarsCents(1564, 67),
		closing: dollarsCents(51867, 68),
		period:  "01 August 2026 to 31 August 2026",
		splitAt: 6, // the DIRECT CREDIT entry straddles the break
		entries: []fixtureEntry{
			{date: "01/08/26", description: []string{"EFTPOS BUNNINGS 4021 PENRITH"},
				debit: dollarsCents(126, 80), balance: dollarsCents(42573, 20)},
			{date: "03/08/26", description: []string{"DEPOSIT ONLINE 2290481", "SMITH J INV 2210"},
				credit: dollarsCents(980, 0), balance: dollarsCents(43553, 20)},
			{date: "03/08/26", description: []string{"OSKO PAYMENT FROM ACME PTY LTD", "REF INV-2026-041"},
				credit: dollarsCents(3300, 0), balance: dollarsCents(46853, 20)},
			{date: "06/08/26", description: []string{"WITHDRAWAL ONLINE 1182734", "BPAY AGL SALES PTY LTD"},
				debit: dollarsCents(212, 45), balance: dollarsCents(46640, 75)},
			{date: "09/08/26", description: []string{"DEBIT CARD PURCHASE", "XERO AUSTRALIA LTD"},
				debit: dollarsCents(75, 0), balance: dollarsCents(46565, 75)},
			{date: "11/08/26", description: []string{"DEBIT CARD PURCHASE", "HOTEL NEW YORK Usa Usd 9.99 incl.", "Foreign Txn Fee Aud $0.39"},
				debit: dollarsCents(15, 42), balance: dollarsCents(46550, 33)},
			{date: "18/08/26", description: []string{"DIRECT CREDIT", "PAYROLL J SMITH AND ASSOCIATES", "PENSION AUGUST"},
				credit: dollarsCents(4800, 0), balance: dollarsCents(51350, 33)},
			{date: "18/08/26", description: []string{"PAYMENT TO ATO", "BAS Q4"},
				debit: dollarsCents(1120, 0), balance: dollarsCents(50230, 33)},
			{date: "25/08/26", description: []string{"DEPOSIT ONLINE 2291004", "JONES K INV 2026-042 PART"},
				credit: dollarsCents(1650, 0), balance: dollarsCents(51880, 33)},
			{date: "31/08/26", description: []string{"INTEREST PAID"},
				credit: dollarsCents(2, 35), balance: dollarsCents(51882, 68)},
			{date: "31/08/26", description: []string{"MONTHLY ACCOUNT FEE"},
				debit: dollarsCents(15, 0), balance: dollarsCents(51867, 68)},
		},
	}
}

// singlePageFixture is the same arithmetic over one page, no split — used where a
// test wants the simplest possible correct document.
func singlePageFixture() statementFixture {
	f := cleanFixture()
	f.splitAt = 0
	return f
}

// dollarsCents builds an exact amount from whole dollars and a cents remainder:
// dollarsCents(126, 80) is $126.80. It is a fixture helper, not a money API — it
// lives here so internal/money keeps its one-argument FromDollars, and it never
// touches a float.
func dollarsCents(dollars, cents int64) money.Cents {
	return money.FromDollars(dollars).Add(money.Cents(cents))
}

// magnitude renders an amount's dollars and cents without a currency sign, so a
// fixture can print its own decoration ("+ $100.00") exactly as a statement does.
func magnitude(c money.Cents) string {
	sign := ""
	if c.IsNegative() {
		sign, c = "-", c.Neg()
	}
	return sign + strings.TrimPrefix(c.Format(), "$")
}

// FixturePDFForTest returns the clean synthetic Westpac statement as PDF bytes: the
// document that passes all three integrity checks. It exists for the web acceptance
// tests, which import a real document through the real parser rather than injecting
// rows.
func FixturePDFForTest(t interface{ Helper() }) []byte {
	t.Helper()
	return singlePageFixture().build()
}

// SabotagedFixturePDFForTest returns the clean fixture with one debit corrupted, so its
// movements no longer reach its closing balance. It is the document a test asserts is
// refused, and it exists here rather than as a hand-edited binary so the corruption is
// visible.
func SabotagedFixturePDFForTest(t interface{ Helper() }) []byte {
	t.Helper()
	f := singlePageFixture()
	for i := range f.entries {
		if entryMentions(f.entries[i], "MONTHLY ACCOUNT FEE") {
			f.entries[i].debit = dollarsCents(99, 99)
		}
	}
	return f.build()
}
