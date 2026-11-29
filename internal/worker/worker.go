package worker

// The worker loop (F12.4, F10.7, F10.8).
//
// The worker has two jobs in this milestone: drain the email queue and poll the bounce
// mailbox. Both are periodic rather than event-driven because there is no queue broker and
// no need for one at one invoice a day: a ticker is a tenth of the code of anything else and
// a failure is a delayed send, not a lost one (the row is in the database either way).
//
// Two rules shape the loop:
//
//   - **A tick never runs concurrently with itself.** The loop is sequential, so there is at
//     most one drain and one poll in flight. That is also why store.ClaimEmail is safe: even
//     if a second worker process is started by mistake, the claim is atomic.
//   - **A failure is logged and the loop continues.** A database that is momentarily locked,
//     an SMTP server that is down, a mailbox that will not select — none of these should end
//     the process, because a supervisor restarting it in a loop would be worse than a
//     delayed tick. The exception is a cancelled context, which is a shutdown.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/mail"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// Intervals are the loop's cadence. They are named so a test can shrink them rather than
// hardcoding a 30-second wait.
type Intervals struct {
	// EmailQueue is how often the queue is drained. A newly queued invoice should go out
	// within a minute; the owner clicked a button and expects it to happen.
	EmailQueue time.Duration
	// BouncePoll is how often the bounce mailbox is read. A bounce is not urgent — it is a
	// fact for the next send — so a slower poll is fine and cheaper.
	BouncePoll time.Duration
	// MaxPerDrain bounds one drain pass, so a backlog cannot hold the loop's only goroutine
	// for minutes and starve the bounce poll.
	MaxPerDrain int
}

// DefaultIntervals are the production cadence.
func DefaultIntervals() Intervals {
	return Intervals{
		EmailQueue:  20 * time.Second,
		BouncePoll:  5 * time.Minute,
		MaxPerDrain: 25,
	}
}

// Deps is what the worker needs.
type Deps struct {
	Store     *store.Store
	Sender    *mail.Sender
	Poller    *mail.BouncePoller
	Logger    *slog.Logger
	Intervals Intervals
	// Recurring is the delivery decision for generated invoices (M12, F11.7). Nil means the
	// scheduler generates nothing: an invoice that no one decided how to send is the failure
	// F11.7's compensating control exists to prevent, so the guard is the absence of this
	// dependency rather than a default that quietly sends.
	Recurring store.SendDecision
	// Allocator hands out invoice numbers. Nil disables scheduling for the same reason.
	Allocator *invoice.Allocator
	// RenderDocument stores a generated invoice's PDF, inside the generation transaction
	// (M12's P0 fix). It is the store's own seam type so the call cannot drift from the
	// signature the transaction needs.
	//
	// Nil disables scheduling: a generated invoice with no document would queue an email
	// that fails permanently on its first drain, which is exactly the defect this seam
	// exists to prevent.
	RenderDocument store.DocumentRenderer
	// GSTRegistered is the business's GST registration status (F5a). It reaches a generated
	// invoice's PDF through this field, and that is the point: the document must be computed
	// in the configured mode, not in whichever mode was convenient. Before M14 the renderer
	// was handed figures computed as if registered while the worker passed this flag for the
	// heading, so an unregistered business auto-emailed documents captioned "GST not
	// collected" with GST on them.
	GSTRegistered bool
}

// Run loops until ctx is cancelled. It returns nil on a clean shutdown (F12.7).
func Run(ctx context.Context, deps Deps) error {
	if deps.Store == nil {
		return errors.New("worker: needs an open store")
	}
	if deps.Logger == nil {
		return errors.New("worker: needs a logger")
	}
	iv := deps.Intervals
	if iv.EmailQueue <= 0 {
		iv = DefaultIntervals()
	}

	log := deps.Logger
	log.Info("worker started",
		"email_queue", iv.EmailQueue.String(),
		"bounce_poll", iv.BouncePoll.String(),
		"smtp_configured", deps.Sender != nil && deps.Sender.SMTPConfigured(),
		"bounce_mailbox_configured", deps.Poller != nil && deps.Poller.Configured())

	// Both timers fire immediately on the first tick: a restart should pick up a queue
	// that is already waiting, not wait a full interval to notice.
	emailTick := time.NewTicker(iv.EmailQueue)
	defer emailTick.Stop()
	var bounceTick *time.Ticker
	var bounceC <-chan time.Time
	if deps.Poller != nil && deps.Poller.Configured() {
		bounceTick = time.NewTicker(iv.BouncePoll)
		defer bounceTick.Stop()
		bounceC = bounceTick.C
	} else {
		log.Warn("bounce polling is off: CAFF_BOUNCE_IMAP_* is not fully set, so a delivery failure will not be recorded")
	}

	// The recurring scheduler (M12). It is its own ticker because its cadence is different:
	// an invoice that must go out on the 1st should not wait for the bounce poll, and it must
	// not run every 20 seconds either. One minute is frequent enough that a period is
	// generated within a minute of midnight and cheap enough to be free.
	recurringC := time.Tick(time.Minute)

	// One immediate pass before the first tick's wait, for the restart case above.
	drainOnce(ctx, deps, iv, log)
	pollOnce(ctx, deps, log)
	scheduleOnce(ctx, deps, log)

	for {
		select {
		case <-ctx.Done():
			log.Info("worker stopped cleanly")
			return nil
		case <-emailTick.C:
			drainOnce(ctx, deps, iv, log)
		case <-bounceC:
			pollOnce(ctx, deps, log)
		case <-recurringC:
			scheduleOnce(ctx, deps, log)
		}
	}
}

