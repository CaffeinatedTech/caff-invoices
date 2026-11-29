package store

// Dashboard reads (M15 follow-up): the four questions the home screen answers, and
// nothing else.
//
// This file exists so the home handler does not have to know SQL. It is deliberately
// not a "report": every figure here is the *same* derivation the screen it links to
// uses, called rather than re-implemented, so the dashboard cannot disagree with the
// page it drills into — the defect the M11 review found between the P&L and the
// invoice list in the other direction.
//
// Four rules:
//
//   - **Unpaid is not a status query.** Due, part-paid and overdue are three states
//     of one question ("what is still owed"), and the derived status of an invoice
//     cannot be expressed in SQL without duplicating internal/invoice's rules in a
//     second language. So the list is read through ListInvoices, which derives status,
//     outstanding and overdue per invoice with the code the invoice page uses.
//   - **A window is a pair of dates, in Sydney.** "The last 30 days" is 30 calendar
//     days ending today, not a 720-hour window measured from an instant: money that
//     arrived at 9 pm on the first day belongs to that day, and Australia/Sydney has
//     two UTC offsets a year. Dates are what the payment and expense screens show, so
//     dates are what the window is made of.
//   - **Deleted payments are not money.** Every payment figure states
//     `deleted_at IS NULL`, like ListPayments does (F5.5).
//   - **Nothing here is a stored total** (F4.4). Outstanding, income and spend are
//     computed from the rows they are derived from, every read.
//
// ponytail: the windows are summed in Go over the rows the lists already return,
// because a per-day SUM in SQL would be a second copy of the payment and expense row
// shapes. One business's month is a few hundred rows.
//
// The cost that is real: each reader below is a scan of one table in Go, the same shape as
// ListInvoices and the P&L, so a render is two invoice scans' worth of work — the unpaid
// list and the window's income read the *same* scan once, and so do recent payments and
// received. The customer search is a third invoice scan per keystroke, bounded by the
// suggestion count and debounced to 250 ms. At the ~10k-invoice ceiling ListInvoices names
// that is a second per search; the fix then is the one recorded there (a materialised
// amount_paid column), not a second query here. Recorded rather than hidden, per the M15a
// review's P3-2.

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// DashboardWindowDays is the length of the "recent" window the dashboard shows. Thirty
// days is a month of trading: long enough that an owner checking weekly sees something,
// short enough that a good week is visible in it.
const DashboardWindowDays = 30

// DashboardWindow is a closed range of Sydney calendar days, inclusive at both ends.
//
// It is a type rather than two loose time.Time arguments because the two mistakes with
// a date range are both invisible: a half-open range that drops the last day, and a
// range whose ends are in different zones. LastDays and ContainsDate do both correctly,
// once.
type DashboardWindow struct {
	Start time.Time
	End   time.Time
}

// LastDays returns the window of the n calendar days ending on (and including) now's
// Sydney date. n below 1 is treated as 1.
func LastDays(now time.Time, n int) DashboardWindow {
	if n < 1 {
		n = 1
	}
	today := startOfSydneyDay(now)
	return DashboardWindow{
		Start: today.AddDate(0, 0, -(n - 1)),
		End:   today,
	}
}

// ContainsDate reports whether a calendar date (as the store's date columns carry it,
// midnight Sydney) falls inside the window.
func (w DashboardWindow) ContainsDate(t time.Time) bool {
	d := startOfSydneyDay(t)
	return !d.Before(w.Start) && !d.After(w.End)
}

// String is the range as the page states it: "1 Nov 2026 – 30 Nov 2026".
func (w DashboardWindow) String() string {
	return w.Start.Format("2 Jan 2006") + " – " + w.End.Format("2 Jan 2006")
}

// startOfSydneyDay is midnight Sydney on t's calendar day. Duplicated from
// internal/invoice's unexported helper on purpose: this package's dates are stored and
// compared as Sydney calendar days, and importing that one function for four lines
// would make an invoice-arithmetic change silently move the store's date boundaries.
func startOfSydneyDay(t time.Time) time.Time {
	y, m, d := t.In(invoice.Location()).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, invoice.Location())
}

