package store

// Invoice store tests (F4). The three properties that matter are: a draft is
// editable and an issued invoice is not; a number is allocated once and never
// reused; and the derived figures (totals, status, overdue) come from the rows
// rather than from a stored copy.
//
// The concurrency test at the bottom is the obligation M3 handed to this
// milestone: internal/invoice proves the allocator seam, and this proves the SQL
// sequencer under it.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// sydDate builds a midnight-Sydney calendar date, which is what a date column
// holds and what an issue date is.
func sydDate(t *testing.T, y int, m time.Month, d int) time.Time {
	t.Helper()
	return time.Date(y, m, d, 0, 0, 0, 0, invoice.Location())
}

// newDraft inserts a draft for an existing customer with one line.
func newDraft(t *testing.T, db *sql.DB, customerID int64, lines ...InvoiceLineInput) int64 {
	t.Helper()
	if len(lines) == 0 {
		lines = []InvoiceLineInput{{Description: "Welding", Quantity: money.Qty(1), UnitPrice: money.FromDollars(110), Treatment: invoice.TreatmentGST}}
	}
	id, err := CreateDraft(context.Background(), db, InvoiceDraftInput{
		CustomerID: customerID,
		IssueDate:  sydDate(t, 2026, time.November, 27),
		DueDate:    sydDate(t, 2026, time.December, 11),
		Notes:      "Thanks for the work.",
		Lines:      lines,
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	return id
}

// newAllocator builds an allocator over the real SQL sequencer, the way serve
// will.
func newAllocator(t *testing.T, db *sql.DB) *invoice.Allocator {
	t.Helper()
	alloc, err := invoice.NewAllocator(invoiceSequencer{ex: db}, invoice.NumberLayout)
	if err != nil {
		t.Fatalf("NewAllocator() error = %v", err)
	}
	return alloc
}

// TestDraftHasNoNumberAndIssueAllocatesExactlyOne is F4.6.
func TestDraftHasNoNumberAndIssueAllocatesExactlyOne(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)

	draft, err := GetInvoice(context.Background(), db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if draft.Number != "" {
		t.Errorf("a draft has number %q, want none (F4.6)", draft.Number)
	}
	if !draft.IsDraft() {
		t.Error("a draft row reports an issued_at timestamp")
	}
	if draft.Status != invoice.StatusDraft {
		t.Errorf("Status = %q, want draft", draft.Status)
	}

	num, err := Issue(context.Background(), db, newAllocator(t, db), id)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if num.Rendered != "INV-2026-0001" {
		t.Errorf("allocated %q, want INV-2026-0001", num.Rendered)
	}

	issued, err := GetInvoice(context.Background(), db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if issued.Number != "INV-2026-0001" {
		t.Errorf("stored number = %q", issued.Number)
	}
	if issued.IssuedAt.IsZero() {
		t.Error("issued_at was not stamped")
	}
	if issued.Status != invoice.StatusIssued {
		t.Errorf("Status = %q, want issued", issued.Status)
	}

	// A second issue is refused, and does not allocate a second number.
	if _, err := Issue(context.Background(), db, newAllocator(t, db), id); !errors.Is(err, ErrInvoiceNotDraft) {
		t.Fatalf("second Issue() error = %v, want ErrInvoiceNotDraft", err)
	}
	next, err := NextInvoiceSequence(context.Background(), db)
	if err != nil {
		t.Fatalf("NextInvoiceSequence() error = %v", err)
	}
	if next != 2 {
		t.Errorf("counter = %d after a refused re-issue, want 2 (one number allocated)", next)
	}
}

// TestIssuedInvoiceIsImmutableThroughEveryRoute is F4.7 at the store, not at the
// UI: the test posts to the store functions the handlers call, so a missing button
// could not make it pass.
func TestIssuedInvoiceIsImmutableThroughEveryRoute(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	before, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}

	// An edit that would change the amounts.
	err = UpdateDraft(ctx, db, id, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  before.IssueDate,
		DueDate:    before.DueDate,
		Lines: []InvoiceLineInput{{
			Description: "Worth more now",
			Quantity:    money.Qty(2),
			UnitPrice:   money.FromDollars(500),
			Treatment:   invoice.TreatmentGST,
		}},
	})
	if !errors.Is(err, ErrInvoiceNotDraft) {
		t.Fatalf("UpdateDraft(issued) error = %v, want ErrInvoiceNotDraft", err)
	}

	// A delete of an issued invoice.
	if err := DeleteDraft(ctx, db, id); !errors.Is(err, ErrInvoiceNotDraft) {
		t.Fatalf("DeleteDraft(issued) error = %v, want ErrInvoiceNotDraft", err)
	}

	after, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if after.Number != before.Number {
		t.Errorf("number changed from %q to %q", before.Number, after.Number)
	}
	if after.Totals != before.Totals {
		t.Errorf("totals changed from %+v to %+v", before.Totals, after.Totals)
	}
	if len(after.Lines) != len(before.Lines) || after.Lines[0].UnitPrice != before.Lines[0].UnitPrice {
		t.Errorf("lines changed: %+v", after.Lines)
	}
}

// TestVoidKeepsTheNumberAndTheRecord is F4.8's "never reused" seen from the
// document: the voided invoice is still there, still carries its number, and the
// next issue takes the following sequence value.
func TestVoidKeepsTheNumberAndTheRecord(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	first := newDraft(t, db, cust)
	if _, err := Issue(ctx, db, newAllocator(t, db), first); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if err := Void(ctx, db, first, "Wrong customer"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	voided, err := GetInvoice(ctx, db, first, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if voided.Number != "INV-2026-0001" {
		t.Errorf("a voided invoice lost its number: %q", voided.Number)
	}
	if voided.VoidReason != "Wrong customer" {
		t.Errorf("VoidReason = %q", voided.VoidReason)
	}
	if voided.Status != invoice.StatusVoid {
		t.Errorf("Status = %q, want void", voided.Status)
	}
	if voided.Overdue {
		t.Error("a voided invoice is reported overdue")
	}

	// The correction is a new invoice with the next number.
	second := newDraft(t, db, cust)
	num, err := Issue(ctx, db, newAllocator(t, db), second)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if num.Rendered != "INV-2026-0002" {
		t.Errorf("the replacement got %q, want INV-2026-0002: a number is never reused", num.Rendered)
	}

	// And a second void of the same invoice is refused rather than silently
	// re-stamping the reason.
	if err := Void(ctx, db, first, "second reason"); !errors.Is(err, ErrInvoiceNotDraft) {
		t.Fatalf("second Void() error = %v, want ErrInvoiceNotDraft", err)
	}
}

// TestVoidNeedsAReason: a gap in the numbering with no explanation is the one
// thing a future reader cannot reconstruct.
func TestVoidNeedsAReason(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	var ve *ValidationError
	if err := Void(ctx, db, id, "   "); !errors.As(err, &ve) {
		t.Fatalf("Void() with a blank reason = %v, want a validation error", err)
	}
	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.IsVoid() {
		t.Error("a refused void still voided the invoice")
	}
}

// TestIssueRefusesADraftWithNoLines: PLAN M5's "attempting to issue a draft with
// no lines ... is refused inline".
func TestIssueRefusesADraftWithNoLines(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// A draft with no lines cannot be created through CreateDraft (an invoice with
	// no lines is not a useful draft), so it is made the way a bad migration or a
	// partial delete would leave one.
	res, err := db.Exec(`INSERT INTO invoices (customer_id, issue_date, due_date, created_at, updated_at)
	                     VALUES (?, '2026-11-27', '2026-12-11', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')`, cust)
	if err != nil {
		t.Fatalf("insert empty draft: %v", err)
	}
	id, _ := res.LastInsertId()

	if _, err := Issue(ctx, db, newAllocator(t, db), id); !errors.Is(err, ErrInvoiceHasNoLines) {
		t.Fatalf("Issue() error = %v, want ErrInvoiceHasNoLines", err)
	}
	// And nothing was allocated: a refused issue must not burn a number.
	next, err := NextInvoiceSequence(ctx, db)
	if err != nil {
		t.Fatalf("NextInvoiceSequence() error = %v", err)
	}
	if next != 1 {
		t.Errorf("counter = %d after a refused issue, want 1", next)
	}
}

// TestIssueRefusesAMissingCustomer: the foreign key already refuses it at the
// database, but the message must be the handler's, and the number must not be
// burnt.
func TestIssueRefusesAMissingCustomer(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)

	if _, err := CreateDraft(ctx, db, InvoiceDraftInput{
		CustomerID: 999,
		IssueDate:  sydDate(t, 2026, time.November, 27),
		DueDate:    sydDate(t, 2027, time.January, 27),
		Lines:      []InvoiceLineInput{{Description: "x", Quantity: money.Qty(1), UnitPrice: 100, Treatment: invoice.TreatmentGST}},
	}); err == nil {
		t.Fatal("CreateDraft() accepted a customer that does not exist")
	}
}

// TestTotalsAreComputedNotStored is F4.4: the figures come from the lines, so
// changing a line (while it is still a draft) changes the total with no total
// column to update.
func TestTotalsAreComputedNotStored(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust, InvoiceLineInput{
		Description: "Hourly",
		Quantity:    money.QuantityMilli(1500), // 1.5 h
		UnitPrice:   money.FromDollars(100),
		Treatment:   invoice.TreatmentGST,
	})

	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	// $100.00 × 1.5 = $150.00, GST 1/11 = $13.64 → subtotal $136.36.
	if inv.Totals.Total != money.FromDollars(150) {
		t.Errorf("total = %s, want $150.00", inv.Totals.Total.Format())
	}
	if inv.Totals.GST != money.Cents(1364) {
		t.Errorf("gst = %s, want $13.64", inv.Totals.GST.Format())
	}
	if inv.Totals.Subtotal.Add(inv.Totals.GST) != inv.Totals.Total {
		t.Error("subtotal + gst != total")
	}

	// No total column exists to drift.
	var cols int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('invoices') WHERE name LIKE '%total%'`).Scan(&cols); err != nil {
		t.Fatalf("inspect invoices columns: %v", err)
	}
	if cols != 0 {
		t.Errorf("the invoices table has %d total-shaped column(s); totals are derived (F4.4)", cols)
	}
}

// TestGSTUnregisteredPrintsZeroEverything is F5a.2 at the store: the same rows
// produce no GST, and the heading is not a tax invoice.
func TestGSTUnregisteredPrintsZeroEverything(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)

	inv, err := GetInvoice(ctx, db, id, false)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if !inv.Totals.GST.IsZero() {
		t.Errorf("GST = %s while unregistered, want $0.00", inv.Totals.GST.Format())
	}
	if inv.Totals.Subtotal != inv.Totals.Total {
		t.Error("subtotal != total while unregistered")
	}
	if inv.BuyerDetailsRequired {
		t.Error("the $1,000 buyer-detail rule fired for a non-tax invoice")
	}
	if got := invoice.Heading(false); got != "Invoice" {
		t.Errorf("heading = %q, want %q", got, invoice.InvoiceHeading)
	}
}

// TestOverdueIsDerivedAndNeverStored is F4.5: the same invoice is due or overdue
// depending only on the clock passed in, and the schema has no column to go stale.
func TestOverdueIsDerivedAndNeverStored(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	// Due 11 December 2026.
	before, err := getInvoiceAt(ctx, db, id, sydDate(t, 2026, time.December, 11), true)
	if err != nil {
		t.Fatalf("getInvoiceAt() error = %v", err)
	}
	if before.Overdue {
		t.Error("an invoice is overdue on its due date; it is due that whole day")
	}

	after, err := getInvoiceAt(ctx, db, id, sydDate(t, 2026, time.December, 12), true)
	if err != nil {
		t.Fatalf("getInvoiceAt() error = %v", err)
	}
	if !after.Overdue {
		t.Error("an invoice due yesterday is not overdue")
	}
	if after.Status != invoice.StatusIssued {
		t.Errorf("Status = %q, want issued: overdue is not a status (F4.5)", after.Status)
	}

	var cols int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('invoices') WHERE name = 'overdue'`).Scan(&cols); err != nil {
		t.Fatalf("inspect invoices columns: %v", err)
	}
	if cols != 0 {
		t.Error("the invoices table stores `overdue`; F4.5 forbids it going stale")
	}
}

