package banking

// Ubank CSV statements (F7.1, ADR-008).
//
// Format, verified against the real export (docs/research/bank-statement-parsing.md
// §7): a quoted CSV with a header row and five columns —
//
//	"Date","Description","Debit","Credit","Balance"
//
// Dates are "01 Oct 2026" (day-first, abbreviated month, four-digit year), which is
// a *different* format from the Westpac PDF's "01/10/26". Money carries "$" and
// "," and the balance carries a leading "+".
//
// The important part is what the file does NOT contain: no statement header, no
// period, no opening/closing summary block. So the file is a **row range, not a
// statement**, and a missing first or last row is invisible to every check the file
// itself supports (ADR-008). That is why Verify needs the owner to type the opening
// and closing balances the bank showed them: two numbers convert an undetectable
// truncation into a detected one. This parser does not invent them and does not
// default them from the file, because a default from the file is exactly the value
// a truncation would corrupt.
//
// The one thing the CSV does prove is interior completeness: every row carries a
// running balance, so a dropped or misread interior row breaks the chain at a named
// row. That check runs in Verify like any other.

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// ubankCSV parses the Ubank export.
type ubankCSV struct{}

func (ubankCSV) Institution() string { return "ubank" }
func (ubankCSV) Format() Format      { return FormatCSV }

// ubankHeader is the exact header the export prints, lowercased for comparison.
// It is the fingerprint: a file whose first row is this five-column header is a
// Ubank export and nothing else in scope is.
var ubankHeader = []string{"date", "description", "debit", "credit", "balance"}

// Matches reports whether raw's first non-empty line is the Ubank header. A CSV
// with a different header is not this format; a PDF starting with "%PDF-" is not
// either.
func (ubankCSV) Matches(raw []byte) bool {
	first := firstLine(raw)
	if first == "" {
		return false
	}
	// Cheap rejections before the CSV parse: a PDF never starts with a quoted date
	// header, and the header check is exact below.
	if strings.HasPrefix(first, "%PDF-") {
		return false
	}
	fields, ok := splitCSVLine(first)
	if !ok || len(fields) != len(ubankHeader) {
		return false
	}
	for i, want := range ubankHeader {
		if strings.ToLower(strings.TrimSpace(fields[i])) != want {
			return false
		}
	}
	return true
}