// DashboardMoney is money in and money out over one window, with the sign kept.
//
// Income and Expenses are not subtracted from each other anywhere in this file: the
// page shows both figures and the difference, because a dashboard that shows only "net"
// hides which half moved.
//
// **The difference is the P&L's, not a second formula.** It is income ex GST minus
// expenses *ex* GST, and "ex" means exactly what report.go's addExpenseSpend means by it:
// for a registered business the GST is claimed back, for an unregistered one the GST in a
// purchase is part of the cost. The first version subtracted the inc-GST spend, which is
// the honest answer to "what left the account" and the wrong answer to "what did I make":
// for the same window the dashboard and the P&L showed numbers that differed by the GST
// on the month's expenses. Both figures are on the page now, labelled, and the difference
// says which one it used.
type DashboardMoney struct {
	Window DashboardWindow
	// Income is issued-invoice value, ex GST, by issue date (F8.2 accrual).
	Income money.Cents
	// IncomeCount is how many invoices make up Income, so a total has something to
	// check it against.
	IncomeCount int
	// Expenses is spend inc GST by spend date: what left the account.
	Expenses money.Cents
	// ExpensesExGST is the same spend with the GST taken out *when the business is
	// registered*, and equal to Expenses when it is not (report.go's rule, F8.4). It is
	// the figure Difference subtracts.
	ExpensesExGST money.Cents
	// ExpensesGST is the GST component of Expenses, shown so the two figures above are
	// reconcilable by the reader.
	ExpensesGST  money.Cents
	ExpenseCount int
	// Received is payments received in the window by payment date. It is a separate
	// figure from Income for F8.2's reason: adding them would count one job twice.
	Received      money.Cents
	ReceivedCount int
}

// Difference is income minus expenses, both ex GST — the same arithmetic as
// ProfitAndLoss.NetProfit for the same window, so the dashboard and the report cannot
// disagree about the month. It is a method rather than a field so the page cannot print a
// difference that disagrees with its own two lines.
func (d DashboardMoney) Difference() money.Cents {
	return d.Income.Sub(d.ExpensesExGST)
}

// DifferenceUsesExGST reports that the GST on expenses was taken out of the cost before
// the difference, which is only true of a registered business (F8.4). The page says so
// beside the figure rather than silently subtracting a different number from the one above
// it, and hides the second figure when it would be the same as the first.
func (d DashboardMoney) DifferenceUsesExGST() bool {
	return d.ExpensesExGST != d.Expenses
}

// Outstanding is the total still owed on issued, non-void invoices, as of now.
type Outstanding struct {
	Count int
	Total money.Cents
	// OverdueCount and OverdueTotal are the part of Total past its due date (F4.5's
	// derivation, per invoice). They are the number the owner acts on.
	OverdueCount int
	OverdueTotal money.Cents
}

// RecentPayment is one payment as the dashboard lists it: dated, against a named
// invoice, for a named customer.
type RecentPayment struct {
	ID            int64
	InvoiceID     int64
	InvoiceNumber string
	CustomerName  string
	PaidOn        time.Time
	Amount        money.Cents
	// Method is not rendered on the dashboard (the payments screen shows it, this list is
	// too narrow); it is kept because the row is built from a PaymentRow and a future
	// version of the list would want it without a second query.
	Method string
}

// UpcomingRecurring is one template that will raise an invoice on its own.
//
// Issued and Total are what will happen, not what happened: they are the same schedule
// arithmetic and the same line totals the scheduler and the generated invoice use, so
// the promise on the dashboard is the one the worker keeps.
type UpcomingRecurring struct {
	ID           int64
	Reference    string
	CustomerID   int64
	CustomerName string
	// NextIssue is when the scheduler will consider it next (the anchor day, clamped).
	NextIssue time.Time
	// Frequency is not rendered today; the date is the fact the list needs. Kept so the row
	// carries enough to say "monthly" without a second query if it is ever shown.
	Frequency string
	// Total is the next generated invoice's total, formatted by the caller's money
	// settings, or "—" when the template's own lines cannot be totalled.
	Total money.Cents
	// TotalOK is false when the lines cannot be totalled; the page says so rather than
	// printing $0.00 for a template the scheduler would refuse.
	TotalOK bool
	// Due reports that the next run is already owed (the worker has not caught up
	// yet). It is the one row the owner might need to do something about.
	Due bool
}

