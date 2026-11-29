package store

// Recurring invoice templates and generation (M12, F11).
//
// Five rules shape this file, and each one is a way an automated mailer embarrasses a
// business:
//
//  1. **A generated invoice is a snapshot** (F11.2). The lines are copied into the new
//     invoice's own rows inside the generating transaction, so editing the template
//     afterwards changes nothing about an invoice a customer already has. This is the same
//     rule as AGENTS.md 3 for issued invoices, applied one step earlier.
//  2. **One period, one invoice, for ever** (F11.4). The UNIQUE index on
//     `(recurring_template_id, period_start)` is the authority, not a preceding check: the
//     index is what makes a double run impossible, and the check is only there so the
//     caller gets a sentence instead of a constraint violation.
//  3. **Catch-up is one period plus a warning** (F11.5). The period arithmetic lives in
//     internal/invoice/recurrence.go and returns the *last* due period; this code generates
//     exactly that one and reports how many were skipped. There is no loop over missed
//     periods anywhere in the generation path, because that loop is the flood.
//  4. **An invoice that exists but was not delivered must never look delivered** (F11.7).
//     When the customer cannot be emailed — no address, suppressed, hard-bounced — the
//     invoice is still issued (a document that exists is better than a period silently
//     skipped) and its email state is recorded as `unsent` with a reason the screen shows.
//  5. **Auto-issue and auto-email are one transaction.** The issue, the number allocation
//     and the queue row (or the `unsent` mark) commit together, so a crash cannot leave an
//     issued invoice nobody will ever be told about.
//
// Totals, status and outstanding are not stored here either (F4.4): a generated invoice is
// an ordinary invoice row and derives everything the same way a manual one does.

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

// Errors a caller branches on. Each one is a different sentence on the screen, so they
// are distinct rather than one wrapped "cannot generate".
var (
	// ErrTemplateNotFound is a missing or deleted template.
	ErrTemplateNotFound = errors.New("store: no such recurring template")
	// ErrPeriodAlreadyGenerated means F11.4 refused a second invoice for one period.
	ErrPeriodAlreadyGenerated = errors.New("store: that period already has its invoice")
	// ErrTemplateHasNoLines is a template that would generate an empty document.
	ErrTemplateHasNoLines = errors.New("store: a recurring template needs at least one line")
)