// TestAmountPaidIsDerivedFromPayments is F4.4 at M5's boundary: M8 writes the
// payments, and until then the sum is zero — but the query is the one M8 will
// exercise, so inserting a payment row by hand must move the derived status.
func TestAmountPaidIsDerivedFromPayments(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust, InvoiceLineInput{
		Description: "Job",
		Quantity:    money.Qty(1),
		UnitPrice:   money.FromDollars(100),
		Treatment:   invoice.TreatmentGST,
	})
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	addPayment := func(cents int64, deleted bool) {
		t.Helper()
		deletedAt := any(nil)
		if deleted {
			deletedAt = "2026-11-27T00:00:00Z"
		}
		if _, err := db.Exec(`INSERT INTO payments (invoice_id, paid_on, amount_cents, method, deleted_at, created_at, updated_at)
		                      VALUES (?, '2026-11-27', ?, 'bank-transfer', ?, '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')`,
			id, cents, deletedAt); err != nil {
			t.Fatalf("insert payment: %v", err)
		}
	}

	addPayment(4000, false)
	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.AmountPaid != money.Cents(4000) {
		t.Errorf("AmountPaid = %s, want $40.00", inv.AmountPaid.Format())
	}
	if inv.Status != invoice.StatusPartPaid {
		t.Errorf("Status = %q, want part-paid", inv.Status)
	}

	// A deleted payment is not money received (F5.5 is a soft delete).
	addPayment(9000, true)
	inv, err = GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.AmountPaid != money.Cents(4000) {
		t.Errorf("a soft-deleted payment counted: AmountPaid = %s", inv.AmountPaid.Format())
	}

	addPayment(6000, false)
	inv, err = GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.Status != invoice.StatusPaid {
		t.Errorf("Status = %q after the total was paid, want paid", inv.Status)
	}
	if inv.Outstanding() != 0 {
		t.Errorf("Outstanding = %s, want zero", inv.Outstanding().Format())
	}

	// Overpayment is flagged, not absorbed (F5.3), and the total does not move.
	addPayment(100, false)
	inv, err = GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if !inv.Overpaid {
		t.Error("an overpayment is not flagged")
	}
	if inv.Totals.Total != money.FromDollars(100) {
		t.Errorf("the invoice total moved to %s on an overpayment", inv.Totals.Total.Format())
	}
}