// DashboardUnpaid is the unpaid-invoice list, newest due date first.
//
// It is not a filter over every invoice: only issued, non-void rows with something
// still owed appear. Drafts are excluded because a draft is not a debt (it has no
// number and nobody was asked for it), and a voided invoice is excluded because it is
// not payable at all (internal/invoice/status.go puts Void first).
type DashboardUnpaid struct {
	Invoices []Invoice
	Total    Outstanding
	// Limit is what the query asked for, so the page can say "showing 8 of 23".
	Limit int
	// UnpaidTotal is how many invoices are unpaid in total, not just how many are
	// listed.
	UnpaidTotal int
}

// Dashboard is every figure the home screen renders, read in one call.
//
// It is one function rather than five because the five questions share a cost: the
// unpaid list is a scan of the invoice table anyway, and the two windows walk the same
// rows. A per-widget query would read the same data twice and let the widgets disagree
// about "now".
type Dashboard struct {
	// Now is the clock the derivations used. It is carried so a test can assert on the
	// page it renders without re-deriving it.
	Now time.Time
	// Money is the 30-day window: income, expenses and payments received.
	Money DashboardMoney
	// Unpaid is what is still owed, with the overdue portion broken out.
	Unpaid DashboardUnpaid
	// Recent are the latest payments in the window, newest first.
	Recent []RecentPayment
	// Upcoming are the active templates, soonest first, bounded.
	Upcoming []UpcomingRecurring
	// UnpaidLimit is how many unpaid invoices the page asks for.
	UnpaidLimit int

	// Each section's read error. They live here rather than being returned as one error
	// because a fault in one read must cost one section, not the page (F11a.6): an empty
	// list and an unreadable one look identical, and on this screen "nothing overdue" and
	// "we could not read your invoices" are opposite answers.
	MoneyErr    error
	UnpaidErr   error
	RecentErr   error
	UpcomingErr error
}

// dashboardUnpaidLimit bounds the unpaid list. Eight fits on a phone screen without
// scrolling past the figures that explain it; the heading links to the full list.
const dashboardUnpaidLimit = 8

// dashboardUpcomingLimit bounds the recurring list, for the same reason.
const dashboardUpcomingLimit = 5

// dashboardRecentLimit bounds the recent-payments list.
const dashboardRecentLimit = 5