// drainOnce sends what is due. It is a named function so the tick and the immediate pass
// cannot drift apart.
func drainOnce(ctx context.Context, deps Deps, iv Intervals, log *slog.Logger) {
	if deps.Sender == nil {
		return
	}
	if !deps.Sender.SMTPConfigured() {
		// Nothing to do, and saying so every 20 seconds would be noise. The UI already
		// warns; this is once per process at startup (above).
		return
	}
	res, err := deps.Sender.DrainQueue(ctx, iv.MaxPerDrain)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		log.Error("drain the email queue", "err", err)
		return
	}
	if res.Sent+res.Failed+res.Retried+res.Recovered > 0 {
		log.Info("email queue drained",
			"sent", res.Sent, "failed", res.Failed, "retried", res.Retried, "recovered", res.Recovered)
	}
}

// pollOnce reads the bounce mailbox.
func pollOnce(ctx context.Context, deps Deps, log *slog.Logger) {
	if deps.Poller == nil || !deps.Poller.Configured() {
		return
	}
	res, err := deps.Poller.Poll(ctx, 50)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		log.Error("poll the bounce mailbox", "err", err)
		return
	}
	if res.Parsed+res.Ignored > 0 {
		log.Info("bounce mailbox polled",
			"fetched", res.Fetched, "parsed", res.Parsed, "hard", res.Hard, "soft", res.Soft,
			"ignored", res.Ignored, "errors", res.Errors)
	}
}

// scheduleOnce runs one recurring-invoice pass (M12, F11).
//
// It asks the store which templates are due and generates each one's single period. The
// decision about *which* period is owed lives in internal/invoice's schedule, so this loop
// can only ever generate what that arithmetic says — there is no second opinion here to
// disagree with it.
//
// A failure on one template is logged and the pass continues: one customer with a corrupt
// row must not stop every other invoice going out.
func scheduleOnce(ctx context.Context, deps Deps, log *slog.Logger) {
	if deps.Allocator == nil || deps.Recurring == nil {
		return
	}
	now := time.Now()
	due, err := store.DueTemplates(ctx, deps.Store.DB(), now)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		log.Error("read due recurring templates", "err", err)
		return
	}
	for _, id := range due {
		res, err := store.GenerateDueTemplate(ctx, deps.Store.DB(), deps.Allocator, id, now, deps.Recurring, deps.RenderDocument, deps.GSTRegistered)
		if err != nil {
			// Not fatal: the next pass retries, and the reason is in the log. The transaction
			// rolled back, so nothing was half-written.
			log.Error("generate a recurring invoice", "template", id, "err", err)
			continue
		}
		if !res.Generated {
			continue
		}
		periods := make([]string, 0, len(res.Periods))
		for _, p := range res.Periods {
			periods = append(periods, p.Start.Format("2006-01"))
		}
		log.Info("recurring invoice generated",
			"template", id, "reference", res.Reference, "invoice", res.InvoiceID,
			"number", res.Number, "generated", len(res.Periods),
			"periods", strings.Join(periods, ","),
			"remaining", res.Remaining, "caught_up", res.CaughtUp,
			"queued_email", res.QueuedEmailID, "held", res.Held)
	}
}

// PendingSummary is what a `worker --once` prints: an honest account of the work waiting and
// what one pass did. It exists so the command can be run from a terminal during a drill and
// checked by hand.
type PendingSummary struct {
	QueueRows int64
	Result    mail.DrainResult
	Bounce    mail.PollResult
}

// RunOnce performs one drain and one poll, then returns. It is the test seam and the
// manual-drill path; the deployed worker uses Run.
func RunOnce(ctx context.Context, deps Deps) (PendingSummary, error) {
	var out PendingSummary
	// The scheduler runs first, so an invoice generated by this pass is queued before the
	// drain below looks for work. Otherwise `--once` would generate an invoice and send it on
	// the *next* run, which makes a drill confusing to read.
	if deps.Allocator != nil && deps.Recurring != nil {
		scheduleOnce(ctx, deps, deps.Logger)
	}

	n, err := store.PendingEmailCount(ctx, deps.Store.DB())
	if err != nil {
		return out, fmt.Errorf("count the queue: %w", err)
	}
	out.QueueRows = n
	if deps.Sender != nil && deps.Sender.SMTPConfigured() {
		res, err := deps.Sender.DrainQueue(ctx, 25)
		if err != nil {
			return out, fmt.Errorf("drain the queue: %w", err)
		}
		out.Result = res
	}
	if deps.Poller != nil && deps.Poller.Configured() {
		res, err := deps.Poller.Poll(ctx, 50)
		if err != nil {
			// A bounce poll failure is not a reason to fail the whole pass: the queue work
			// already happened.
			if deps.Logger != nil {
				deps.Logger.Error("poll the bounce mailbox", "err", err)
			}
		} else {
			out.Bounce = res
		}
	}
	return out, nil
}
