package store

// Report tests (M11, F8). A P&L is the screen an accountant reads, so the tests here
// are about the three ways it lies: the wrong year, income that was never earned (a
// draft, or a voided invoice), and GST counted as profit.

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// issueOn creates and issues a one-line invoice dated on a calendar day, returning
// its id. The issue date is the day the document shows, which is what the FY filter
// reads — issued_at is whenever the test ran.
func issueOn(t *testing.T, db *sql.DB, customerID int64, issueDate time.Time, lines ...InvoiceLineInput) int64 {
	t.Helper()
	if len(lines) == 0 {
		lines = []InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(110), Treatment: invoice.TreatmentGST,
		}}
	}
	id, err := CreateDraft(context.Background(), db, InvoiceDraftInput{
		CustomerID: customerID,
		IssueDate:  issueDate,
		DueDate:    issueDate.AddDate(0, 0, 14),
		Lines:      lines,
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := Issue(context.Background(), db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return id
}

// mustP&L is the report for one year, failing the test on error.
func mustPL(t *testing.T, db *sql.DB, fy string, now time.Time, gstRegistered bool) ProfitAndLoss {
	t.Helper()
	p, err := BuildProfitAndLoss(context.Background(), db, fy, now, gstRegistered)
	if err != nil {
		t.Fatalf("BuildProfitAndLoss(%q) error = %v", fy, err)
	}
	return p
}

// TestReportFYBoundaryIsExact is F8.1's boundary: an invoice issued 30 June 2026
// belongs to FY2025-26 and one issued 1 July 2026 to FY2026-27. Both are midnight
// Sydney dates, so the test fails if the filter ever compares instants in UTC or
// widens the range by a day.
func TestReportFYBoundaryIsExact(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	issueOn(t, db, cust, sydDate(t, 2026, time.June, 30))
	issueOn(t, db, cust, sydDate(t, 2026, time.July, 1))
	now := time.Date(2026, time.December, 1, 12, 0, 0, 0, invoice.Location())

	old := mustPL(t, db, "2025-26", now, true)
	if old.Income.Count != 1 || old.Income.Total != money.FromDollars(110) {
		t.Errorf("FY2025-26 income = %d invoices %s, want 1 invoice $110.00",
			old.Income.Count, old.Income.Total.Format())
	}
	if old.Label != "FY2025-26" {
		t.Errorf("label = %q, want FY2025-26", old.Label)
	}

	next := mustPL(t, db, "2026-27", now, true)
	if next.Income.Count != 1 || next.Income.Total != money.FromDollars(110) {
		t.Errorf("FY2026-27 income = %d invoices %s, want 1 invoice $110.00",
			next.Income.Count, next.Income.Total.Format())
	}
}

// TestReportExcludesDraftsAndVoidedInvoices is F8.2's excluded half. A draft was
// never a document anybody received, and a voided invoice is a withdrawal — counting
// either as revenue is the defect this test exists for. A voided row keeps its number
// (F4.8), so a query filtering on `number IS NOT NULL` alone would count it.
func TestReportExcludesDraftsAndVoidedInvoices(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	day := sydDate(t, 2026, time.August, 10)
	now := time.Date(2026, time.September, 1, 9, 0, 0, 0, invoice.Location())

	issueOn(t, db, cust, day)

	// A draft in the same year, with real lines and a real total.
	if _, err := CreateDraft(context.Background(), db, InvoiceDraftInput{
		CustomerID: cust, IssueDate: day, DueDate: day.AddDate(0, 0, 14),
		Lines: []InvoiceLineInput{{
			Description: "Draft work", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(999), Treatment: invoice.TreatmentGST,
		}},
	}); err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}

	// A voided invoice in the same year.
	voided := issueOn(t, db, cust, day)
	if err := Void(context.Background(), db, voided, "Raised in error"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	p := mustPL(t, db, "2026-27", now, true)
	if p.Income.Count != 1 {
		t.Errorf("income count = %d, want 1 (the draft and the voided invoice are not income)", p.Income.Count)
	}
	if want := money.FromDollars(110); p.Income.Total != want {
		t.Errorf("income total = %s, want %s", p.Income.Total.Format(), want.Format())
	}
}

// TestReportArithmeticHolds is F8.4 and the acceptance criterion "sum(category
// totals) == total expenses and income − expenses == net": every figure the page
// prints has to add up, over a seeded set with several categories, a vendor-less
// expense and a GST-free expense.
func TestReportArithmeticHolds(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	blobs := testBlobs(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	day := sydDate(t, 2026, time.September, 3)
	now := time.Date(2026, time.September, 30, 9, 0, 0, 0, invoice.Location())

	// Two invoices, one with two lines.
	issueOn(t, db, cust, day)
	issueOn(t, db, cust, day, InvoiceLineInput{
		Description: "Welding", Quantity: money.Qty(1), UnitPrice: money.FromDollars(100), Treatment: invoice.TreatmentGST,
	}, InvoiceLineInput{
		Description: "Callout", Quantity: money.Qty(1), UnitPrice: money.FromDollars(50), Treatment: invoice.TreatmentGST,
	})

	vendor, err := CreateVendor(ctx, db, VendorInput{Name: "Steel Supplies"})
	if err != nil {
		t.Fatalf("CreateVendor() error = %v", err)
	}
	expenses := []ExpenseInput{
		{SpentOn: "2026-09-05", Amount: money.FromDollars(220), Description: "Steel", Category: "Materials", VendorID: vendor},
		{SpentOn: "2026-09-06", Amount: money.FromDollars(55), Description: "Sundries", Category: "Materials"},
		{SpentOn: "2026-09-07", Amount: money.FromDollars(11), Description: "Coffee", Category: "Other"},
		{SpentOn: "2026-09-08", Amount: money.FromDollars(33), Description: "A tin of paint", Category: ""},
	}
	for _, in := range expenses {
		if _, err := CreateExpense(ctx, db, blobs, true, in); err != nil {
			t.Fatalf("CreateExpense(%q) error = %v", in.Description, err)
		}
	}

	p := mustPL(t, db, "2026-27", now, true)

	// Income: 110 + 150 = 260 inc GST. Tax invoices: the two documents' line GSTs.
	if want := money.FromDollars(260); p.Income.Total != want {
		t.Errorf("income total = %s, want %s", p.Income.Total.Format(), want.Format())
	}
	var wantGST money.Cents
	for _, inc := range []int64{11000, 15000} {
		wantGST = wantGST.Add(money.GSTOfInclusive(money.Cents(inc)))
	}
	if p.Income.GST != wantGST {
		t.Errorf("income GST = %s, want %s", p.Income.GST.Format(), wantGST.Format())
	}
	if want := p.Income.Total.Sub(p.Income.GST); p.Income.Subtotal != want {
		t.Errorf("income subtotal = %s, want total − GST = %s",
			p.Income.Subtotal.Format(), want.Format())
	}

	// Expenses: 220 + 55 + 11 + 33 = 319, GST is their stored components.
	var wantExpenseTotal, wantExpenseGST money.Cents
	for _, in := range expenses {
		wantExpenseTotal = wantExpenseTotal.Add(in.Amount)
		wantExpenseGST = wantExpenseGST.Add(money.GSTOfInclusive(in.Amount))
	}
	if p.Expenses.Total != wantExpenseTotal {
		t.Errorf("expense total = %s, want %s", p.Expenses.Total.Format(), wantExpenseTotal.Format())
	}
	if p.Expenses.GST != wantExpenseGST {
		t.Errorf("expense GST = %s, want %s", p.Expenses.GST.Format(), wantExpenseGST.Format())
	}
	if want := p.Expenses.Total.Sub(p.Expenses.GST); p.Expenses.ExGST != want {
		t.Errorf("expenses ex GST = %s, want %s", p.Expenses.ExGST.Format(), want.Format())
	}

	// sum(category totals) == total expenses, including the uncategorised row.
	var sumCategories money.Cents
	for _, c := range p.Expenses.ByCategory {
		sumCategories = sumCategories.Add(c.Amount)
	}
	if sumCategories != p.Expenses.Total {
		t.Errorf("categories sum to %s but expenses total %s",
			sumCategories.Format(), p.Expenses.Total.Format())
	}
	if len(p.Expenses.ByCategory) != 3 {
		t.Errorf("categories = %d rows, want 3 (Materials, Other, Uncategorised): %v",
			len(p.Expenses.ByCategory), p.Expenses.ByCategory)
	}

	// income − expenses == net, on the ex-GST figures (F8.4).
	wantNet := p.Income.Subtotal.Sub(p.Expenses.ExGST)
	if p.NetProfit() != wantNet {
		t.Errorf("net = %s, want %s", p.NetProfit().Format(), wantNet.Format())
	}

	// GST section: collected − credited, and it is NOT part of net profit.
	if want := p.Income.GST.Sub(p.Expenses.GST); p.GST.Net != want {
		t.Errorf("GST net = %s, want %s", p.GST.Net.Format(), want.Format())
	}
	if p.GST.Net.IsZero() {
		t.Error("GST net is zero for a seeded year; the test is no longer exercising the section")
	}

	// By vendor: the vendor-less expenses group under "No vendor" and the two groups
	// add up to the total.
	var sumVendors money.Cents
	var sawNoVendor bool
	for _, v := range p.ByVendor {
		sumVendors = sumVendors.Add(v.Total)
		if v.VendorID == 0 {
			sawNoVendor = true
			if v.Name != "No vendor" {
				t.Errorf("vendor-less row name = %q, want \"No vendor\"", v.Name)
			}
		}
	}
	if sumVendors != p.Expenses.Total {
		t.Errorf("vendor totals sum to %s but expenses total %s",
			sumVendors.Format(), p.Expenses.Total.Format())
	}
	if !sawNoVendor {
		t.Error("vendor-less expenses were dropped from the breakdown")
	}

	// By customer: one customer, so one row with all the income.
	if len(p.ByCustomer) != 1 || p.ByCustomer[0].Count != 2 || p.ByCustomer[0].Subtotal != p.Income.Subtotal {
		t.Errorf("by customer = %v, want one row with 2 invoices and the year's subtotal", p.ByCustomer)
	}
}

// TestReportIncomeIsAccrualAndPaymentsAreSeparate is F8.2's central distinction:
// income comes from the invoices, payments are their own figure, and neither is added
// to the other. A P&L that added them would double count the same work.
func TestReportIncomeIsAccrualAndPaymentsAreSeparate(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")
	day := sydDate(t, 2026, time.October, 2)
	now := time.Date(2026, time.October, 20, 9, 0, 0, 0, invoice.Location())

	id := issueOn(t, db, cust, day) // $110 inc GST, $100 ex
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: id, PaidOn: sydDate(t, 2026, time.October, 5), Amount: money.FromDollars(60),
		Method: string(PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	p := mustPL(t, db, "2026-27", now, true)
	if want := money.FromDollars(110); p.Income.Total != want {
		t.Errorf("income = %s, want the invoice's %s", p.Income.Total.Format(), want.Format())
	}
	if p.Income.Paid != money.FromDollars(60) {
		t.Errorf("income paid = %s, want $60.00", p.Income.Paid.Format())
	}
	if p.Income.Outstanding != money.FromDollars(50) {
		t.Errorf("outstanding = %s, want $50.00", p.Income.Outstanding.Format())
	}
	if p.Payments.Total != money.FromDollars(60) || p.Payments.Count != 1 {
		t.Errorf("payments received = %d / %s, want 1 / $60.00",
			p.Payments.Count, p.Payments.Total.Format())
	}
	// The two are not summed: net profit comes from the accrual income only.
	if p.NetProfit() == p.Income.Subtotal.Sub(p.Expenses.ExGST).Add(p.Payments.Total) {
		t.Error("payments received were added to net profit; they are a separate figure (F8.2)")
	}
}

// TestReportOverdueIsBrokenOut is F8.2's "unpaid and overdue amounts broken out": an
// invoice past its due date with money owing is counted separately, and one paid in
// full is not overdue however long ago it was due (the F4.5 rule, reused).
func TestReportOverdueIsBrokenOut(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")

	// Issued 1 July 2026, due 15 July 2026, unpaid, read on 1 September: overdue.
	issueOn(t, db, cust, sydDate(t, 2026, time.July, 1))
	// Issued 2 July 2026, due 16 July 2026, paid in full: not overdue.
	paid := issueOn(t, db, cust, sydDate(t, 2026, time.July, 2))
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: paid, PaidOn: sydDate(t, 2026, time.July, 3), Amount: money.FromDollars(110),
		Method: string(PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	now := time.Date(2026, time.September, 1, 9, 0, 0, 0, invoice.Location())
	p := mustPL(t, db, "2026-27", now, true)
	if p.Income.OverdueCount != 1 {
		t.Errorf("overdue count = %d, want 1 (the paid invoice is not overdue)", p.Income.OverdueCount)
	}
	if p.Income.OverdueAmount != money.FromDollars(110) {
		t.Errorf("overdue amount = %s, want $110.00", p.Income.OverdueAmount.Format())
	}
	if p.Income.Outstanding != money.FromDollars(110) {
		t.Errorf("outstanding = %s, want $110.00", p.Income.Outstanding.Format())
	}

	// Read before the due date: nothing is overdue, and the same invoice is still
	// outstanding. That distinction is the reason overdue is derived and never stored.
	early := time.Date(2026, time.July, 10, 9, 0, 0, 0, invoice.Location())
	p = mustPL(t, db, "2026-27", early, true)
	if p.Income.OverdueCount != 0 || !p.Income.Outstanding.IsPositive() {
		t.Errorf("before the due date: overdue = %d, outstanding = %s; want 0 and positive",
			p.Income.OverdueCount, p.Income.Outstanding.Format())
	}
}

// TestReportExcludesDeletedPayments keeps F5.5's soft delete out of the cash figure:
// a deleted payment is not money received.
func TestReportExcludesDeletedPayments(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issueOn(t, db, cust, sydDate(t, 2026, time.October, 2))
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: id, PaidOn: sydDate(t, 2026, time.October, 5), Amount: money.FromDollars(60),
		Method: string(PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}
	payments, err := ListPaymentsForInvoice(ctx, db, id)
	if err != nil || len(payments) != 1 {
		t.Fatalf("ListPaymentsForInvoice() = %d rows, %v", len(payments), err)
	}
	if err := DeletePayment(ctx, db, payments[0].ID, "Entered twice"); err != nil {
		t.Fatalf("DeletePayment() error = %v", err)
	}

	now := time.Date(2026, time.October, 20, 9, 0, 0, 0, invoice.Location())
	p := mustPL(t, db, "2026-27", now, true)
	if p.Payments.Count != 0 || !p.Payments.Total.IsZero() {
		t.Errorf("payments received = %d / %s, want none after the delete",
			p.Payments.Count, p.Payments.Total.Format())
	}
	if !p.Income.Paid.IsZero() || p.Income.Outstanding != money.FromDollars(110) {
		t.Errorf("paid = %s, outstanding = %s; want zero and $110.00",
			p.Income.Paid.Format(), p.Income.Outstanding.Format())
	}
}

// TestReportGSTSectionWhenNotRegistered is F5a.5: while unregistered the GST section
// is a zero line that says so, and the invoices' own sub-totals have no GST in them.
// A non-zero figure here would be the report inventing a tax liability.
func TestReportGSTSectionWhenNotRegistered(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	blobs := testBlobs(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	issueOn(t, db, cust, sydDate(t, 2026, time.November, 5))
	if _, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-11-06", Amount: money.FromDollars(44), Description: "Fuel",
	}); err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}

	now := time.Date(2026, time.November, 20, 9, 0, 0, 0, invoice.Location())
	p := mustPL(t, db, "2026-27", now, false)
	if p.Registered {
		t.Error("Registered = true for an unregistered business")
	}
	if !p.GST.Collected.IsZero() || !p.GST.Credited.IsZero() || !p.GST.Net.IsZero() {
		t.Errorf("GST section = %s / %s / %s, want zeros",
			p.GST.Collected.Format(), p.GST.Credited.Format(), p.GST.Net.Format())
	}
	if p.Income.Subtotal != p.Income.Total {
		t.Errorf("unregistered: subtotal %s != total %s",
			p.Income.Subtotal.Format(), p.Income.Total.Format())
	}
	if p.Expenses.ExGST != p.Expenses.Total {
		t.Errorf("unregistered: expenses ex GST %s != total %s",
			p.Expenses.ExGST.Format(), p.Expenses.Total.Format())
	}
}

// TestReportUsesTheIssueDateNotTheIssueInstant is the reason the year filter reads
// `issue_date`: an invoice backdated into the previous financial year is income for
// that year, even though it was written to the database now.
func TestReportUsesTheIssueDateNotTheIssueInstant(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	// Issued now (the test's wall clock, 2026 by the fixture dates elsewhere), but
	// dated in the previous financial year.
	issueOn(t, db, cust, sydDate(t, 2026, time.May, 20))
	now := time.Date(2026, time.December, 1, 9, 0, 0, 0, invoice.Location())

	p := mustPL(t, db, "2025-26", now, true)
	if p.Income.Count != 1 {
		t.Errorf("FY2025-26 count = %d, want 1 (the backdated invoice)", p.Income.Count)
	}
	next := mustPL(t, db, "2026-27", now, true)
	if next.Income.Count != 0 {
		t.Errorf("FY2026-27 count = %d, want 0: the year comes from the issue date", next.Income.Count)
	}
}

// TestReportUnknownFYIsARefusal keeps a hand-typed ?fy= from silently showing an
// empty year, which would read as "no income that year".
func TestReportUnknownFYIsARefusal(t *testing.T) {
	db := storeDB(t)
	now := time.Date(2026, time.December, 1, 9, 0, 0, 0, invoice.Location())
	for _, fy := range []string{"2026-2027", "FY2026-27", "26-27", "2026-28", "", "  "} {
		if _, err := BuildProfitAndLoss(context.Background(), db, fy, now, true); !errors.Is(err, ErrUnknownFY) {
			t.Errorf("BuildProfitAndLoss(%q) error = %v, want ErrUnknownFY", fy, err)
		}
	}
}

// TestReportYearsOffersOnlyYearsWithData is F8.1's selector: it must offer history,
// not twelve empty years, and it must always offer the current one so a fresh install
// has something to show.
func TestReportYearsOffersOnlyYearsWithData(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	blobs := testBlobs(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	issueOn(t, db, cust, sydDate(t, 2024, time.August, 1))
	if _, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-03-01", Amount: money.FromDollars(10), Description: "Expense-only year",
	}); err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}

	now := time.Date(2026, time.December, 1, 9, 0, 0, 0, invoice.Location())
	years, err := ReportYears(ctx, db, now)
	if err != nil {
		t.Fatalf("ReportYears() error = %v", err)
	}
	want := []string{"2026-27", "2025-26", "2024-25"}
	if len(years) != len(want) {
		t.Fatalf("years = %v, want %v", years, want)
	}
	for i := range want {
		if years[i] != want[i] {
			t.Errorf("years = %v, want %v (newest first)", years, want)
			break
		}
	}
}