// ReadDashboard assembles the home screen's figures.
//
// now is injected rather than read from the wall clock, because "overdue" and "the last
// 30 days" are both functions of it (F11a.7) and a test that cannot move the clock can
// only assert the easy half. **Every derived fact here uses it**, including overdue:
// ListInvoices derives its own Overdue from the wall clock, so an invoice's overdue state
// is recomputed from the stored dates with the injected clock below. The first version
// took `now` and used ListInvoices' answer, which made the parameter dead.
//
// **One failed read costs one section.** Each reader sets its own error and leaves its own
// figures empty; the rest of the page still renders. That is why this returns a
// Dashboard rather than (Dashboard, error): there is no single failure that should take
// the whole screen down, and returning a zero Dashboard alongside an error would tell the
// caller "nothing loaded" when three of four sections did.
//
// **Each table is read once** for the sections that share it. The unpaid list and the
// window's income are the same invoice scan; recent payments and payments received are the
// same payment scan. Reading them twice was correct but doubled the cost of every render
// for no benefit (found by the M15a review, P3-2).
func ReadDashboard(ctx context.Context, db *sql.DB, now time.Time, gstRegistered bool) Dashboard {
	window := LastDays(now, DashboardWindowDays)
	d := Dashboard{
		Now:         now,
		Money:       DashboardMoney{Window: window},
		UnpaidLimit: dashboardUnpaidLimit,
	}

	// The invoice scan feeds two sections. A failure in it is reported by both, which is
	// honest: both figures are missing for the same reason.
	invs, invErr := ListInvoices(ctx, db, ListInvoicesOptions{}, gstRegistered)
	if invErr != nil {
		invErr = fmt.Errorf("store: read invoices for the dashboard: %w", invErr)
	}
	d.Unpaid, d.UnpaidErr = outstandingFrom(invs, invErr, now)
	d.Money.Income, d.Money.IncomeCount = incomeFrom(invs, invErr, window)
	if invErr != nil {
		d.MoneyErr = invErr
	}

	var payErr error
	payments, payErr := ListPayments(ctx, db, ListPaymentsOptions{})
	if payErr != nil {
		payErr = fmt.Errorf("store: read payments for the dashboard: %w", payErr)
		d.RecentErr = payErr
	}
	if payErr == nil {
		d.Recent = recentFrom(payments, window)
		d.Money.Received, d.Money.ReceivedCount = receivedFrom(payments, window)
	}

	expenses, expErr := ListExpenses(ctx, db, ExpenseFilters{})
	if expErr != nil {
		// Expenses belong to the money panel, so a failure there is the money panel's
		// error and hides its figures rather than printing a zero cost.
		if d.MoneyErr == nil {
			d.MoneyErr = fmt.Errorf("store: read expenses for the dashboard: %w", expErr)
		}
	} else {
		expenseTotalsInto(&d.Money, expenses, window, gstRegistered)
	}

	d.Upcoming, d.UpcomingErr = upcomingFrom(ctx, db, now, gstRegistered)
	return d
}

// outstandingFrom builds the unpaid list and its totals from an invoice scan.
//
// The filter is the invoice's own derivation (Invoice.Outstanding), not a second rule:
// "unpaid" is "something still owed on an invoice that could be paid". The overdue flag is
// recomputed with the injected clock, because ListInvoices derived it from time.Now().
func outstandingFrom(invs []Invoice, readErr error, now time.Time) (DashboardUnpaid, error) {
	out := DashboardUnpaid{Limit: dashboardUnpaidLimit}
	if readErr != nil {
		return out, readErr
	}
	unpaid := make([]Invoice, 0, dashboardUnpaidLimit)
	for _, inv := range invs {
		outstanding := inv.Outstanding()
		if !outstanding.IsPositive() {
			continue
		}
		// Never payable, so never a debt: a draft has no number and a void was
		// cancelled (F4.5).
		if inv.IsDraft() || inv.IsVoid() {
			continue
		}
		// Re-derive both facts with the caller's clock, so the header's overdue totals and
		// the row's badge cannot disagree and neither depends on the wall clock.
		state := invoice.State{
			IsDraft: inv.IsDraft(), IsVoid: inv.IsVoid(),
			IssueDate: inv.IssueDate, DueDate: inv.DueDate,
			Total: inv.Totals.Total, AmountPaid: inv.AmountPaid,
		}
		inv.Status = state.Status(now)
		inv.Overdue = state.Overdue(now)
		inv.Overpaid = state.IsOverpaid()

		out.UnpaidTotal++
		out.Total.Total = out.Total.Total.Add(outstanding)
		if inv.Overdue {
			out.Total.OverdueCount++
			out.Total.OverdueTotal = out.Total.OverdueTotal.Add(outstanding)
		}
		unpaid = append(unpaid, inv)
	}
	out.Total.Count = out.UnpaidTotal

	// Soonest due first: the invoice most likely to need chasing is the one at the top.
	// ListInvoices orders newest issue date first, which is right for browsing and wrong
	// for chasing, so the order is set here rather than a second query.
	sortByDueDate(unpaid)

	if len(unpaid) > dashboardUnpaidLimit {
		unpaid = unpaid[:dashboardUnpaidLimit]
	}
	out.Invoices = unpaid
	return out, nil
}

