package store

// Invoice storage (F4): the legal document.
//
// Three rules shape this file, and they are the three ways an invoicing system
// goes wrong in the real world:
//
//  1. **A draft is editable; an issued invoice is not** (F4.7). Every write
//     states `issued_at IS NULL` in its WHERE clause, so immutability is a
//     database condition rather than a check the UI is trusted to perform. The
//     refusal is an error type the handler turns into a sentence, never a silent
//     no-op.
//  2. **A number is allocated once, inside the transaction that issues the
//     invoice** (F4.6/F4.8). Two concurrent issues cannot collide because the
//     allocation is one `UPDATE ... RETURNING` (invoice_sequencer.go) and the
//     row it numbers is written after it, in the same transaction.
//  3. **A voided invoice keeps its number and its record** (F4.8). Void writes
//     `voided_at`/`void_reason` and touches nothing else; the correction is a new
//     invoice, which is a different row with a different number.
//
// Totals are never stored (F4.4). They are computed from the lines on read, by
// internal/invoice, so a stored total cannot drift away from the lines it claims
// to sum.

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

// ErrInvoiceNotDraft means a write was refused because the invoice has already
// been issued (or voided). F4.7: corrections are void-and-reissue, so this is a
// refusal, not a conflict to be resolved.
var ErrInvoiceNotDraft = errors.New("store: the invoice has already been issued and cannot be edited")

// ErrInvoiceHasNoLines and ErrInvoiceHasNoCustomer are the two inline refusals
// an issue can hit, named so the handler can say which one (PLAN M5).
var (
	ErrInvoiceHasNoLines    = errors.New("store: an invoice needs at least one line before it can be issued")
	ErrInvoiceHasNoCustomer = errors.New("store: an invoice needs a customer before it can be issued")
)

// Invoice is one invoice with its lines and derived figures.
//
// Status is the derived status (F4.5) as of the moment this was read; Overdue
// is separate because it is a second fact about the same row, not a status.
// Neither is a column: the schema deliberately stores only the facts they are
// derived from (issued_at, voided_at, the payments).
type Invoice struct {
	ID int64
	// CustomerID is the reference; Customer is the joined record, loaded by the
	// list and detail readers so a screen does not have to fetch it separately.
	CustomerID int64
	Customer   Customer
	// Number is empty for a draft (F4.6).
	Number string
	// IssueDate is a calendar date at midnight Sydney. It is the date the
	// document shows and the date the number's year segment comes from (F4.8) —
	// not IssuedAt, which is the instant the row was written.
	IssueDate time.Time
	DueDate   time.Time
	// PurchaseOrder is the buyer's own reference for the order, or empty for none
	// (F4.1b). It is a snapshot of what the customer asked for, printed on the
	// document, and it is not a link to anything: there is no purchase-order table.
	PurchaseOrder string
	Notes         string
	Lines         []InvoiceLine

	IssuedAt time.Time
	VoidedAt time.Time
	// VoidReason is why it was cancelled, shown on the detail page and kept
	// forever (F4.8: the number is never reused, so the reason is the only
	// explanation a future reader has).
	VoidReason string

	CreatedAt time.Time
	UpdatedAt time.Time

	// AmountPaid is the sum of the non-deleted payments (F4.4). It is read, not
	// stored: M8 writes the payment rows and this query follows.
	AmountPaid money.Cents

	// Totals are computed from Lines (F4.4).
	Totals invoice.Totals
	// Status is derived; see internal/invoice/status.go.
	Status invoice.Status
	// Overdue is Status's sibling fact, never a status value (F4.5).
	Overdue bool
	// Overpaid flags an overpayment rather than absorbing it (F5.3).
	Overpaid bool
	// BuyerDetailsRequired is the $1,000 tax-invoice rule (F4.10). It is false
	// for an unregistered business, which is why it is computed rather than asked.
	BuyerDetailsRequired bool
}

// IsDraft and IsVoid are the two stored facts, exposed for templates.
func (i Invoice) IsDraft() bool { return i.IssuedAt.IsZero() }
func (i Invoice) IsVoid() bool  { return !i.VoidedAt.IsZero() }

// IsPartPaid reports the derived status without a template having to compare the typed
// value against a string literal. html/template refuses `eq` between a named string type
// and a bare literal, and the workaround (`printf "%s"`) is a comparison no compiler
// checks — so a status renamed in internal/invoice would silently stop matching.
func (i Invoice) IsPartPaid() bool { return i.Status == invoice.StatusPartPaid }