// Parse reads the CSV into a Statement. It does not verify: Verify is a separate
// step so the two can be tested apart, and so the caller cannot write before
// checking.
func (ubankCSV) Parse(raw []byte) (*Statement, error) {
	r := csv.NewReader(bytes.NewReader(raw))
	// The export is well-formed, but a lenient reader turns a ragged row into a
	// silent shift of columns, which is a money bug. FieldsPerRecord is left to the
	// default so a ragged row is an error.
	r.ReuseRecord = false

	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("banking: read the Ubank CSV: %w", err)
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("banking: the Ubank CSV is empty")
	}
	// The header was already matched by Matches; skip it.
	body := records[1:]
	if len(body) == 0 {
		return nil, fmt.Errorf("banking: the Ubank CSV has a header and no transactions")
	}

	st := &Statement{BalancesSource: BalancesUserConfirmed}
	var first, last *Row
	for i, rec := range body {
		line := i + 2 // 1-based, counting the header, for the error message
		if len(rec) != len(ubankHeader) {
			return nil, fmt.Errorf("banking: Ubank CSV line %d has %d columns, want %d",
				line, len(rec), len(ubankHeader))
		}
		date, err := parseCSVDate(rec[0])
		if err != nil {
			return nil, fmt.Errorf("banking: Ubank CSV line %d: %w", line, err)
		}
		// Debit and Credit are separate unsigned columns. Empty means "no amount",
		// not zero (research §7), so both empty is an error rather than a $0.00 row
		// that would silently occupy a slot.
		debitRaw, creditRaw := strings.TrimSpace(rec[2]), strings.TrimSpace(rec[3])
		switch {
		case debitRaw != "" && creditRaw != "":
			return nil, fmt.Errorf("banking: Ubank CSV line %d has both a debit and a credit", line)
		case debitRaw == "" && creditRaw == "":
			return nil, fmt.Errorf("banking: Ubank CSV line %d has neither a debit nor a credit", line)
		}
		amount, err := parseCSVMoney(firstNonEmpty(debitRaw, creditRaw))
		if err != nil {
			return nil, fmt.Errorf("banking: Ubank CSV line %d: %w", line, err)
		}
		// Credit stays positive; debit is negated. The file prints magnitudes, so this is
		// where the sign comes from — and Verify's running balance is what proves the sign
		// was right.
		if creditRaw == "" {
			amount = amount.Neg()
		}
		balance, err := parseCSVMoney(strings.TrimSpace(rec[4]))
		if err != nil {
			return nil, fmt.Errorf("banking: Ubank CSV line %d balance: %w", line, err)
		}

		row := Row{
			Seq:         i + 1,
			Date:        date,
			Description: strings.TrimSpace(rec[1]),
			Amount:      amount,
			Balance:     balance,
			HasBalance:  true,
		}
		if row.Description == "" {
			return nil, fmt.Errorf("banking: Ubank CSV line %d has no description", line)
		}
		st.Rows = append(st.Rows, row)
		if first == nil {
			first = &st.Rows[0]
		}
		last = &st.Rows[len(st.Rows)-1]
	}

	// The period and the balances are derived from the rows for display, but they
	// are NOT the completeness claim: a truncated file derives a consistent period
	// and a closing equal to its own last row. Verify overrides Opening and Closing
	// with the confirmed figures when it checks.
	st.PeriodStart, st.PeriodEnd = st.Rows[0].Date, st.Rows[len(st.Rows)-1].Date
	for _, row := range st.Rows {
		if row.Date.Before(st.PeriodStart) {
			st.PeriodStart = row.Date
		}
		if row.Date.After(st.PeriodEnd) {
			st.PeriodEnd = row.Date
		}
	}
	st.Opening = first.Balance.Sub(first.Amount)
	st.Closing = last.Balance

	// A statement whose rows are not in date order cannot be re-checked later, and
	// the "first row implies opening" arithmetic would be meaningless. The Ubank
	// export is chronological; if it is not, say so rather than silently sorting a
	// document whose order is evidence.
	if err := requireChronological(st.Rows); err != nil {
		return nil, fmt.Errorf("banking: Ubank CSV: %w", err)
	}
	return st, nil
}

// parseCSVDate reads "01 Oct 2026", the Ubank format. It is deliberately separate
// from the Westpac "01/10/26" reader: one date format shared between two
// institutions is how a day becomes a month.
func parseCSVDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("no date")
	}
	return time.Parse("02 Jan 2006", s)
}

// parseCSVMoney reads a Ubank money cell: "$7.90", "+$1,430.23", "-$15.42", or a
// bare "0.00". money.Parse accepts an optional sign, "$" and grouped thousands
// already, which is why this is a thin wrapper: the CSV's decoration is exactly
// what the one parser in the app handles.
func parseCSVMoney(s string) (money.Cents, error) {
	if strings.TrimSpace(s) == "" {
		return 0, fmt.Errorf("no amount")
	}
	c, err := money.Parse(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not an amount", s)
	}
	return c, nil
}

// requireChronological reports a row that goes backwards in time.
func requireChronological(rows []Row) error {
	for i := 1; i < len(rows); i++ {
		if rows[i].Date.Before(rows[i-1].Date) {
			return fmt.Errorf("row %d (%s) is dated before the row above it (%s); the export is out of order",
				i+1, rows[i].Date.Format("2 Jan 2006"), rows[i-1].Date.Format("2 Jan 2006"))
		}
	}
	return nil
}

// firstNonEmpty returns the first non-empty argument.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// firstLine returns raw's first line that has content, trimmed.
func firstLine(raw []byte) string {
	for _, line := range strings.Split(string(raw), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// splitCSVLine splits one header line using the same quoting rules as the body
// parser, so Matches and Parse cannot disagree about what the header is.
func splitCSVLine(line string) ([]string, bool) {
	r := csv.NewReader(strings.NewReader(line))
	rec, err := r.Read()
	if err != nil {
		return nil, false
	}
	return rec, true
}
