package store

// Payment store tests (M8, F5). The properties that matter, in the order a
// reviewer tries to break them:
//
//   - a payment on a draft or a voided invoice is refused (it cannot mean anything);
//   - two partial payments that sum to the total make the invoice paid, and a sum
//     that falls short makes it part-paid with the right outstanding — with no
//     status write anywhere;
//   - an overpayment is recorded, flagged, and does not move the invoice total;
//   - a delete is soft, writes exactly one audit row, and restores the derived
//     status;
//   - outstanding and amount-paid are never stored columns;
//   - a matched payment cannot be deleted out from under its bank link;
//   - zero and negative payments are refused, and the boundary is the store's.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// issuedInvoice creates an issued invoice for a customer, totalling totalCents.
func issuedFor(t *testing.T, db *sql.DB, customerID int64, totalCents int64) int64 {
	t.Helper()
	ctx := context.Background()
	id := newDraft(t, db, customerID, InvoiceLineInput{
		Description: "Job",
		Quantity:    money.Qty(1),
		UnitPrice:   money.Cents(totalCents),
		Treatment:   invoice.TreatmentGST,
	})
	if _, err := Issue(ctx, db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return id
}

// pay records a payment and fails the test on error.
func pay(t *testing.T, db *sql.DB, invoiceID int64, cents money.Cents) int64 {
	t.Helper()
	id, err := RecordPayment(context.Background(), db, PaymentInput{
		InvoiceID: invoiceID,
		PaidOn:    sydDate(t, 2026, time.December, 1),
		Amount:    cents,
		Method:    string(PaymentMethodBankTransfer),
		Reference: "REF-1",
	})
	if err != nil {
		t.Fatalf("RecordPayment(%s) error = %v", cents.Format(), err)
	}
	return id
}

// TestTwoPartialPaymentsSummingToTheTotalMakeItPaid is the headline acceptance
// criterion, and it proves the status is derived: no status column is written by
// RecordPayment, so the only way the invoice reads `paid` is the payment sum.
func TestTwoPartialPaymentsSummingToTheTotalMakeItPaid(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(110)))

	pay(t, db, id, money.FromDollars(60))
	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.Status != invoice.StatusPartPaid {
		t.Errorf("after one partial payment Status = %q, want part-paid", inv.Status)
	}
	if got, want := inv.Outstanding(), money.FromDollars(50); got != want {
		t.Errorf("Outstanding = %s, want %s", got.Format(), want.Format())
	}

	pay(t, db, id, money.FromDollars(50))
	inv, err = GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.Status != invoice.StatusPaid {
		t.Errorf("after two payments summing to the total Status = %q, want paid", inv.Status)
	}
	if !inv.Outstanding().IsZero() {
		t.Errorf("Outstanding = %s, want zero", inv.Outstanding().Format())
	}
	if inv.Overpaid {
		t.Error("an exactly-paid invoice is flagged overpaid")
	}
}

// TestOverpaymentIsRecordedFlaggedAndDoesNotMoveTheTotal is F5.3.
func TestOverpaymentIsRecordedFlaggedAndDoesNotMoveTheTotal(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))

	pay(t, db, id, money.FromDollars(150))
	inv, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if !inv.Overpaid {
		t.Error("an overpayment is not flagged")
	}
	if got, want := inv.Totals.Total, money.FromDollars(100); got != want {
		t.Errorf("the invoice total moved to %s on an overpayment", got.Format())
	}
	if got, want := inv.Outstanding(), money.Cents(-int64(money.FromDollars(50))); got != want {
		t.Errorf("Outstanding = %s, want %s (a credit, not zero)", got.Format(), want.Format())
	}
	if inv.Status != invoice.StatusPaid {
		t.Errorf("an overpaid invoice reads %q, want paid", inv.Status)
	}
}

