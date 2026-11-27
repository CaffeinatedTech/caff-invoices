package invoice

import (
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// Status is the derived state of an invoice (F4.5). Only Draft, Issued and Void
// are stored facts; PartPaid and Paid are derived from the payments, and
// Overdue is never a status at all — see State.Overdue.
type Status string

const (
	StatusDraft    Status = "draft"
	StatusIssued   Status = "issued"
	StatusPartPaid Status = "part-paid"
	StatusPaid     Status = "paid"
	StatusVoid     Status = "void"
)

// State is the stored facts an invoice's status is derived from.
//
// Overdue is deliberately absent (F4.5): it would go stale the moment the clock
// passed midnight, so it is a function of these facts and a caller-supplied
// clock. Nothing in this package reads the wall clock.
type State struct {
	// IsDraft reports that no invoice number has been allocated yet (F4.6).
	IsDraft bool
	// IsVoid reports that the invoice was cancelled. A voided invoice keeps its
	// number forever (F4.8) and is never payable.
	IsVoid bool

	IssueDate time.Time
	// DueDate is the last day the customer may pay. It is a date, not an
	// instant: the invoice is overdue once that whole day has passed in Sydney
	// (see State.Overdue).
	DueDate time.Time

	Total money.Cents
	// AmountPaid is the sum of the non-deleted payments (F4.4). It is a
	// parameter rather than a column because it is derived from the payment
	// rows.
	AmountPaid money.Cents
}

// Outstanding returns what is still owed. It is Total - AmountPaid and may be
// negative when the invoice was overpaid (F5.3): an overpayment is flagged, not
// absorbed, so the caller can show it rather than presenting a zero.
func (s State) Outstanding() money.Cents {
	return s.Total.Sub(s.AmountPaid)
}

// IsOverpaid reports that more than the total was paid (F5.3).
func (s State) IsOverpaid() bool {
	return s.AmountPaid.Compare(s.Total) > 0
}

// Status returns the derived status as of now.
//
// Order matters: Void wins over everything (a voided invoice is never payable
// whatever was paid against it before), then Draft (an unissued invoice has no
// number and is not a debt), then payment state.
func (s State) Status(now time.Time) Status {
	switch {
	case s.IsVoid:
		return StatusVoid
	case s.IsDraft:
		return StatusDraft
	case s.Outstanding().Compare(0) <= 0:
		return StatusPaid
	case s.AmountPaid.IsZero():
		return StatusIssued
	default:
		return StatusPartPaid
	}
}

// Overdue reports whether the invoice is payable and the due date has passed.
//
// It is a function of the due date, the outstanding amount and a passed-in
// clock, and never a stored flag (F4.5). The comparison is on Sydney calendar
// days, not instants: an invoice due on 30 June is not overdue at 09:00 on 30
// June, and becomes overdue at 00:00 on 1 July Sydney. Comparing instants
// against midnight instead makes an invoice overdue for its entire due date,
// which is a day early for every customer.
//
// A paid, void, or draft invoice is never overdue: there is nothing to chase.
func (s State) Overdue(now time.Time) bool {
	if s.IsVoid || s.IsDraft || s.Outstanding().Compare(0) <= 0 {
		return false
	}
	// A zero DueDate means "not set", not "due in year 1". Without this guard an
	// issued invoice with no due date reads as overdue the instant it exists,
	// which is exactly the invented urgency AGENTS.md forbids — and it would be
	// the first thing on the first screen.
	if s.DueDate.IsZero() {
		return false
	}
	return startOfDay(now).After(startOfDay(s.DueDate))
}

// startOfDay returns midnight Sydney on t's Sydney calendar day. It is used only
// for day-granularity comparisons, so the instant it returns is never displayed
// or stored.
func startOfDay(t time.Time) time.Time {
	y, m, d := t.In(sydney).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, sydney)
}