// incomeFrom totals issued-invoice value ex GST by issue date within the window.
//
// The filter is the P&L's (F8.2): a draft was never a document anybody received, and a
// voided invoice is a withdrawal, so neither is income.
func incomeFrom(invs []Invoice, readErr error, window DashboardWindow) (money.Cents, int) {
	if readErr != nil {
		return 0, 0
	}
	var (
		total money.Cents
		count int
	)
	for _, inv := range invs {
		if inv.IsDraft() || inv.IsVoid() {
			continue
		}
		if !window.ContainsDate(inv.IssueDate) {
			continue
		}
		count++
		total = total.Add(inv.Totals.Subtotal)
	}
	return total, count
}

// sortByDueDate orders invoices by due date, then by issue date, then by id, so the
// list is stable between two requests over the same data.
func sortByDueDate(invs []Invoice) {
	// sort.SliceStable over the whole unpaid set, before it is cut to the page: sorting
	// the cut slice would show the right first row and the wrong rest. The comparison is
	// a named function so "stable between two requests" is asserted once.
	sort.SliceStable(invs, func(i, j int) bool { return dueBefore(invs[i], invs[j]) })
}

// dueBefore reports whether a should sort before b.
func dueBefore(a, b Invoice) bool {
	if !a.DueDate.Equal(b.DueDate) {
		return a.DueDate.Before(b.DueDate)
	}
	if !a.IssueDate.Equal(b.IssueDate) {
		return a.IssueDate.Before(b.IssueDate)
	}
	return a.ID < b.ID
}

// recentFrom is the window's newest payments, joined to the invoice and customer they
// belong to. ListPayments already excludes deleted rows and does the join, so this only
// ranges by date and cuts to the page.
func recentFrom(rows []PaymentRow, window DashboardWindow) []RecentPayment {
	out := make([]RecentPayment, 0, dashboardRecentLimit)
	for _, r := range rows {
		if !window.ContainsDate(r.PaidOn) {
			continue
		}
		out = append(out, RecentPayment{
			ID:            r.ID,
			InvoiceID:     r.InvoiceID,
			InvoiceNumber: r.InvoiceNumber,
			CustomerName:  r.CustomerName,
			PaidOn:        r.PaidOn,
			Amount:        r.Amount,
			Method:        r.Method.Label(),
		})
		if len(out) == dashboardRecentLimit {
			break
		}
	}
	return out
}

// receivedFrom sums the window's payments. It is not the same figure as income: income is
// what was invoiced, this is what arrived, and adding them would count one job twice
// (F8.2).
func receivedFrom(rows []PaymentRow, window DashboardWindow) (money.Cents, int) {
	var (
		total money.Cents
		count int
	)
	for _, r := range rows {
		if !window.ContainsDate(r.PaidOn) {
			continue
		}
		count++
		total = total.Add(r.Amount)
	}
	return total, count
}

// expenseTotalsInto adds the window's spending to the money panel.
//
// ListExpenses' FY filter cannot express "the last 30 days" (it takes a financial-year
// label), so the list is read unfiltered and ranged here.
func expenseTotalsInto(m *DashboardMoney, expenses []Expense, window DashboardWindow, gstRegistered bool) {
	for _, e := range expenses {
		if !window.ContainsDate(e.SpentOn) {
			continue
		}
		m.ExpenseCount++
		m.Expenses = m.Expenses.Add(e.Amount)
		m.ExpensesGST = m.ExpensesGST.Add(e.GST)
	}
	// The GST is only claimable back by a registered business (F8.4, and see
	// addExpenseSpend's comment): for an unregistered one the GST in a purchase is part of
	// its cost, so taking it out would raise the difference by money that cannot be
	// recovered.
	if gstRegistered {
		m.ExpensesExGST = m.Expenses.Sub(m.ExpensesGST)
	} else {
		m.ExpensesExGST = m.Expenses
	}
}