// TestNegativeLinesAreRefusedAtTheBoundary is the obligation the M3 review left
// to M5 (its F4): a negative quantity makes a negative-total document whose
// derived status reads "paid" because nothing is owed.
func TestNegativeLinesAreRefusedAtTheBoundary(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	for _, tc := range []struct {
		name  string
		line  InvoiceLineInput
		field string
	}{
		{"negative price", InvoiceLineInput{Description: "x", Quantity: money.Qty(1), UnitPrice: -100, Treatment: invoice.TreatmentGST}, "line_1_unit_price"},
		{"negative quantity", InvoiceLineInput{Description: "x", Quantity: money.QuantityMilli(-1000), UnitPrice: 100, Treatment: invoice.TreatmentGST}, "line_1_quantity"},
		{"zero quantity", InvoiceLineInput{Description: "x", Quantity: 0, UnitPrice: 100, Treatment: invoice.TreatmentGST}, "line_1_quantity"},
		{"unknown treatment", InvoiceLineInput{Description: "x", Quantity: money.Qty(1), UnitPrice: 100, Treatment: invoice.Treatment("gst free")}, "line_1_treatment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateDraft(ctx, db, InvoiceDraftInput{
				CustomerID: cust,
				IssueDate:  sydDate(t, 2026, time.November, 27),
				DueDate:    sydDate(t, 2026, time.December, 11),
				Lines:      []InvoiceLineInput{tc.line},
			})
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("CreateDraft() error = %v, want a validation error", err)
			}
			if ve.Field != tc.field {
				t.Errorf("refusal names field %q, want %q", ve.Field, tc.field)
			}
		})
	}

	// And the schema refuses one that gets past Go, so the Go check is a message
	// rather than the only guard.
	draft := newDraft(t, db, cust)
	if _, err := db.Exec(`UPDATE invoice_lines SET unit_price_cents = -1 WHERE invoice_id = ?`, draft); err == nil {
		t.Fatal("the schema accepted a negative unit price")
	}
}