// Outstanding is what is still owed, from the derived figures.
func (i Invoice) Outstanding() money.Cents { return i.Totals.Total.Sub(i.AmountPaid) }

// InvoiceLine is one stored line item (F4.2), with its computed total.
type InvoiceLine struct {
	ID          int64
	LineNo      int
	Description string
	// ItemCode is the catalogue code the line was written with, or empty for none
	// (F4.2b, M15). It is a snapshot: the catalogue can be renamed or archived without
	// this string changing, which is what F4.7 requires of an issued document.
	ItemCode  string
	Quantity  money.QuantityMilli
	UnitPrice money.Cents
	Treatment invoice.Treatment
	// Total is quantity × unit price, rounded once (ADR-006).
	Total money.Cents
}

// InvoiceLineInput is the writable shape of a line. It mirrors InvoiceLine
// without the id and the total, so a form cannot post a total that is then
// stored or trusted.
type InvoiceLineInput struct {
	// ItemCode is the catalogue code, optional: a line with no code is a completed line,
	// not a half-filled one.
	ItemCode    string
	Description string
	Quantity    money.QuantityMilli
	UnitPrice   money.Cents
	Treatment   invoice.Treatment
}

// InvoiceDraftInput is the writable shape of a draft's header.
type InvoiceDraftInput struct {
	CustomerID int64
	// IssueDate and DueDate are calendar dates (midnight Sydney).
	IssueDate time.Time
	DueDate   time.Time
	// PurchaseOrder is the buyer's reference for this order, optional (F4.1b).
	PurchaseOrder string
	Notes         string
	Lines         []InvoiceLineInput
}

// Line validation limits. A description is required because an invoice line that
// says nothing is not a description of a supply, which a tax invoice must carry
// (F4.10).
const (
	maxLineDescriptionLen = 500
	maxInvoiceNotesLen    = 4000
	maxInvoiceLines       = 200
)

// MaxPurchaseOrderLen is the ceiling on a customer's PO reference (F4.1b). It is
// exported because the recurring-template form enforces the same limit, and because a test
// asserts it matches the length in the schema CHECK (which has to be a literal).
const MaxPurchaseOrderLen = 60

// validateInvoiceInput checks a draft at the boundary and names the field the
// form uses.
//
// It refuses a negative unit price or quantity and a zero quantity, which the
// M3 review left to M5: a negative line makes a negative-total document, whose
// derived status reads as "paid" because nothing is owed. Refusing it here is
// the lazy-correct place — the schema already refuses it, and this is the
// message that explains it.
func validateInvoiceInput(in InvoiceDraftInput) error {
	if in.CustomerID <= 0 {
		return &ValidationError{Field: "customer_id", Message: "Choose a customer."}
	}
	if in.IssueDate.IsZero() {
		return &ValidationError{Field: "issue_date", Message: "An issue date is required."}
	}
	if in.DueDate.IsZero() {
		return &ValidationError{Field: "due_date", Message: "A due date is required."}
	}
	if in.DueDate.Before(in.IssueDate) {
		return &ValidationError{Field: "due_date", Message: "The due date cannot be before the issue date."}
	}
	if len(in.Notes) > maxInvoiceNotesLen {
		return &ValidationError{Field: "notes", Message: fmt.Sprintf("Notes must be %d characters or fewer.", maxInvoiceNotesLen)}
	}
	if len(strings.TrimSpace(in.PurchaseOrder)) > MaxPurchaseOrderLen {
		return &ValidationError{Field: "purchase_order", Message: fmt.Sprintf("A purchase order number must be %d characters or fewer.", MaxPurchaseOrderLen)}
	}
	return validateLines(in.Lines)
}

