package store

// Report aggregates (M11, F8): the profit and loss for one Australian financial
// year, and the two breakdowns beside it.
//
// Five rules shape this file, and each one is a way a P&L lies:
//
//  1. **Income is read from issued invoices, not from payments** (F8.2). The primary
//     view is accrual: an invoice issued in June belongs to the year it was issued,
//     whether or not it was paid. Payments received are a *separate* figure, so the
//     cash view is available without either one being added to the other. The report
//     states which is which on the page; this file keeps them apart so it can.
//  2. **A draft and a voided invoice are not income** (F8.2). A draft was never a
//     document anybody received, and a voided invoice is a withdrawal: `invoices`'
//     own CHECKs mean a voided row still has its number, so a query that filtered on
//     `number IS NOT NULL` alone would count cancelled work as revenue.
//  3. **GST is not income** (F8.4). The invoice's prints include GST; the P&L's
//     income line is the ex-GST subtotal, and the GST component is reported in its
//     own section. When the business is not registered the section is a zero line
//     saying so (F5a.5) rather than absent, because an absent line reads as "we
//     forgot" and a zero line reads as "there was none".
//  4. **The figures are the invoice's own arithmetic.** The subtotal of a line is
//     `unit_price × quantity` rounded once, via invoice.ComputeTotals — the same
//     function the document, the list and the detail page use. Summing
//     `total - gst` here instead would be a second rounding rule, and the report
//     would disagree with the invoice it drills into by a cent.
//  5. **The period is the financial year, defined once** (F8.1). Both ends come from
//     invoice.FYBounds, so 30 June is in the old year and 1 July in the new one, and
//     a date is compared as the date the document shows rather than as an instant in
//     some zone.
//
// ponytail: every figure here is computed in a single pass over the year's invoices
// and expenses, in Go, because the derived status of an invoice cannot be expressed
// in SQL without duplicating internal/invoice's rules in a second language. One
// business's year is hundreds of invoices and thousands of expenses; that is
// microseconds. The ceiling is the same one ListInvoices names (~10k invoices), and
// the upgrade is a materialised per-invoice totals row, not a stored report.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// ErrUnknownFY is the refusal for a financial-year label that is not "YYYY-YY" with
// a consecutive pair. It exists as a sentinel because both the store and the handler
// branch on it: an unknown year is the user's filter being wrong, not an internal
// fault, and the two get different answers.
var ErrUnknownFY = errors.New("store: that is not a financial year")

// ProfitAndLoss is one financial year's report (F8.1-F8.4).
type ProfitAndLoss struct {
	// FY is the label as the caller asked for it ("2026-27"); Label is what the page
	// prints ("FY2026-27"). Both exist because the selector's value and its display
	// text are different strings and conflating them is how a filter stops matching.
	FY    string
	Label string

	// Income is accrual: issued, not void, issued within the year (F8.2).
	Income IncomeSummary
	// Expenses is by category, with GST shown separately (F8.3).
	Expenses ExpenseSummary
	// GST is the separate, clearly-not-income section (F8.4).
	GST GSTSummary
	// Payments is the cash figure, deliberately outside NetProfit (F8.2).
	Payments PaymentsSummary

	// ByCustomer and ByVendor are F8.6's breakdowns, largest first.
	ByCustomer []CustomerIncome
	ByVendor   []VendorSpend

	// Registered reports whether GST was collected at all, which decides whether the
	// GST section is a real figure or a zero line that says so (F5a.5).
	Registered bool
}

// IncomeSummary is the issued-invoice half of the report.
type IncomeSummary struct {
	// Count is how many invoices make up the figures: a total with no count is a
	// number nobody can check.
	Count int
	// Subtotal is ex GST (F8.4) — this is the income line.
	Subtotal money.Cents
	// GST is the GST component included in the invoices' totals, reported separately.
	GST money.Cents
	// Total is what the invoices add up to, GST included.
	Total money.Cents
	// Paid is the part of Total that has been received.
	Paid money.Cents
	// Outstanding is Total - Paid, never negative: an overpayment is reported as
	// overpaid, not as money owed the other way.
	Outstanding money.Cents
	// Overpaid is how much more than Total was received, across the year.
	Overpaid money.Cents
	// OverdueCount and OverdueAmount are the part of Outstanding that is past its due
	// date (F8.2's "unpaid and overdue amounts broken out").
	OverdueCount  int
	OverdueAmount money.Cents
}