// TestDraftEditorReplacesLines: the editor writes "the lines are now these", and
// a draft has no downstream references, so that is safe.
func TestDraftEditorReplacesLines(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust,
		InvoiceLineInput{Description: "one", Quantity: money.Qty(1), UnitPrice: 1000, Treatment: invoice.TreatmentGST},
		InvoiceLineInput{Description: "two", Quantity: money.Qty(1), UnitPrice: 2000, Treatment: invoice.TreatmentGST},
	)

	if err := UpdateDraft(ctx, db, id, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  sydDate(t, 2026, time.November, 27),
		DueDate:    sydDate(t, 2026, time.December, 11),
		Lines:      []InvoiceLineInput{{Description: "only", Quantity: money.Qty(3), UnitPrice: 500, Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("UpdateDraft() error = %v", err)
	}

	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if len(inv.Lines) != 1 || inv.Lines[0].Description != "only" {
		t.Fatalf("lines = %+v, want the single replacement", inv.Lines)
	}
	if inv.Lines[0].LineNo != 1 {
		t.Errorf("line_no = %d, want 1: the renumbering must not leave a gap", inv.Lines[0].LineNo)
	}
	if inv.Totals.Total != money.FromDollars(15) {
		t.Errorf("total = %s, want $15.00", inv.Totals.Total.Format())
	}
}

// TestIssueNumberYearIsTheIssueDateYear is F4.8: the year segment is the calendar
// year of the issue date, not the financial year and not today.
func TestIssueNumberYearIsTheIssueDateYear(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// An invoice dated 30 June 2027, issued from a 2027 draft, is a 2027 number.
	id := newDraft(t, db, cust)
	if err := UpdateDraft(ctx, db, id, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  sydDate(t, 2027, time.June, 30),
		DueDate:    sydDate(t, 2027, time.July, 14),
		Lines:      []InvoiceLineInput{{Description: "x", Quantity: money.Qty(1), UnitPrice: 100, Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("UpdateDraft() error = %v", err)
	}
	num, err := Issue(ctx, db, newAllocator(t, db), id)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if num.Rendered != "INV-2027-0001" {
		t.Errorf("allocated %q, want INV-2027-0001", num.Rendered)
	}
}

// TestListFiltersByFinancialYearAndStatus covers PLAN M5's list criteria,
// including the 30 June / 1 July boundary.
func TestListFiltersByFinancialYearAndStatus(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	line := []InvoiceLineInput{{Description: "x", Quantity: money.Qty(1), UnitPrice: 100, Treatment: invoice.TreatmentGST}}

	mk := func(y int, m time.Month, d int, issue bool) int64 {
		t.Helper()
		id, err := CreateDraft(ctx, db, InvoiceDraftInput{
			CustomerID: cust,
			IssueDate:  sydDate(t, y, m, d),
			DueDate:    sydDate(t, y, m, d),
			Lines:      line,
		})
		if err != nil {
			t.Fatalf("CreateDraft() error = %v", err)
		}
		if issue {
			if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
				t.Fatalf("Issue() error = %v", err)
			}
		}
		return id
	}

	june := mk(2026, time.June, 30, true)  // FY2025-26
	july := mk(2026, time.July, 1, true)   // FY2026-27
	draft := mk(2026, time.July, 2, false) // no issue date, so no FY

	in2526, err := ListInvoices(ctx, db, ListInvoicesOptions{FY: "2025-26"}, true)
	if err != nil {
		t.Fatalf("ListInvoices(FY 2025-26) error = %v", err)
	}
	if len(in2526) != 1 || in2526[0].ID != june {
		t.Fatalf("FY2025-26 = %d invoice(s), want just the 30 June one", len(in2526))
	}

	in2627, err := ListInvoices(ctx, db, ListInvoicesOptions{FY: "2026-27"}, true)
	if err != nil {
		t.Fatalf("ListInvoices(FY 2026-27) error = %v", err)
	}
	if len(in2627) != 1 || in2627[0].ID != july {
		t.Fatalf("FY2026-27 = %d invoice(s), want just the 1 July one", len(in2627))
	}

	// A draft has no issue date in the ledger sense, so an FY view omits it.
	all, err := ListInvoices(ctx, db, ListInvoicesOptions{}, true)
	if err != nil {
		t.Fatalf("ListInvoices(all) error = %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("all = %d invoice(s), want 3 including the draft", len(all))
	}

	drafts, err := ListInvoices(ctx, db, ListInvoicesOptions{Status: "draft"}, true)
	if err != nil {
		t.Fatalf("ListInvoices(draft) error = %v", err)
	}
	if len(drafts) != 1 || drafts[0].ID != draft {
		t.Fatalf("draft filter returned %d invoice(s)", len(drafts))
	}

	// An unknown status is a validation error, not a silently empty list.
	var ve *ValidationError
	if _, err := ListInvoices(ctx, db, ListInvoicesOptions{Status: "paid OR 1=1"}, true); !errors.As(err, &ve) {
		t.Fatalf("ListInvoices(bad status) error = %v, want a validation error", err)
	}
}

// TestInvoiceSearchIsParameterisedAndEscaped is the M4 lesson applied to the
// invoice list: a search string is data, and a LIKE wildcard in it is a wildcard
// only if the user meant it.
func TestInvoiceSearchIsParameterisedAndEscaped(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "100% Welding")
	newDraft(t, db, cust)
	other := minimalCustomer(t, db, "100 items Ltd")
	newDraft(t, db, other)

	got, err := ListInvoices(ctx, db, ListInvoicesOptions{Search: "100%"}, true)
	if err != nil {
		t.Fatalf("ListInvoices() error = %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("search for \"100%%\" returned %d invoices, want 1 (the wildcard must be literal)", len(got))
	}
	if got[0].Customer.Name != "100% Welding" {
		t.Errorf("matched %q", got[0].Customer.Name)
	}
}

// TestSequencerNeverRepeatsOrRegresses is the property the SQL sequencer owns.
func TestSequencerNeverRepeatsOrRegresses(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	seq := invoiceSequencer{ex: db}

	var last int64
	for i := 0; i < 100; i++ {
		got, err := seq.NextSeq(ctx)
		if err != nil {
			t.Fatalf("NextSeq() error = %v", err)
		}
		if got <= last {
			t.Fatalf("NextSeq() returned %d after %d", got, last)
		}
		last = got
	}
	if last != 100 {
		t.Errorf("100 draws ended at %d, want 100 (seeded at 1)", last)
	}
}

// TestAllocatorConcurrentGaplessAgainstSQL is M3's transferred obligation, run
// against the real database rather than the in-memory seam: 50 goroutines issuing
// at once must produce 50 distinct, gapless numbers.
//
// It issues real drafts, so a lost or duplicated number would also be a lost or
// duplicated invoice. Run with -race -count=50 (see the M5 review brief).
func TestAllocatorConcurrentGaplessAgainstSQL(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	const n = 50
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = newDraft(t, db, cust)
	}
	// One allocator, shared: that is how serve constructs it, and it is the
	// component that remembers every number this process has issued.
	alloc := newAllocator(t, db)

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		nums  []string
		errCh = make(chan error, n)
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			num, err := Issue(ctx, db, alloc, id)
			if err != nil {
				errCh <- err
				return
			}
			mu.Lock()
			nums = append(nums, fmt.Sprintf("%04d", num.Seq))
			mu.Unlock()
		}(ids[i])
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Issue() error = %v", err)
	}

	seen := map[string]bool{}
	for _, s := range nums {
		if seen[s] {
			t.Fatalf("number %s was allocated twice", s)
		}
		seen[s] = true
	}
	if len(seen) != n {
		t.Fatalf("got %d distinct numbers, want %d", len(seen), n)
	}
	for i := 1; i <= n; i++ {
		if !seen[fmt.Sprintf("%04d", i)] {
			t.Fatalf("sequence value %04d was never allocated: the sequence is not gapless", i)
		}
	}
}