// validateLines is the line half of validateInvoiceInput, extracted so a recurring template
// enforces exactly the same rules (M12). A template is not a document and has no dates, but
// a line it carries becomes a line on an invoice, so it must clear the same bar — including
// the per-line cap, which is the boundary that made a fat-fingered price permanent in M5.
func validateLines(lines []InvoiceLineInput) error {
	if len(lines) > maxInvoiceLines {
		return &ValidationError{Field: "lines", Message: fmt.Sprintf("An invoice can have at most %d lines.", maxInvoiceLines)}
	}
	for i, l := range lines {
		field := fmt.Sprintf("line_%d", i+1)
		if len(strings.TrimSpace(l.ItemCode)) > maxItemCodeLen {
			return &ValidationError{Field: field + "_item_code", Message: fmt.Sprintf("An item code must be %d characters or fewer.", maxItemCodeLen)}
		}
		switch {
		case strings.TrimSpace(l.Description) == "":
			return &ValidationError{Field: field + "_description", Message: "Every line needs a description."}
		case len(l.Description) > maxLineDescriptionLen:
			return &ValidationError{Field: field + "_description", Message: fmt.Sprintf("A description must be %d characters or fewer.", maxLineDescriptionLen)}
		case l.Quantity <= 0:
			return &ValidationError{Field: field + "_quantity", Message: "Quantity must be greater than zero."}
		case l.UnitPrice < 0:
			return &ValidationError{Field: field + "_unit_price", Message: "Unit price cannot be negative."}
		}
		if err := l.Treatment.Valid(); err != nil {
			return &ValidationError{Field: field + "_treatment", Message: "Choose a GST treatment."}
		}
		// The line total, not the unit price, is what the cap protects: a small
		// price with a huge quantity is the same money as a huge price.
		//
		// This is the *write* boundary, and it must enforce money.MaxLineTotalCents
		// itself. The M5 review found that it did not: the cap lived only in
		// invoice.ComputeTotals, which is the read path, so a single fat-fingered
		// price ($10,000,000,000.01 at quantity 1) was accepted, numbered, made
		// immutable, and then made every invoice screen return 500 with no way in
		// the app to correct or delete it. A cap enforced only where a value is
		// displayed is not a cap.
		total, err := (invoice.Line{
			Description: l.Description,
			Quantity:    l.Quantity,
			UnitPrice:   l.UnitPrice,
			Treatment:   l.Treatment,
		}).Total()
		if err != nil {
			return &ValidationError{Field: field + "_quantity", Message: "That quantity and price are too large."}
		}
		if err := total.CheckLineTotal(); err != nil {
			return &ValidationError{
				Field:   field + "_unit_price",
				Message: fmt.Sprintf("That line comes to %s, over the %s limit for one line.", total.Format(), money.MaxLineTotalCents.Format()),
			}
		}
	}
	return nil
}

