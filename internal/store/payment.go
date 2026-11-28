package store

// Payment storage (F5): money received against one invoice.
//
// Four rules shape this file, and each one is a way an invoicing system loses
// someone's money:
//
//  1. **Nothing is stored that can be derived** (F4.4). There is no `amount_paid`
//     or `outstanding` column anywhere; the invoice's paid total is a SUM over the
//     non-deleted payments in `invoiceColumns`, and the status comes from
//     internal/invoice. That is why recording a payment moves an invoice from
//     `issued` to `part-paid`/`paid` without a single status write (F4.5) — there
//     is nothing to keep in step.
//  2. **A payment is refused where it cannot mean anything.** A draft has no
//     number and was never sent to anyone, so money "against" it is money against
//     a page nobody saw; a voided invoice is not payable at all
//     (internal/invoice/status.go puts Void first). Both refusals are stated in the
//     same transaction as the insert, so an invoice voided a moment ago cannot
//     quietly acquire a payment.
//  3. **Deleting a payment is a soft delete with an audit row in the same
//     transaction** (F5.5). It changes what the customer owes, so "it never
//     existed" is the wrong record. Writing the audit row here rather than in the
//     handler is deliberate: a crash between the delete and a follow-up INSERT
//     would leave the balance changed and no explanation.
//  4. **A payment that is linked to a bank line is not deletable.** The link is
//     evidence that the money arrived (M9, ADR-010); deleting the payment would
//     leave a statement line matched to something that is not counted, which is
//     exactly the "bank says yes, books say no" contradiction this app refuses to
//     create. Un-match first, then delete.
//
// Amounts are money.Cents end to end (ADR-006). No float appears in this file, and
// internal/money's float test scans it.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// PaymentMethod is how the money arrived (F5.1). The schema has the same closed
// list in a CHECK, so a new method is a migration and not a typo in a form.
type PaymentMethod string

const (
	PaymentMethodBankTransfer PaymentMethod = "bank-transfer"
	PaymentMethodCash         PaymentMethod = "cash"
	PaymentMethodCard         PaymentMethod = "card"
	PaymentMethodOther        PaymentMethod = "other"
)

// paymentMethods is the allow-list. S9's rule applies to values as well as to
// columns: a form value never becomes a stored value or a SQL keyword unchecked.
var paymentMethods = map[PaymentMethod]bool{
	PaymentMethodBankTransfer: true,
	PaymentMethodCash:         true,
	PaymentMethodCard:         true,
	PaymentMethodOther:        true,
}

// ParsePaymentMethod turns a form value into one of the four methods.
func ParsePaymentMethod(s string) (PaymentMethod, error) {
	m := PaymentMethod(strings.TrimSpace(s))
	if !paymentMethods[m] {
		return "", &ValidationError{Field: "method", Message: "Choose how the money arrived."}
	}
	return m, nil
}

// Label is what the screen shows: "Bank transfer", not "bank-transfer".
func (m PaymentMethod) Label() string {
	switch m {
	case PaymentMethodBankTransfer:
		return "Bank transfer"
	case PaymentMethodCash:
		return "Cash"
	case PaymentMethodCard:
		return "Card"
	case PaymentMethodOther:
		return "Other"
	}
	return string(m)
}

// Refusal reasons. They are named so a handler can turn each into a sentence
// instead of showing a 500 for an expected state.
var (
	// ErrPaymentOnDraft means the invoice has no number yet, so there is nothing
	// to have paid.
	ErrPaymentOnDraft = errors.New("store: a draft cannot take a payment; issue the invoice first")
	// ErrPaymentOnVoid means the invoice was cancelled. A voided invoice is never
	// payable, whatever was paid against it before it was voided.
	ErrPaymentOnVoid = errors.New("store: a voided invoice is not payable")
	// ErrPaymentMatched means the payment is linked to a bank statement line, so
	// deleting it would break a match rather than undo a mistake.
	ErrPaymentMatched = errors.New("store: this payment is matched to a bank line; un-match it first")
)

