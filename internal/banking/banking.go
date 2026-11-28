// Package banking parses bank statements into transactions, and proves the parse
// complete before anyone trusts it (F7.1, F7.3).
//
// This package holds no database and no HTTP. It takes bytes and returns either a
// statement whose own arithmetic agrees with itself, or an IntegrityError listing
// what did not add up. That split is deliberate: the one thing that must never
// happen is a wrong row reaching the ledger, and the cheapest way to guarantee it
// is to make "parsed" and "written" different steps with a check between them.
//
// Three rules come from the prototype proven against a real Westpac eStatement
// (docs/research/bank-statement-parsing.md §6), and they are why this is not a
// text-scraping exercise:
//
//  1. **Geometry, not character offsets.** Statement fonts are not monospace, so
//     slicing rendered text by column position breaks the moment a font or colour
//     changes. Glyph x/y coordinates are what the bank actually drew.
//  2. **Columns are learned per document, never hardcoded** (F7.2). Money is
//     right-aligned exactly at its column's right edge, so the column a figure
//     belongs to is the header edge it sits under. An interest-rate table full of
//     `0.00 %` figures in the description area is then unclaimed by construction.
//  3. **A sign is checked, not assumed.** The debit/credit column says which way
//     the money went; the printed running balance says whether that was true. A
//     disagreement is an error, never a guess.
//
// Amounts are money.Cents end to end (ADR-006). Nothing here parses a decimal
// into a float: the digits are scaled into an integer by internal/money. The float64
// in this package is a glyph coordinate (see pdfdoc.go) and never touches an amount.
// internal/money's float test scans this package, so that claim fails a test rather
// than relying on a reader (the M9 review's N1 found the previous version of this
// sentence promised coverage the test's glob did not include).
package banking

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// Format is a statement's source format. It is stored (F7.1a) so the strength of
// the assurance behind an imported period is visible rather than assumed.
type Format string

const (
	FormatPDF Format = "pdf"
	FormatCSV Format = "csv"
)

// BalancesSource says where the opening and closing balances came from: printed
// on the document (a PDF) or typed by the owner (a CSV, ADR-008). It is stored and
// shown, because "the bank printed this" and "the owner confirmed this" are
// different claims and only one of them is evidence.
type BalancesSource string

const (
	BalancesPrinted       BalancesSource = "printed"
	BalancesUserConfirmed BalancesSource = "user-confirmed"
)

// Row is one transaction as the document printed it.
//
// Amount is signed: positive is money in, negative is money out. Balance is the
// bank's own running balance after this row, carried so a later reader can
// re-detect drift. HasBalance distinguishes "the document did not print one" from
// "the balance was zero".
type Row struct {
	Seq         int
	Date        time.Time
	Description string
	Amount      money.Cents
	Balance     money.Cents
	HasBalance  bool
}

// Statement is a parsed, not yet verified, statement.
type Statement struct {
	// Institution is the parser that produced this, e.g. "westpac".
	Institution string
	Format      Format
	// AccountLabel is the BSB/account the document printed, for the owner to
	// confirm they are importing the account they think they are. Optional: a CSV
	// has no such header (ADR-008).
	AccountLabel   string
	BalancesSource BalancesSource
	PeriodStart    time.Time
	PeriodEnd      time.Time
	Opening        money.Cents
	Closing        money.Cents
	Rows           []Row

	// CreditsPrinted and DebitsPrinted are the document's own summary figures when
	// it printed them. They are the second independent check for a PDF; a CSV
	// prints none and leaves HasPrintedTotals false.
	CreditsPrinted, DebitsPrinted money.Cents
	HasPrintedTotals              bool

	// Notes are parse observations that are not failures: a row whose balance the
	// document omitted, an entry split across a page break. They are shown with the
	// import so an odd-looking parse is explained rather than mysterious.
	Notes []string
}

// Options are the import-time facts the parser cannot know by itself.
type Options struct {
	// ConfirmedOpening and ConfirmedClosing are the balances the owner typed for a
	// CSV (F7.3a, ADR-008). They are required for a CSV: a truncated export is
	// internally consistent, so the file alone cannot prove it is complete, and
	// only the bank's own figure for the period can.
	ConfirmedOpening money.Cents
	ConfirmedClosing money.Cents
}

// Problem codes, so a caller can act on a refusal without matching on prose. A
// test asserts on the code; the human-readable Detail names the row.
const (
	// ProblemMovements: opening + credits - debits did not equal closing.
	ProblemMovements = "movements"
	// ProblemCredits / ProblemDebits: a printed per-column total disagreed.
	ProblemCredits = "credits-total"
	ProblemDebits  = "debits-total"
	// ProblemRunningBalance: a row's printed balance disagreed with the balance
	// implied by the rows before it. The Detail names the row.
	ProblemRunningBalance = "running-balance"
	// ProblemNoBalances: the document stated no balances at all, so completeness
	// cannot be proven — an unsupported layout, not a bad number.
	ProblemNoBalances = "no-balances"
	// ProblemConfirmedClosing: the owner's confirmed closing balance disagreed with
	// the file's last balance, which is how a truncated CSV export is caught.
	ProblemConfirmedClosing = "confirmed-closing"
	// ProblemConfirmedOpening: the owner's confirmed opening balance disagreed with
	// the balance implied by the first row.
	ProblemConfirmedOpening = "confirmed-opening"
	// ProblemNoRows: the document parsed to zero transactions.
	ProblemNoRows = "no-rows"
	// ProblemUnreadable: the bytes could not be read as the format they claimed.
	ProblemUnreadable = "unreadable"
)