// CreateDraft inserts an invoice with its lines in one transaction and returns
// its id. The invoice has no number: a draft is not a document yet (F4.6).
func CreateDraft(ctx context.Context, db *sql.DB, in InvoiceDraftInput) (int64, error) {
	if err := validateInvoiceInput(in); err != nil {
		return 0, err
	}
	if err := requireCustomer(ctx, db, in.CustomerID); err != nil {
		return 0, err
	}

	var id int64
	err := inTx(ctx, db, func(ex execer) error {
		now := formatTime(time.Now())
		res, err := ex.ExecContext(ctx,
			`INSERT INTO invoices (customer_id, issue_date, due_date, currency, purchase_order, notes, created_at, updated_at)
			 VALUES (?, ?, ?, 'AUD', ?, ?, ?, ?)`,
			in.CustomerID, formatDate(in.IssueDate), formatDate(in.DueDate),
			orNull(in.PurchaseOrder), orNull(in.Notes), now, now)
		if err != nil {
			return fmt.Errorf("store: create invoice: %w", err)
		}
		id, err = res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: create invoice: %w", err)
		}
		return insertLines(ctx, ex, "invoice_lines", "invoice_id", id, in.Lines)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// UpdateDraft replaces a draft's header and lines. It refuses anything that has
// been issued (F4.7), and it replaces the lines wholesale rather than diffing
// them: a draft has no downstream references, so "the lines are now these" is
// both simpler and closer to what the editor does.
func UpdateDraft(ctx context.Context, db *sql.DB, id int64, in InvoiceDraftInput) error {
	if err := validateInvoiceInput(in); err != nil {
		return err
	}
	if err := requireCustomer(ctx, db, in.CustomerID); err != nil {
		return err
	}

	return inTx(ctx, db, func(ex execer) error {
		res, err := ex.ExecContext(ctx,
			`UPDATE invoices
			    SET customer_id = ?, issue_date = ?, due_date = ?, purchase_order = ?, notes = ?,
			        updated_at = ?
			  WHERE id = ? AND issued_at IS NULL`,
			in.CustomerID, formatDate(in.IssueDate), formatDate(in.DueDate),
			orNull(in.PurchaseOrder), orNull(in.Notes), formatTime(time.Now()), id)
		if err != nil {
			return fmt.Errorf("store: update draft: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: update draft: %w", err)
		}
		if n == 0 {
			// Either it does not exist or it is no longer a draft. The second is
			// the one that matters, so it is distinguished.
			issued, err := invoiceIssued(ctx, ex, id)
			if err != nil {
				return err
			}
			if issued {
				return ErrInvoiceNotDraft
			}
			return ErrNotFound
		}
		// Replace the lines: no downstream row can reference a draft line, so
		// deleting and re-inserting cannot break a payment or a bank match.
		if _, err := ex.ExecContext(ctx, `DELETE FROM invoice_lines WHERE invoice_id = ?`, id); err != nil {
			return fmt.Errorf("store: clear draft lines: %w", err)
		}
		return insertLines(ctx, ex, "invoice_lines", "invoice_id", id, in.Lines)
	})
}

// invoiceIssued reports whether the row exists and has been issued.
func invoiceIssued(ctx context.Context, ex execer, id int64) (bool, error) {
	var issuedAt sql.NullString
	err := ex.QueryRowContext(ctx, `SELECT issued_at FROM invoices WHERE id = ?`, id).Scan(&issuedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: read invoice for edit refusal: %w", err)
	}
	return issuedAt.Valid && issuedAt.String != "", nil
}

// insertLines writes line items for a draft or a template. The table and column
// names are parameters supplied by this package's own constants, never by a
// caller: S9's allow-list rule applies even to the code that writes the allow-list.
func insertLines(ctx context.Context, ex execer, table, parentColumn string, parentID int64, lines []InvoiceLineInput) error {
	for i, l := range lines {
		if _, err := ex.ExecContext(ctx,
			`INSERT INTO `+table+` (`+parentColumn+`, line_no, item_code, description, quantity_milli, unit_price_cents, gst_treatment)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			parentID, i+1, orNull(strings.TrimSpace(l.ItemCode)), strings.TrimSpace(l.Description), int64(l.Quantity),
			int64(l.UnitPrice), string(l.Treatment)); err != nil {
			return fmt.Errorf("store: insert line %d: %w", i+1, err)
		}
	}
	return nil
}

// requireCustomer refuses an invoice for a customer that does not exist.
//
// An archived customer is allowed on purpose: F2.4 says archiving hides a
// customer from pickers but keeps their history, and reissuing a PDF for an
// archived customer must keep working. A *new* invoice is a UI-level restriction
// (the picker omits archived customers), not a store one, because void-and-
// reissue of an old invoice is a legitimate workflow and M8's credit path will
// need it.
func requireCustomer(ctx context.Context, ex execer, id int64) error {
	var n int
	if err := ex.QueryRowContext(ctx, `SELECT count(*) FROM customers WHERE id = ?`, id).Scan(&n); err != nil {
		return fmt.Errorf("store: check customer: %w", err)
	}
	if n == 0 {
		return &ValidationError{Field: "customer_id", Message: "That customer does not exist."}
	}
	return nil
}

// Issue allocates the invoice's number and makes it immutable, in one
// transaction (F4.6/F4.8).
//
// The order is load-bearing: the lines are read first (so the totals the
// document will show are computed from what is actually stored), then the number
// is drawn, then the row is updated. If the update fails the counter rolls back
// with it, so a failure leaves no gap and no document.
//
// The allocator is passed in rather than constructed here because it remembers
// every number this process has issued; a per-call allocator would start with an
// empty memory and could not catch a sequencer that repeats a value.
func Issue(ctx context.Context, db *sql.DB, alloc *invoice.Allocator, id int64) (invoice.Number, error) {
	if alloc == nil {
		return invoice.Number{}, errors.New("store: issue needs an allocator")
	}
	var number invoice.Number
	// releaseOnFailure is set once the number is drawn; if the transaction does not commit it
	// hands the in-memory claim back (M14 B3, see Allocate).
	var releaseOnFailure func()
	err := inTx(ctx, db, func(ex execer) error {
		// A row lock via the write lock taken by BEGIN IMMEDIATE (inTx) means the
		// state below cannot change under us.
		var (
			storeIssueDate string
			issuedAt       sql.NullString
			voidedAt       sql.NullString
			customerID     int64
		)
		err := ex.QueryRowContext(ctx,
			`SELECT customer_id, issue_date, issued_at, voided_at FROM invoices WHERE id = ?`, id).
			Scan(&customerID, &storeIssueDate, &issuedAt, &voidedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: read invoice to issue: %w", err)
		}
		if issuedAt.Valid || voidedAt.Valid {
			return ErrInvoiceNotDraft
		}

		lines, err := loadLines(ctx, ex, id)
		if err != nil {
			return err
		}
		if len(lines) == 0 {
			return ErrInvoiceHasNoLines
		}
		// Defence in depth for a row written before the boundary enforced the cap
		// (review N3): numbering a document whose own totals cannot be computed
		// makes it permanent and unreadable. A draft is at least correctable.
		if err := checkLinesComputable(lines); err != nil {
			return err
		}
		if customerID == 0 {
			return ErrInvoiceHasNoCustomer
		}

		// The calendar year on the number is the issue date's year (F4.8), not
		// today's: an invoice dated 30 June and issued on 1 July is a June
		// invoice.
		date, err := parseDate(storeIssueDate)
		if err != nil {
			// A corrupt issue_date must not become a number: time.Time{} renders a
			// year of 1, and "INV-1-0001" is a legal-looking number for a document
			// that has none. The M5 review found this error discarded.
			return err
		}
		// Drawn on this transaction's connection: a number allocated outside the
		// transaction would survive a failed issue as a gap (see
		// txSequencerKey).
		//
		// release gives the in-memory claim back if this transaction does not commit (M14
		// B3). Without it a rolled-back draw left the claim held while the counter rolled
		// back too, so every retry re-drew the same sequence and was refused for ever.
		var release func()
		number, release, err = alloc.Allocate(withTxSequencer(ctx, ex), date, false)
		if err != nil {
			return err
		}
		releaseOnFailure = release

		res, err := ex.ExecContext(ctx,
			`UPDATE invoices
			    SET number = ?, issued_at = ?, updated_at = ?
			  WHERE id = ? AND issued_at IS NULL`,
			number.Rendered, formatTime(time.Now()), formatTime(time.Now()), id)
		if err != nil {
			return fmt.Errorf("store: stamp the issued invoice: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: stamp the issued invoice: %w", err)
		}
		if n == 0 {
			return ErrInvoiceNotDraft
		}
		return nil
	})
	if err != nil {
		if releaseOnFailure != nil {
			releaseOnFailure()
		}
		return invoice.Number{}, err
	}
	return number, nil
}

// checkLinesComputable reports whether an invoice's stored lines produce totals at
// all — no overflow and no line over money.MaxLineTotalCents. It is what Issue runs
// before making a document permanent.
func checkLinesComputable(lines []InvoiceLine) error {
	arith := make([]invoice.Line, 0, len(lines))
	for _, l := range lines {
		arith = append(arith, l.invoiceLine())
	}
	// Both GST modes are checked: a line can be under the cap for one and over for
	// the other? No — the cap is on the line total, which does not depend on the
	// mode. Registered is checked because it is the stricter arithmetic.
	if _, err := invoice.ComputeTotals(arith, true); err != nil {
		return fmt.Errorf("%w: %v", ErrInvoiceNotComputable, err)
	}
	return nil
}

// ErrInvoiceNotComputable means an invoice's stored lines cannot produce totals, so
// issuing it would make an unreadable document permanent.
var ErrInvoiceNotComputable = errors.New("store: this invoice's totals cannot be computed, so it cannot be issued")

// Void cancels an issued invoice, keeping its number and its record (F4.8).
//
// A draft is deleted instead of voided: it never had a number, so there is
// nothing to keep, and voiding it would leave a document with no number in the
// ledger. A voided invoice is never payable, whatever was paid against it
// (internal/invoice/status.go puts Void first).
func Void(ctx context.Context, db *sql.DB, id int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return &ValidationError{Field: "void_reason", Message: "Give a reason so the gap in the numbering is explainable later."}
	}
	if len(reason) > maxNotesLen {
		return &ValidationError{Field: "void_reason", Message: fmt.Sprintf("The reason must be %d characters or fewer.", maxNotesLen)}
	}

	var voided bool
	err := inTx(ctx, db, func(ex execer) error {
		res, err := ex.ExecContext(ctx,
			`UPDATE invoices
			    SET voided_at = ?, void_reason = ?, updated_at = ?
			  WHERE id = ? AND issued_at IS NOT NULL AND voided_at IS NULL`,
			formatTime(time.Now()), reason, formatTime(time.Now()), id)
		if err != nil {
			return fmt.Errorf("store: void invoice: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: void invoice: %w", err)
		}
		if n == 0 {
			return nil
		}
		voided = true
		// F10.7/F4.7: a voided invoice is not payable, so a mail queued for it must not go out.
		// Cancelling in the same transaction as the void means there is no window in which the
		// invoice is withdrawn and its email is still waiting for the next drain. The M14
		// review found a voided invoice could still be delivered by a worker tick seconds
		// later, which is an obvious mistake in front of a customer.
		if err := cancelQueuedEmail(ctx, ex, id); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !voided {
		// Distinguish "no such invoice" (404) from "already void / still a draft"
		// (a refusal the page can explain).
		issued, err := invoiceIssued(ctx, db, id)
		if err != nil {
			return err
		}
		if !issued {
			return ErrNotFound
		}
		return ErrInvoiceNotDraft
	}
	return nil
}

// DeleteDraft removes a draft and its lines. It refuses an issued invoice: F4.7
// says the correction is void-and-reissue, so there is no path from an issued
// invoice to "gone".
func DeleteDraft(ctx context.Context, db *sql.DB, id int64) error {
	return inTx(ctx, db, func(ex execer) error {
		issued, err := invoiceIssued(ctx, ex, id)
		if err != nil {
			return err
		}
		if issued {
			return ErrInvoiceNotDraft
		}
		var exists int
		if err := ex.QueryRowContext(ctx, `SELECT count(*) FROM invoices WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("store: check draft: %w", err)
		}
		if exists == 0 {
			return ErrNotFound
		}
		// Lines first: invoice_lines has ON DELETE RESTRICT, so the parent cannot
		// go first.
		if _, err := ex.ExecContext(ctx, `DELETE FROM invoice_lines WHERE invoice_id = ?`, id); err != nil {
			return fmt.Errorf("store: delete draft lines: %w", err)
		}
		if _, err := ex.ExecContext(ctx, `DELETE FROM invoices WHERE id = ? AND issued_at IS NULL`, id); err != nil {
			return fmt.Errorf("store: delete draft: %w", err)
		}
		return nil
	})
}

// invoiceColumns is the SELECT list, in the order scanInvoice reads it.
const invoiceColumns = `SELECT i.id, i.customer_id, i.number, i.issue_date, i.due_date,
       i.purchase_order, i.notes,
       i.issued_at, i.voided_at, i.void_reason, i.created_at, i.updated_at,
       (SELECT coalesce(sum(p.amount_cents), 0) FROM payments p
         WHERE p.invoice_id = i.id AND p.deleted_at IS NULL) AS amount_paid
  FROM invoices i`

func scanInvoice(row rowScanner) (Invoice, error) {
	var (
		inv                            Invoice
		number, notes                  sql.NullString
		purchaseOrder                  sql.NullString
		issue, due                     string
		issuedAt, voidedAt, voidReason sql.NullString
		createdAt, updatedAt           string
		paid                           int64
	)
	if err := row.Scan(&inv.ID, &inv.CustomerID, &number, &issue, &due, &purchaseOrder, &notes,
		&issuedAt, &voidedAt, &voidReason, &createdAt, &updatedAt, &paid); err != nil {
		return Invoice{}, err
	}
	inv.Number, inv.Notes = number.String, notes.String
	inv.PurchaseOrder = purchaseOrder.String
	inv.IssuedAt, inv.VoidedAt, inv.VoidReason = parseTime(issuedAt.String), parseTime(voidedAt.String), voidReason.String
	inv.CreatedAt, inv.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	inv.AmountPaid = money.Cents(paid)

	var err error
	if inv.IssueDate, err = parseDate(issue); err != nil {
		return Invoice{}, err
	}
	if inv.DueDate, err = parseDate(due); err != nil {
		return Invoice{}, err
	}
	return inv, nil
}

// loadLines reads an invoice's lines and computes each one's total.
func loadLines(ctx context.Context, q execer, invoiceID int64) ([]InvoiceLine, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, line_no, item_code, description, quantity_milli, unit_price_cents, gst_treatment
		   FROM invoice_lines WHERE invoice_id = ? ORDER BY line_no`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("store: read invoice lines: %w", err)
	}
	defer rows.Close()

	var out []InvoiceLine
	for rows.Next() {
		var (
			l         InvoiceLine
			itemCode  sql.NullString
			quantity  int64
			unitPrice int64
			treatment string
		)
		if err := rows.Scan(&l.ID, &l.LineNo, &itemCode, &l.Description, &quantity, &unitPrice, &treatment); err != nil {
			return nil, fmt.Errorf("store: scan invoice line: %w", err)
		}
		l.ItemCode = itemCode.String
		l.Quantity, l.UnitPrice, l.Treatment = money.QuantityMilli(quantity), money.Cents(unitPrice), invoice.Treatment(treatment)
		total, err := l.invoiceLine().Total()
		if err != nil {
			return nil, err
		}
		l.Total = total
		out = append(out, l)
	}
	return out, rows.Err()
}

// invoiceLine adapts the stored line to the arithmetic type.
func (l InvoiceLine) invoiceLine() invoice.Line {
	return invoice.Line{Description: l.Description, Quantity: l.Quantity, UnitPrice: l.UnitPrice, Treatment: l.Treatment}
}

// derive fills in the computed figures for an invoice: lines, totals, status,
// overdue and overpayment. Every read path funnels through it so a list row and
// a detail page cannot disagree about a total.
func derive(ctx context.Context, db *sql.DB, inv *Invoice, now time.Time, gstRegistered bool) error {
	lines, err := loadLines(ctx, db, inv.ID)
	if err != nil {
		return err
	}
	inv.Lines = lines

	arith := make([]invoice.Line, 0, len(lines))
	for _, l := range lines {
		arith = append(arith, l.invoiceLine())
	}
	totals, err := invoice.ComputeTotals(arith, gstRegistered)
	if err != nil {
		return fmt.Errorf("store: compute totals for invoice %d: %w", inv.ID, err)
	}
	inv.Totals = totals
	inv.BuyerDetailsRequired = invoice.BuyerDetailsRequired(totals, gstRegistered)

	state := invoice.State{
		IsDraft:    inv.IsDraft(),
		IsVoid:     inv.IsVoid(),
		IssueDate:  inv.IssueDate,
		DueDate:    inv.DueDate,
		Total:      totals.Total,
		AmountPaid: inv.AmountPaid,
	}
	inv.Status = state.Status(now)
	inv.Overdue = state.Overdue(now)
	inv.Overpaid = state.IsOverpaid()
	return nil
}

// GetInvoice reads one invoice with its lines and derived figures.
func GetInvoice(ctx context.Context, db *sql.DB, id int64, gstRegistered bool) (Invoice, error) {
	return getInvoiceAt(ctx, db, id, time.Now(), gstRegistered)
}

// getInvoiceAt is GetInvoice with an injected clock, because `overdue` and
// `part-paid` are functions of now and a test that cannot move the clock can
// only test the easy half of F4.5.
func getInvoiceAt(ctx context.Context, db *sql.DB, id int64, now time.Time, gstRegistered bool) (Invoice, error) {
	inv, err := scanInvoice(db.QueryRowContext(ctx, invoiceColumns+` WHERE i.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, ErrNotFound
	}
	if err != nil {
		return Invoice{}, fmt.Errorf("store: read invoice: %w", err)
	}
	if err := derive(ctx, db, &inv, now, gstRegistered); err != nil {
		return Invoice{}, err
	}
	c, err := GetCustomer(ctx, db, inv.CustomerID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Invoice{}, fmt.Errorf("store: read the invoice's customer: %w", err)
	}
	inv.Customer = c
	return inv, nil
}

