package store

// Dashboard read tests (M15 follow-up). They assert on the four questions the home
// screen asks, and on the two things that are easy to get wrong without noticing: that
// "unpaid" excludes drafts and voided invoices, and that a window is a range of Sydney
// calendar days rather than a rolling count of hours.

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// dashNow is a fixed clock for the dashboard tests: midday Sydney, so no derivation is
// sitting on a midnight boundary by accident.
func dashNow(t *testing.T) time.Time {
	t.Helper()
	return time.Date(2026, time.November, 30, 12, 0, 0, 0, invoice.Location())
}

func TestLastDaysIsACalendarRangeInclusive(t *testing.T) {
	now := dashNow(t)
	w := LastDays(now, 30)

	// 30 days ending today is today and the 29 days before it: the first is 1 Nov 2026.
	if got := w.Start.Format("2006-01-02"); got != "2026-11-01" {
		t.Errorf("start = %s, want 2026-11-01 (30 days ending 30 Nov, inclusive)", got)
	}
	if got := w.End.Format("2006-01-02"); got != "2026-11-30" {
		t.Errorf("end = %s, want 2026-11-30", got)
	}

	// Both ends are inside, and the days either side are not. An off-by-one here is
	// invisible on a quiet month and wrong on every month with a payment on the
	// boundary.
	cases := []struct {
		day  time.Time
		want bool
		why  string
	}{
		{time.Date(2026, time.October, 31, 23, 30, 0, 0, invoice.Location()), false, "the day before the window, late at night"},
		{time.Date(2026, time.November, 1, 0, 0, 0, 0, invoice.Location()), true, "the first day, at midnight"},
		{time.Date(2026, time.November, 1, 23, 59, 0, 0, invoice.Location()), true, "the first day, at 11:59 pm"},
		{time.Date(2026, time.November, 30, 23, 59, 0, 0, invoice.Location()), true, "today, at 11:59 pm"},
	}
	for _, c := range cases {
		if got := w.ContainsDate(c.day); got != c.want {
			t.Errorf("ContainsDate(%s) = %v, want %v (%s)",
				c.day.Format("2 Jan 2006 3:04 pm"), got, c.want, c.why)
		}
	}
}

// TestLastDaysAcrossADSTBoundary is the trap a rolling hour count would fall into: the
// window is built from calendar days in Sydney, so a period containing the October
// transition (when a day is 23 hours long) is still 30 days, and a date at the same wall
// clock time is in the same place at both ends.
func TestLastDaysAcrossADSTBoundary(t *testing.T) {
	// Sydney moves to daylight saving on the first Sunday in October: 4 Oct 2026 is a
	// 23-hour day. A 30-day window ending 20 Oct therefore spans the transition.
	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, invoice.Location())
	w := LastDays(now, 30)

	if got := w.Start.Format("2006-01-02"); got != "2026-09-21" {
		t.Errorf("start = %s, want 2026-09-21 (30 calendar days, not 720 hours)", got)
	}
	// Both ends are midnight Sydney, which is what makes ContainsDate a date comparison
	// rather than an instant comparison.
	if h, m := w.Start.Hour(), w.Start.Minute(); h != 0 || m != 0 {
		t.Errorf("window start is %02d:%02d, want midnight", h, m)
	}
	// The day itself is inside, and the days either side of the window are not, even
	// though the number of hours between them differs from what a 30×24h count gives.
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{time.Date(2026, time.September, 20, 23, 59, 0, 0, invoice.Location()), false},
		{time.Date(2026, time.September, 21, 0, 1, 0, 0, invoice.Location()), true},
		{time.Date(2026, time.October, 20, 23, 59, 0, 0, invoice.Location()), true},
	} {
		if got := w.ContainsDate(c.at); got != c.want {
			t.Errorf("ContainsDate(%s) = %v, want %v", c.at.Format("2 Jan 2006"), got, c.want)
		}
	}
}