// ExpenseSummary is the spending half.
type ExpenseSummary struct {
	Count int
	// Total is what was paid, GST included; GST is the component, and ExGST is
	// Total - GST — the figure that belongs in the net profit (F8.4).
	Total money.Cents
	GST   money.Cents
	ExGST money.Cents
	// ByCategory is the breakdown (F8.3), largest first. Uncategorised rows appear
	// under "Uncategorised" rather than being dropped: a breakdown that omits them
	// does not add up to Total.
	ByCategory []CategoryTotal
}

// GSTSummary is the section that must never be read as income (F8.4).
type GSTSummary struct {
	// Collected is the GST charged on invoices in the year.
	Collected money.Cents
	// Credited is the GST included in expenses in the year.
	Credited money.Cents
	// Net is Collected - Credited: what would be remitted. It is labelled in the UI
	// as a GST figure, not a profit.
	Net money.Cents
}

// PaymentsSummary is money actually received in the year, by payment date (F8.2).
type PaymentsSummary struct {
	Count int
	Total money.Cents
}

// CustomerIncome is one row of F8.6's income-by-customer breakdown.
type CustomerIncome struct {
	CustomerID int64
	Name       string
	Count      int
	// Subtotal is ex GST, matching the report's income basis.
	Subtotal money.Cents
}

// VendorSpend is one row of F8.6's expenses-by-vendor breakdown.
type VendorSpend struct {
	VendorID int64
	Name     string
	Count    int
	// Total is GST inclusive, matching the expense rows it summarises; GST is broken
	// out so the ex-GST figure is available without another query.
	Total money.Cents
	GST   money.Cents
}

// NetProfit is income ex GST minus expenses ex GST (F8.4).
//
// GST is deliberately absent from both sides: it is collected on behalf of the ATO
// and credited back, so including it would inflate profit by the amount the business
// owes. A function rather than a stored field so the page, the CSV and any future
// caller cannot disagree about the formula.
func (p ProfitAndLoss) NetProfit() money.Cents {
	return p.Income.Subtotal.Sub(p.Expenses.ExGST)
}

// BuildProfitAndLoss assembles one financial year's report.
//
// now is injected because "overdue" is a function of the clock (F4.5) and a test that
// cannot move it can only assert the easy half. gstRegistered decides whether the GST
// section carries figures or a zero line (F5a.5).
func BuildProfitAndLoss(ctx context.Context, db *sql.DB, fy string, now time.Time, gstRegistered bool) (ProfitAndLoss, error) {
	start, end, err := invoice.FYBounds(fy)
	if err != nil {
		return ProfitAndLoss{}, fmt.Errorf("%w: %v", ErrUnknownFY, err)
	}
	label, err := invoice.FormatFYLabel(fy)
	if err != nil {
		return ProfitAndLoss{}, fmt.Errorf("%w: %v", ErrUnknownFY, err)
	}
	p := ProfitAndLoss{FY: fy, Label: label, Registered: gstRegistered}

	if err := addInvoiceIncome(ctx, db, &p, start, end, now, gstRegistered); err != nil {
		return ProfitAndLoss{}, err
	}
	if err := addExpenseSpend(ctx, db, &p, start, end); err != nil {
		return ProfitAndLoss{}, err
	}
	if err := addPaymentsReceived(ctx, db, &p, start, end); err != nil {
		return ProfitAndLoss{}, err
	}

	// The GST section is a subtraction of two figures already computed, so the page
	// cannot show a net that disagrees with its own two lines. While unregistered
	// both are exactly zero by construction (F5a.2/F6.2), which is what makes the
	// "GST not collected" line honest rather than decorative.
	p.GST = GSTSummary{
		Collected: p.Income.GST,
		Credited:  p.Expenses.GST,
		Net:       p.Income.GST.Sub(p.Expenses.GST),
	}
	return p, nil
}