// Problem is one failed check.
type Problem struct {
	// Code is one of the Problem* constants above.
	Code string
	// Detail is a sentence safe to show the owner, naming the row or figure.
	Detail string
}

// IntegrityError is a refused parse: the document did not prove itself complete.
//
// It is a distinct type because the caller's job differs from a normal error: the
// response is to quarantine the document and show the problems, not to retry with
// different arguments and not to write a partial import. Problems is a list
// because the first failure usually hides a second, and seeing both is what tells
// the owner whether they uploaded the wrong month's statement.
type IntegrityError struct {
	Institution string
	Problems    []Problem
	// Rows is how many transactions were read before the checks ran. It is what
	// makes "nothing was written" a meaningful statement rather than a silent one:
	// the owner sees that 41 rows were found and none were kept.
	Rows int
}

func (e *IntegrityError) Error() string {
	if len(e.Problems) == 0 {
		return "banking: the statement did not pass its integrity checks"
	}
	return "banking: " + e.Problems[0].Detail
}

// Has reports whether the parse was refused for the given problem code.
func (e *IntegrityError) Has(code string) bool {
	for _, p := range e.Problems {
		if p.Code == code {
			return true
		}
	}
	return false
}

// errNotMine is returned by a parser offered a document it does not recognise. It
// is how Parse moves on to the next parser rather than failing the import: the
// fingerprint is the selection mechanism (F7.2).
var errNotMine = errors.New("banking: not this institution's document")

// Parser is one institution's statement format: a fingerprint plus a parse.
//
// There are two implementations and no more general abstraction is needed
// (AGENTS.md: no interface with one implementation). The seam exists because the
// plan says adding an institution must be a new parser plus a fixture, and this is
// where a new type plugs in.
type Parser interface {
	// Institution names the format, e.g. "westpac".
	Institution() string
	// Format is the source format the parser reads.
	Format() Format
	// Matches reports whether raw looks like this format, by fingerprint rather
	// than by filename (F7.2).
	Matches(raw []byte) bool
	// Parse reads raw into a Statement, or returns an error explaining why not.
	Parse(raw []byte) (*Statement, error)
}

// parsers is the registry, in fingerprint order. The Ubank CSV is checked first
// because its header is unambiguous, while the PDF check is a magic-byte prefix.
var parsers = []Parser{
	ubankCSV{},
	westpacPDF{},
}

// Parse selects a parser by fingerprint and parses the document.
//
// The format is decided by content, never by a filename extension: an uploaded
// "statement.pdf" that is really a CSV is a normal accident, and the fingerprint is
// what F7.2 asks for. The returned Statement's Institution is set here, so a
// parser cannot mislabel itself.
func Parse(raw []byte) (*Statement, error) {
	if len(raw) == 0 {
		return nil, errors.New("banking: the document is empty")
	}
	for _, p := range parsers {
		if !p.Matches(raw) {
			continue
		}
		st, err := p.Parse(raw)
		if err != nil {
			return nil, err
		}
		st.Institution, st.Format = p.Institution(), p.Format()
		return st, nil
	}
	return nil, errors.New("banking: no parser recognises this document; supported formats are a Westpac AU eStatement PDF and a Ubank CSV export")
}

// Verify proves the parse complete (F7.3). It writes nothing and changes nothing;
// it returns an *IntegrityError listing every check that failed.
//
// The checks are independent on purpose. Movements-versus-balances catches a
// misread digit anywhere; the printed per-column totals catch a parse that reads
// every row but assigns one to the wrong column — and catch a duplicated or
// dropped row that happens to shift two figures in opposite directions; the
// running balance catches a single wrong row and names it. A document has to
// satisfy all of them.
func (s *Statement) Verify(opts Options) error {
	if len(s.Rows) == 0 {
		return &IntegrityError{Institution: s.Institution,
			Problems: []Problem{{Code: ProblemNoRows, Detail: "The document contains no transactions."}}}
	}

	var problems []Problem
	if s.BalancesSource == BalancesUserConfirmed {
		problems = s.verifyConfirmed(opts)
	} else {
		problems = s.verifyPrinted()
	}
	if len(problems) > 0 {
		return &IntegrityError{Institution: s.Institution, Problems: problems, Rows: len(s.Rows)}
	}
	return nil
}

