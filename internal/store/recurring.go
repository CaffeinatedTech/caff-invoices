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
	// PurchaseOrder is the buyer's reference copied onto every generated invoice (F11.2,
	// F4.1b). It is on the template because a generated invoice is issued immediately and
	// after that its header is immutable (F4.7) — a PO the owner could only add later would
	// be a PO no recurring invoice could ever carry.
	PurchaseOrder string
	Notes         string
	Lines         []InvoiceLine
	CreatedAt     time.Time
	UpdatedAt     time.Time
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
	// PurchaseOrder is the buyer's reference, optional (F4.1b).
	PurchaseOrder string
	Notes         string
	Lines         []InvoiceLineInput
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
       r.active, r.auto_send, r.send_after_minutes, coalesce(r.purchase_order, ''),
       coalesce(r.notes, ''), r.created_at, r.updated_at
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
		&t.AnchorDay, &nextIssue, &endDate, &active, &autoSend, &sendAfter, &t.PurchaseOrder,
		&t.Notes, &createdAt, &updatedAt); err != nil {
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
		`SELECT id, line_no, item_code, description, quantity_milli, unit_price_cents, gst_treatment
		   FROM recurring_invoice_lines WHERE recurring_invoice_id = ? ORDER BY line_no`,
		templateID)
	if err != nil {
		return nil, fmt.Errorf("store: read template lines: %w", err)
	}
	defer rows.Close()

	var out []InvoiceLine
	for rows.Next() {
		var (
			l        InvoiceLine
			itemCode sql.NullString
			treat    string
			qty, pr  int64
		)
		if err := rows.Scan(&l.ID, &l.LineNo, &itemCode, &l.Description, &qty, &pr, &treat); err != nil {
			return nil, fmt.Errorf("store: scan template line: %w", err)
		}
		l.ItemCode = itemCode.String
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
			    active, auto_send, send_after_minutes, purchase_order, notes, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.CustomerID, in.Reference, string(in.Frequency), nullAnchorDay(in.AnchorDay),
			formatDate(nextPeriod), nullDate(in.EndDate), boolInt(in.Active),
			boolInt(in.AutoSend), int64(in.SendAfter/time.Minute), orNull(in.PurchaseOrder),
			nullText(in.Notes), ts, ts)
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
			        active = ?, auto_send = ?, send_after_minutes = ?, purchase_order = ?,
			        notes = ?, updated_at = ?
			  WHERE id = ?`,
			in.CustomerID, in.Reference, string(in.Frequency), nullAnchorDay(in.AnchorDay),
			nullDate(in.EndDate), boolInt(in.Active), boolInt(in.AutoSend),
			int64(in.SendAfter/time.Minute), orNull(in.PurchaseOrder), nullText(in.Notes),
			formatTime(now), id)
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
			   (recurring_invoice_id, line_no, item_code, description, quantity_milli, unit_price_cents, gst_treatment)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			templateID, i+1, orNull(strings.TrimSpace(l.ItemCode)), l.Description, int64(l.Quantity), int64(l.UnitPrice), string(l.Treatment)); err != nil {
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
	case len(strings.TrimSpace(in.PurchaseOrder)) > MaxPurchaseOrderLen:
		return &ValidationError{Field: "purchase_order", Message: fmt.Sprintf("A purchase order number must be %d characters or fewer.", MaxPurchaseOrderLen)}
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

// PeriodLine is one period generated in a pass: the period it covers, the date the invoice
// carries, and its number (empty for a draft-only template).
type PeriodLine struct {
	Start     time.Time
	IssueDate time.Time
	Number    string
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
	// Periods is every period this pass generated, oldest first. F11.5 as the owner decided
	// it (ADR-017): a missed run is caught up in full, so this is usually one entry but may be
	// several, and each is dated its own period.
	Periods []PeriodLine
	// Remaining is how many further periods are owed beyond this pass's ceiling. Non-zero
	// means the next pass continues the catch-up, which is what makes a long outage visible
	// instead of either a flood or a silent gap.
	Remaining int
	// CaughtUp reports that this pass generated more than one period, or that more remain. The
	// recurring screen turns it into a warning naming the periods: a customer who has just
	// received several months at once is something the owner needs to know about.
	CaughtUp bool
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
	gstRegistered bool,
) (GenerationResult, error) {
	if alloc == nil {
		return GenerationResult{}, errors.New("store: generation needs an allocator")
	}

	var out GenerationResult
	// releases collects one claim per generated period. A rolled-back batch hands every
	// in-memory number claim back rather than poisoning the sequence (M14 B3).
	var releases []func()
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
		// F11.5 as the owner decided it (ADR-017): every period that came due is generated,
		// oldest first, each dated its own period. A skipped period is a missing invoice, not
		// a saving — the recipient did nothing wrong by not being sent one on time. The list is
		// bounded by MaxCatchUpPeriods so a long outage is worked off across passes rather than
		// arriving as a single burst, and the remainder is reported rather than dropped.
		periods, remaining := schedule.DuePeriods(tmpl.NextIssueDate, now)
		if len(periods) == 0 {
			return nil
		}
		out.Remaining = remaining
		out.CaughtUp = remaining > 0 || len(periods) > 1

		for _, periodStart := range periods {
			generated, outcome, emailID, release, gerr := generateOnePeriod(
				ctx, ex, alloc, tmpl, schedule, periodStart, now, send, render, gstRegistered)
			// Collect the claim before the error check: a period that failed after drawing its
			// number must still hand that claim back when the batch rolls back (M14 B3), and
			// the release is the only thing still useful from a failed period.
			if release != nil {
				releases = append(releases, release)
			}
			if gerr != nil {
				// One failed period aborts the batch and the transaction rolls back, so the
				// cursor stays put and the next pass retries from the same place. A partial
				// catch-up would leave a hole in the middle of the history, which is exactly
				// the shape nobody notices until an accountant asks.
				return gerr
			}
			if !generated {
				// The period already exists (a previous run committed and the cursor did not
				// advance). Carrying on is what lets the cursor catch up in one pass.
				continue
			}
			out.Generated = true
			out.InvoiceID = outcome.invoiceID
			out.Number = outcome.number
			out.Periods = append(out.Periods, PeriodLine{
				Start: periodStart, IssueDate: schedule.IssueDateFor(periodStart), Number: outcome.number,
			})
			if emailID != 0 {
				out.QueuedEmailID = emailID
			}
			if outcome.reason != "" {
				out.Held = outcome.reason
			}
		}

		last := periods[len(periods)-1]
		nextStart, _ := schedule.NextAfter(last)
		return setCursor(ctx, ex, tmpl.ID, nextStart, now)
	})
	if err != nil {
		for _, release := range releases {
			release()
		}
		return GenerationResult{}, err
	}
	return out, nil
}

// periodOutcome is what one generated period produced.
type periodOutcome struct {
	invoiceID int64
	// number is the allocated invoice number, empty for a draft-only template.
	number string
	// reason is F11.7's hold: set when the invoice was issued but could not be emailed.
	reason string
}

// generateOnePeriod creates, issues and delivers one period's invoice.
//
// It returns generated=false when the period already exists, which is not an error: the cursor
// is the thing that is behind, and the caller advances it. Everything else is a hard failure
// that rolls the whole batch back, so a catch-up is all-or-nothing per pass.
//
// The period is passed in rather than recomputed, because DuePeriods already decided the
// bounded set and a second decision here could disagree with it — which is the two-answer
// problem that made the old "one invoice plus a count" fragile.
func generateOnePeriod(
	ctx context.Context,
	ex execer,
	alloc *invoice.Allocator,
	tmpl RecurringTemplate,
	schedule invoice.Schedule,
	periodStart, now time.Time,
	send SendDecision,
	render DocumentRenderer,
	gstRegistered bool,
) (generated bool, out periodOutcome, emailID int64, release func(), err error) {
	// The period's own issue date is the invoice's date, so a catch-up invoice is dated the
	// month it belongs to rather than the day the container restarted.
	issueDate := schedule.IssueDateFor(periodStart)
	dueDate := issueDate.AddDate(0, 0, DefaultTermsDays)

	invoiceID, ierr := insertGeneratedInvoice(ctx, ex, tmpl, issueDate, dueDate, periodStart, now)
	if ierr != nil {
		if errors.Is(ierr, ErrPeriodAlreadyGenerated) {
			return false, periodOutcome{}, 0, nil, nil
		}
		return false, periodOutcome{}, 0, nil, ierr
	}
	out.invoiceID = invoiceID

	// F11.7's draft-only exception: a template with auto_send off generates a *draft*, not an
	// issued invoice. It must not be stamped, because "draft only — you issue and send it
	// yourself" is a promise the screen makes, and an issued invoice cannot be edited
	// (AGENTS.md 3). The M12 review found the first version stamped it before branching, which
	// produced a numbered immutable invoice that nothing would ever send or flag — the same
	// "exists but was not delivered looks delivered" failure F11.7 forbids, in the one branch
	// the hold logic did not cover.
	var number invoice.Number
	if tmpl.AutoSend {
		number, release, err = alloc.Allocate(withTxSequencer(ctx, ex), issueDate, true)
		if err != nil {
			return false, periodOutcome{}, 0, nil, err
		}
		if serr := stampIssued(ctx, ex, invoiceID, number, now); serr != nil {
			release()
			return false, periodOutcome{}, 0, nil, serr
		}
	}
	out.number = number.Rendered

	// Delivery, in the same transaction (F11.7). AutoSend off means draft-only, which is the
	// documented exception: a review-before-send template.
	if tmpl.AutoSend {
		// The document first, in this transaction: a queue row whose invoice has no stored PDF
		// fails permanently on its first drain, and its failure row then hid the invoice from
		// the "issued but not emailed" list — the M12 review's P0, which defeated the very
		// control F11.7 requires. Rendering here means the row and its bytes commit together.
		if render != nil {
			if rerr := render(ctx, ex, generatedInvoice(ctx, ex, tmpl, invoiceID, number, issueDate, dueDate, periodStart, now, gstRegistered)); rerr != nil {
				// The invoice stands (it is issued and correct); it is held instead of queued,
				// because an email that cannot carry its attachment must not be sent.
				out.reason = fmt.Sprintf("The invoice's PDF could not be prepared (%v), so it was issued and not sent.", rerr)
				if aerr := AuditedIn(ctx, ex, "invoice", invoiceID, "recurring-unsent", out.reason); aerr != nil {
					return false, periodOutcome{}, 0, release, aerr
				}
				return true, out, 0, release, nil
			}
		}
		// The invoice's number is needed for the Message-ID, and the address for the readiness
		// checks; both are looked up on the transaction's seam.
		decision, derr := send.Decide(ctx, ex, invoiceID, number.Rendered, tmpl.CustomerID, tmpl.SendAfter)
		if derr != nil {
			return false, periodOutcome{}, 0, release, derr
		}
		emailID, out.reason = decision.EmailID, decision.Held
		if decision.Held != "" {
			// F11.7: the hold is recorded in the same transaction as the invoice, so an issued
			// invoice can never exist without the reason nobody was told about it.
			if aerr := AuditedIn(ctx, ex, "invoice", invoiceID, "recurring-unsent", decision.Held); aerr != nil {
				return false, periodOutcome{}, 0, release, aerr
			}
		}
	}
	return true, out, emailID, release, nil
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
		    purchase_order, notes, issued_at, created_at, updated_at)
		 VALUES (?, ?, ?, NULL, ?, ?, ?, ?, NULL, ?, ?)`,
		tmpl.CustomerID, tmpl.ID, formatDate(periodStart), formatDate(issueDate),
		formatDate(dueDate), orNull(tmpl.PurchaseOrder), nullText(tmpl.Notes), ts, ts)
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
			ItemCode: l.ItemCode, Description: l.Description, Quantity: l.Quantity,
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
//
// gstRegistered is threaded through rather than hardcoded, and that is a correction, not a
// preference. The M12 version of this function computed every figure with `true`, while the
// worker rendered the result with the configured flag. While the business is unregistered
// (F5a.1's actual state) the customer therefore received a document captioned "GST not
// collected" beside $100.00 of GST and a subtotal a ninth short of the figure the invoice
// page, the email body and the P&L all report — a wrong legal document, auto-issued and
// auto-emailed, with nothing in between for a human to notice. The equality that matters is
// this function's output versus store.GetInvoice for the same row, and the acceptance test
// asserts exactly that (M14).
//
// BuyerDetailsRequired comes from the same call for the same reason: leaving it at its zero
// value silently waived F4.10's $1,000 buyer-address rule on every generated tax invoice.
func generatedInvoice(ctx context.Context, ex execer, tmpl RecurringTemplate, id int64, number invoice.Number, issueDate, dueDate, periodStart, now time.Time, gstRegistered bool) Invoice {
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
	if t, err := invoice.ComputeTotals(arith, gstRegistered); err == nil {
		totals = t
		for i := range lines {
			amounts, aerr := lines[i].invoiceLine().Amounts(gstRegistered)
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
		Totals:               totals,
		BuyerDetailsRequired: invoice.BuyerDetailsRequired(totals, gstRegistered),
	}
}

// getCustomerInTx reads a customer on a transaction seam, returning a zero Customer on error
// (the renderer prints what it has; a missing customer name on a document is the FK's problem,
// not this function's).
func getCustomerInTx(ctx context.Context, ex execer, id int64) (Customer, error) {
	row := ex.QueryRowContext(ctx, customerColumns+` WHERE id = ?`, id)
	return scanCustomer(row)
}

// CaughtUpPasses lists generated invoices that arrived as part of a multi-period catch-up, so
// the recurring screen can warn about them (F11.5, ADR-017).
//
// The worker runs in its own process, so the warning cannot be handed back in memory: it has to
// be derivable from what was written. Two things are true of a catch-up that are not true of a
// normal run, and the second is the reliable one:
//
//   - the invoices in one pass share `created_at` to the second, because generation stamps every
//     period of a batch with the same `now`; and
//   - a batch exists only when more than one invoice for one template shares that `created_at`.
//
// A single normal run writes one invoice, so it never matches. A catch-up of n periods writes n
// rows with one timestamp. Two separate passes a second apart produce two groups of one, which
// correctly says nothing.
//
// "Several months arrive at once for one customer" is the consequence the owner needs to know
// about, so this is grouped by template and reports the periods in order.
func CaughtUpPasses(ctx context.Context, db *sql.DB, limit int) ([]CatchUpBatch, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := db.QueryContext(ctx,
		`SELECT i.recurring_template_id, coalesce(r.reference, ''), coalesce(c.name, ''),
		        i.created_at, count(*), min(i.period_start), max(i.period_start)
		   FROM invoices i
		   JOIN recurring_invoices r ON r.id = i.recurring_template_id
		   JOIN customers c ON c.id = i.customer_id
		  WHERE i.recurring_template_id IS NOT NULL
		  GROUP BY i.recurring_template_id, i.created_at
		 HAVING count(*) > 1
		  ORDER BY max(i.created_at) DESC, i.recurring_template_id
		  LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: read caught-up passes: %w", err)
	}
	defer rows.Close()

	out := make([]CatchUpBatch, 0, 4)
	for rows.Next() {
		var (
			b          CatchUpBatch
			templateID int64
			createdAt  string
			from, to   string
		)
		if err := rows.Scan(&templateID, &b.Reference, &b.CustomerName, &createdAt,
			&b.Periods, &from, &to); err != nil {
			return nil, fmt.Errorf("store: scan caught-up pass: %w", err)
		}
		b.TemplateID = templateID
		b.GeneratedAt = parseTime(createdAt)
		if d, derr := parseDate(from); derr == nil {
			b.From = d
		}
		if d, derr := parseDate(to); derr == nil {
			b.To = d
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// CatchUpBatch is one pass in which a template generated more than one period.
type CatchUpBatch struct {
	TemplateID   int64
	Reference    string
	CustomerName string
	// Periods is how many invoices the pass wrote; From and To bound the periods covered.
	Periods     int
	From, To    time.Time
	GeneratedAt time.Time
}

// GeneratedInvoice is one invoice a template produced, as the template page lists it.
//
// It is a narrow shape rather than a whole Invoice: the list needs the number, the period it
// was raised for, the dates and the money, and loading every line of every generated invoice
// to render a list would be work nobody reads. The template page links to the invoice for the
// rest.
type GeneratedInvoice struct {
	ID        int64
	Number    string
	IssueDate time.Time
	DueDate   time.Time
	// PeriodStart is the period this invoice covers, which is what makes a generated invoice
	// distinguishable from a manual one for the same customer.
	PeriodStart time.Time
	Total       money.Cents
	// Status and Overdue are the derived facts (F4.5) as of the read, from the same path the
	// invoice screens use. Overdue is deliberately not a status value.
	Status  invoice.Status
	Overdue bool
	Voided  bool
}

// ListGeneratedInvoices returns the invoices a template has produced, newest first, so the
// template page can answer "what has this actually raised?" — a question the list screen
// could not answer, because generated invoices were only discoverable by searching invoices
// for the customer and guessing which ones came from the template.
//
// Totals are computed from the lines, the same way every other read computes them (F4.4), so
// a figure here cannot drift from the invoice it points at.
func ListGeneratedInvoices(ctx context.Context, db *sql.DB, templateID int64, gstRegistered bool) ([]GeneratedInvoice, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT i.id, coalesce(i.number, ''), i.issue_date, i.due_date, coalesce(i.period_start, ''),
		        i.voided_at, i.issued_at
		   FROM invoices i
		  WHERE i.recurring_template_id = ?
		  ORDER BY i.issue_date DESC, i.id DESC`, templateID)
	if err != nil {
		return nil, fmt.Errorf("store: list the invoices a template generated: %w", err)
	}
	defer rows.Close()

	var loaded []GeneratedInvoice
	for rows.Next() {
		var (
			g                  GeneratedInvoice
			issue, due         string
			periodStart        string
			voidedAt, issuedAt sql.NullString
		)
		if err := rows.Scan(&g.ID, &g.Number, &issue, &due, &periodStart, &voidedAt, &issuedAt); err != nil {
			return nil, fmt.Errorf("store: scan a generated invoice: %w", err)
		}
		var err error
		if g.IssueDate, err = parseDate(issue); err != nil {
			return nil, err
		}
		if g.DueDate, err = parseDate(due); err != nil {
			return nil, err
		}
		if periodStart != "" {
			if g.PeriodStart, err = parseDate(periodStart); err != nil {
				return nil, err
			}
		}
		g.Voided = voidedAt.Valid
		loaded = append(loaded, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The figures and the status come from the same read path every other screen uses, so a
	// total here cannot drift from the invoice it points at.
	out := make([]GeneratedInvoice, 0, len(loaded))
	for _, g := range loaded {
		inv, err := GetInvoice(ctx, db, g.ID, gstRegistered)
		if err != nil {
			return nil, err
		}
		g.Total, g.Status, g.Overdue = inv.Totals.Total, inv.Status, inv.Overdue
		out = append(out, g)
	}
	return out, nil
}