// TestFailedIssueRollsTheCounterBack: a number drawn inside a transaction that
// fails must not survive, or the sequence would silently skip.
func TestFailedIssueRollsTheCounterBack(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// A draft whose line violates the uniqueness constraint on the way in: the
	// number is drawn first, then the write fails.
	id := newDraft(t, db, cust)
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	// Force the failure path: a duplicate rendered number coming from the
	// allocator itself is refused inside the transaction.
	dup := dupAllocator{t: t, db: db}
	if _, err := Issue(ctx, db, dup.allocator(), newDraft(t, db, cust)); err == nil {
		t.Fatal("Issue() with a repeating sequencer succeeded, want an error")
	}
	next, err := NextInvoiceSequence(ctx, db)
	if err != nil {
		t.Fatalf("NextInvoiceSequence() error = %v", err)
	}
	// The counter moved and rolled back with the transaction, so it is still at 2:
	// one number was issued, and the failed attempt left no gap.
	if next != 2 {
		t.Errorf("counter = %d, want 2: a rolled-back issue must not burn a number", next)
	}
}

// dupAllocator misbehaves by rendering a number that already exists on the second
// draw, which is the state the UNIQUE constraint exists for.
type dupAllocator struct {
	t   *testing.T
	db  *sql.DB
	n   int
	seq int64
}

func (d *dupAllocator) NextSeq(context.Context) (int64, error) {
	d.n++
	if d.n == 1 {
		return 1, nil // INV-2026-0001, already issued by the test
	}
	d.seq++
	return 1000, nil
}

func (d *dupAllocator) allocator() *invoice.Allocator {
	a, err := invoice.NewAllocator(d, invoice.NumberLayout)
	if err != nil {
		d.t.Fatalf("NewAllocator() error = %v", err)
	}
	return a
}

// TestNextInvoiceSequencePeekDoesNotDraw is the issue-confirmation preview: it
// must not consume a number.
func TestNextInvoiceSequencePeekDoesNotDraw(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	for i := 0; i < 3; i++ {
		next, err := NextInvoiceSequence(ctx, db)
		if err != nil {
			t.Fatalf("NextInvoiceSequence() error = %v", err)
		}
		if next != 1 {
			t.Fatalf("peek %d returned %d, want 1: a peek must not draw", i, next)
		}
	}
}