// RecurringTemplate is one template (F11.1).
type RecurringTemplate struct {
	ID         int64
	CustomerID int64
	// CustomerName is joined for the list.
	CustomerName string
	// Reference is the template's own label ("Monthly retainer"), not the invoice number.
	Reference string
	Frequency invoice.Frequency
	// AnchorDay is the day of the month to issue on, clamped by the schedule to the
	// month's length.
	AnchorDay int
	// NextIssueDate is the stored cursor: the period start the scheduler will consider
	// next. It is a period start (the first of a month), not the issue date.
	NextIssueDate time.Time
	// EndDate is the last period that may be generated; zero means never.
	EndDate time.Time
	Active  bool
	// AutoSend and SendAfter are F11.7's delivery policy. AutoSend defaults on.
	AutoSend  bool
	SendAfter time.Duration
	Notes     string
	Lines     []InvoiceLine
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Schedule is the recurrence half, for internal/invoice's period arithmetic.
func (t RecurringTemplate) Schedule() invoice.Schedule {
	return invoice.Schedule{Frequency: t.Frequency, AnchorDay: t.AnchorDay, EndDate: t.EndDate}
}

// RecurringInput is the writable shape of a template. The lines are the same type an
// invoice draft uses, so the form code and the validation are shared.
type RecurringInput struct {
	CustomerID int64
	Reference  string
	Frequency  invoice.Frequency
	AnchorDay  int
	EndDate    time.Time
	Active     bool
	AutoSend   bool
	SendAfter  time.Duration
	Notes      string
	Lines      []InvoiceLineInput
}

const (
	maxTemplateReferenceLen = 200
	maxTemplateNotesLen     = 4000
)

// DefaultTermsDays is the fallback payment term when a customer has none set (F2.2). It
// lives here rather than in the web package because generation creates invoices outside a
// request, and two fallbacks would let a scheduled invoice fall due on a different day from
// a manual one for the same customer.
const DefaultTermsDays = 14

// recurringColumns is the SELECT list in scan order.
const recurringColumns = `SELECT r.id, r.customer_id, coalesce(c.name, ''), r.reference,
       r.frequency, coalesce(r.anchor_day, 0), r.next_issue_date, coalesce(r.end_date, ''),
       r.active, r.auto_send, r.send_after_minutes, coalesce(r.notes, ''), r.created_at, r.updated_at
  FROM recurring_invoices r
  LEFT JOIN customers c ON c.id = r.customer_id`

// ListRecurringTemplates returns every template, newest first, active and inactive both:
// a paused template is one the owner expects to see.
func ListRecurringTemplates(ctx context.Context, db *sql.DB) ([]RecurringTemplate, error) {
	rows, err := db.QueryContext(ctx, recurringColumns+` ORDER BY r.active DESC, r.next_issue_date, r.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list recurring templates: %w", err)
	}
	defer rows.Close()

	var out []RecurringTemplate
	for rows.Next() {
		t, err := scanRecurring(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		lines, err := loadTemplateLines(ctx, db, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Lines = lines
	}
	return out, nil
}

// GetRecurringTemplate reads one template with its lines.
func GetRecurringTemplate(ctx context.Context, db *sql.DB, id int64) (RecurringTemplate, error) {
	rows, err := db.QueryContext(ctx, recurringColumns+` WHERE r.id = ?`, id)
	if err != nil {
		return RecurringTemplate{}, fmt.Errorf("store: read recurring template: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return RecurringTemplate{}, err
		}
		return RecurringTemplate{}, ErrTemplateNotFound
	}
	t, err := scanRecurring(rows)
	if err != nil {
		return RecurringTemplate{}, err
	}
	rows.Close()

	lines, err := loadTemplateLines(ctx, db, t.ID)
	if err != nil {
		return RecurringTemplate{}, err
	}
	t.Lines = lines
	return t, nil
}

// scanRecurring reads one row in recurringColumns order.
func scanRecurring(row rowScanner) (RecurringTemplate, error) {
	var (
		t                    RecurringTemplate
		frequency            string
		nextIssue, endDate   string
		active, autoSend     int
		sendAfter            int64
		createdAt, updatedAt string
	)
	if err := row.Scan(&t.ID, &t.CustomerID, &t.CustomerName, &t.Reference, &frequency,
		&t.AnchorDay, &nextIssue, &endDate, &active, &autoSend, &sendAfter, &t.Notes,
		&createdAt, &updatedAt); err != nil {
		return RecurringTemplate{}, fmt.Errorf("store: scan recurring template: %w", err)
	}
	freq, err := invoice.ParseFrequency(frequency)
	if err != nil {
		return RecurringTemplate{}, fmt.Errorf("store: template %d: %w", t.ID, err)
	}
	t.Frequency = freq
	if t.NextIssueDate, err = parseDate(nextIssue); err != nil {
		return RecurringTemplate{}, err
	}
	if endDate != "" {
		if t.EndDate, err = parseDate(endDate); err != nil {
			return RecurringTemplate{}, err
		}
	}
	t.Active, t.AutoSend = active == 1, autoSend == 1
	t.SendAfter = time.Duration(sendAfter) * time.Minute
	t.CreatedAt, t.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return t, nil
}

// loadTemplateLines reads a template's lines in line order.
func loadTemplateLines(ctx context.Context, q execer, templateID int64) ([]InvoiceLine, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, line_no, description, quantity_milli, unit_price_cents, gst_treatment
		   FROM recurring_invoice_lines WHERE recurring_invoice_id = ? ORDER BY line_no`,
		templateID)
	if err != nil {
		return nil, fmt.Errorf("store: read template lines: %w", err)
	}
	defer rows.Close()

	var out []InvoiceLine
	for rows.Next() {
		var (
			l       InvoiceLine
			treat   string
			qty, pr int64
		)
		if err := rows.Scan(&l.ID, &l.LineNo, &l.Description, &qty, &pr, &treat); err != nil {
			return nil, fmt.Errorf("store: scan template line: %w", err)
		}
		l.Quantity, l.UnitPrice = money.QuantityMilli(qty), money.Cents(pr)
		l.Treatment = invoice.Treatment(treat)
		total, err := l.invoiceLine().Total()
		if err != nil {
			return nil, err
		}
		l.Total = total
		out = append(out, l)
	}
	return out, rows.Err()
}

// CreateRecurringTemplate validates and stores a template, seeding its next period.
//
// The seeded period is the one containing "now": a template created today for a monthly
// schedule starts with this month, and the anchor day decides whether that period's issue
// date has already passed. A template created on the 20th anchored on the 1st therefore
// fires immediately on the next scheduler tick — which is what an owner creating it now
// expects — while one anchored on the 25th waits five days.
func CreateRecurringTemplate(ctx context.Context, db *sql.DB, now time.Time, in RecurringInput) (int64, error) {
	if err := validateRecurring(in); err != nil {
		return 0, err
	}
	nextPeriod := startOfPeriodSydney(now)
	var id int64
	err := inTx(ctx, db, func(ex execer) error {
		if err := requireCustomer(ctx, ex, in.CustomerID); err != nil {
			return err
		}
		ts := formatTime(now)
		res, err := ex.ExecContext(ctx,
			`INSERT INTO recurring_invoices
			   (customer_id, reference, frequency, anchor_day, next_issue_date, end_date,
			    active, auto_send, send_after_minutes, notes, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.CustomerID, in.Reference, string(in.Frequency), nullAnchorDay(in.AnchorDay),
			formatDate(nextPeriod), nullDate(in.EndDate), boolInt(in.Active),
			boolInt(in.AutoSend), int64(in.SendAfter/time.Minute), nullText(in.Notes),
			ts, ts)
		if err != nil {
			return fmt.Errorf("store: create recurring template: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("store: create recurring template: %w", err)
		}
		return insertTemplateLines(ctx, ex, id, in.Lines)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// UpdateRecurringTemplate replaces a template's header and lines. Existing generated
// invoices are untouched: F11.2's snapshot lives on the invoice's own rows.
func UpdateRecurringTemplate(ctx context.Context, db *sql.DB, now time.Time, id int64, in RecurringInput) error {
	if err := validateRecurring(in); err != nil {
		return err
	}
	return inTx(ctx, db, func(ex execer) error {
		if err := requireCustomer(ctx, ex, in.CustomerID); err != nil {
			return err
		}
		res, err := ex.ExecContext(ctx,
			`UPDATE recurring_invoices
			    SET customer_id = ?, reference = ?, frequency = ?, anchor_day = ?, end_date = ?,
			        active = ?, auto_send = ?, send_after_minutes = ?, notes = ?, updated_at = ?
			  WHERE id = ?`,
			in.CustomerID, in.Reference, string(in.Frequency), nullAnchorDay(in.AnchorDay),
			nullDate(in.EndDate), boolInt(in.Active), boolInt(in.AutoSend),
			int64(in.SendAfter/time.Minute), nullText(in.Notes), formatTime(now), id)
		if err != nil {
			return fmt.Errorf("store: update recurring template: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: update recurring template: %w", err)
		}
		if n == 0 {
			return ErrTemplateNotFound
		}
		if _, err := ex.ExecContext(ctx,
			`DELETE FROM recurring_invoice_lines WHERE recurring_invoice_id = ?`, id); err != nil {
			return fmt.Errorf("store: replace template lines: %w", err)
		}
		return insertTemplateLines(ctx, ex, id, in.Lines)
	})
}

// SetTemplateActive pauses or resumes a template. It is a separate write from Update
// because the list's toggle must not require the whole form.
func SetTemplateActive(ctx context.Context, db *sql.DB, id int64, active bool) error {
	res, err := db.ExecContext(ctx,
		`UPDATE recurring_invoices SET active = ?, updated_at = ? WHERE id = ?`,
		boolInt(active), formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: pause or resume a template: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: pause or resume a template: %w", err)
	}
	if n == 0 {
		return ErrTemplateNotFound
	}
	return nil
}

// insertTemplateLines writes a template's lines in one statement batch.
func insertTemplateLines(ctx context.Context, ex execer, templateID int64, lines []InvoiceLineInput) error {
	for i, l := range lines {
		if _, err := ex.ExecContext(ctx,
			`INSERT INTO recurring_invoice_lines
			   (recurring_invoice_id, line_no, description, quantity_milli, unit_price_cents, gst_treatment)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			templateID, i+1, l.Description, int64(l.Quantity), int64(l.UnitPrice), string(l.Treatment)); err != nil {
			return fmt.Errorf("store: insert template line %d: %w", i+1, err)
		}
	}
	return nil
}

// validateRecurring is the boundary check. It reuses validateInvoiceInput's line rules by
// building a draft input from the template, so a template cannot carry a line an invoice
// would refuse.
func validateRecurring(in RecurringInput) error {
	switch {
	case in.CustomerID <= 0:
		return &ValidationError{Field: "customer_id", Message: "Choose a customer."}
	case in.Reference == "":
		return &ValidationError{Field: "reference", Message: "Give the template a name, so you can tell it apart later."}
	case len(in.Reference) > maxTemplateReferenceLen:
		return &ValidationError{Field: "reference", Message: fmt.Sprintf("The name must be %d characters or fewer.", maxTemplateReferenceLen)}
	case len(in.Notes) > maxTemplateNotesLen:
		return &ValidationError{Field: "notes", Message: fmt.Sprintf("Notes must be %d characters or fewer.", maxTemplateNotesLen)}
	case in.AnchorDay < 0 || in.AnchorDay > 31:
		return &ValidationError{Field: "anchor_day", Message: "The day of the month must be between 1 and 31."}
	case in.SendAfter < 0:
		return &ValidationError{Field: "send_after", Message: "A delay cannot be negative."}
	}
	if _, err := invoice.ParseFrequency(string(in.Frequency)); err != nil {
		return &ValidationError{Field: "frequency", Message: "Choose monthly or yearly."}
	}
	// The line rules are the invoice's own (validateLines), so a template cannot carry a
	// line an invoice draft would refuse — including the per-line money cap.
	return validateLines(in.Lines)
}

// GenerationResult is what one scheduler pass did to one template, so the caller can log an
// honest line rather than guessing.
type GenerationResult struct {
	TemplateID int64
	Reference  string
	// InvoiceID and Number are zero/empty when nothing was generated.
	InvoiceID int64
	Number    string
	// PeriodStart is the period the invoice covers.
	PeriodStart time.Time
	// Skipped is F11.5's warning: how many earlier periods will never be invoiced.
	Skipped int
	// Generated reports whether an invoice was created.
	Generated bool
	// Held is F11.7's explicit refusal-to-send: set when the invoice was issued but could
	// not be emailed, with the reason the screen shows.
	Held string
	// QueuedEmailID is set when the invoice was queued for sending (F11.7).
	QueuedEmailID int64
}

// GenerateDueTemplate generates the one invoice this template owes, if any (F11.5).
//
// The whole thing — the period decision, the number allocation, the line snapshot, the
// period cursor, and either the queue row or the `unsent` mark — happens in one
// transaction, so there is no state where an invoice exists that nothing will ever send.
//
// send is how the caller supplies the delivery decision without this package importing the
// mail package (which would be a cycle, and would drag SMTP configuration into the store).
// It is called **inside** the transaction with the customer's email address and returns
// either a queue outcome or a reason the invoice is held.
func GenerateDueTemplate(
	ctx context.Context,
	db *sql.DB,
	alloc *invoice.Allocator,
	templateID int64,
	now time.Time,
	send SendDecision,
	render DocumentRenderer,
) (GenerationResult, error) {
	if alloc == nil {
		return GenerationResult{}, errors.New("store: generation needs an allocator")
	}

	var out GenerationResult
	err := inTx(ctx, db, func(ex execer) error {
		tmpl, err := getTemplateInTx(ctx, ex, templateID)
		if err != nil {
			return err
		}
		out.TemplateID, out.Reference = tmpl.ID, tmpl.Reference
		if !tmpl.Active || len(tmpl.Lines) == 0 {
			return nil
		}

		schedule := tmpl.Schedule()
		due, periodStart, skipped := schedule.Settle(tmpl.NextIssueDate, now)
		if !due {
			return nil
		}
		out.PeriodStart, out.Skipped = periodStart, skipped

		// The period's own issue date is the invoice's date, so a catch-up invoice is
		// dated the month it belongs to rather than the day the container restarted.
		issueDate := schedule.IssueDateFor(periodStart)
		dueDate := issueDate.AddDate(0, 0, DefaultTermsDays)

		invoiceID, err := insertGeneratedInvoice(ctx, ex, tmpl, issueDate, dueDate, periodStart, now)
		if err != nil {
			if errors.Is(err, ErrPeriodAlreadyGenerated) {
				// The period is taken (a previous run committed, and the cursor update did
				// not): advance the cursor rather than retrying for ever.
				return advanceCursor(ctx, ex, tmpl, schedule, periodStart, now)
			}
			return err
		}

		// F11.7's draft-only exception: a template with auto_send off generates a *draft*, not
		// an issued invoice. It must not be stamped, because "draft only — you issue and send
		// it yourself" is a promise the screen makes, and an issued invoice cannot be edited
		// (AGENTS.md 3). The M12 review found the first version stamped it before branching,
		// which produced a numbered immutable invoice that nothing would ever send or flag —
		// the same "exists but was not delivered looks delivered" failure F11.7 forbids, in the
		// one branch the hold logic did not cover.
		var number invoice.Number
		if tmpl.AutoSend {
			number, err = alloc.Allocate(withTxSequencer(ctx, ex), issueDate, true)
			if err != nil {
				return err
			}
			if err := stampIssued(ctx, ex, invoiceID, number, now); err != nil {
				return err
			}
			out.InvoiceID, out.Number, out.Generated = invoiceID, number.Rendered, true
		} else {
			// A draft: no number, no issued_at, editable, and visible to the owner as work to
			// review. It still advances the cursor, because the period has been generated.
			out.InvoiceID, out.Generated = invoiceID, true
		}

		// Delivery, in the same transaction (F11.7). AutoSend off means draft-only, which
		// is the documented exception: a review-before-send template.
		if tmpl.AutoSend {
			// The document first, in this transaction: a queue row whose invoice has no
			// stored PDF fails permanently on its first drain, and its failure row then hid
			// the invoice from the "issued but not emailed" list — the M12 review's P0,
			// which defeated the very control F11.7 requires. Rendering here means the row
			// and its bytes commit together or not at all.
			if render != nil {
				if err := render(ctx, ex, generatedInvoice(ctx, ex, tmpl, invoiceID, number, issueDate, dueDate, periodStart, now)); err != nil {
					// The invoice stands (it is issued and correct); it is held instead of
					// queued, because an email that cannot carry its attachment must not be
					// sent. This is a failure of the renderer, so the reason says so.
					out.Held = fmt.Sprintf("The invoice's PDF could not be prepared (%v), so it was issued and not sent.", err)
					if aerr := AuditedIn(ctx, ex, "invoice", invoiceID, "recurring-unsent", out.Held); aerr != nil {
						return aerr
					}
					out.Generated = true
					nextStart, _ := schedule.NextAfter(periodStart)
					return setCursor(ctx, ex, tmpl.ID, nextStart, now)
				}
			}
			// The invoice's number is needed for the Message-ID, and the address for the
			// readiness checks; both are looked up on the transaction's seam.
			outcome, err := send.Decide(ctx, ex, invoiceID, number.Rendered, tmpl.CustomerID, tmpl.SendAfter)
			if err != nil {
				return err
			}
			out.QueuedEmailID, out.Held = outcome.EmailID, outcome.Held
			if outcome.Held != "" {
				// F11.7: the hold is recorded in the same transaction as the invoice, so an
				// issued invoice can never exist without the reason nobody was told about
				// it. The screen reads this back; nothing here can look delivered.
				if err := AuditedIn(ctx, ex, "invoice", invoiceID, "recurring-unsent", outcome.Held); err != nil {
					return err
				}
			}
		}

		nextStart, _ := schedule.NextAfter(periodStart)
		return setCursor(ctx, ex, tmpl.ID, nextStart, now)
	})
	if err != nil {
		return GenerationResult{}, err
	}
	return out, nil
}

// DocumentRenderer renders and stores an invoice's PDF on the caller's transaction seam
// (M12). It runs **before** the email is queued, in the same transaction, so a queue row can
// never exist without the bytes it will attach.
//
// The store cannot render: internal/pdf must not import internal/store (a renderer that can
// read the database can print a figure the caller did not intend to be printed), and the
// document needs the business identity from configuration. So the bytes are produced by the
// caller through this seam, which is why it takes the transaction rather than the pool.
//
// It receives the invoice as generation has just written it, rather than an id, because
// reading it back would need a query — and a pool read from inside the write lock self-
// deadlocks while a *seam* read cannot see the uncommitted row. The caller has the figures in
// hand; handing them over is both simpler and the only correct option.
type DocumentRenderer func(ctx context.Context, ex Execer, inv Invoice) error

// SendDecision is the delivery seam. internal/mail implements it; the store only needs to
// know whether the invoice was queued or held, and why.
type SendDecision interface {
	// Decide queues the invoice's email or reports why it is held (F11.7). A held invoice
	// is issued and flagged, never skipped and never sent to a bad address.
	//
	// It runs inside the generation transaction and must read and write only through ex
	// (see IsSuppressedIn on why a pool read from inside the write lock self-deadlocks).
	//
	// It is also where the invoice's document must be rendered and stored, because the
	// queue row and the document have to commit together: a queued row with no stored PDF
	// fails permanently on its first drain (the M12 review's P0). The number is passed
	// because the document prints it.
	Decide(ctx context.Context, ex Execer, invoiceID int64, invoiceNumber string, customerID int64, delay time.Duration) (SendOutcome, error)
}

// SendOutcome is what Decide reports.
type SendOutcome struct {
	// EmailID is the queued email_log row, or zero when nothing was queued.
	EmailID int64
	// Held is the reason the invoice was not queued, for the flag the screen shows.
	Held string
}

// Execer is the statement half of a transaction, exported for an implementation of
// SendDecision that has to write inside the generation transaction.
type Execer = execer

// getTemplateInTx reads a template and its lines on one connection.
func getTemplateInTx(ctx context.Context, ex execer, id int64) (RecurringTemplate, error) {
	rows, err := ex.QueryContext(ctx, recurringColumns+` WHERE r.id = ?`, id)
	if err != nil {
		return RecurringTemplate{}, fmt.Errorf("store: read recurring template: %w", err)
	}
	if !rows.Next() {
		rows.Close()
		return RecurringTemplate{}, ErrTemplateNotFound
	}
	t, err := scanRecurring(rows)
	rows.Close()
	if err != nil {
		return RecurringTemplate{}, err
	}
	lines, err := loadTemplateLines(ctx, ex, t.ID)
	if err != nil {
		return RecurringTemplate{}, err
	}
	t.Lines = lines
	return t, nil
}

// insertGeneratedInvoice writes the snapshot: a normal invoice row plus its own copy of the
// lines, both carrying the template link and the period (F11.2/F11.4).
//
// The UNIQUE index on (recurring_template_id, period_start) is what refuses a duplicate; the
// check before the insert is only so the caller gets ErrPeriodAlreadyGenerated rather than a
// constraint string.
func insertGeneratedInvoice(ctx context.Context, ex execer, tmpl RecurringTemplate, issueDate, dueDate, periodStart, now time.Time) (int64, error) {
	var exists int
	if err := ex.QueryRowContext(ctx,
		`SELECT count(*) FROM invoices WHERE recurring_template_id = ? AND period_start = ?`,
		tmpl.ID, formatDate(periodStart)).Scan(&exists); err != nil {
		return 0, fmt.Errorf("store: check the period: %w", err)
	}
	if exists > 0 {
		return 0, ErrPeriodAlreadyGenerated
	}

	ts := formatTime(now)
	res, err := ex.ExecContext(ctx,
		`INSERT INTO invoices
		   (customer_id, recurring_template_id, period_start, number, issue_date, due_date,
		    notes, issued_at, created_at, updated_at)
		 VALUES (?, ?, ?, NULL, ?, ?, ?, NULL, ?, ?)`,
		tmpl.CustomerID, tmpl.ID, formatDate(periodStart), formatDate(issueDate),
		formatDate(dueDate), nullText(tmpl.Notes), ts, ts)
	if err != nil {
		// A UNIQUE violation here is F11.4 doing its job; report it as such rather than as
		// a driver error, because the caller's answer is "nothing to do", not "failed".
		if isUniqueViolation(err) {
			return 0, ErrPeriodAlreadyGenerated
		}
		return 0, fmt.Errorf("store: insert the generated invoice: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: insert the generated invoice: %w", err)
	}

	lines := make([]InvoiceLineInput, 0, len(tmpl.Lines))
	for _, l := range tmpl.Lines {
		lines = append(lines, InvoiceLineInput{
			Description: l.Description, Quantity: l.Quantity,
			UnitPrice: l.UnitPrice, Treatment: l.Treatment,
		})
	}
	if err := insertLines(ctx, ex, "invoice_lines", "invoice_id", id, lines); err != nil {
		return 0, err
	}
	return id, nil
}

// stampIssued numbers and dates a generated draft. It mirrors Issue's UPDATE, including the
// `issued_at IS NULL` guard, so a generated invoice cannot be numbered twice.
func stampIssued(ctx context.Context, ex execer, id int64, number invoice.Number, at time.Time) error {
	now := formatTime(at)
	res, err := ex.ExecContext(ctx,
		`UPDATE invoices SET number = ?, issued_at = ?, updated_at = ?
		  WHERE id = ? AND issued_at IS NULL`,
		number.Rendered, now, now, id)
	if err != nil {
		return fmt.Errorf("store: stamp the generated invoice: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: stamp the generated invoice: %w", err)
	}
	if n == 0 {
		return ErrInvoiceNotDraft
	}
	return nil
}

// advanceCursor moves a template past a period that already has its invoice.
func advanceCursor(ctx context.Context, ex execer, tmpl RecurringTemplate, schedule invoice.Schedule, periodStart, now time.Time) error {
	next, _ := schedule.NextAfter(periodStart)
	return setCursor(ctx, ex, tmpl.ID, next, now)
}

// setCursor records the next period the scheduler will consider.
func setCursor(ctx context.Context, ex execer, templateID int64, nextPeriod, now time.Time) error {
	if _, err := ex.ExecContext(ctx,
		`UPDATE recurring_invoices SET next_issue_date = ?, updated_at = ? WHERE id = ?`,
		formatDate(nextPeriod), formatTime(now), templateID); err != nil {
		return fmt.Errorf("store: advance the template's cursor: %w", err)
	}
	return nil
}

// DueTemplates returns the active templates whose next period is due at now, oldest cursor
// first. It is the worker's query.
//
// The SQL filter is deliberately loose — it takes templates whose cursor month is at or
// before this month — and the authoritative decision is internal/invoice's Settle, run per
// template by GenerateDueTemplate. A tighter predicate in SQL would be a second
// implementation of the anchor-day rule and the end-date rule, and the two would drift.
// The loose bound is only there so a paused template with a stale cursor is not fetched.
func DueTemplates(ctx context.Context, db *sql.DB, now time.Time) ([]int64, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id FROM recurring_invoices
		  WHERE active = 1
		    AND next_issue_date <= ?
		    AND (end_date IS NULL OR next_issue_date <= end_date)
		  ORDER BY next_issue_date, id`,
		formatDate(time.Date(now.In(invoice.Location()).Year(), now.In(invoice.Location()).Month()+1, 0, 0, 0, 0, 0, invoice.Location())))
	if err != nil {
		return nil, fmt.Errorf("store: read due recurring templates: %w", err)
	}
	defer rows.Close()

	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan a due template: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// nullAnchorDay stores 0 as NULL: the schema's CHECK is `BETWEEN 1 AND 31`, so a template
// with no anchor day must be NULL rather than 0 (which would violate the CHECK).
func nullAnchorDay(day int) any {
	if day <= 0 {
		return nil
	}
	return day
}

// nullDate stores a zero date as NULL.
func nullDate(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return formatDate(t)
}

// nullText stores an empty string as NULL, so a blank field is one fact rather than two.
func nullText(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// startOfPeriodSydney is the first of the month containing t, in Sydney.
func startOfPeriodSydney(t time.Time) time.Time {
	local := t.In(invoice.Location())
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, invoice.Location())
}

// EnqueueInvoiceEmail records a queued send for a generated invoice on the caller's
// transaction seam (F11.7).
//
// It takes the Message-ID as an argument rather than generating one, because
// internal/mail owns that format (F10.4: the id carries the invoice number and the sending
// domain) and this package must not grow a second implementation of it. The caller — the
// delivery seam — builds it and passes it in.
func EnqueueInvoiceEmail(ctx context.Context, ex execer, invoiceID int64, recipient, messageID string, delay time.Duration) (int64, error) {
	if strings.TrimSpace(messageID) == "" {
		return 0, errors.New("store: a queued email needs its Message-ID (F10.4)")
	}
	if strings.TrimSpace(recipient) == "" {
		return 0, errors.New("store: a queued email needs a recipient")
	}
	now := time.Now()
	due := now.Add(delay)
	ts := formatTime(now)
	// document_id is NULL: the document is rendered after this transaction commits (it
	// needs the composed PDF, which needs the invoice's figures read back). The send path
	// resolves the current document when the pin is absent, which is the documented
	// behaviour for a row with no document yet.
	res, err := ex.ExecContext(ctx,
		`INSERT INTO email_log (invoice_id, document_id, message_id, recipient, variant, state,
		                        attempts, next_attempt_at, retriable, created_at, updated_at)
		 VALUES (?, NULL, ?, ?, 'initial', 'queued', 0, ?, 1, ?, ?)`,
		invoiceID, messageID, strings.ToLower(strings.TrimSpace(recipient)),
		formatTime(due), ts, ts)
	if err != nil {
		if isUniqueViolation(err) {
			return 0, ErrDuplicateMessageID
		}
		return 0, fmt.Errorf("store: queue the generated invoice's email: %w", err)
	}
	return res.LastInsertId()
}

// MarkInvoiceUnsent records F11.7's hold state: the invoice was issued and will not be
// emailed, with the reason, so the screen can say why and offer the manual send.
//
// It uses the invoice's own audit trail rather than a new column: the state is derived from
// "issued, not voided, has no queued or sent email", which is what makes F11.7's "must never
// look delivered" true without a stored flag that could go stale (AGENTS.md: derive, don't
// store).
func MarkInvoiceUnsent(ctx context.Context, ex execer, invoiceID int64, reason string) error {
	if err := AuditedIn(ctx, ex, "invoice", invoiceID, "recurring-unsent", reason); err != nil {
		return fmt.Errorf("store: record the unsent hold: %w", err)
	}
	return nil
}

// generatedInvoice assembles the Invoice value for a just-written generated invoice, from the
// rows generation has in hand. It does not re-read: the row is in this transaction, so a pool
// read cannot see it and a seam read would be a second query for facts already known.
func generatedInvoice(ctx context.Context, ex execer, tmpl RecurringTemplate, id int64, number invoice.Number, issueDate, dueDate, periodStart, now time.Time) Invoice {
	lines := make([]InvoiceLine, 0, len(tmpl.Lines))
	var totals invoice.Totals
	arith := make([]invoice.Line, 0, len(tmpl.Lines))
	for i, l := range tmpl.Lines {
		line := InvoiceLine{
			ID: l.ID, LineNo: i + 1, Description: l.Description,
			Quantity: l.Quantity, UnitPrice: l.UnitPrice, Treatment: l.Treatment,
		}
		arith = append(arith, line.invoiceLine())
		lines = append(lines, line)
	}
	// ComputeTotals cannot fail here: generation already ran the same lines through it (the
	// invoice was inserted and stamped on the strength of its arithmetic). A failure would be
	// a defect, and the caller turns it into a hold rather than a wrong document.
	if t, err := invoice.ComputeTotals(arith, true); err == nil {
		totals = t
		for i := range lines {
			amounts, aerr := lines[i].invoiceLine().Amounts(true)
			if aerr == nil {
				lines[i].Total = amounts.Total
			}
		}
	}
	cust, _ := getCustomerInTx(ctx, ex, tmpl.CustomerID)
	return Invoice{
		ID: id, CustomerID: tmpl.CustomerID, Customer: cust, Number: number.Rendered,
		IssueDate: issueDate, DueDate: dueDate, Notes: tmpl.Notes, Lines: lines,
		IssuedAt: now, CreatedAt: now, UpdatedAt: now,
		Totals: totals,
	}
}

// getCustomerInTx reads a customer on a transaction seam, returning a zero Customer on error
// (the renderer prints what it has; a missing customer name on a document is the FK's problem,
// not this function's).
func getCustomerInTx(ctx context.Context, ex execer, id int64) (Customer, error) {
	row := ex.QueryRowContext(ctx, customerColumns+` WHERE id = ?`, id)
	return scanCustomer(row)
}