// verifyPrinted runs the three checks a PDF can prove about itself.
func (s *Statement) verifyPrinted() []Problem {
	if !s.HasPrintedTotals && s.Opening.IsZero() && s.Closing.IsZero() {
		// Nothing at all was printed: this layout is not understood well enough to
		// trust, even if the rows happen to look plausible. A real statement states
		// its balances; a document that does not is a different layout.
		return []Problem{{Code: ProblemNoBalances,
			Detail: "The statement does not state its opening and closing balance, so its completeness cannot be proven."}}
	}

	var problems []Problem
	credits, debits := s.movementTotals()

	if got, want := credits.Sub(debits), s.Closing.Sub(s.Opening); got != want {
		problems = append(problems, Problem{Code: ProblemMovements,
			Detail: fmt.Sprintf("The movements add up to %s but opening and closing differ by %s.",
				got.FormatSigned(), want.FormatSigned())})
	}
	if s.HasPrintedTotals {
		if credits != s.CreditsPrinted {
			problems = append(problems, Problem{Code: ProblemCredits,
				Detail: fmt.Sprintf("The credits add up to %s, but the statement prints %s.",
					credits.Format(), s.CreditsPrinted.Format())})
		}
		if debits != s.DebitsPrinted {
			problems = append(problems, Problem{Code: ProblemDebits,
				Detail: fmt.Sprintf("The debits add up to %s, but the statement prints %s.",
					debits.Format(), s.DebitsPrinted.Format())})
		}
	}
	return append(problems, s.verifyRunningBalance()...)
}

// verifyConfirmed runs the checks a CSV supports: the running balance, and the
// owner-confirmed opening and closing balances that stand in for the summary block
// a CSV does not print (F7.3a, ADR-008).
func (s *Statement) verifyConfirmed(opts Options) []Problem {
	problems := s.verifyRunningBalance()

	if first := s.Rows[0]; first.HasBalance {
		if implied := first.Balance.Sub(first.Amount); implied != opts.ConfirmedOpening {
			problems = append(problems, Problem{Code: ProblemConfirmedOpening,
				Detail: fmt.Sprintf("The file's first row implies an opening balance of %s, but you entered %s.",
					implied.Format(), opts.ConfirmedOpening.Format())})
		}
	}
	if last := s.Rows[len(s.Rows)-1]; last.HasBalance && last.Balance != opts.ConfirmedClosing {
		problems = append(problems, Problem{Code: ProblemConfirmedClosing,
			Detail: fmt.Sprintf("The file ends at %s, but you entered the closing balance %s. A truncated export looks consistent, which is why this is checked.",
				last.Balance.Format(), opts.ConfirmedClosing.Format())})
	}
	if len(problems) == 0 {
		// State the positive check too, since it is the only completeness claim a CSV
		// can make and the owner typed a number to earn it.
		credits, debits := s.movementTotals()
		if got, want := opts.ConfirmedOpening.Add(credits).Sub(debits), opts.ConfirmedClosing; got != want {
			problems = append(problems, Problem{Code: ProblemMovements,
				Detail: fmt.Sprintf("The confirmed opening balance plus the movements is %s, not the confirmed closing balance %s.",
					got.Format(), want.Format())})
		}
	}
	return problems
}

// verifyRunningBalance walks the rows, carrying the opening balance, and reports
// the first five rows whose printed balance disagrees with the arithmetic.
//
// It stops after five because one mis-read amount desynchronises every later row,
// and a list of forty identical complaints hides the one that matters. It also
// rebases the running total on a disagreeing row's printed balance, so the next
// row is judged against the document rather than against the accumulated error.
func (s *Statement) verifyRunningBalance() []Problem {
	var problems []Problem
	run := s.Opening
	for i, r := range s.Rows {
		run = run.Add(r.Amount)
		if !r.HasBalance {
			continue
		}
		if r.Balance != run {
			if len(problems) < 5 {
				problems = append(problems, Problem{Code: ProblemRunningBalance,
					Detail: fmt.Sprintf("Row %d (%s, %s): the rows above reach %s, but the statement prints %s.",
						i+1, r.Date.Format("2 Jan 2006"), r.Description, run.Format(), r.Balance.Format())})
			}
			run = r.Balance
		}
	}
	return problems
}

// movementTotals returns the sum of the credit rows and the sum of the magnitudes
// of the debit rows, both positive — the two figures a statement's summary block
// prints, so "total debits" is compared against a positive value rather than a
// negative one.
func (s *Statement) movementTotals() (credits, debits money.Cents) {
	for _, r := range s.Rows {
		if r.Amount.IsNegative() {
			debits = debits.Sub(r.Amount)
			continue
		}
		credits = credits.Add(r.Amount)
	}
	return credits, debits
}

// sortRows orders rows by date, keeping the document's order within a day. It is
// stable because a statement's same-day order is the bank's own ordering, and the
// occurrence counter used for deduplication (F7.4) numbers same-day repeats in
// that order. Re-sorting within the day would make a second import of an
// overlapping statement renumber the repeats and insert duplicates.
func sortRows(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Date.Before(rows[j].Date) })
}

// looksLikePDF is the PDF magic-byte check. Some writers put a byte-order mark or
// whitespace first, so the check scans the first kilobyte rather than five bytes.
func looksLikePDF(raw []byte) bool {
	head := raw
	if len(head) > 1024 {
		head = head[:1024]
	}
	return bytes.Contains(head, []byte("%PDF-"))
}