// upcomingFrom is the active templates' next run, soonest first.
// The next issue date is the same schedule arithmetic the recurring screen and the
// worker use, from the stored cursor, so three screens cannot predict three dates. The
// total is the template's own line arithmetic — the figure the generated invoice will
// carry (F11.2).
func upcomingFrom(ctx context.Context, db *sql.DB, now time.Time, gstRegistered bool) ([]UpcomingRecurring, error) {
	templates, err := ListRecurringTemplates(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("store: read recurring templates for the dashboard: %w", err)
	}
	out := make([]UpcomingRecurring, 0, dashboardUpcomingLimit)
	for _, t := range templates {
		if !t.Active {
			continue
		}
		schedule := t.Schedule()
		// A template whose end date has passed will never run again, so it is not
		// upcoming however much the owner might wish it were.
		if schedule.Ended(t.NextIssueDate) {
			continue
		}
		row := UpcomingRecurring{
			ID:           t.ID,
			Reference:    t.Reference,
			CustomerID:   t.CustomerID,
			CustomerName: t.CustomerName,
			NextIssue:    schedule.IssueDateFor(t.NextIssueDate),
			Frequency:    string(t.Frequency),
			Due:          schedule.Due(t.NextIssueDate, now),
		}
		row.Total, row.TotalOK = templateTotals(t, gstRegistered)
		out = append(out, row)
	}
	// Soonest first; ListRecurringTemplates already orders by cursor within the active
	// group, and the issue date is a clamp of the cursor, so the order survives.
	if len(out) > dashboardUpcomingLimit {
		out = out[:dashboardUpcomingLimit]
	}
	return out, nil
}

// templateTotals is what the template's own lines come to, using the same arithmetic
// the generated invoice will use (F11.2). ok is false when they cannot be totalled: a
// template the scheduler would refuse must not be shown as "$0.00".
func templateTotals(t RecurringTemplate, gstRegistered bool) (money.Cents, bool) {
	arith := make([]invoice.Line, 0, len(t.Lines))
	for _, l := range t.Lines {
		arith = append(arith, invoice.Line{
			Description: l.Description, Quantity: l.Quantity,
			UnitPrice: l.UnitPrice, Treatment: l.Treatment,
		})
	}
	totals, err := invoice.ComputeTotals(arith, gstRegistered)
	if err != nil {
		return 0, false
	}
	return totals.Total, true
}

// CustomerSuggestion is one row of the dashboard's customer search.
type CustomerSuggestion struct {
	ID    int64
	Name  string
	Email string
	Phone string
	// Unpaid is what this customer owes, so the search answers the question the owner
	// typed a name to ask ("does Acme still owe me for the last one?").
	Unpaid money.Cents
}

// SearchCustomersForDashboard runs the home screen's customer search.
//
// It wraps ListCustomers rather than writing its own LIKE: the bound on the search
// length and the escaping of % and _ are the same rules, and a second copy of them is a
// second place to forget one (the M13 review's F1 was exactly that).
func SearchCustomersForDashboard(ctx context.Context, db *sql.DB, search string, limit int, gstRegistered bool) ([]CustomerSuggestion, error) {
	if limit <= 0 {
		limit = 5
	}
	customers, err := ListCustomers(ctx, db, ListCustomersOptions{Search: search, Limit: limit})
	if err != nil {
		return nil, err
	}
	if len(customers) == 0 {
		return nil, nil
	}
	// Unpaid per customer, in one pass over the unpaid invoices, so a suggestion can say
	// what is owed without a query per row.
	unpaid, err := ListInvoices(ctx, db, ListInvoicesOptions{}, gstRegistered)
	if err != nil {
		return nil, fmt.Errorf("store: read invoices for the customer search: %w", err)
	}
	byCustomer := map[int64]money.Cents{}
	for _, inv := range unpaid {
		if inv.IsDraft() || inv.IsVoid() {
			continue
		}
		if o := inv.Outstanding(); o.IsPositive() {
			byCustomer[inv.CustomerID] = byCustomer[inv.CustomerID].Add(o)
		}
	}
	out := make([]CustomerSuggestion, 0, len(customers))
	for _, c := range customers {
		out = append(out, CustomerSuggestion{
			ID:     c.ID,
			Name:   c.Name,
			Email:  c.EmailDisplay,
			Phone:  c.Phone,
			Unpaid: byCustomer[c.ID],
		})
	}
	return out, nil
}