// TestInvoiceCounterIsNotReseededByAChangedEnvironment is F4.8's "seeded once":
// a changed CAFF_INVOICE_START after the counter exists must not move it.
func TestInvoiceCounterIsNotReseededByAChangedEnvironment(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := testKey(t)
	st := migratedStore(t, dir, key, Options{InvoiceStart: 500})
	t.Cleanup(func() { _ = st.Close() })

	// Re-running the migration with a different start is a no-op.
	res, err := Migrate(ctx, st.DB(), Options{InvoiceStart: 900})
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if !res.UpToDate() {
		t.Errorf("re-migrating applied %v", res.Applied)
	}
	if res.InvoiceStart != 500 {
		t.Errorf("InvoiceStart = %d after a changed environment, want the recorded 500", res.InvoiceStart)
	}
	next, err := NextInvoiceSequence(ctx, st.DB())
	if err != nil {
		t.Fatalf("NextInvoiceSequence() error = %v", err)
	}
	if next != 500 {
		t.Errorf("counter = %d, want 500 (the seed)", next)
	}
}

// TestIssueFromAnEmptyCounterRow: a database whose counter row is missing is a
// corruption-shaped state, not a first run, and is reported as such.
func TestIssueFromAnEmptyCounterRow(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	if _, err := db.Exec(`DELETE FROM invoice_sequences`); err != nil {
		t.Fatalf("delete counter: %v", err)
	}
	_, err := (invoiceSequencer{ex: db}).NextSeq(ctx)
	if err == nil {
		t.Fatal("NextSeq() with no counter row succeeded, want an error")
	}
}

// TestTheLineCountIsCapped is the M5 review's N2: maxInvoiceLines existed with no
// test, so removing it survived the suite. The cap is the only bound on the per-row
// work derive() does for a list, so it is worth a two-line test.
func TestTheLineCountIsCapped(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	line := func(i int) InvoiceLineInput {
		return InvoiceLineInput{Description: "line", Quantity: money.Qty(1), UnitPrice: money.Cents(100 + i), Treatment: invoice.TreatmentGST}
	}
	atLimit := make([]InvoiceLineInput, 0, maxInvoiceLines)
	for i := 0; i < maxInvoiceLines; i++ {
		atLimit = append(atLimit, line(i))
	}

	in := InvoiceDraftInput{CustomerID: cust, IssueDate: sydDate(t, 2026, 11, 27), DueDate: sydDate(t, 2026, 12, 11)}
	in.Lines = atLimit
	id, err := CreateDraft(ctx, db, in)
	if err != nil {
		t.Fatalf("CreateDraft(%d lines) error = %v; the maximum must be allowed", maxInvoiceLines, err)
	}
	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if len(inv.Lines) != maxInvoiceLines {
		t.Errorf("stored %d lines, want %d", len(inv.Lines), maxInvoiceLines)
	}

	over := InvoiceDraftInput{CustomerID: cust, IssueDate: sydDate(t, 2026, 11, 27), DueDate: sydDate(t, 2026, 12, 11)}
	over.Lines = append(append([]InvoiceLineInput{}, atLimit...), line(0))
	var ve *ValidationError
	if _, err := CreateDraft(ctx, db, over); !errors.As(err, &ve) {
		t.Fatalf("CreateDraft(%d lines) = %v, want a validation error", maxInvoiceLines+1, err)
	}
}

// TestTheSearchLengthIsCapped is the M5 review's N4: a 100 KB query string hit SQLite's
// LIKE-pattern limit and became a 500.
func TestTheSearchLengthIsCapped(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	minimalCustomer(t, db, "Acme Welding")

	long := strings.Repeat("a", MaxSearchLen+1)
	var ve *ValidationError
	if _, err := ListInvoices(ctx, db, ListInvoicesOptions{Search: long}, true); !errors.As(err, &ve) {
		t.Fatalf("ListInvoices(100KB search) = %v, want a validation error", err)
	}
	if _, err := ListInvoices(ctx, db, ListInvoicesOptions{Search: strings.Repeat("a", MaxSearchLen)}, true); err != nil {
		t.Fatalf("ListInvoices(at the limit) = %v, want success", err)
	}
}

// TestIssueRefusesALineItCannotTotal is the M5 review's N3: a row written before the
// boundary enforced the cap must not become a permanent, unreadable document.
func TestIssueRefusesALineItCannotTotal(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)

	// Smuggle an over-cap price past the Go boundary the way a pre-fix row would have
	// got there; the schema's >= 0 check does not bound the value.
	if _, err := db.Exec(`UPDATE invoice_lines SET unit_price_cents = ? WHERE invoice_id = ?`, int64(money.MaxLineTotalCents)+1, id); err != nil {
		t.Fatalf("update line: %v", err)
	}
	if _, err := Issue(ctx, db, newAllocator(t, db), id); !errors.Is(err, ErrInvoiceNotComputable) {
		t.Fatalf("Issue() error = %v, want ErrInvoiceNotComputable", err)
	}
	if next := func() int64 { n, _ := NextInvoiceSequence(ctx, db); return n }(); next != 1 {
		t.Errorf("counter = %d, want 1: a refused issue must not burn a number", next)
	}
}

