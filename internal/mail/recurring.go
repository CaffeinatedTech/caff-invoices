package mail

// The delivery half of recurring-invoice generation (M12, F11.7).
//
// internal/store generates an invoice and has to decide, **inside the same transaction**,
// whether to queue its email or hold it as `unsent`. It cannot call this package to do that
// — the dependency runs this way, not the other way — so it declares a two-method seam and
// this file implements it.
//
// Three rules are load-bearing:
//
//  1. **Held, not skipped, and never sent to a bad address.** A customer with no email, a
//     suppression, or a hard bounce on record means the invoice is issued and flagged with
//     the reason. F11.7 is explicit that an invoice which exists but was not delivered must
//     never look delivered — so the flag travels with it.
//  2. **Not configured is also a hold, not a failure.** A worker with no SMTP block should
//     still issue the invoice (the document is the point) and say why it is waiting. Holding
//     it means the owner sees it in the list and can send it once the server is configured,
//     instead of finding a month of invoices that never existed.
//  3. **Everything runs on the transaction's connection.** The generation transaction holds
//     SQLite's write lock, so a read on the pool from inside it self-deadlocks. That is why
//     the seam passes the store's seam through rather than a *sql.DB.
//
// The queue row is inserted directly rather than through Sender.QueueSend: QueueSend reads
// the invoice through the pool (which would deadlock here) and builds the document, which
// generation must not do — the PDF is rendered after the transaction commits, by the caller.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// RecurringSender implements store.SendDecision for the worker.
type RecurringSender struct {
	// DB is used for nothing inside a generation transaction; it is here only so a caller
	// can tell whether this object was built at all. Everything transactional goes through
	// the seam.
	cfg SMTPConfig
}

// NewRecurringSender builds the delivery decision from the same SMTP configuration the
// Sender uses, so "configured" means one thing in both places.
func NewRecurringSender(cfg SMTPConfig) *RecurringSender {
	return &RecurringSender{cfg: cfg}
}

// Decide queues the invoice's email, or reports why it is held (F11.7).
//
// The order matters: no address, then suppression, then hard bounce, then SMTP
// configuration. Each is a different sentence, and the most specific one wins so the owner
// knows what to fix.
func (r *RecurringSender) Decide(ctx context.Context, ex store.Execer, invoiceID int64, invoiceNumber string, customerID int64, delay time.Duration) (store.SendOutcome, error) {
	var to string
	if err := ex.QueryRowContext(ctx,
		`SELECT coalesce(email, '') FROM customers WHERE id = ?`, customerID).Scan(&to); err != nil {
		// A missing customer is impossible here (the invoice's FK). A read error becomes a
		// hold with a reason rather than an aborted generation, because aborting would lose
		// the period: F11.4 refuses to regenerate it, so the month would simply never be
		// invoiced.
		return store.SendOutcome{Held: "The customer's email address could not be read, so the invoice was issued and not sent."}, nil
	}
	to = strings.TrimSpace(to)

	readiness, err := store.ReadinessIn(ctx, ex, to, r.cfg.Configured(), r.cfg.Missing())
	if err != nil {
		return store.SendOutcome{}, err
	}
	switch {
	case readiness.NoAddress:
		return store.SendOutcome{Held: "No billing email address for this customer, so the invoice was issued and not sent."}, nil
	case readiness.Suppressed:
		return store.SendOutcome{Held: "This address is on the suppression list, so the invoice was issued and not sent."}, nil
	case readiness.HasHardBounce:
		// A hard bounce is a warning with an explicit override in the manual path
		// (F10.8). For an automatic send there is nobody to ask, so the invoice waits.
		reason := readiness.LastBounceReason
		if reason == "" {
			reason = "a previous delivery failed permanently"
		}
		return store.SendOutcome{Held: fmt.Sprintf("A previous email to this address hard-bounced (%s), so the invoice was issued and not sent.", reason)}, nil
	case !readiness.SMTPConfigured:
		return store.SendOutcome{Held: "Email is not configured on this server, so the invoice was issued and not sent."}, nil
	}

	messageID, err := NewMessageID(r.cfg.From, invoiceNumber)
	if err != nil {
		return store.SendOutcome{}, err
	}
	id, err := store.EnqueueInvoiceEmail(ctx, ex, invoiceID, to, messageID, delay)
	if err != nil {
		return store.SendOutcome{}, err
	}
	return store.SendOutcome{EmailID: id}, nil
}