// ListInvoicesOptions filters a list. Every field is optional; the zero value
// means "everything, newest first".
type ListInvoicesOptions struct {
	// Status filters by derived status ("draft", "issued", "part-paid", "paid",
	// "void", "overdue"). It is one of a closed set, refused otherwise, so a form
	// value cannot become SQL.
	Status     string
	CustomerID int64
	// FY filters by Australian financial year of the issue date ("2026-27").
	FY string
	// Search matches the invoice number and the customer's name.
	Search string
	// IncludeDrafts is off by default for the FY-filtered view, where a draft has
	// no issue date in the ledger's sense.
	IncludeDrafts bool
	// ExcludeVoid drops voided invoices. It exists for a drill-through from a report
	// total, which never includes them (F8.8): a list that shows rows the total does not
	// is a list that makes a correct total look wrong.
	ExcludeVoid bool
	Limit       int
	Offset      int
}

// invoiceStatuses is the allow-list for the status filter (S9: a column or
// keyword from user input comes from a closed list, never from the string).
var invoiceStatuses = map[string]bool{
	"draft": true, "issued": true, "part-paid": true, "paid": true,
	"void": true, "overdue": true,
}

// ListInvoices returns invoices matching opts, newest first by issue date then
// sequence (F4.8: never by rendered string, which sorts wrongly when the padding
// widens).
//
// The status filter runs in Go, not in SQL, for the derived statuses: `paid` and
// `part-paid` depend on a payment sum, `overdue` depends on the clock, and
// expressing those in SQL would duplicate the derivation rules in a second
// language where they could drift. This business has hundreds of invoices, so a
// scan is honest; the ceiling is recorded in a ponytail comment below.
func ListInvoices(ctx context.Context, db *sql.DB, opts ListInvoicesOptions, gstRegistered bool) ([]Invoice, error) {
	now := time.Now()
	query := invoiceColumns
	var (
		clauses []string
		args    []any
	)
	if opts.CustomerID > 0 {
		clauses = append(clauses, "i.customer_id = ?")
		args = append(args, opts.CustomerID)
	}
	if opts.FY != "" {
		start, end, err := invoice.FYBounds(opts.FY)
		if err != nil {
			return nil, &ValidationError{Field: "fy", Message: "That is not a financial year."}
		}
		clauses = append(clauses, "i.issue_date BETWEEN ? AND ?")
		args = append(args, formatDate(start), formatDate(end))
	}
	if !opts.IncludeDrafts && opts.FY != "" {
		clauses = append(clauses, "i.issued_at IS NOT NULL")
	}
	// F8.8: a drill-through from a report figure lists the rows that figure sums. The
	// P&L excludes voided invoices from income (a withdrawal earns nothing), so the
	// ledger view it links to must exclude them too — otherwise the list behind a total
	// contains rows the total does not, and the reader concludes the arithmetic is wrong
	// when it is the list that is. A voided invoice is still visible on its own page and
	// under the Void filter, which is where someone looking for it will go.
	//
	// Found by the M11 review (F3): the report excluded voided invoices and this query
	// did not, so the two disagreed about the same year.
	if opts.ExcludeVoid {
		clauses = append(clauses, "i.voided_at IS NULL")
	}
	if s := strings.TrimSpace(opts.Search); s != "" {
		if err := CheckSearchLen(s, MaxSearchLen); err != nil {
			return nil, err
		}
		pattern := "%" + escapeLike(s) + "%"
		clauses = append(clauses, `(i.number LIKE ? ESCAPE '\' OR i.customer_id IN (SELECT id FROM customers WHERE name LIKE ? ESCAPE '\'))`)
		args = append(args, pattern, pattern)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY i.issue_date DESC, i.id DESC"

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list invoices: %w", err)
	}
	defer rows.Close()

	var out []Invoice
	for rows.Next() {
		inv, err := scanInvoice(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan invoice: %w", err)
		}
		if err := derive(ctx, db, &inv, now, gstRegistered); err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if err := attachCustomers(ctx, db, out); err != nil {
		return nil, err
	}

	// The derived-status filter, in Go. ponytail: this is a full scan of the
	// invoice table per request, which is correct and instant at a few hundred
	// rows. The ceiling is ~10k invoices; the upgrade is a materialised
	// `amount_paid_cents` column maintained by the payment writes, at which point
	// only `overdue` still needs the clock.
	if opts.Status != "" {
		if !invoiceStatuses[opts.Status] {
			return nil, &ValidationError{Field: "status", Message: "Unknown status filter."}
		}
		filtered := out[:0]
		for _, inv := range out {
			if matchesStatus(inv, opts.Status) {
				filtered = append(filtered, inv)
			}
		}
		out = filtered
	}

	// Paging after filtering, so a page is always full when there is more to show.
	if opts.Offset > 0 {
		if opts.Offset >= len(out) {
			return nil, nil
		}
		out = out[opts.Offset:]
	}
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return out, nil
}

// attachCustomers fills in the joined customer for a list of invoices in one
// query rather than one per row.
//
// A LIST row shows the customer's name, and the search matches on it, so an
// invoice without its customer is not a listable row. It is one follow-up query
// for the whole page, not an N+1, and it uses the same GetCustomer scan so a
// customer cannot render differently in a list and on its own page.
func attachCustomers(ctx context.Context, db *sql.DB, invs []Invoice) error {
	if len(invs) == 0 {
		return nil
	}
	seen := make(map[int64]Customer, len(invs))
	for i := range invs {
		id := invs[i].CustomerID
		c, ok := seen[id]
		if !ok {
			var err error
			c, err = GetCustomer(ctx, db, id)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return fmt.Errorf("store: read the invoice's customer %d: %w", id, err)
			}
			seen[id] = c
		}
		invs[i].Customer = c
	}
	return nil
}

// matchesStatus applies the status filter, keeping `overdue` orthogonal to the
// derived status the way F4.5 defines it.
func matchesStatus(inv Invoice, status string) bool {
	if status == "overdue" {
		return inv.Overdue
	}
	return string(inv.Status) == status
}

// formatDate renders a calendar date column: ISO-8601, in Sydney, so the date
// stored is the date the document shows.
func formatDate(t time.Time) string {
	return t.In(invoice.Location()).Format("2006-01-02")
}

// parseDate reads a calendar date column back as midnight Sydney.
func parseDate(s string) (time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", s, invoice.Location())
	if err != nil {
		return time.Time{}, fmt.Errorf("store: date %q is not YYYY-MM-DD: %w", s, err)
	}
	return t, nil
}