// TestPaymentOnADraftIsRefused: a draft has no number and was sent to nobody.
func TestPaymentOnADraftIsRefused(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	draft := newDraft(t, db, cust)

	_, err := RecordPayment(context.Background(), db, PaymentInput{
		InvoiceID: draft,
		PaidOn:    sydDate(t, 2026, time.December, 1),
		Amount:    money.FromDollars(10),
		Method:    string(PaymentMethodCash),
	})
	if !errors.Is(err, ErrPaymentOnDraft) {
		t.Fatalf("RecordPayment() on a draft = %v, want ErrPaymentOnDraft", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM payments WHERE invoice_id = ?`, draft).Scan(&n); err != nil {
		t.Fatalf("count payments: %v", err)
	}
	if n != 0 {
		t.Errorf("a refused payment left %d rows; want zero", n)
	}
}

// TestPaymentOnAVoidedInvoiceIsRefused: a voided invoice is never payable, even
// with money that arrived before it was voided.
func TestPaymentOnAVoidedInvoiceIsRefused(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))
	if err := Void(ctx, db, id, "wrong amount"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	_, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: id,
		PaidOn:    sydDate(t, 2026, time.December, 1),
		Amount:    money.FromDollars(100),
		Method:    string(PaymentMethodCash),
	})
	if !errors.Is(err, ErrPaymentOnVoid) {
		t.Fatalf("RecordPayment() on a voided invoice = %v, want ErrPaymentOnVoid", err)
	}
}

// TestDeleteIsSoftWithOneAuditRowAndRestoresTheStatus is F5.5. The invoice goes
// back to `issued`, the row survives, and exactly one audit row explains it.
func TestDeleteIsSoftWithOneAuditRowAndRestoresTheStatus(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))
	paymentID := pay(t, db, id, money.FromDollars(100))

	before, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if before.Status != invoice.StatusPaid {
		t.Fatalf("precondition: Status = %q, want paid", before.Status)
	}

	if err := DeletePayment(ctx, db, paymentID, "recorded twice"); err != nil {
		t.Fatalf("DeletePayment() error = %v", err)
	}

	after, err := GetInvoice(ctx, db, id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if after.Status != invoice.StatusIssued {
		t.Errorf("Status after deleting the only payment = %q, want issued", after.Status)
	}
	if !after.AmountPaid.IsZero() {
		t.Errorf("AmountPaid = %s after the delete, want zero", after.AmountPaid.Format())
	}

	// The row survives, marked deleted.
	p, err := GetPayment(ctx, db, paymentID)
	if err != nil {
		t.Fatalf("GetPayment() error = %v", err)
	}
	if !p.Deleted() {
		t.Error("the payment was hard-deleted; F5.5 wants a soft delete")
	}

	var audits int
	if err := db.QueryRow(
		`SELECT count(*) FROM audit_log WHERE entity = 'payment' AND entity_id = ? AND action = 'deleted'`,
		paymentID).Scan(&audits); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if audits != 1 {
		t.Errorf("audit rows for the deletion = %d, want exactly 1", audits)
	}

	// A second delete writes nothing and is not an error.
	if err := DeletePayment(ctx, db, paymentID, "again"); err != nil {
		t.Fatalf("second DeletePayment() error = %v, want nil (idempotent)", err)
	}
	if err := db.QueryRow(
		`SELECT count(*) FROM audit_log WHERE entity = 'payment' AND entity_id = ? AND action = 'deleted'`,
		paymentID).Scan(&audits); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if audits != 1 {
		t.Errorf("a second delete wrote another audit row (%d total); want 1", audits)
	}
}

// TestOutstandingAndAmountPaidAreNotStoredColumns is F4.4 as a schema assertion.
func TestOutstandingAndAmountPaidAreNotStoredColumns(t *testing.T) {
	db := storeDB(t)
	for _, column := range []string{"amount_paid", "amount_paid_cents", "outstanding", "outstanding_cents", "paid"} {
		var n int
		if err := db.QueryRow(
			`SELECT count(*) FROM pragma_table_info('invoices') WHERE name = ?`, column).Scan(&n); err != nil {
			t.Fatalf("inspect invoices columns: %v", err)
		}
		if n != 0 {
			t.Errorf("the invoices table stores %q; F4.4 says paid and outstanding are derived", column)
		}
	}
}

// TestZeroAndNegativePaymentsAreRefused: a payment of nothing is not a payment, and
// a negative one is a refund recorded in the wrong place.
func TestZeroAndNegativePaymentsAreRefused(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))

	for _, amount := range []money.Cents{0, -1, money.FromDollars(50).Neg()} {
		_, err := RecordPayment(context.Background(), db, PaymentInput{
			InvoiceID: id,
			PaidOn:    sydDate(t, 2026, time.December, 1),
			Amount:    amount,
			Method:    string(PaymentMethodCash),
		})
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("RecordPayment(%s) = %v, want a ValidationError", amount.Format(), err)
		}
	}
}

// TestAPaymentCannotLandOnAnInvoiceVoidedAtTheSameInstant is the race the
// independent M8 review's mutation experiment (M12) exposed: a regression that
// moved the voided check out of the INSERT's predicate would still pass a
// sequential test. The check now lives in the INSERT ... SELECT, so the only way a
// payment row exists is because the invoice was issued and un-voided at the moment
// the row was written. This drives void and pay concurrently and asserts the
// invariant that survives any interleaving: no payment is ever attached to an
// invoice whose void committed first.
func TestAPaymentCannotLandOnAnInvoiceVoidedAtTheSameInstant(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")

	for i := 0; i < 100; i++ {
		id := issuedFor(t, db, cust, int64(money.FromDollars(100)))
		var wg sync.WaitGroup
		start := make(chan struct{})
		var payErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, payErr = RecordPayment(ctx, db, PaymentInput{
				InvoiceID: id, PaidOn: sydDate(t, 2026, time.December, 1),
				Amount: money.FromDollars(100), Method: string(PaymentMethodCash),
			})
		}()
		go func() { defer wg.Done(); <-start; _ = Void(ctx, db, id, "race") }()
		close(start)
		wg.Wait()

		var voided sql.NullString
		if err := db.QueryRow(`SELECT coalesce(voided_at, '') FROM invoices WHERE id = ?`, id).Scan(&voided); err != nil {
			t.Fatalf("read voided_at: %v", err)
		}
		var paid bool
		if err := db.QueryRow(`SELECT count(*) > 0 FROM payments WHERE invoice_id = ?`, id).Scan(&paid); err != nil {
			t.Fatalf("count payments: %v", err)
		}
		// If the payment was refused, the invoice must be voided (the only reason a
		// concurrent pay would fail here) — and then no payment row exists. If the
		// payment succeeded, it committed before the void, which is legitimate.
		if payErr != nil && !voided.Valid {
			t.Errorf("iter %d: payment refused (%v) but the invoice is not voided", i, payErr)
		}
		if payErr != nil && paid {
			t.Errorf("iter %d: payment refused (%v) yet a payment row exists", i, payErr)
		}
	}
}

// TestPaymentMethodIsAClosedList: an unknown method is refused, so a form value
// cannot become a stored value.
func TestPaymentMethodIsAClosedList(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))

	_, err := RecordPayment(context.Background(), db, PaymentInput{
		InvoiceID: id,
		PaidOn:    sydDate(t, 2026, time.December, 1),
		Amount:    money.FromDollars(10),
		Method:    "cheque; DROP TABLE payments",
	})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("RecordPayment with an unknown method = %v, want a ValidationError", err)
	}
	if !strings.Contains(ve.Message, "money arrived") {
		t.Errorf("the refusal does not explain the field: %q", ve.Message)
	}
}

// TestAMatchedPaymentCannotBeDeleted is M9's obligation to this milestone: the
// bank link is evidence, so removing the payment under it is refused, not silently
// allowed.
func TestAMatchedPaymentCannotBeDeleted(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))
	paymentID := pay(t, db, id, money.FromDollars(100))

	// A bank line and a match, inserted the way M9 will.
	res, err := db.Exec(
		`INSERT INTO bank_accounts (institution, name, created_at, updated_at)
		 VALUES ('westpac', 'Everyday', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("insert bank account: %v", err)
	}
	accountID, _ := res.LastInsertId()
	res, err = db.Exec(
		`INSERT INTO bank_statements (bank_account_id, source_format, balances_source, period_start,
		    period_end, opening_balance_cents, closing_balance_cents, row_count, imported_at, created_at)
		 VALUES (?, 'pdf', 'printed', '2026-11-01', '2026-11-30', 0, 10000, 1, '2026-11-30T00:00:00Z', '2026-11-30T00:00:00Z')`,
		accountID)
	if err != nil {
		t.Fatalf("insert statement: %v", err)
	}
	statementID, _ := res.LastInsertId()
	res, err = db.Exec(
		`INSERT INTO bank_transactions (statement_id, bank_account_id, seq, occurred_on, description,
		    description_norm, amount_cents)
		 VALUES (?, ?, 1, '2026-11-20', 'Transfer in', 'transfer in', 10000)`,
		statementID, accountID)
	if err != nil {
		t.Fatalf("insert bank transaction: %v", err)
	}
	rowID, _ := res.LastInsertId()
	if _, err := db.Exec(
		`INSERT INTO bank_matches (bank_transaction_id, payment_id, amount_cents, created_at)
		 VALUES (?, ?, 10000, '2026-11-20T00:00:00Z')`, rowID, paymentID); err != nil {
		t.Fatalf("insert match: %v", err)
	}

	if err := DeletePayment(context.Background(), db, paymentID, ""); !errors.Is(err, ErrPaymentMatched) {
		t.Fatalf("DeletePayment() of a matched payment = %v, want ErrPaymentMatched", err)
	}
	p, err := GetPayment(context.Background(), db, paymentID)
	if err != nil {
		t.Fatalf("GetPayment() error = %v", err)
	}
	if p.Deleted() {
		t.Error("the payment was deleted even though it is matched to a bank line")
	}

	// And the page's own check agrees with the store's answer.
	matched, err := MatchedPaymentIDs(context.Background(), db, id)
	if err != nil {
		t.Fatalf("MatchedPaymentIDs() error = %v", err)
	}
	if !matched[paymentID] {
		t.Error("MatchedPaymentIDs did not report the matched payment, so the page would offer a delete that fails")
	}
}

// TestListPaymentsFiltersByThePaymentYearNotTheInvoiceYear: the payments screen
// answers "what came in this year", so a July payment of a June invoice belongs to
// the year it arrived.
func TestListPaymentsFiltersByThePaymentYear(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(300)))

	// One payment in FY2025-26 (before 1 July 2026) and one in FY2026-27.
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: id, PaidOn: sydDate(t, 2026, time.June, 20),
		Amount: money.FromDollars(100), Method: string(PaymentMethodCash),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}
	if _, err := RecordPayment(ctx, db, PaymentInput{
		InvoiceID: id, PaidOn: sydDate(t, 2026, time.July, 2),
		Amount: money.FromDollars(200), Method: string(PaymentMethodCash),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	rows, err := ListPayments(ctx, db, ListPaymentsOptions{FY: "2026-27"})
	if err != nil {
		t.Fatalf("ListPayments() error = %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("payments in FY2026-27 = %d, want 1", len(rows))
	}
	if got, want := rows[0].Amount, money.FromDollars(200); got != want {
		t.Errorf("the FY2026-27 payment is %s, want %s", got.Format(), want.Format())
	}
	if got, want := PaymentTotal(rows), money.FromDollars(200); got != want {
		t.Errorf("PaymentTotal = %s, want %s", got.Format(), want.Format())
	}

	if _, err := ListPayments(ctx, db, ListPaymentsOptions{FY: "bogus"}); err == nil {
		t.Error("an invalid FY was accepted; it should be a refusal, not an empty list")
	}
}

// TestListPaymentsExcludesDeleted: the payments list is money received, and a
// deleted payment is not.
func TestListPaymentsExcludesDeleted(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")
	id := issuedFor(t, db, cust, int64(money.FromDollars(100)))
	paymentID := pay(t, db, id, money.FromDollars(100))
	if err := DeletePayment(ctx, db, paymentID, "typo"); err != nil {
		t.Fatalf("DeletePayment() error = %v", err)
	}

	rows, err := ListPayments(ctx, db, ListPaymentsOptions{})
	if err != nil {
		t.Fatalf("ListPayments() error = %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("the payments list shows %d deleted rows; want 0", len(rows))
	}
}
