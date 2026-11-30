package mail

// The sender: the one place a message becomes a real send (F10.7).
//
// The rules this file implements, in the order they matter:
//
//  1. **Acceptance is recorded before anything else may happen.** The moment the
//     transport returns without error the row is marked accepted, and only then is
//     anything logged or audited. See store.MarkEmailAccepted for why the ordering is
//     the substance of F10.7.
//  2. **A suppression or a missing address is refused before the queue is touched**,
//     not after a message has been built. F10.10 is absolute: a suppressed address
//     never receives mail from here, including from an automatic recurring send.
//  3. **A hard bounce warns rather than silently blocking** (F10.8). The caller may
//     proceed with an explicit override, and the UI must have asked.
//  4. **A failure is classified, not guessed.** A 5xx and a hard bounce are permanent;
//     a greylist, a timeout and a relay restart are retriable. The classification is
//     persisted so a restart does not change the answer.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// Identity is the seller's configuration as the message needs it. It is a value
// struct rather than config.Config so this package has no opinion about environment
// variables.
type Identity struct {
	Seller  Seller
	Payment PaymentDetails
}

// Sender composes and sends invoice email.
type Sender struct {
	db        *sql.DB
	transport Transport
	cfg       SMTPConfig
	id        Identity
	gst       bool
	logger    *slog.Logger
	// now is injected so a test can move the clock for backoff and Date headers. A
	// nil now means time.Now.
	now func() time.Time
}

// SenderConfig is what NewSender needs.
type SenderConfig struct {
	Store     *store.Store
	Transport Transport
	SMTP      SMTPConfig
	Identity  Identity
	// GSTRegistered decides the GST caption in the body, so it cannot disagree with
	// the document (F5a).
	GSTRegistered bool
	Logger        *slog.Logger
	// Now is optional; nil means time.Now.
	Now func() time.Time
}