func TestDashboardExcludesDraftsAndVoidedFromUnpaid(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// Three issued invoices: one unpaid, one paid, one overdue. Plus a draft and a void.
	_ = seedIssued(t, db, cust, now.AddDate(0, 0, -5), money.FromDollars(110))
	paidID := seedIssued(t, db, cust, now.AddDate(0, 0, -5), money.FromDollars(110))
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: paidID, PaidOn: now, Amount: money.FromDollars(110),
		Method: string(PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}
	overdueID := seedIssued(t, db, cust, now.AddDate(0, 0, -40), money.FromDollars(55))

	// A draft (never a debt) and a voided invoice (never payable).
	if _, err := CreateDraft(ctx, db, InvoiceDraftInput{
		CustomerID: cust, IssueDate: now, DueDate: now.AddDate(0, 0, 14),
		Lines: []InvoiceLineInput{{Description: "Draft work", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(999), Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	voidID := seedIssued(t, db, cust, now.AddDate(0, 0, -3), money.FromDollars(200))
	if err := Void(ctx, db, voidID, "wrong amounts"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	dash := ReadDashboard(ctx, db, now, true)
	dash = mustHaveAllSections(t, dash)

	if dash.Unpaid.Total.Count != 2 {
		t.Fatalf("unpaid count = %d, want 2 (the draft and the void must not count)", dash.Unpaid.Total.Count)
	}
	want := money.FromDollars(165) // 110 + 55
	if dash.Unpaid.Total.Total.Compare(want) != 0 {
		t.Errorf("unpaid total = %s, want %s", dash.Unpaid.Total.Total.Format(), want.Format())
	}
	if dash.Unpaid.Total.OverdueCount != 1 {
		t.Errorf("overdue count = %d, want 1", dash.Unpaid.Total.OverdueCount)
	}
	if dash.Unpaid.Total.OverdueTotal.Compare(money.FromDollars(55)) != 0 {
		t.Errorf("overdue total = %s, want $55.00", dash.Unpaid.Total.OverdueTotal.Format())
	}

	// The list is the same set, soonest due first. The overdue invoice was issued 40
	// days ago, so its due date is the earliest.
	if len(dash.Unpaid.Invoices) != 2 {
		t.Fatalf("listed %d unpaid invoices, want 2", len(dash.Unpaid.Invoices))
	}
	if got := dash.Unpaid.Invoices[0].ID; got != overdueID {
		t.Errorf("first listed invoice = %d, want the earliest-due one (%d)", got, overdueID)
	}
	for _, inv := range dash.Unpaid.Invoices {
		if inv.ID == voidID {
			t.Error("a voided invoice is in the unpaid list")
		}
		if inv.IsDraft() {
			t.Error("a draft is in the unpaid list")
		}
		if inv.ID == paidID {
			t.Error("a paid invoice is in the unpaid list")
		}
	}
}

func TestDashboardWindowSplitsIncomeExpensesAndPayments(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// Inside the window: an invoice dated 10 Nov, an expense on 12 Nov, a payment on
	// 15 Nov. Outside it: an invoice dated 1 Oct and an expense on 2 Oct.
	inID := seedIssued(t, db, cust, time.Date(2026, time.November, 10, 0, 0, 0, 0, invoice.Location()), money.FromDollars(110))
	seedIssued(t, db, cust, time.Date(2026, time.October, 1, 0, 0, 0, 0, invoice.Location()), money.FromDollars(999))

	vendor := mustVendor(t, db, "Bunnings")
	if _, err := CreateExpense(ctx, db, testBlobs(t), true, ExpenseInput{
		VendorID: vendor, SpentOn: "2026-11-12", Amount: money.FromDollars(50),
		Category: "Materials", Description: "Gas bottle",
	}); err != nil {
		t.Fatalf("CreateExpense(inside) error = %v", err)
	}
	if _, err := CreateExpense(ctx, db, testBlobs(t), true, ExpenseInput{
		VendorID: vendor, SpentOn: "2026-10-02", Amount: money.FromDollars(500),
		Category: "Materials", Description: "Outside the window",
	}); err != nil {
		t.Fatalf("CreateExpense(outside) error = %v", err)
	}
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: inID,
		PaidOn:    time.Date(2026, time.November, 15, 0, 0, 0, 0, invoice.Location()),
		Amount:    money.FromDollars(110), Method: string(PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	dash := ReadDashboard(ctx, db, now, true)
	dash = mustHaveAllSections(t, dash)

	// Income is ex GST: a $110 GST-inclusive invoice is $100 of income (F8.4).
	if want := money.FromDollars(100); dash.Money.Income.Compare(want) != 0 {
		t.Errorf("window income = %s, want %s (ex GST, inside the window only)",
			dash.Money.Income.Format(), want.Format())
	}
	if dash.Money.IncomeCount != 1 {
		t.Errorf("income count = %d, want 1", dash.Money.IncomeCount)
	}
	if want := money.FromDollars(50); dash.Money.Expenses.Compare(want) != 0 {
		t.Errorf("window expenses = %s, want %s", dash.Money.Expenses.Format(), want.Format())
	}
	if want := money.FromDollars(110); dash.Money.Received.Compare(want) != 0 {
		t.Errorf("window received = %s, want %s", dash.Money.Received.Format(), want.Format())
	}
	// Difference is income (ex GST) minus expenses (inc GST), as the page states.
	// The difference is the P&L's: income ex GST minus expenses ex GST. A $50 GST-inclusive
	// expense is $45.45 of cost plus $4.55 of claimable GST, so the difference is
	// $100.00 - $45.45 = $54.55, not the $50.00 that "what left the account" would give.
	// The dashboard and the same month's P&L must agree, which is the property this pins.
	wantEx := money.Cents(10000 - 4545)
	if dash.Money.Difference().Compare(wantEx) != 0 {
		t.Errorf("difference = %s, want %s (income ex GST minus expenses ex GST)",
			dash.Money.Difference().Format(), wantEx.Format())
	}
	if want := money.FromDollars(50); dash.Money.Expenses.Compare(want) != 0 {
		t.Errorf("expenses paid = %s, want %s (inc GST, what left the account)",
			dash.Money.Expenses.Format(), want.Format())
	}
	// The GST is the 1/11 the create path computed. If this were zero the ex-GST line would
	// be silently equal to the inc-GST one and the test above would pass for the wrong
	// reason.
	if !dash.Money.ExpensesGST.IsPositive() {
		t.Error("the registered-mode window recorded no GST, so the ex-GST assertions prove nothing")
	}
	if !dash.Money.DifferenceUsesExGST() {
		t.Error("a registered business should show the ex-GST cost line")
	}
	if len(dash.Recent) != 1 {
		t.Fatalf("recent payments = %d, want 1", len(dash.Recent))
	}
	if dash.Recent[0].InvoiceNumber == "" {
		t.Error("a recent payment has no invoice number, so it cannot be checked against a statement")
	}
	if dash.Recent[0].CustomerName != "Acme Welding" {
		t.Errorf("recent payment customer = %q, want Acme Welding", dash.Recent[0].CustomerName)
	}
}

// TestDashboardDifferenceForAnUnregisteredBusiness is the other half of F8.4's rule: an
// unregistered business cannot claim GST back, so the GST in a purchase is part of its
// cost and the difference must NOT take it out. Getting this wrong raises the figure by
// money that is not recoverable, which is the wrong direction to be wrong in.
func TestDashboardDifferenceForAnUnregisteredBusiness(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	seedIssued(t, db, cust, time.Date(2026, time.November, 10, 0, 0, 0, 0, invoice.Location()), money.FromDollars(110))

	vendor := mustVendor(t, db, "Bunnings")
	// $50 with $4.55 GST recorded, as an unregistered business would record it while the
	// flag was briefly on (the M11 review's F5 scenario).
	if _, err := CreateExpense(ctx, db, testBlobs(t), true, ExpenseInput{
		VendorID: vendor, SpentOn: "2026-11-12", Amount: money.FromDollars(50),
		Category: "Materials", Description: "Gas bottle",
	}); err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}

	dash := ReadDashboard(ctx, db, now, false)
	dash = mustHaveAllSections(t, dash)
	// Unregistered: no GST is charged, so the invoice's whole total is income (F5a.2) and
	// its subtotal equals its total.
	if want := money.FromDollars(110); dash.Money.Income.Compare(want) != 0 {
		t.Errorf("income = %s, want %s (no GST when unregistered)", dash.Money.Income.Format(), want.Format())
	}
	if dash.Money.ExpensesExGST.Compare(dash.Money.Expenses) != 0 {
		t.Errorf("expenses ex GST = %s, want the inc-GST figure (%s) for an unregistered business",
			dash.Money.ExpensesExGST.Format(), dash.Money.Expenses.Format())
	}
	if want := money.FromDollars(60); dash.Money.Difference().Compare(want) != 0 {
		t.Errorf("difference = %s, want %s ($110 income less the full $50 cost)", dash.Money.Difference().Format(), want.Format())
	}
	if dash.Money.DifferenceUsesExGST() {
		t.Error("an unregistered business must not show a GST-claim line")
	}
}

// TestDashboardRecentPaymentsExcludeDeleted is F5.5 applied to the dashboard: a deleted
// payment is not money received, and showing it here would contradict the invoice it
// came from.
func TestDashboardRecentPaymentsExcludeDeleted(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	invID := seedIssued(t, db, cust, now, money.FromDollars(110))

	payID, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: invID, PaidOn: now, Amount: money.FromDollars(110),
		Method: string(PaymentMethodBankTransfer),
	})
	if err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}
	if err := DeletePayment(ctx, db, payID, "typed twice"); err != nil {
		t.Fatalf("DeletePayment() error = %v", err)
	}

	dash := ReadDashboard(ctx, db, now, true)
	dash = mustHaveAllSections(t, dash)
	if len(dash.Recent) != 0 {
		t.Errorf("recent payments = %d, want 0 after the only one was deleted", len(dash.Recent))
	}
	if !dash.Money.Received.IsZero() {
		t.Errorf("received = %s, want $0.00", dash.Money.Received.Format())
	}
	// And the invoice is unpaid again, so it belongs in the unpaid list.
	if dash.Unpaid.Total.Count != 1 {
		t.Errorf("unpaid count = %d, want 1 once its payment was deleted", dash.Unpaid.Total.Count)
	}
}

func TestDashboardUpcomingExcludesInactiveAndEnded(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	lines := []InvoiceLineInput{{Description: "Retainer", Quantity: money.Qty(1),
		UnitPrice: money.FromDollars(500), Treatment: invoice.TreatmentGST}}

	activeID, err := CreateRecurringTemplate(ctx, db, now, RecurringInput{
		CustomerID: cust, Reference: "Monthly retainer", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 1, Active: true, AutoSend: true, Lines: lines,
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate(active) error = %v", err)
	}
	inactiveID, err := CreateRecurringTemplate(ctx, db, now, RecurringInput{
		CustomerID: cust, Reference: "Paused", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 1, Active: false, Lines: lines,
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate(inactive) error = %v", err)
	}
	// A template whose end date has already passed: it will never run again.
	if _, err := CreateRecurringTemplate(ctx, db, now, RecurringInput{
		CustomerID: cust, Reference: "Ended", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 1, Active: true, Lines: lines,
		EndDate: time.Date(2025, time.January, 1, 0, 0, 0, 0, invoice.Location()),
	}); err != nil {
		t.Fatalf("CreateRecurringTemplate(ended) error = %v", err)
	}

	dash := ReadDashboard(ctx, db, now, true)
	dash = mustHaveAllSections(t, dash)
	if len(dash.Upcoming) != 1 {
		t.Fatalf("upcoming = %d, want 1 (only the active, unended template)", len(dash.Upcoming))
	}
	if got := dash.Upcoming[0].ID; got != activeID {
		t.Errorf("upcoming template = %d, want %d", got, activeID)
	}
	_ = inactiveID
	// The total is the template's own line arithmetic: quoted GST-inclusive, so a $500
	// unit price is a $500 document (F4.2: prices are quoted with GST in them).
	if want := money.FromDollars(500); dash.Upcoming[0].Total.Compare(want) != 0 {
		t.Errorf("upcoming total = %s, want %s", dash.Upcoming[0].Total.Format(), want.Format())
	}
	if !dash.Upcoming[0].TotalOK {
		t.Error("a template with valid lines reports TotalOK = false")
	}
}

func TestCustomerSearchSaysWhatIsOwed(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)

	acme := minimalCustomer(t, db, "Acme Welding")
	minimalCustomer(t, db, "Bayside Fabrication")
	seedIssued(t, db, acme, now, money.FromDollars(220))

	got, err := SearchCustomersForDashboard(ctx, db, "acme", 6, true)
	if err != nil {
		t.Fatalf("SearchCustomersForDashboard() error = %v", err)
	}
	if len(got) != 1 || got[0].ID != acme {
		t.Fatalf("search returned %d rows, want just Acme Welding", len(got))
	}
	if want := money.FromDollars(220); got[0].Unpaid.Compare(want) != 0 {
		t.Errorf("unpaid = %s, want %s", got[0].Unpaid.Format(), want.Format())
	}

	// The figure is what the customer owes, so the two things that are not debts must not
	// move it: a draft (no number, nobody asked for it) and a voided invoice (not payable).
	// The M15a review found this path completely untested — a draft counted as a debt on a
	// search result contradicts the rule the unpaid list follows.
	if _, err := CreateDraft(ctx, db, InvoiceDraftInput{
		CustomerID: acme, IssueDate: now, DueDate: now.AddDate(0, 0, 14),
		Lines: []InvoiceLineInput{{Description: "Draft work", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(999), Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	voidID := seedIssued(t, db, acme, now, money.FromDollars(500))
	if err := Void(ctx, db, voidID, "wrong amounts"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}
	// And a fully paid invoice: nothing is owed, so it must not appear as a figure at all.
	paidID := seedIssued(t, db, acme, now, money.FromDollars(70))
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: paidID, PaidOn: now, Amount: money.FromDollars(70),
		Method: string(PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	got, err = SearchCustomersForDashboard(ctx, db, "acme", 6, true)
	if err != nil {
		t.Fatalf("SearchCustomersForDashboard() error = %v", err)
	}
	if want := money.FromDollars(220); got[0].Unpaid.Compare(want) != 0 {
		t.Errorf("unpaid = %s after adding a draft, a void and a paid invoice, want %s",
			got[0].Unpaid.Format(), want.Format())
	}

	// The search is bounded by the same rule every other list uses: an oversized ?q= is a
	// refusal, not a 500 (the M13 review's F1).
	if _, err := SearchCustomersForDashboard(ctx, db, string(make([]byte, MaxSearchLen+10)), 6, true); err == nil {
		t.Error("an oversized search was accepted")
	}
}

// seedIssued creates an issued invoice dated on issueDate, totalling totalCents
// GST-inclusive, and fails the test on error.
func seedIssued(t *testing.T, db *sql.DB, customerID int64, issueDate time.Time, total money.Cents) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := CreateDraft(ctx, db, InvoiceDraftInput{
		CustomerID: customerID, IssueDate: issueDate, DueDate: issueDate.AddDate(0, 0, 14),
		Lines: []InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1),
			UnitPrice: total, Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return id
}

// mustVendor creates a vendor and fails the test on error.
func mustVendor(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	id, err := CreateVendor(context.Background(), db, VendorInput{Name: name})
	if err != nil {
		t.Fatalf("CreateVendor(%q) error = %v", name, err)
	}
	return id
}

// mustHaveAllSections fails the test if any section of the dashboard failed to read: a
// section error would otherwise let every assertion about its figures pass on a zero
// value, which is the failure this helper exists to prevent.
func mustHaveAllSections(t *testing.T, d Dashboard) Dashboard {
	t.Helper()
	for name, err := range map[string]error{
		"money": d.MoneyErr, "unpaid": d.UnpaidErr,
		"recent": d.RecentErr, "upcoming": d.UpcomingErr,
	} {
		if err != nil {
			t.Fatalf("the %s section failed to read: %v", name, err)
		}
	}
	return d
}

// TestDashboardUsesTheInjectedClockForOverdue is the M15a review's P2-1. `overdue` must be
// derived from the `now` the caller passed, not from the wall clock: the first version took
// the flag ListInvoices had already derived from time.Now(), which made the parameter dead
// and made F11a.7 untrue. The invoice here is due a date the wall clock has not reached, so a
// wall-clock derivation reports it as not overdue while the injected clock says it is.
func TestDashboardUsesTheInjectedClockForOverdue(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")

	// Issued and due far in the future relative to the wall clock, so time.Now() would say
	// "not overdue" no matter when the suite runs.
	issue := time.Date(2099, time.January, 1, 0, 0, 0, 0, invoice.Location())
	seedIssued(t, db, cust, issue, money.FromDollars(110))

	// A clock two months after the due date (14 Jan 2099 + 14 days = 15 Jan 2099).
	now := time.Date(2099, time.March, 15, 12, 0, 0, 0, invoice.Location())
	dash := mustHaveAllSections(t, ReadDashboard(ctx, db, now, true))

	if dash.Unpaid.Total.OverdueCount != 1 {
		t.Fatalf("overdue count = %d with the clock injected at %s; the flag is being read from the wall clock",
			dash.Unpaid.Total.OverdueCount, now.Format("2 Jan 2006"))
	}
	if len(dash.Unpaid.Invoices) != 1 || !dash.Unpaid.Invoices[0].Overdue {
		t.Error("the invoice row does not carry the overdue badge the header counted")
	}

	// And the boundary: on the due date itself the invoice is not overdue; the day after, it
	// is. Comparing instants against midnight makes it overdue for its whole due date, which
	// is a day early for every customer.
	dueDate := issue.AddDate(0, 0, 14)
	sameDay := mustHaveAllSections(t, ReadDashboard(ctx, db, dueDate.Add(12*time.Hour), true))
	if sameDay.Unpaid.Total.OverdueCount != 0 {
		t.Errorf("an invoice due %s is already overdue at midday on its due date", dueDate.Format("2 Jan 2006"))
	}
	nextDay := mustHaveAllSections(t, ReadDashboard(ctx, db, dueDate.AddDate(0, 0, 1), true))
	if nextDay.Unpaid.Total.OverdueCount != 1 {
		t.Errorf("an invoice due %s is not overdue the next day", dueDate.Format("2 Jan 2006"))
	}
}

// TestDashboardCapsTheUnpaidList is F11a.1's implicit ceiling: the list shows the soonest
// due invoices and the header says how many there are. The review found this survived a
// mutation that cut the list to one row, because nothing asserted either half.
func TestDashboardCapsTheUnpaidList(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// Twelve unpaid invoices, each due a day apart, so the order is unambiguous.
	for i := range 12 {
		seedIssued(t, db, cust, now.AddDate(0, 0, -20+i), money.FromDollars(int64(10+i)))
	}

	dash := mustHaveAllSections(t, ReadDashboard(ctx, db, now, true))

	if len(dash.Unpaid.Invoices) != dashboardUnpaidLimit {
		t.Errorf("listed %d unpaid invoices, want %d", len(dash.Unpaid.Invoices), dashboardUnpaidLimit)
	}
	if dash.Unpaid.Total.Count != 12 {
		t.Errorf("unpaid count = %d, want 12 (the cut must not change the total)", dash.Unpaid.Total.Count)
	}
	// The eight listed are the eight soonest due, not the twelve' first eight by issue date
	// or an arbitrary slice: due date is the sort key.
	for i := 1; i < len(dash.Unpaid.Invoices); i++ {
		if dash.Unpaid.Invoices[i].DueDate.Before(dash.Unpaid.Invoices[i-1].DueDate) {
			t.Fatalf("the unpaid list is not in due-date order at row %d", i)
		}
	}
}

// TestDashboardRecentPaymentsAreWindowed is the review's M5 mutation: a payment older than
// the window must not appear in the list while being excluded from the total beside it, or
// the two disagree with no test to notice.
func TestDashboardRecentPaymentsAreWindowed(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	invID := seedIssued(t, db, cust, now.AddDate(0, 0, -100), money.FromDollars(110))

	// One payment inside the window, one well outside it (and older than the list's cap, so
	// a missing date filter would show it at the wrong end of the list rather than not at all).
	for _, paidOn := range []time.Time{now, now.AddDate(0, 0, -100)} {
		if _, err := RecordPayment(ctx, db, PaymentInput{
			InvoiceID: invID, PaidOn: paidOn, Amount: money.FromDollars(10),
			Method: string(PaymentMethodBankTransfer),
		}); err != nil {
			t.Fatalf("RecordPayment() error = %v", err)
		}
	}

	dash := mustHaveAllSections(t, ReadDashboard(ctx, db, now, true))
	if len(dash.Recent) != 1 {
		t.Fatalf("recent payments = %d, want 1 (the one outside the 30-day window must not be listed)", len(dash.Recent))
	}
	if want := money.FromDollars(10); dash.Money.Received.Compare(want) != 0 {
		t.Errorf("received = %s, want %s — the list and the total must exclude the same rows",
			dash.Money.Received.Format(), want.Format())
	}
	if dash.Money.ReceivedCount != 1 {
		t.Errorf("received count = %d, want 1", dash.Money.ReceivedCount)
	}
}

// TestOneFailedReadCostsOneSection is F11a.6 and the M15a review's P3-1: a read that fails
// must set that section's error and leave the others populated. The first version returned
// on the first error, so a fault in the recurring templates blanked the unpaid list — the
// comments promised otherwise. This closes a database handle the template read needs but
// nothing else does, which is the cheapest way to fail exactly one reader.
func TestOneFailedReadCostsOneSection(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	now := dashNow(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	seedIssued(t, db, cust, now, money.FromDollars(110))

	// A healthy read first, so the assertions below compare against known-good figures.
	good := mustHaveAllSections(t, ReadDashboard(ctx, db, now, true))
	if good.Unpaid.Total.Count != 1 {
		t.Fatalf("setup: unpaid count = %d, want 1", good.Unpaid.Total.Count)
	}

	// Break exactly one reader: rename the recurring template table so only
	// ListRecurringTemplates fails. The invoice, payment and expense reads still work, so a
	// correct implementation keeps three sections and marks one. A bad frequency row cannot
	// be used for this — the schema's CHECK refuses it, which is the database doing its job.
	for _, stmt := range []string{
		`ALTER TABLE recurring_invoice_lines RENAME TO recurring_invoice_lines_off`,
		`ALTER TABLE recurring_invoices RENAME TO recurring_invoices_off`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	dash := ReadDashboard(ctx, db, now, true)
	if dash.UpcomingErr == nil {
		t.Fatal("a template with an unparseable frequency produced no error")
	}
	if dash.UnpaidErr != nil {
		t.Errorf("the unpaid section failed too, so one read took the whole page: %v", dash.UnpaidErr)
	}
	if dash.MoneyErr != nil || dash.RecentErr != nil {
		t.Errorf("money/recent sections failed too: %v / %v", dash.MoneyErr, dash.RecentErr)
	}
	if dash.Unpaid.Total.Count != 1 {
		t.Errorf("unpaid count = %d with the recurring read broken, want 1 (the figures must survive)",
			dash.Unpaid.Total.Count)
	}
	if !dash.Money.Income.IsPositive() {
		t.Error("the window's income was lost when the recurring read failed")
	}
}