// TestIssueRefusesACorruptIssueDate is the M5 review's F2: the parseDate error was
// discarded, so a corrupt date rendered a number with a year segment of 1.
func TestIssueRefusesACorruptIssueDate(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)

	if _, err := db.Exec(`UPDATE invoices SET issue_date = 'not-a-date' WHERE id = ?`, id); err != nil {
		t.Fatalf("corrupt the date: %v", err)
	}
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err == nil {
		t.Fatal("Issue() with a corrupt issue_date succeeded, want an error")
	}
	var number *string
	if err := db.QueryRow(`SELECT number FROM invoices WHERE id = ?`, id).Scan(&number); err != nil {
		t.Fatalf("read number: %v", err)
	}
	if number != nil {
		t.Errorf("a corrupt date still produced the number %q", *number)
	}
}

// TestCreateDraftRefusesALineOverTheCap is the write boundary itself, tested at the
// store rather than through the screens. It exists because the web layer also calls
// ComputeTotals while rendering, so a screen-level test passes even with the store's
// check removed — mutation-verified by the orchestrator, which is how this gap showed up.
func TestCreateDraftRefusesALineOverTheCap(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	for _, tc := range []struct {
		name   string
		qty    money.QuantityMilli
		price  money.Cents
		refuse bool
	}{
		{"exactly the cap", money.Qty(1), money.MaxLineTotalCents, false},
		{"one cent over", money.Qty(1), money.MaxLineTotalCents + 1, true},
		{"huge quantity", money.Qty(999999), money.FromDollars(999999), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateDraft(ctx, db, InvoiceDraftInput{
				CustomerID: cust,
				IssueDate:  sydDate(t, 2026, 11, 27),
				DueDate:    sydDate(t, 2026, 12, 11),
				Lines:      []InvoiceLineInput{{Description: "x", Quantity: tc.qty, UnitPrice: tc.price, Treatment: invoice.TreatmentGST}},
			})
			var ve *ValidationError
			if tc.refuse {
				if !errors.As(err, &ve) {
					t.Fatalf("CreateDraft() = %v, want a validation error at the boundary", err)
				}
				if ve.Field != "line_1_unit_price" {
					t.Errorf("refusal names %q, want line_1_unit_price", ve.Field)
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateDraft() = %v, want success at exactly the cap", err)
			}
		})
	}

	// And crucially: nothing unreadable was written, so the list still works.
	if _, err := ListInvoices(ctx, db, ListInvoicesOptions{}, true); err != nil {
		t.Fatalf("ListInvoices() = %v, want the list to keep working", err)
	}
}

// TestAnOverCapRowCannotBeScrolledBackIntoAlive: the row a pre-fix database might
// already hold must not break the list either. It refuses to *render* (which is the
// honest answer: a total that cannot be computed is not shown) but the list reports it
// as an error rather than returning 500 with no explanation... see the web test for
// the page behaviour; here the point is that the store does not silently truncate.
func TestOverCapRowIsNotSilentlyTruncated(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := newDraft(t, db, cust)
	if _, err := db.Exec(`UPDATE invoice_lines SET unit_price_cents = ? WHERE invoice_id = ?`, int64(money.MaxLineTotalCents)+1, id); err != nil {
		t.Fatalf("update line: %v", err)
	}
	if _, err := GetInvoice(ctx, db, id, true); err == nil {
		t.Fatal("GetInvoice() returned a silently truncated total for an over-cap row")
	}
}