// NewSender builds a Sender.
func NewSender(cfg SenderConfig) (*Sender, error) {
	if cfg.Store == nil {
		return nil, errors.New("mail: NewSender needs an open store")
	}
	if cfg.Transport == nil {
		return nil, errors.New("mail: NewSender needs a transport; nil would mean a send that goes nowhere silently")
	}
	s := &Sender{
		db:        cfg.Store.DB(),
		transport: cfg.Transport,
		cfg:       cfg.SMTP,
		id:        cfg.Identity,
		gst:       cfg.GSTRegistered,
		logger:    cfg.Logger,
		now:       cfg.Now,
	}
	if s.logger == nil {
		s.logger = slog.New(slog.DiscardHandler)
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Clock returns the sender's current time, for a caller that wants the same clock the
// queue uses.
func (s *Sender) Clock() time.Time { return s.now() }

// SMTPConfigured reports whether this process can send at all. It is exposed so the UI
// can show a banner instead of failing per click (F10's "visible warning in the UI when
// it is unconfigured").
func (s *Sender) SMTPConfigured() bool { return s.cfg.Configured() }

// MissingConfig names the unset SMTP variables.
func (s *Sender) MissingConfig() []string { return s.cfg.Missing() }

// QueueOptions is what the UI chooses when it queues a send.
type QueueOptions struct {
	InvoiceID int64
	Variant   Variant
	// OverrideHardBounce permits a send to an address that hard-bounced before. It is
	// the "explicit override" F10.8 requires, and the UI must have shown the warning.
	OverrideHardBounce bool
	// Delay postpones the first attempt (F11.7's send_after).
	Delay time.Duration
}

// QueueResult is what QueueSend did, so a handler can say something specific.
type QueueResult struct {
	EmailID      int64
	MessageID    string
	DocumentID   int64
	Recipient    string
	Variant      Variant
	FirstAttempt time.Time
}

// QueueSend validates and enqueues a send. It does not send: the worker does
// (F10.7's "queued and asynchronous").
//
// Everything that can be decided now is decided now: the invoice must be issued, not
// void, have a stored document, and the address must be sendable. The alternative —
// discovering it in the worker — is a queued row that fails for a reason the person
// who clicked could have been told immediately.
func (s *Sender) QueueSend(ctx context.Context, opts QueueOptions) (QueueResult, error) {
	inv, err := store.GetInvoice(ctx, s.db, opts.InvoiceID, s.gst)
	if err != nil {
		return QueueResult{}, err
	}
	if inv.IsDraft() {
		return QueueResult{}, fmt.Errorf("%w: a draft has no document to send", ErrIncompleteMessage)
	}
	if inv.IsVoid() {
		return QueueResult{}, fmt.Errorf("%w: a voided invoice is not payable and must not be sent as one", ErrIncompleteMessage)
	}

	// The document: the current stored bytes. F9.1's whole promise is that this is the
	// PDF the customer receives, and pinning its id on the row means a later re-render
	// cannot swap the attachment under a queued send.
	doc, _, err := store.CurrentDocument(ctx, s.db, inv.ID)
	if errors.Is(err, store.ErrNotFound) {
		return QueueResult{}, fmt.Errorf("%w: this invoice has no stored PDF; render it first", ErrNoAttachment)
	}
	if err != nil {
		return QueueResult{}, err
	}

	to := recipientFor(inv)
	readiness, err := store.ReadinessFor(ctx, s.db, to, s.cfg.Configured(), s.cfg.Missing())
	if err != nil {
		return QueueResult{}, err
	}
	if readiness.NoAddress {
		return QueueResult{}, fmt.Errorf("%w: %s", store.ErrNoEmailQueued, readiness.Blocking())
	}
	if readiness.Suppressed {
		return QueueResult{}, fmt.Errorf("%w: %s", store.ErrSuppressed, readiness.Blocking())
	}
	// An unconfigured SMTP block is a refusal here, not a queued row that the worker will
	// fail. The drill found the earlier version doing exactly that: the page said "Cannot
	// send" and the POST still wrote a `queued` row, which is a queue that grows for a
	// reason the person who clicked was already told — and a row that looks like work in
	// progress when nothing can ever make progress.
	if !s.cfg.Configured() {
		return QueueResult{}, fmt.Errorf("%w: SMTP is not configured (%s)",
			ErrNotConfigured, strings.Join(s.cfg.Missing(), ", "))
	}
	if readiness.HasHardBounce && !opts.OverrideHardBounce {
		return QueueResult{}, fmt.Errorf("%w: a previous send to %s hard-bounced (%s); confirm the address is right before sending again",
			ErrHardBounceOnRecord, to, readiness.LastBounceReason)
	}

	messageID, err := NewMessageID(s.cfg.From, inv.Number)
	if err != nil {
		return QueueResult{}, err
	}
	variant := opts.Variant
	if !variant.Valid() {
		variant = VariantInitial
	}
	due := s.now().Add(opts.Delay)
	id, err := store.EnqueueEmail(ctx, s.db, store.EmailLog{
		InvoiceID:  inv.ID,
		DocumentID: doc.ID,
		MessageID:  messageID,
		Recipient:  to,
		Variant:    string(variant),
	}, due)
	if err != nil {
		return QueueResult{}, err
	}

	// The audit row is the record a customer dispute is answered from (F10.1). It is
	// best-effort: a missing audit row must not stop the queue entry that was already
	// written.
	if aerr := store.Audited(ctx, s.db, "invoice", inv.ID, "email-queued",
		fmt.Sprintf("%s to %s (%s)", variant, to, messageID)); aerr != nil {
		s.logger.WarnContext(ctx, "audit the queued email", "invoice", inv.ID, "err", aerr)
	}
	return QueueResult{
		EmailID:      id,
		MessageID:    messageID,
		DocumentID:   doc.ID,
		Recipient:    to,
		Variant:      variant,
		FirstAttempt: due,
	}, nil
}

// ErrInvoiceVoid means a queued email's invoice was voided before it went out, so it must not be
// delivered. Permanent: a withdrawn invoice does not become payable later.
var ErrInvoiceVoid = errors.New("mail: the invoice was voided")

// ErrHardBounceOnRecord means a previous send to this address bounced and the caller
// has not confirmed an override.
var ErrHardBounceOnRecord = errors.New("mail: a previous send to this address hard-bounced")

// recipientFor is the customer's billing address, preferring the display form only
// for cosmetics elsewhere. The address itself is what SMTP uses.
func recipientFor(inv store.Invoice) string {
	if a := strings.TrimSpace(inv.Customer.Email); a != "" {
		return a
	}
	return strings.TrimSpace(inv.Customer.EmailDisplay)
}

// DrainResult reports what one drain pass did, so the worker logs one honest line.
type DrainResult struct {
	Sent      int
	Failed    int
	Retried   int
	Recovered int
	// Suppressed counts queued rows abandoned because their address is on the suppression
	// list after they were queued (F10.10).
	Suppressed int
}

// DrainQueue sends due messages, up to max, and returns what happened.
//
// One message at a time, deliberately: a burst of sends from this app is a reputation risk
// (deliverability doc §6), and the volume is a handful of invoices a week. The loop takes the
// oldest ready row each time, so a batch of recurring invoices goes out in issue order.
//
// ponytail: consecutive sends are not staggered by a second or two, which deliverability doc
// §6 point 4 suggests for a volume spike. At "a handful a week" the spike does not exist, and
// a sleep here would make the drill slower for no benefit. Upgrade path: if M12's recurring
// batch ever issues dozens at once, sleep between sends inside this loop.
func (s *Sender) DrainQueue(ctx context.Context, max int) (DrainResult, error) {
	var res DrainResult

	// First, fail any queued row whose address is now suppressed. ClaimEmail will not pick
	// such a row up (F10.10 is absolute), so without this it would sit in `queued` for ever
	// looking like work in progress. Failing it makes the page tell the truth.
	suppressed, err := store.SuppressedPendingEmailIDs(ctx, s.db)
	if err != nil {
		return res, err
	}
	for _, id := range suppressed {
		if err := store.FailSuppressedEmail(ctx, s.db, id, s.now()); err != nil {
			s.logger.ErrorContext(ctx, "fail a queued email whose address was suppressed", "email", id, "err", err)
			continue
		}
		s.logger.InfoContext(ctx, "queued email not sent: the address is on the suppression list",
			"email", id)
		res.Suppressed++
	}

	// Then resolve rows a previous process left mid-flight (F10.7's crash case).
	//
	// The grace is three SMTP timeouts: a send that is still inside the transport has an
	// `updated_at` within the timeout, and only a dead process can leave a row untouched for
	// longer than that. Without it, two overlapping workers (the documented rolling deploy)
	// requeue each other's live sends and one message goes out twice.
	accepted, requeued, err := store.RecoverInFlight(ctx, s.db, s.now(), 3*s.cfg.Timeout)
	if err != nil {
		return res, err
	}
	if accepted > 0 || requeued > 0 {
		s.logger.WarnContext(ctx, "recovered in-flight email after an unclean stop",
			"accepted", accepted, "requeued", requeued)
		res.Recovered = int(accepted + requeued)
	}

	for i := 0; i < max; i++ {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		e, err := store.ClaimEmail(ctx, s.db, s.now())
		if errors.Is(err, store.ErrNoEmailQueued) {
			return res, nil
		}
		if err != nil {
			return res, err
		}
		outcome := s.sendOne(ctx, e)
		switch outcome {
		case sendSent:
			res.Sent++
		case sendRetried:
			res.Retried++
		case sendFailed:
			res.Failed++
		}
	}
	return res, nil
}

type sendOutcome int

const (
	sendSent sendOutcome = iota
	sendRetried
	sendFailed
)

// sendOne builds and sends one claimed row, recording the result.
//
// The order of the first two steps is the requirement: send, then record acceptance,
// then do anything else. Anything before the record — an audit insert, a log line that
// flushes, a query — widens the window in which a crash loses the acceptance and the
// retry double-sends.
func (s *Sender) sendOne(ctx context.Context, e store.EmailLog) sendOutcome {
	msg, err := s.composeFor(ctx, e)
	if err != nil {
		// The message cannot be built from stored state. That is not transient: the
		// invoice or document is gone or corrupt, and retrying produces the same
		// answer. It fails permanently with the reason visible.
		s.recordFailure(ctx, e, err, true)
		return sendFailed
	}

	// The acceptance write runs on a context that is **not** the caller's, once the transport
	// has accepted the message. A graceful shutdown cancels the caller's context, and a cancel
	// landing between the server's 250 and this write would fail the record and leave the row
	// `sending` — the one state where a recovery pass might resend, and the exact acceptance
	// F10.7 says must be recorded the instant the transport returns. Measured: a worker test
	// cancelled mid-send and the row stayed `sending` under load, because MarkEmailAccepted
	// returned "context canceled". The write is bounded so a wedged database still gives up.
	sendErr := s.transport.Send(ctx, msg)
	if sendErr == nil {
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := store.MarkEmailAccepted(recordCtx, s.db, e.ID, s.now()); err != nil {
			// The server accepted the message but the local record did not. Say so
			// loudly: this is the one case where the queue and reality disagree, and
			// the next recovery pass could resend. It is logged at error level with the
			// Message-ID, which is what makes it findable in the mail server's log.
			s.logger.ErrorContext(ctx, "SMTP accepted the message but the acceptance could not be recorded; a retry could double-send",
				"email", e.ID, "message_id", e.MessageID, "err", err)
			return sendSent
		}
		s.logger.InfoContext(ctx, "invoice emailed",
			"email", e.ID, "invoice", e.InvoiceID, "message_id", e.MessageID, "variant", e.Variant)
		if aerr := store.Audited(ctx, s.db, "invoice", e.InvoiceID, "email-sent",
			fmt.Sprintf("%s to %s (%s)", e.Variant, e.Recipient, e.MessageID)); aerr != nil {
			s.logger.WarnContext(ctx, "audit the sent email", "email", e.ID, "err", aerr)
		}
		return sendSent
	}

	permanent := IsPermanentError(sendErr)
	s.recordFailure(ctx, e, sendErr, permanent)
	logLevel := slog.LevelWarn
	if permanent {
		logLevel = slog.LevelError
	}
	s.logger.Log(ctx, logLevel, "invoice email failed",
		"email", e.ID, "invoice", e.InvoiceID, "message_id", e.MessageID, "permanent", permanent, "err", sendErr)
	if permanent {
		return sendFailed
	}
	return sendRetried
}

// recordFailure persists the failure and, for a permanent one, writes the audit row
// the owner reads.
func (s *Sender) recordFailure(ctx context.Context, e store.EmailLog, cause error, permanent bool) {
	// Same reasoning as the acceptance write: a cancelled caller context must not turn a
	// recorded failure into an unrecorded one. A row left `sending` is recovered later, so this
	// is less dangerous than losing an acceptance, but recording the outcome on a bounded
	// context that outlives the request is strictly better than dropping it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	updated, err := store.FailEmail(ctx, s.db, e.ID, cause, permanent, s.now())
	if store.IsAlreadyAccepted(err) {
		// The transport reported a failure but the row says the server accepted an
		// earlier attempt. Acceptance wins: do not write a failure over it.
		s.logger.WarnContext(ctx, "ignoring a failure for a message that was already accepted",
			"email", e.ID, "message_id", e.MessageID)
		return
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "record the email failure", "email", e.ID, "err", err)
		return
	}
	if updated.Retriable {
		return
	}
	if aerr := store.Audited(ctx, s.db, "invoice", e.InvoiceID, "email-failed",
		fmt.Sprintf("%s to %s: %v", e.Variant, e.Recipient, cause)); aerr != nil {
		s.logger.WarnContext(ctx, "audit the failed email", "email", e.ID, "err", aerr)
	}
}

// composeFor rebuilds the message from the database, not from anything in memory.
//
// That is what makes a retry after a crash correct: the row carries the Message-ID, the
// recipient, the variant and the pinned document, so the message that goes out the
// second time is the message the first attempt would have sent, with the same
// Message-ID (which is what a receiving server dedupes on).
func (s *Sender) composeFor(ctx context.Context, e store.EmailLog) (Message, error) {
	inv, err := store.GetInvoice(ctx, s.db, e.InvoiceID, s.gst)
	if err != nil {
		return Message{}, fmt.Errorf("read invoice %d for sending: %w", e.InvoiceID, err)
	}
	// A voided invoice is not payable and must never be delivered (F4.7). Void cancels queued
	// rows in the same transaction, so this is the second line of defence for the two cases
	// that ordering cannot cover: a row queued between the cancel and the claim, and a
	// database that was restored from a backup taken before the void. It fails as a permanent
	// error, which is right — retrying would send a withdrawn invoice later.
	if inv.IsVoid() {
		return Message{}, &PermanentError{
			Reason: "the invoice was voided, so it was not sent",
			Err:    ErrInvoiceVoid,
		}
	}

	doc, data, err := s.documentBytes(ctx, e)
	if err != nil {
		return Message{}, err
	}

	return Build(MessageInput{
		MessageID:     e.MessageID,
		Date:          firstNonZero(e.CreatedAt, s.now()),
		From:          s.cfg.From,
		EnvelopeFrom:  s.cfg.EnvelopeFrom,
		ReplyTo:       s.cfg.ReplyTo,
		To:            e.Recipient,
		ToName:        inv.Customer.Name,
		Variant:       Variant(e.Variant),
		Number:        inv.Number,
		PurchaseOrder: inv.PurchaseOrder,
		IssueDate:     inv.IssueDate,
		DueDate:       inv.DueDate,
		Total:         inv.Totals.Total,
		GSTLine:       invoice.GSTLabel(s.gst),
		AmountPaid:    inv.AmountPaid,
		Outstanding:   inv.Outstanding(),
		Seller:        s.id.Seller,
		Payment:       s.id.Payment,
		Attachment: Attachment{
			Filename: doc.Filename,
			Bytes:    data,
		},
	})
}

// documentBytes returns the pinned document if the row names one, else the current
// one. Either way it returns the stored bytes and their recorded filename, never a
// fresh render (F9.1).
func (s *Sender) documentBytes(ctx context.Context, e store.EmailLog) (store.InvoiceDocument, []byte, error) {
	if e.DocumentID != 0 {
		// Find which version the pinned id is, so the read goes through the same
		// integrity check as a current read.
		docs, err := store.ListDocuments(ctx, s.db, e.InvoiceID)
		if err != nil {
			return store.InvoiceDocument{}, nil, err
		}
		for _, d := range docs {
			if d.ID == e.DocumentID {
				return store.DocumentAtVersion(ctx, s.db, e.InvoiceID, d.Version)
			}
		}
		// The pinned document is gone (deleted by hand). Falling back to the current
		// document is better than refusing to send, and the fallback is logged because
		// it means the row's pin no longer describes what went out.
		s.logger.WarnContext(ctx, "the pinned document is missing; using the current one",
			"email", e.ID, "document", e.DocumentID, "invoice", e.InvoiceID)
	}
	return store.CurrentDocument(ctx, s.db, e.InvoiceID)
}

// firstNonZero returns a unless it is the zero time.
func firstNonZero(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	return a
}

// ComposePreview builds the message a queued send would produce, without sending it.
// A preview is how the owner can see the body and the subject before an automatic send
// goes out, which is the honest way to review a template that sends itself.
func (s *Sender) ComposePreview(ctx context.Context, emailID int64) (Message, error) {
	e, err := store.EmailByID(ctx, s.db, emailID)
	if err != nil {
		return Message{}, err
	}
	return s.composeFor(ctx, e)
}

// BuildForInvoice composes an unsent message for an invoice, for a preview before queueing.
// It shares every line with composeFor except the queue row, so a preview cannot show a
// different body from the one that will be sent.
//
// It works with SMTP unconfigured, deliberately and only in one narrow way: a preview sends
// nothing, so refusing it would mean an operator cannot see what an invoice email will say
// until after they have configured the server that sends it. The From header is then the
// only thing missing, and a placeholder derived from the business identity keeps
// Build's header validation honest rather than skipping it. A real send never uses this
// path: it goes through QueueSend, which refuses without a configured SMTP block.
func (s *Sender) BuildForInvoice(ctx context.Context, invoiceID int64, variant Variant) (Message, error) {
	inv, err := store.GetInvoice(ctx, s.db, invoiceID, s.gst)
	if err != nil {
		return Message{}, err
	}
	doc, data, err := store.CurrentDocument(ctx, s.db, invoiceID)
	if err != nil {
		return Message{}, err
	}
	from := s.cfg.From
	replyTo := s.cfg.ReplyTo
	previewOnly := false
	if strings.TrimSpace(from) == "" {
		// A preview with no configured From. The address is synthetic and says so, so a
		// preview can never be mistaken for a real header if it is ever copied.
		from = previewFrom(s.id.Seller)
		replyTo = ""
		previewOnly = true
	}
	messageID, err := NewMessageID(from, inv.Number)
	if err != nil {
		return Message{}, err
	}
	msg, err := Build(MessageInput{
		MessageID:     messageID,
		Date:          s.now(),
		From:          from,
		EnvelopeFrom:  s.cfg.EnvelopeFrom,
		ReplyTo:       replyTo,
		To:            recipientFor(inv),
		ToName:        inv.Customer.Name,
		Variant:       variant,
		Number:        inv.Number,
		PurchaseOrder: inv.PurchaseOrder,
		IssueDate:     inv.IssueDate,
		DueDate:       inv.DueDate,
		Total:         inv.Totals.Total,
		GSTLine:       invoice.GSTLabel(s.gst),
		AmountPaid:    inv.AmountPaid,
		Outstanding:   inv.Outstanding(),
		Seller:        s.id.Seller,
		Payment:       s.id.Payment,
		Attachment:    Attachment{Filename: doc.Filename, Bytes: data},
	})
	if err != nil {
		return Message{}, err
	}
	msg.previewOnly = previewOnly
	return msg, nil
}

// previewFrom builds a clearly-synthetic sender for a preview with no configured mailbox.
func previewFrom(s Seller) string {
	domain := "example.invalid"
	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "Preview"
	}
	// An example.invalid domain is reserved by RFC 2606 and cannot resolve, so an address
	// built from it is permanently undeliverable: a preview header can never send mail.
	return name + " <invoices@" + domain + ">"
}