// Payment is one row of the payments table.
//
// DeletedAt is kept rather than the row being removed (F5.5). A deleted payment
// is never counted by any total, but it is still readable, because "this invoice
// used to say paid" needs an answer.
type Payment struct {
	ID        int64
	InvoiceID int64
	// PaidOn is a calendar date at midnight Sydney: the day the money arrived.
	PaidOn    time.Time
	Amount    money.Cents
	Method    PaymentMethod
	Reference string
	Notes     string
	DeletedAt time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Deleted reports that the payment was soft-deleted (F5.5) and is not counted.
func (p Payment) Deleted() bool { return !p.DeletedAt.IsZero() }

// PaymentInput is the writable shape. Method is the raw form value so the store
// validates it against its own closed list rather than trusting the caller.
type PaymentInput struct {
	InvoiceID int64
	PaidOn    time.Time
	Amount    money.Cents
	Method    string
	Reference string
	Notes     string
}

// Payment field limits. A reference is what the bank printed, so it is short; the
// notes are for the owner's explanation of an oddity.
const (
	maxPaymentReferenceLen = 200
	maxPaymentNotesLen     = 2000
)

// validatePayment checks an input at the boundary and names the field the form
// uses. A payment of zero or less is refused: the schema refuses it too, and a
// negative payment would be a refund recorded in the wrong place.
func validatePayment(in PaymentInput) (PaymentMethod, error) {
	if in.PaidOn.IsZero() {
		return "", &ValidationError{Field: "paid_on", Message: "A payment needs the date it arrived."}
	}
	switch {
	case in.Amount.IsZero():
		return "", &ValidationError{Field: "amount", Message: "Enter the amount that arrived."}
	case in.Amount.IsNegative():
		return "", &ValidationError{Field: "amount", Message: "A payment cannot be negative. To correct a payment, delete it and record the right one."}
	}
	// The same ceiling as an invoice line: $10 billion is far beyond any real
	// payment and leaves the column sum six orders of magnitude of headroom before
	// an int64 cent total could wrap.
	if err := in.Amount.CheckLineTotal(); err != nil {
		return "", &ValidationError{Field: "amount", Message: fmt.Sprintf("That is over the %s limit for one payment.", money.MaxLineTotalCents.Format())}
	}
	method, err := ParsePaymentMethod(in.Method)
	if err != nil {
		return "", err
	}
	if len(in.Reference) > maxPaymentReferenceLen {
		return "", &ValidationError{Field: "reference", Message: fmt.Sprintf("A reference must be %d characters or fewer.", maxPaymentReferenceLen)}
	}
	if len(in.Notes) > maxPaymentNotesLen {
		return "", &ValidationError{Field: "notes", Message: fmt.Sprintf("Notes must be %d characters or fewer.", maxPaymentNotesLen)}
	}
	return method, nil
}

// RecordPayment inserts a payment against an issued invoice.
//
// The invoice's state is enforced by the INSERT, not by a read before it: the
// INSERT ... SELECT only produces a row when the invoice is issued and not voided.
// That is the same rule F4.7 uses for every invoice write — state the condition in
// the statement rather than trusting a check the code is meant to have performed —
// and it means a regression that moved a pre-flight read out of the transaction
// still could not land a payment on a voided invoice.
//
// When the INSERT produces no row, the state is read *in the same transaction*
// only to name the reason (draft, voided, missing), so the handler can say which.
func RecordPayment(ctx context.Context, db *sql.DB, in PaymentInput) (int64, error) {
	method, err := validatePayment(in)
	if err != nil {
		return 0, err
	}

	var id int64
	err = inTx(ctx, db, func(ex execer) error {
		now := formatTime(time.Now())
		res, err := ex.ExecContext(ctx,
			`INSERT INTO payments (invoice_id, paid_on, amount_cents, method, reference, notes, created_at, updated_at)
			 SELECT i.id, ?, ?, ?, ?, ?, ?, ?
			   FROM invoices i
			  WHERE i.id = ? AND i.issued_at IS NOT NULL AND i.voided_at IS NULL`,
			formatDate(in.PaidOn), int64(in.Amount), string(method),
			orNull(in.Reference), orNull(in.Notes), now, now, in.InvoiceID)
		if err != nil {
			return fmt.Errorf("store: record payment: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: record payment: %w", err)
		}
		if n == 0 {
			// No row: say why. The reason is read here, inside the same
			// transaction, so it cannot disagree with the INSERT's predicate.
			var issuedAt, voidedAt sql.NullString
			rerr := ex.QueryRowContext(ctx, `SELECT issued_at, voided_at FROM invoices WHERE id = ?`, in.InvoiceID).
				Scan(&issuedAt, &voidedAt)
			if errors.Is(rerr, sql.ErrNoRows) {
				return ErrNotFound
			}
			if rerr != nil {
				return fmt.Errorf("store: read the invoice after a refused payment: %w", rerr)
			}
			switch {
			case voidedAt.Valid:
				return ErrPaymentOnVoid
			default:
				return ErrPaymentOnDraft
			}
		}
		id, err = res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: record payment: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// paymentColumns is the SELECT list, in the order scanPayment reads it.
const paymentColumns = `SELECT id, invoice_id, paid_on, amount_cents, method,
       coalesce(reference, ''), coalesce(notes, ''), coalesce(deleted_at, ''),
       created_at, updated_at
  FROM payments`

func scanPayment(row rowScanner) (Payment, error) {
	var (
		p                  Payment
		paidOn             string
		method             string
		deletedAt          string
		createdAt, updated string
		amount             int64
	)
	if err := row.Scan(&p.ID, &p.InvoiceID, &paidOn, &amount, &method,
		&p.Reference, &p.Notes, &deletedAt, &createdAt, &updated); err != nil {
		return Payment{}, err
	}
	p.Amount, p.Method = money.Cents(amount), PaymentMethod(method)
	p.DeletedAt = parseTime(deletedAt)
	p.CreatedAt, p.UpdatedAt = parseTime(createdAt), parseTime(updated)

	var err error
	if p.PaidOn, err = parseDate(paidOn); err != nil {
		return Payment{}, err
	}
	return p, nil
}

// GetPayment reads one payment, including a deleted one, because the delete
// handler has to report what it removed.
func GetPayment(ctx context.Context, db *sql.DB, id int64) (Payment, error) {
	p, err := scanPayment(db.QueryRowContext(ctx, paymentColumns+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Payment{}, ErrNotFound
	}
	if err != nil {
		return Payment{}, fmt.Errorf("store: read payment: %w", err)
	}
	return p, nil
}

// ListPaymentsForInvoice returns every payment against an invoice, newest first,
// deleted rows included: the invoice page shows a deleted payment as deleted
// rather than pretending it never happened (F5.5).
func ListPaymentsForInvoice(ctx context.Context, db *sql.DB, invoiceID int64) ([]Payment, error) {
	rows, err := db.QueryContext(ctx,
		paymentColumns+` WHERE invoice_id = ? ORDER BY paid_on DESC, id DESC`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("store: list payments: %w", err)
	}
	defer rows.Close()

	var out []Payment
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan payment: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PaymentRow is one line of the payments screen: the payment plus what it is for.
// A payment list without an invoice number is a list of amounts, which is not
// something anyone can check against a bank statement.
type PaymentRow struct {
	Payment
	InvoiceNumber string
	CustomerID    int64
	CustomerName  string
}

// ListPaymentsOptions filters the payments screen.
type ListPaymentsOptions struct {
	// FY filters by the financial year of the payment date ("2026-27"), not of the
	// invoice: the question this screen answers is "what came in this year".
	FY     string
	Search string
	// Limit caps the page. Zero means every row, which is honest at this scale.
	Limit int
}

// ListPayments returns payments matching opts, newest first. Deleted payments are
// excluded: this screen is money received, and a deleted payment is not money
// received. It is still on the invoice page and in the audit log.
func ListPayments(ctx context.Context, db *sql.DB, opts ListPaymentsOptions) ([]PaymentRow, error) {
	query := `SELECT p.id, p.invoice_id, p.paid_on, p.amount_cents, p.method,
       coalesce(p.reference, ''), coalesce(p.notes, ''), coalesce(p.deleted_at, ''),
       p.created_at, p.updated_at,
       coalesce(i.number, ''), coalesce(c.id, 0), coalesce(c.name, '')
  FROM payments p
  JOIN invoices i ON i.id = p.invoice_id
  LEFT JOIN customers c ON c.id = i.customer_id
 WHERE p.deleted_at IS NULL`
	var args []any
	if opts.FY != "" {
		start, end, err := invoice.FYBounds(opts.FY)
		if err != nil {
			return nil, &ValidationError{Field: "fy", Message: "That is not a financial year."}
		}
		query += ` AND p.paid_on BETWEEN ? AND ?`
		args = append(args, formatDate(start), formatDate(end))
	}
	if s := strings.TrimSpace(opts.Search); s != "" {
		if len(s) > MaxSearchLen {
			return nil, &ValidationError{Field: "q", Message: fmt.Sprintf("Search must be %d characters or fewer.", MaxSearchLen)}
		}
		pattern := "%" + escapeLike(s) + "%"
		query += ` AND (i.number LIKE ? ESCAPE '\' OR c.name LIKE ? ESCAPE '\' OR p.reference LIKE ? ESCAPE '\')`
		args = append(args, pattern, pattern, pattern)
	}
	query += ` ORDER BY p.paid_on DESC, p.id DESC`
	if opts.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, opts.Limit)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list payments: %w", err)
	}
	defer rows.Close()

	var out []PaymentRow
	for rows.Next() {
		var (
			row                PaymentRow
			paidOn             string
			method             string
			deletedAt          string
			createdAt, updated string
			amount             int64
		)
		if err := rows.Scan(&row.ID, &row.InvoiceID, &paidOn, &amount, &method,
			&row.Reference, &row.Notes, &deletedAt, &createdAt, &updated,
			&row.InvoiceNumber, &row.CustomerID, &row.CustomerName); err != nil {
			return nil, fmt.Errorf("store: scan payment row: %w", err)
		}
		row.Amount, row.Method = money.Cents(amount), PaymentMethod(method)
		row.DeletedAt = parseTime(deletedAt)
		row.CreatedAt, row.UpdatedAt = parseTime(createdAt), parseTime(updated)
		if row.PaidOn, err = parseDate(paidOn); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// PaymentTotal sums a list of payments. It is a function rather than a SQL total
// so the payments screen and any future report cannot add them up differently.
func PaymentTotal(rows []PaymentRow) money.Cents {
	var total money.Cents
	for _, r := range rows {
		total = total.Add(r.Amount)
	}
	return total
}

// DeletePayment soft-deletes a payment and writes its audit row, in one
// transaction (F5.5).
//
// A second delete of the same row is not an error: it wrote nothing and changed
// nothing, and a double-click should not produce a red box. A payment that does
// not exist is ErrNotFound, and one that is matched to a bank line is refused
// (ErrPaymentMatched) rather than silently breaking the match.
func DeletePayment(ctx context.Context, db *sql.DB, id int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > maxPaymentNotesLen {
		return &ValidationError{Field: "reason", Message: fmt.Sprintf("The reason must be %d characters or fewer.", maxPaymentNotesLen)}
	}

	return inTx(ctx, db, func(ex execer) error {
		var (
			payment   Payment
			paidOn    string
			method    string
			deletedAt string
			createdAt string
			updatedAt string
			amount    int64
			matches   int
		)
		err := ex.QueryRowContext(ctx,
			`SELECT id, invoice_id, paid_on, amount_cents, method, coalesce(deleted_at, ''),
			        created_at, updated_at
			   FROM payments WHERE id = ?`, id).
			Scan(&payment.ID, &payment.InvoiceID, &paidOn, &amount, &method, &deletedAt, &createdAt, &updatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: read payment to delete: %w", err)
		}
		if deletedAt != "" {
			// Already deleted: nothing to write, and no second audit row.
			return nil
		}
		payment.Amount, payment.Method = money.Cents(amount), PaymentMethod(method)

		if err := ex.QueryRowContext(ctx,
			`SELECT count(*) FROM bank_matches WHERE payment_id = ?`, id).Scan(&matches); err != nil {
			return fmt.Errorf("store: check bank matches for the payment: %w", err)
		}
		if matches > 0 {
			return ErrPaymentMatched
		}

		now := formatTime(time.Now())
		res, err := ex.ExecContext(ctx,
			`UPDATE payments SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`,
			now, now, id)
		if err != nil {
			return fmt.Errorf("store: delete payment: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: delete payment: %w", err)
		}
		if n == 0 {
			// Raced with another delete: the row is gone either way, and the other
			// transaction wrote the audit row.
			return nil
		}

		detail := payment.Amount.Format() + " via " + payment.Method.Label()
		if payment.PaidOn, err = parseDate(paidOn); err == nil {
			detail += " on " + payment.PaidOn.Format("2 Jan 2006")
		}
		if reason != "" {
			detail += ": " + reason
		}
		// The audit row is written here, inside the transaction, not by the caller:
		// a balance that changed with no explanation is the failure F5.5 exists to
		// prevent.
		if _, err := ex.ExecContext(ctx,
			`INSERT INTO audit_log (occurred_at, entity, entity_id, action, detail) VALUES (?, ?, ?, ?, ?)`,
			now, "payment", id, "deleted", detail); err != nil {
			return fmt.Errorf("store: audit the payment deletion: %w", err)
		}
		return nil
	})
}

// MatchedPaymentIDs returns the ids of an invoice's payments that are linked to a
// bank statement line, keyed for lookup.
//
// It is one query for the whole invoice rather than a per-row check, and it exists
// because two places must agree: the page disables the delete button for a matched
// payment, and the store refuses the delete (ErrPaymentMatched). The page asking
// the same question the store answers is what stops the UI from offering an action
// that can only fail.
func MatchedPaymentIDs(ctx context.Context, db *sql.DB, invoiceID int64) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT m.payment_id
		   FROM bank_matches m
		   JOIN payments p ON p.id = m.payment_id
		  WHERE p.invoice_id = ? AND m.payment_id IS NOT NULL`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("store: read matched payments: %w", err)
	}
	defer rows.Close()

	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan matched payment: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