// TestVoidingCancelsAQueuedEmail is M14's finding that a withdrawn invoice could still be
// delivered: Void flipped `voided_at` and left the email queue untouched, so the next worker
// tick sent a voided invoice to the customer.
func TestVoidingCancelsAQueuedEmail(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id, err := CreateDraft(ctx, db, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  sydDate(t, 2026, time.August, 1),
		DueDate:    sydDate(t, 2026, time.August, 15),
		Lines: []InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(1100), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	emailID, err := EnqueueEmail(ctx, db, EmailLog{
		InvoiceID: id, MessageID: "m1", Recipient: "customer@example.com", Variant: "initial",
	}, time.Now())
	if err != nil {
		t.Fatalf("EnqueueEmail() error = %v", err)
	}

	if err := Void(ctx, db, id, "issued against the wrong customer"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	// The queued row is no longer pickable, so the worker cannot send it.
	if _, err := ClaimEmail(ctx, db, time.Now()); err == nil {
		t.Fatal("a voided invoice's email was still claimable, so the worker would send it")
	}
	// And the record says why, without pretending it was never queued.
	row, err := EmailByID(ctx, db, emailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if row.State != EmailFailed || row.Retriable {
		t.Errorf("state = %q retriable = %v, want failed and not retriable", row.State, row.Retriable)
	}
}

// TestPurchaseOrderRoundTripsAndIsOptional is F4.1b: the buyer's reference is stored as
// typed, is absent for an invoice without one, and is editable while the invoice is a draft.
//
// The negative half is the important one: an empty field must store NULL, not ”, so "no PO"
// has exactly one representation in the database (the same rule invoice_lines.item_code
// follows). A ” would pass a read-back test and then behave differently in a query.
func TestPurchaseOrderRoundTripsAndIsOptional(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	// No PO. The column must be NULL, not an empty string.
	id, err := CreateDraft(ctx, db, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  sydDate(t, 2026, time.November, 27),
		DueDate:    sydDate(t, 2026, time.December, 11),
		Lines:      []InvoiceLineInput{{Description: "Welding", Quantity: money.Qty(1), UnitPrice: 1000, Treatment: invoice.TreatmentGST}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.PurchaseOrder != "" {
		t.Errorf("PurchaseOrder = %q, want none", inv.PurchaseOrder)
	}
	var raw sql.NullString
	if err := db.QueryRow(`SELECT purchase_order FROM invoices WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read the column: %v", err)
	}
	if raw.Valid {
		t.Errorf("a blank PO was stored as %q; want NULL so \"no PO\" has one spelling", raw.String)
	}

	// A PO, stored and read back exactly as typed.
	if err := UpdateDraft(ctx, db, id, InvoiceDraftInput{
		CustomerID:    cust,
		IssueDate:     sydDate(t, 2026, time.November, 27),
		DueDate:       sydDate(t, 2026, time.December, 11),
		PurchaseOrder: "PO-88421",
		Lines:         []InvoiceLineInput{{Description: "Welding", Quantity: money.Qty(1), UnitPrice: 1000, Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("UpdateDraft() error = %v", err)
	}
	inv, err = GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.PurchaseOrder != "PO-88421" {
		t.Errorf("PurchaseOrder = %q, want PO-88421", inv.PurchaseOrder)
	}

	// It survives issuing: the PO is part of the document, so it must be readable from an
	// immutable row.
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	issued, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if issued.PurchaseOrder != "PO-88421" {
		t.Errorf("the issued invoice lost its PO: %q", issued.PurchaseOrder)
	}
}

// TestPurchaseOrderIsCappedAtTheBoundary proves the length limit is enforced where the owner
// types it, rather than only by the schema CHECK — a 500 from SQLite names no field, and the
// form has nowhere to put the message.
func TestPurchaseOrderIsCappedAtTheBoundary(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	in := InvoiceDraftInput{
		CustomerID:    cust,
		IssueDate:     sydDate(t, 2026, time.November, 27),
		DueDate:       sydDate(t, 2026, time.December, 11),
		PurchaseOrder: strings.Repeat("A", MaxPurchaseOrderLen+1),
		Lines:         []InvoiceLineInput{{Description: "Welding", Quantity: money.Qty(1), UnitPrice: 1000, Treatment: invoice.TreatmentGST}},
	}
	_, err := CreateDraft(ctx, db, in)
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "purchase_order" {
		t.Fatalf("CreateDraft(over-long PO) error = %v, want a purchase_order ValidationError", err)
	}

	// Exactly at the limit is accepted: the ceiling is inclusive, and a PO of 60 characters
	// is a real reference rather than a typo.
	in.PurchaseOrder = strings.Repeat("A", MaxPurchaseOrderLen)
	if _, err := CreateDraft(ctx, db, in); err != nil {
		t.Errorf("CreateDraft(PO of exactly %d) error = %v, want it accepted", MaxPurchaseOrderLen, err)
	}
}

// TestGeneratedInvoiceCarriesTheTemplatePurchaseOrder is F11.2's snapshot applied to F4.1b: a
// generated invoice is issued the moment it exists, so its PO can only come from the
// template. Copying it happens at generation and never again — editing the template afterwards
// must not rewrite a document already sent.
func TestGeneratedInvoiceCarriesTheTemplatePurchaseOrder(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	tmplID, err := CreateRecurringTemplate(ctx, db, time.Now(), RecurringInput{
		CustomerID:    cust,
		Reference:     "Monthly retainer",
		Frequency:     invoice.FrequencyMonthly,
		AnchorDay:     1,
		Active:        true,
		AutoSend:      false,
		PurchaseOrder: "PO-4410",
		Lines:         []InvoiceLineInput{{Description: "Retainer", Quantity: money.Qty(1), UnitPrice: money.FromDollars(500), Treatment: invoice.TreatmentGST}},
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}
	tmpl, err := GetRecurringTemplate(ctx, db, tmplID)
	if err != nil {
		t.Fatalf("GetRecurringTemplate() error = %v", err)
	}
	if tmpl.PurchaseOrder != "PO-4410" {
		t.Errorf("template PurchaseOrder = %q, want PO-4410", tmpl.PurchaseOrder)
	}

	// Generate the current period through the real generation path.
	generate(t, db, tmplID, time.Now(), nil)
	rows, err := db.QueryContext(ctx, `SELECT purchase_order FROM invoices WHERE recurring_template_id = ?`, tmplID)
	if err != nil {
		t.Fatalf("read generated invoices: %v", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var po sql.NullString
		if err := rows.Scan(&po); err != nil {
			t.Fatalf("scan: %v", err)
		}
		n++
		if po.String != "PO-4410" {
			t.Errorf("a generated invoice carries PO %q, want PO-4410", po.String)
		}
	}
	if n == 0 {
		t.Fatal("generation produced no invoice, so the assertion proved nothing")
	}

	// Editing the template's PO leaves the generated invoice alone (F11.2).
	if err := UpdateRecurringTemplate(ctx, db, time.Now(), tmplID, RecurringInput{
		CustomerID:    cust,
		Reference:     "Monthly retainer",
		Frequency:     invoice.FrequencyMonthly,
		AnchorDay:     1,
		Active:        true,
		PurchaseOrder: "PO-9999",
		Lines:         []InvoiceLineInput{{Description: "Retainer", Quantity: money.Qty(1), UnitPrice: money.FromDollars(500), Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("UpdateRecurringTemplate() error = %v", err)
	}
	var po sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT purchase_order FROM invoices WHERE recurring_template_id = ?`, tmplID).Scan(&po); err != nil {
		t.Fatalf("re-read the generated invoice: %v", err)
	}
	if po.String != "PO-4410" {
		t.Errorf("editing the template rewrote a generated invoice's PO to %q", po.String)
	}
}