// addInvoiceIncome accumulates the issued invoices of the period (F8.2).
//
// The SELECT is the filter that must not be got wrong: `issued_at IS NOT NULL` and
// `voided_at IS NULL`. Every invoice row carries its own issue date, so the year
// filter is on `issue_date` — the date the document shows — rather than on
// `issued_at`, which is the instant the row was written and could be a different
// calendar year for an invoice backdated into the previous one.
func addInvoiceIncome(ctx context.Context, db *sql.DB, p *ProfitAndLoss, start, end time.Time, now time.Time, gstRegistered bool) error {
	rows, err := db.QueryContext(ctx,
		`SELECT i.id, i.customer_id, coalesce(c.name, ''), i.number, i.issue_date, i.due_date
		   FROM invoices i
		   LEFT JOIN customers c ON c.id = i.customer_id
		  WHERE i.issued_at IS NOT NULL
		    AND i.voided_at IS NULL
		    AND i.issue_date BETWEEN ? AND ?
		  ORDER BY i.issue_date, i.id`,
		formatDate(start), formatDate(end))
	if err != nil {
		return fmt.Errorf("store: read the year's invoices: %w", err)
	}
	defer rows.Close()

	type row struct {
		id, customerID int64
		name           string
		issueDate      time.Time
		dueDate        time.Time
	}
	var invoices []row
	for rows.Next() {
		var (
			r          row
			number     sql.NullString
			issue, due string
		)
		if err := rows.Scan(&r.id, &r.customerID, &r.name, &number, &issue, &due); err != nil {
			return fmt.Errorf("store: scan an invoice for the report: %w", err)
		}
		if r.issueDate, err = parseDate(issue); err != nil {
			return err
		}
		if r.dueDate, err = parseDate(due); err != nil {
			return err
		}
		invoices = append(invoices, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Close before the per-invoice reads: the pool has one connection in the common
	// case, and a SQLite connection cannot serve a second query while a result set
	// is open on it.
	rows.Close()

	byCustomer := map[int64]*CustomerIncome{}
	var order []int64
	for _, r := range invoices {
		totals, paid, overpaid, err := invoiceFigures(ctx, db, r.id, gstRegistered)
		if err != nil {
			return err
		}
		p.Income.Count++
		p.Income.Subtotal = p.Income.Subtotal.Add(totals.Subtotal)
		p.Income.GST = p.Income.GST.Add(totals.GST)
		p.Income.Total = p.Income.Total.Add(totals.Total)
		p.Income.Paid = p.Income.Paid.Add(paid)
		p.Income.Overpaid = p.Income.Overpaid.Add(overpaid)

		outstanding := totals.Total.Sub(paid)
		if outstanding.IsPositive() {
			p.Income.Outstanding = p.Income.Outstanding.Add(outstanding)
			// Overdue is the same derivation the invoice list and detail page use, so a
			// row counted here is a row tagged Overdue on that screen.
			state := invoice.State{
				IssueDate: r.issueDate, DueDate: r.dueDate,
				Total: totals.Total, AmountPaid: paid,
			}
			if state.Overdue(now) {
				p.Income.OverdueCount++
				p.Income.OverdueAmount = p.Income.OverdueAmount.Add(outstanding)
			}
		}

		c, ok := byCustomer[r.customerID]
		if !ok {
			c = &CustomerIncome{CustomerID: r.customerID, Name: r.name}
			byCustomer[r.customerID] = c
			order = append(order, r.customerID)
		}
		c.Count++
		c.Subtotal = c.Subtotal.Add(totals.Subtotal)
	}

	p.ByCustomer = make([]CustomerIncome, 0, len(order))
	for _, id := range order {
		p.ByCustomer = append(p.ByCustomer, *byCustomer[id])
	}
	// Largest first, ties by name so the report is stable between two runs over the
	// same data.
	sort.SliceStable(p.ByCustomer, func(i, j int) bool {
		if a, b := p.ByCustomer[i].Subtotal, p.ByCustomer[j].Subtotal; a != b {
			return a > b
		}
		return p.ByCustomer[i].Name < p.ByCustomer[j].Name
	})
	return nil
}

// invoiceFigures returns one invoice's totals, its non-deleted payments, and how much
// of them is an overpayment.
//
// It goes through loadLines + invoice.ComputeTotals rather than a SUM in SQL, because
// the document's own arithmetic is per-line GST rounded once (ADR-006); a
// document-level 1/11 can differ by a cent and the report must agree with the invoice
// it drills into.
func invoiceFigures(ctx context.Context, db *sql.DB, invoiceID int64, gstRegistered bool) (invoice.Totals, money.Cents, money.Cents, error) {
	lines, err := loadLines(ctx, db, invoiceID)
	if err != nil {
		return invoice.Totals{}, 0, 0, err
	}
	arith := make([]invoice.Line, 0, len(lines))
	for _, l := range lines {
		arith = append(arith, l.invoiceLine())
	}
	totals, err := invoice.ComputeTotals(arith, gstRegistered)
	if err != nil {
		return invoice.Totals{}, 0, 0, fmt.Errorf("store: compute totals for invoice %d: %w", invoiceID, err)
	}

	var paid int64
	if err := db.QueryRowContext(ctx,
		`SELECT coalesce(sum(amount_cents), 0) FROM payments
		  WHERE invoice_id = ? AND deleted_at IS NULL`, invoiceID).Scan(&paid); err != nil {
		return invoice.Totals{}, 0, 0, fmt.Errorf("store: sum payments for invoice %d: %w", invoiceID, err)
	}
	amountPaid := money.Cents(paid)
	var overpaid money.Cents
	if amountPaid.Compare(totals.Total) > 0 {
		overpaid = amountPaid.Sub(totals.Total)
	}
	return totals, amountPaid, overpaid, nil
}

// addExpenseSpend accumulates the year's expenses and their categories (F8.3).
//
// The category breakdown reuses ExpenseTotalsByCategory's filter — an FY over
// `spent_on` — so the report's per-category rows are the same rows the expenses
// screen shows for that year. One query for the whole year rather than one per
// category, and the weighting is in Go because the row count is small.
func addExpenseSpend(ctx context.Context, db *sql.DB, p *ProfitAndLoss, start, end time.Time) error {
	expenses, err := ListExpenses(ctx, db, ExpenseFilters{FY: p.FY})
	if err != nil {
		return err
	}
	// The FY filter already bounds the list; the assert is cheap and catches a
	// caller passing a filter that silently widened.
	for _, e := range expenses {
		if e.SpentOn.Before(start) || e.SpentOn.After(end) {
			return fmt.Errorf("store: expense %d is outside %s despite the filter", e.ID, p.FY)
		}
	}

	byCategory := map[string]*CategoryTotal{}
	var order []string
	p.Expenses.Count = len(expenses)
	for _, e := range expenses {
		p.Expenses.Total = p.Expenses.Total.Add(e.Amount)
		p.Expenses.GST = p.Expenses.GST.Add(e.GST)

		name := strings.TrimSpace(e.Category)
		if name == "" {
			name = UncategorisedLabel
		}
		ct, ok := byCategory[name]
		if !ok {
			ct = &CategoryTotal{Category: name}
			byCategory[name] = ct
			order = append(order, name)
		}
		ct.Amount = ct.Amount.Add(e.Amount)
		ct.Count++
	}
	// Expenses ex GST, which is what net profit subtracts (F8.4).
	//
	// Only a GST-registered business can claim the GST back, so for an unregistered one
	// the GST in a purchase is part of its cost and must stay in the expense side. This
	// matters because the flag can be flipped on a database that recorded GST while it
	// was on: taking that GST out of the expense would *raise* profit by money the
	// business cannot recover — the opposite of the conservative answer, and a figure an
	// accountant would query. Found by the M11 review (F5).
	if p.Registered {
		p.Expenses.ExGST = p.Expenses.Total.Sub(p.Expenses.GST)
	} else {
		p.Expenses.ExGST = p.Expenses.Total
	}

	p.Expenses.ByCategory = make([]CategoryTotal, 0, len(order))
	for _, name := range order {
		p.Expenses.ByCategory = append(p.Expenses.ByCategory, *byCategory[name])
	}
	sortCategoryTotals(p.Expenses.ByCategory)

	vendors, err := expensesByVendor(ctx, db, p.FY)
	if err != nil {
		return err
	}
	p.ByVendor = vendors
	return nil
}

// expensesByVendor is F8.6's spending breakdown, aggregated in SQL because every
// column it needs is stored (no derivation, unlike an invoice's totals).
//
// A vendor-less expense is reported as "No vendor" rather than dropped, for the same
// reason uncategorised spending is: the rows must add up to the total.
func expensesByVendor(ctx context.Context, db *sql.DB, fy string) ([]VendorSpend, error) {
	start, end, err := invoice.FYBounds(fy)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnknownFY, err)
	}
	rows, err := db.QueryContext(ctx,
		`SELECT coalesce(v.id, 0), coalesce(v.name, ''),
		        count(*), coalesce(sum(e.amount_cents), 0), coalesce(sum(e.gst_cents), 0)
		   FROM expenses e
		   LEFT JOIN vendors v ON v.id = e.vendor_id
		  WHERE e.spent_on BETWEEN ? AND ?
		  GROUP BY coalesce(v.id, 0)`,
		formatDate(start), formatDate(end))
	if err != nil {
		return nil, fmt.Errorf("store: expenses by vendor: %w", err)
	}
	defer rows.Close()

	var out []VendorSpend
	for rows.Next() {
		var (
			v          VendorSpend
			count      int
			total, gst int64
		)
		if err := rows.Scan(&v.VendorID, &v.Name, &count, &total, &gst); err != nil {
			return nil, fmt.Errorf("store: scan a vendor total: %w", err)
		}
		v.Count, v.Total, v.GST = count, money.Cents(total), money.Cents(gst)
		if v.Name == "" {
			v.Name = "No vendor"
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := out[i].Total, out[j].Total; a != b {
			return a > b
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// addPaymentsReceived accumulates money actually received in the period, by payment
// date (F8.2).
//
// It is separate from Income on purpose: adding it to accrual income would count the
// same work twice, which is the single most common way a small-business P&L is wrong.
// A deleted payment is not money received (F5.5), which is why the predicate is here
// rather than left to the screen.
func addPaymentsReceived(ctx context.Context, db *sql.DB, p *ProfitAndLoss, start, end time.Time) error {
	var (
		count int
		total int64
	)
	err := db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(sum(amount_cents), 0)
		   FROM payments
		  WHERE deleted_at IS NULL
		    AND paid_on BETWEEN ? AND ?`,
		formatDate(start), formatDate(end)).Scan(&count, &total)
	if err != nil {
		return fmt.Errorf("store: sum payments received: %w", err)
	}
	p.Payments = PaymentsSummary{Count: count, Total: money.Cents(total)}
	return nil
}

// ReportYears returns the financial years that actually have data, newest first, so
// the selector offers history rather than twelve empty years. It unions the years of
// issued invoices, of expenses and of payments, because a year with only expenses is
// still a year somebody wants to look at.
//
// The current year is always present, so a brand-new install still offers something.
func ReportYears(ctx context.Context, db *sql.DB, now time.Time) ([]string, error) {
	seen := map[string]bool{}
	add := func(t time.Time) { seen[invoice.FYFor(t)] = true }

	queries := []struct {
		sql  string
		col  string
		kind string
	}{
		{"SELECT DISTINCT issue_date FROM invoices WHERE issued_at IS NOT NULL", "issue_date", "date"},
		{"SELECT DISTINCT spent_on FROM expenses", "spent_on", "date"},
		{"SELECT DISTINCT paid_on FROM payments WHERE deleted_at IS NULL", "paid_on", "date"},
	}
	for _, q := range queries {
		rows, err := db.QueryContext(ctx, q.sql)
		if err != nil {
			return nil, fmt.Errorf("store: read the years with data: %w", err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				return nil, fmt.Errorf("store: scan a year: %w", err)
			}
			t, err := parseDate(s)
			if err != nil {
				rows.Close()
				return nil, err
			}
			add(t)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	add(now)

	out := make([]string, 0, len(seen))
	for fy := range seen {
		out = append(out, fy)
	}
	// Newest first: the year just ended is the one an owner opens. The label sorts
	// lexically because the format is fixed-width YYYY-YY.
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}
