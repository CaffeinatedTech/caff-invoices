package mail

// The sender against a real encrypted store and a recording transport (F10.7).
//
// These tests prove the ordering the requirement is about: a send that is accepted is
// recorded before anything else, a send that fails is classified, and a retry after a
// crash either resends (no acceptance) or does not (acceptance recorded). The transport
// is the fake, because a real SMTP server would prove the network works and not that the
// state machine is right.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// ownedDB is one migrated encrypted database plus the ids of a customer and an issued
// invoice with a stored document — everything a send needs.
type ownedDB struct {
	st         *store.Store
	db         *sql.DB
	customerID int64
	invoiceID  int64
	docID      int64
	number     string
}

// seedSendable builds the fixture: a customer with an address, an issued invoice, and its
// stored PDF.
func seedSendable(t *testing.T) *ownedDB {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("store.Migrate() error = %v", err)
	}
	db := st.DB()
	ctx := context.Background()

	customerID, err := store.CreateCustomer(ctx, db, store.CustomerInput{
		Name:  "Acme Pty Ltd",
		Email: "sam@example.com",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}
	draft, err := store.CreateDraft(ctx, db, store.InvoiceDraftInput{
		CustomerID: customerID,
		IssueDate:  time.Date(2026, 11, 30, 0, 0, 0, 0, invoice.Location()),
		DueDate:    time.Date(2026, 12, 14, 0, 0, 0, 0, invoice.Location()),
		Lines: []store.InvoiceLineInput{{
			Description: "Welding",
			Quantity:    money.Qty(1),
			UnitPrice:   money.FromDollars(1210),
			Treatment:   invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	alloc, err := invoice.NewAllocator(store.NewSequencer(db), invoice.NumberLayout)
	if err != nil {
		t.Fatalf("NewAllocator() error = %v", err)
	}
	num, err := store.Issue(ctx, db, alloc, draft)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	doc, err := store.StoreDocument(ctx, db, store.DocumentInput{
		InvoiceID:        draft,
		GeneratorVersion: 1,
		Filename:         "2026-0001-Acme-Pty-Ltd-INV.pdf",
		Bytes:            []byte("%PDF-1.4\n% synthetic test document\n%%EOF\n"),
	})
	if err != nil {
		t.Fatalf("StoreDocument() error = %v", err)
	}
	return &ownedDB{st: st, db: db, customerID: customerID, invoiceID: draft, docID: doc.ID, number: num.Rendered}
}

// isoTime formats a timestamp the way the store's TEXT columns are written, so a test can
// backdate a row to simulate a process that died.
func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// testIdentity is the seller identity a test uses.
func testIdentity() Identity {
	return Identity{
		Seller: Seller{
			Name:  "Acme Welding",
			ABN:   "12345678901",
			Email: "invoices@example.com",
			Phone: "0400 000 000",
		},
		Payment: PaymentDetails{BSB: "000-000", AccountNo: "000000", AccountName: "Acme Welding", PayID: "acme@example.com"},
	}
}

// testSMTP is a configured SMTP block; the fake transport never dials it.
func testSMTP() SMTPConfig {
	return SMTPConfig{
		Host:    "smtp.example.com",
		Port:    587,
		User:    "invoices@invoices.example.com",
		Pass:    "placeholder-smtp-password", // synthetic test value
		From:    "Acme Welding <invoices@invoices.example.com>",
		ReplyTo: "Acme Welding <accounts@example.com>",
		Timeout: 5 * time.Second,
	}
}

// newSender builds a sender over a real store and the given transport.
func newSender(t *testing.T, o *ownedDB, transport Transport, opts ...func(*SenderConfig)) *Sender {
	t.Helper()
	cfg := SenderConfig{
		Store:         o.st,
		Transport:     transport,
		SMTP:          testSMTP(),
		Identity:      testIdentity(),
		GSTRegistered: true,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:           func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) },
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	s, err := NewSender(cfg)
	if err != nil {
		t.Fatalf("NewSender() error = %v", err)
	}
	return s
}

// TestQueueAndDrainSendsExactlyOneMessage is the happy path end to end.
func TestQueueAndDrainSendsExactlyOneMessage(t *testing.T) {
	o := seedSendable(t)
	transport := NewFakeTransport()
	s := newSender(t, o, transport)

	res, err := s.QueueSend(context.Background(), QueueOptions{InvoiceID: o.invoiceID, Variant: VariantInitial})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	if res.Recipient != "sam@example.com" {
		t.Errorf("recipient = %q", res.Recipient)
	}
	if res.DocumentID != o.docID {
		t.Errorf("pinned document = %d, want %d", res.DocumentID, o.docID)
	}

	drained, err := s.DrainQueue(context.Background(), 10)
	if err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	if drained.Sent != 1 {
		t.Fatalf("drained %+v, want 1 sent", drained)
	}
	if got := transport.Count(); got != 1 {
		t.Fatalf("the transport saw %d messages, want exactly 1", got)
	}

	sent, _ := transport.Last()
	if sent.MessageID != res.MessageID {
		t.Errorf("the sent Message-ID %q does not match the queued one %q", sent.MessageID, res.MessageID)
	}
	if len(sent.Attachment.Bytes) == 0 {
		t.Error("the sent message has no attachment")
	}
	if !strings.Contains(sent.Subject, o.number) {
		t.Errorf("subject = %q does not name the invoice", sent.Subject)
	}

	// The queue row is sent and keeps the Message-ID for a dispute to be answered from.
	e, err := store.EmailByID(context.Background(), o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != store.EmailSent {
		t.Errorf("state = %q, want %q", e.State, store.EmailSent)
	}
	if e.SMTPAccepted.IsZero() {
		t.Error("the acceptance was not recorded")
	}
}

// TestACrashAfterAcceptanceDoesNotResend is F10.7's "both branches" criterion, the accepted
// half. The row is left mid-flight with an acceptance recorded, exactly as a crash in the
// wrong instant would leave it.
func TestACrashAfterAcceptanceDoesNotResend(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()

	// First drain sends it.
	transport := NewFakeTransport()
	s := newSender(t, o, transport)
	res, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	if _, err := s.DrainQueue(ctx, 10); err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	if transport.Count() != 1 {
		t.Fatalf("sent %d, want 1", transport.Count())
	}

	// Simulate the crash: the row is stuck in 'sending' with an acceptance recorded and an
	// `updated_at` old enough that it cannot be a live send (RecoverInFlight is age-based, so
	// that two overlapping workers do not requeue each other's in-flight sends — the M7
	// review's F3). This is the row shape that could double-send.
	if _, err := o.db.Exec(
		`UPDATE email_log SET state = 'sending', sent_at = NULL, updated_at = ? WHERE id = ?`,
		isoTime(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)), res.EmailID); err != nil {
		t.Fatalf("simulate the crash: %v", err)
	}

	// A second drain must recover it as sent and not resend.
	transport2 := NewFakeTransport()
	s2 := newSender(t, o, transport2)
	drained, err := s2.DrainQueue(ctx, 10)
	if err != nil {
		t.Fatalf("DrainQueue() after the crash error = %v", err)
	}
	if drained.Sent != 0 {
		t.Errorf("the recovered row was resent: %+v", drained)
	}
	if transport2.Count() != 0 {
		t.Fatalf("a message with a recorded acceptance was sent again (%d messages)", transport2.Count())
	}
	if drained.Recovered != 1 {
		t.Errorf("Recovered = %d, want 1", drained.Recovered)
	}
}

// TestACrashWithNoAcceptanceResends is the other half of the same criterion. Losing an
// invoice the customer never received is the worse failure, so it is retried.
func TestACrashWithNoAcceptanceResends(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()

	// Queue it and claim it, then fail the send with a transient error, leaving a
	// 'sending' row with no acceptance is impossible through the sender (a failure
	// requeues), so the crash is simulated by claiming and stopping.
	transport := NewFakeTransport()
	s := newSender(t, o, transport)
	res, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	if _, err := store.ClaimEmail(ctx, o.db, s.Clock()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	// Age the claimed row, as a real dead process would: `updated_at` must be older than the
	// recovery grace or the row still looks like a live send.
	if _, err := o.db.Exec(`UPDATE email_log SET updated_at = ? WHERE id = ?`,
		isoTime(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)), res.EmailID); err != nil {
		t.Fatalf("age the claimed row: %v", err)
	}

	transport2 := NewFakeTransport()
	s2 := newSender(t, o, transport2)
	drained, err := s2.DrainQueue(ctx, 10)
	if err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	if drained.Sent != 1 {
		t.Fatalf("drained %+v, want the unaccepted row to be resent", drained)
	}
	if transport2.Count() != 1 {
		t.Fatalf("sent %d messages, want 1", transport2.Count())
	}
	sent, _ := transport2.Last()
	if sent.MessageID != res.MessageID {
		t.Errorf("the resend's Message-ID %q differs from the original %q; a receiver cannot dedupe on it",
			sent.MessageID, res.MessageID)
	}
	// An attempts count of 2 proves the claim was retaken.
	e, err := store.EmailByID(ctx, o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", e.Attempts)
	}
}

// TestATransientFailureIsRetriedAndAPermanentOneIsNot is the classification reaching the
// queue.
func TestATransientFailureIsRetriedAndAPermanentOneIsNot(t *testing.T) {
	t.Run("transient", func(t *testing.T) {
		o := seedSendable(t)
		transport := NewFakeTransport()
		transport.FailWith(errors.New("451 relay busy"), 1, false)
		s := newSender(t, o, transport)
		res, err := s.QueueSend(context.Background(), QueueOptions{InvoiceID: o.invoiceID})
		if err != nil {
			t.Fatalf("QueueSend() error = %v", err)
		}
		drained, err := s.DrainQueue(context.Background(), 10)
		if err != nil {
			t.Fatalf("DrainQueue() error = %v", err)
		}
		if drained.Retried != 1 {
			t.Errorf("drained %+v, want 1 retried", drained)
		}
		e, err := store.EmailByID(context.Background(), o.db, res.EmailID)
		if err != nil {
			t.Fatalf("EmailByID() error = %v", err)
		}
		if !e.Retriable || e.State != store.EmailQueued {
			t.Errorf("a transient failure left state = %q retriable = %v, want queued and retriable", e.State, e.Retriable)
		}
		if e.NextAttempt.IsZero() || !e.NextAttempt.After(s.Clock()) {
			t.Errorf("next_attempt_at = %v, want a backoff in the future", e.NextAttempt)
		}
	})

	t.Run("permanent", func(t *testing.T) {
		o := seedSendable(t)
		transport := NewFakeTransport()
		transport.FailWith(errors.New("550 no such user"), 1, true)
		s := newSender(t, o, transport)
		res, err := s.QueueSend(context.Background(), QueueOptions{InvoiceID: o.invoiceID})
		if err != nil {
			t.Fatalf("QueueSend() error = %v", err)
		}
		drained, err := s.DrainQueue(context.Background(), 10)
		if err != nil {
			t.Fatalf("DrainQueue() error = %v", err)
		}
		if drained.Failed != 1 {
			t.Errorf("drained %+v, want 1 failed", drained)
		}
		e, err := store.EmailByID(context.Background(), o.db, res.EmailID)
		if err != nil {
			t.Fatalf("EmailByID() error = %v", err)
		}
		if e.Retriable {
			t.Error("a permanent failure left the row retriable")
		}
		if !strings.Contains(e.LastError, "permanent") {
			t.Errorf("last_error = %q, want the permanent reason", e.LastError)
		}
		// Drain again: nothing is sent.
		transport2 := NewFakeTransport()
		s2 := newSender(t, o, transport2)
		if _, err := s2.DrainQueue(context.Background(), 10); err != nil {
			t.Fatalf("second DrainQueue() error = %v", err)
		}
		if transport2.Count() != 0 {
			t.Errorf("a permanently failed row was sent again (%d messages)", transport2.Count())
		}
	})
}

// TestASuppressedAddressIsRefusedBeforeQueueing is F10.10 at the send boundary.
func TestASuppressedAddressIsRefusedBeforeQueueing(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	if err := store.Suppress(ctx, o.db, "sam@example.com", "asked to stop"); err != nil {
		t.Fatalf("Suppress() error = %v", err)
	}
	s := newSender(t, o, NewFakeTransport())
	_, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if !errors.Is(err, store.ErrSuppressed) {
		t.Fatalf("QueueSend() error = %v, want store.ErrSuppressed", err)
	}
	// Nothing was queued: a refused send must not leave a row that a later drain sends.
	var n int
	if err := o.db.QueryRow(`SELECT count(*) FROM email_log`).Scan(&n); err != nil {
		t.Fatalf("count email_log: %v", err)
	}
	if n != 0 {
		t.Errorf("%d queue rows exist after a refused send", n)
	}
}

// TestAHardBounceOnRecordIsOverridableNotSilent is F10.8: the next send warns and requires
// an explicit override.
func TestAHardBounceOnRecordIsOverridableNotSilent(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	if _, err := store.RecordBounce(ctx, o.db, store.Bounce{
		MessageID: "old@example.com", Recipient: "sam@example.com",
		Classification: store.BounceHard, Diagnostic: "550 user unknown",
	}); err != nil {
		t.Fatalf("RecordBounce() error = %v", err)
	}
	s := newSender(t, o, NewFakeTransport())

	_, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if !errors.Is(err, ErrHardBounceOnRecord) {
		t.Fatalf("QueueSend() error = %v, want ErrHardBounceOnRecord", err)
	}
	if !strings.Contains(err.Error(), "550 user unknown") {
		t.Errorf("error = %q, want the bounce reason so the owner can judge", err)
	}

	// With the override, it queues.
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID, OverrideHardBounce: true}); err != nil {
		t.Fatalf("QueueSend() with an override error = %v", err)
	}
}

// TestADraftAndAVoidedInvoiceCannotBeSent: neither has anything legal to send.
func TestADraftAndAVoidedInvoiceCannotBeSent(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	s := newSender(t, o, NewFakeTransport())

	draft, err := store.CreateDraft(ctx, o.db, store.InvoiceDraftInput{
		CustomerID: o.customerID,
		IssueDate:  time.Date(2026, 11, 30, 0, 0, 0, 0, invoice.Location()),
		DueDate:    time.Date(2026, 12, 14, 0, 0, 0, 0, invoice.Location()),
		Lines: []store.InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1), UnitPrice: money.FromDollars(110), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: draft}); !errors.Is(err, ErrIncompleteMessage) {
		t.Errorf("QueueSend(draft) error = %v, want ErrIncompleteMessage", err)
	}

	if err := store.Void(ctx, o.db, o.invoiceID, "wrong amount"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID}); !errors.Is(err, ErrIncompleteMessage) {
		t.Errorf("QueueSend(voided) error = %v, want ErrIncompleteMessage", err)
	}
}

// TestAMissingStoredDocumentIsRefused: F9.1's document is the attachment, so an invoice
// with no stored PDF cannot be emailed.
func TestAMissingStoredDocumentIsRefused(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	// Delete the document (and the invoice it belongs to is untouched; documents are their
	// own table precisely so this is possible).
	if _, err := o.db.Exec(`DELETE FROM invoice_documents WHERE invoice_id = ?`, o.invoiceID); err != nil {
		t.Fatalf("delete the document: %v", err)
	}
	s := newSender(t, o, NewFakeTransport())
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID}); !errors.Is(err, ErrNoAttachment) {
		t.Fatalf("QueueSend() error = %v, want ErrNoAttachment", err)
	}
}

// TestThePinnedDocumentIsWhatIsSent is F9.1's promise carried into the email: a re-render
// after the send is queued must not change the attachment.
func TestThePinnedDocumentIsWhatIsSent(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	transport := NewFakeTransport()
	s := newSender(t, o, transport)

	res, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}

	// A re-render with different bytes (a GST registration flip would do this) appends a
	// version and makes it current.
	newBytes := []byte("%PDF-1.4\n% a corrected document, different bytes\n%%EOF\n")
	if _, err := s.stStoreDocument(ctx, o, newBytes); err != nil {
		t.Fatalf("store the second document: %v", err)
	}

	if _, err := s.DrainQueue(ctx, 10); err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	sent, ok := transport.Last()
	if !ok {
		t.Fatal("nothing was sent")
	}
	if string(sent.Attachment.Bytes) == string(newBytes) {
		t.Fatal("the send used the current document instead of the one pinned at queue time")
	}
	if string(sent.Attachment.Bytes) != "%PDF-1.4\n% synthetic test document\n%%EOF\n" {
		t.Errorf("the attachment is neither document: %q", sent.Attachment.Bytes)
	}
	_ = res
}

// stStoreDocument appends a new rendering to the invoice.
func (s *Sender) stStoreDocument(ctx context.Context, o *ownedDB, bytes []byte) (store.InvoiceDocument, error) {
	return store.StoreDocument(ctx, o.db, store.DocumentInput{
		InvoiceID:        o.invoiceID,
		GeneratorVersion: 2,
		Filename:         "2026-0001-Acme-Pty-Ltd-INV-v2.pdf",
		Bytes:            bytes,
	})
}

// TestTheRetryRebuildsTheSameMessage: a retry after a crash must produce the same subject,
// body and Message-ID, or the customer gets two visibly different messages.
func TestTheRetryRebuildsTheSameMessage(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	transport := NewFakeTransport()
	s := newSender(t, o, transport)
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID}); err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	// Claim without sending, then rebuild through the preview path.
	e, err := store.ClaimEmail(ctx, o.db, s.Clock())
	if err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	preview, err := s.ComposePreview(ctx, e.ID)
	if err != nil {
		t.Fatalf("ComposePreview() error = %v", err)
	}
	if preview.MessageID != e.MessageID {
		t.Errorf("the rebuilt Message-ID %q differs from the queued %q", preview.MessageID, e.MessageID)
	}
	if !strings.Contains(preview.Subject, o.number) {
		t.Errorf("the rebuilt subject %q does not name the invoice", preview.Subject)
	}
	if len(preview.Attachment.Bytes) == 0 {
		t.Error("the rebuilt message has no attachment")
	}
}

// TestSMTPPreflightIsExplicit is F10's "startup preflight refuses to send when unconfigured"
// plus the visible-warning requirement.
func TestSMTPPreflightIsExplicit(t *testing.T) {
	o := seedSendable(t)
	transport := NewFakeTransport()
	s := newSender(t, o, transport, func(c *SenderConfig) { c.SMTP = SMTPConfig{} })
	if s.SMTPConfigured() {
		t.Error("SMTPConfigured() = true for an empty config")
	}
	missing := s.MissingConfig()
	if len(missing) < 4 {
		t.Errorf("Missing() = %v, want every required variable named", missing)
	}
	for _, m := range missing {
		if strings.Contains(m, "placeholder") {
			t.Errorf("Missing() leaked a value: %q", m)
		}
	}

	// And a send is refused with a permanent error rather than attempted.
	realTransport := &smtpTransport{cfg: SMTPConfig{}}
	err := realTransport.Send(context.Background(), Message{})
	if !IsPermanentError(err) {
		t.Errorf("an unconfigured transport returned %v, want a permanent error", err)
	}
	if !errors.Is(err, ErrNotConfigured) {
		t.Errorf("error = %v, want ErrNotConfigured", err)
	}
}

// TestBodyIsBuiltFromStoredFigures is the M6→M7 handoff: the email's figures are the
// stored invoice's, including a corrected GST caption after a configuration change.
func TestBodyIsBuiltFromStoredFigures(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	transport := NewFakeTransport()
	s := newSender(t, o, transport, func(c *SenderConfig) { c.GSTRegistered = false })
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID}); err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	if _, err := s.DrainQueue(ctx, 10); err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	sent, _ := transport.Last()
	if strings.Contains(sent.PlainText, "GST not collected") {
		t.Errorf("an unregistered business's body repeats the document's GST note (F5a: the PDF carries it):\n%s", sent.PlainText)
	}
	if !strings.Contains(sent.PlainText, "$") {
		t.Errorf("the amount vanished from the body:\n%s", sent.PlainText)
	}
}

// TestQueueSendRefusesAnUnconfiguredSMTPBlock pins the first bug the M7 live drill found:
// the page said "Cannot send" and the POST still wrote a queued row. A queue that grows for
// a reason the person clicking was already told looks like work in progress when nothing can
// ever make progress.
func TestQueueSendRefusesAnUnconfiguredSMTPBlock(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	s := newSender(t, o, NewFakeTransport(), func(c *SenderConfig) { c.SMTP = SMTPConfig{} })

	_, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("QueueSend() error = %v, want ErrNotConfigured", err)
	}
	if !strings.Contains(err.Error(), "CAFF_SMTP_HOST") {
		t.Errorf("error = %q, want it to name the unset variable", err)
	}
	var n int
	if err := o.db.QueryRow(`SELECT count(*) FROM email_log`).Scan(&n); err != nil {
		t.Fatalf("count email_log: %v", err)
	}
	if n != 0 {
		t.Errorf("an unconfigured SMTP block left %d queued rows", n)
	}
}

// TestAPreviewWorksWithNoMailboxAndCannotBeSent pins the second: a preview must be readable
// before the mail server is configured, and must be unable to become a real send.
func TestAPreviewWorksWithNoMailboxAndCannotBeSent(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	s := newSender(t, o, NewFakeTransport(), func(c *SenderConfig) { c.SMTP = SMTPConfig{} })

	msg, err := s.BuildForInvoice(ctx, o.invoiceID, VariantInitial)
	if err != nil {
		t.Fatalf("BuildForInvoice() with no mailbox error = %v, want a readable preview", err)
	}
	if !msg.PreviewOnly() {
		t.Error("a preview with no configured sender is not marked preview-only")
	}
	if !strings.Contains(msg.From, "example.invalid") {
		t.Errorf("From = %q, want a reserved, undeliverable domain so a preview cannot send", msg.From)
	}
	if !strings.Contains(msg.PlainText, o.number) {
		t.Errorf("the preview body does not name the invoice:\n%s", msg.PlainText)
	}

	// The transport refuses it even if a caller skips QueueSend.
	real := &smtpTransport{cfg: testSMTP()}
	err = real.Send(ctx, msg)
	if !errors.Is(err, ErrPreviewNotSendable) {
		t.Fatalf("sending a preview error = %v, want ErrPreviewNotSendable", err)
	}
}

// TestSuppressionAddedAfterQueueingStopsTheSend pins the M7 review's blocker (F1). The first
// version checked suppression only in QueueSend, so a message already queued — including one
// sitting in a retry backoff, the ~8-hour window a dead mailbox occupies — was still
// delivered to a customer who had just asked to stop. F10.10 calls that control absolute.
func TestSuppressionAddedAfterQueueingStopsTheSend(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	transport := NewFakeTransport()
	s := newSender(t, o, transport)

	res, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	// The customer asks to stop *after* the row is queued.
	if err := store.Suppress(ctx, o.db, "SAM@Example.com ", "asked us to stop"); err != nil {
		t.Fatalf("Suppress() error = %v", err)
	}

	drained, err := s.DrainQueue(ctx, 10)
	if err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	if transport.Count() != 0 {
		t.Fatalf("a suppressed address received %d messages after asking to stop", transport.Count())
	}
	if drained.Suppressed != 1 {
		t.Errorf("drained %+v, want the suppressed row reported", drained)
	}

	e, err := store.EmailByID(ctx, o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Retriable || e.State != store.EmailFailed {
		t.Errorf("the suppressed row is state=%q retriable=%v, want failed and not retriable", e.State, e.Retriable)
	}
	if !strings.Contains(e.LastError, "suppression") {
		t.Errorf("last_error = %q, want it to name the suppression so the page explains", e.LastError)
	}
}

// TestSuppressionDuringARetryBackoffStopsTheRetry is the same window with the message already
// attempted once — the case the review said was most likely, because a dead mailbox sits in
// backoff for hours.
func TestSuppressionDuringARetryBackoffStopsTheRetry(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	transport := NewFakeTransport()
	transport.FailWith(errTestTransient("451 greylisted"), 1, false)
	s := newSender(t, o, transport)

	res, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	if _, err := s.DrainQueue(ctx, 10); err != nil {
		t.Fatalf("first DrainQueue() error = %v", err)
	}
	e, err := store.EmailByID(ctx, o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != store.EmailQueued || !e.Retriable {
		t.Fatalf("after a transient failure: state = %q retriable = %v", e.State, e.Retriable)
	}

	// Now the customer asks to stop, mid-backoff.
	if err := store.Suppress(ctx, o.db, "sam@example.com", "stop"); err != nil {
		t.Fatalf("Suppress() error = %v", err)
	}

	// A later drain, with the clock past the backoff, must not retry.
	transport2 := NewFakeTransport()
	s2 := newSender(t, o, transport2, func(c *SenderConfig) {
		c.Now = func() time.Time { return time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC) }
	})
	if _, err := s2.DrainQueue(ctx, 10); err != nil {
		t.Fatalf("second DrainQueue() error = %v", err)
	}
	if transport2.Count() != 0 {
		t.Fatalf("the retry reached a suppressed address (%d messages)", transport2.Count())
	}
	e, err = store.EmailByID(ctx, o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != store.EmailFailed || e.Retriable {
		t.Errorf("state = %q retriable = %v, want the row abandoned", e.State, e.Retriable)
	}
}

// TestAClaimedRowCannotBeStolenByASecondWorkerAfterAGraceMoment removes the recovery sweep's
// ability to double-send (the M7 review's F3). A row claimed a moment ago may belong to a
// live send, so RecoverInFlight must leave it alone.
func TestAnInFlightRowIsNotRequeuedWhileItCouldStillBeLive(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	s := newSender(t, o, NewFakeTransport())
	if _, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID}); err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}
	if _, err := store.ClaimEmail(ctx, o.db, s.Clock()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}

	// Immediately after the claim: this could be worker A inside the transport right now.
	accepted, requeued, err := store.RecoverInFlight(ctx, o.db, s.Clock(), 3*30*time.Second)
	if err != nil {
		t.Fatalf("RecoverInFlight() error = %v", err)
	}
	if accepted+requeued != 0 {
		t.Fatalf("a just-claimed row was swept (accepted=%d requeued=%d); two workers would double-send",
			accepted, requeued)
	}

	// Well past the grace: it cannot be a live send, so it is recovered.
	accepted, requeued, err = store.RecoverInFlight(ctx, o.db, s.Clock().Add(time.Hour), 3*30*time.Second)
	if err != nil {
		t.Fatalf("RecoverInFlight() error = %v", err)
	}
	if requeued != 1 {
		t.Errorf("after the grace, requeued = %d, want 1 (accepted=%d)", requeued, accepted)
	}
}

// TestABounceForADifferentRecipientDoesNotFailTheSend pins the M7 review's F2: a DSN can quote
// our Message-ID while naming a different envelope recipient (a forwarding MTA does exactly
// that), and acting on it writes off a message the customer did receive.
func TestABounceForADifferentRecipientDoesNotFailTheSend(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	s := newSender(t, o, NewFakeTransport())
	res, err := s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID})
	if err != nil {
		t.Fatalf("QueueSend() error = %v", err)
	}

	err = store.MarkEmailBounced(ctx, o.db, res.EmailID, "someone-else@example.com",
		"550 5.1.1 user unknown", s.Clock())
	if !errors.Is(err, store.ErrBounceRecipientMismatch) {
		t.Fatalf("MarkEmailBounced() for a different recipient error = %v, want ErrBounceRecipientMismatch", err)
	}
	e, err := store.EmailByID(ctx, o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != store.EmailQueued || !e.Retriable {
		t.Errorf("a bounce about another address failed this send: state = %q retriable = %v", e.State, e.Retriable)
	}

	// The real recipient's bounce still fails it.
	if err := store.MarkEmailBounced(ctx, o.db, res.EmailID, "Sam@Example.com",
		"550 5.1.1 user unknown", s.Clock()); err != nil {
		t.Fatalf("MarkEmailBounced() for the right recipient error = %v", err)
	}
	e, err = store.EmailByID(ctx, o.db, res.EmailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Retriable || e.State != store.EmailFailed {
		t.Errorf("the matching bounce did not fail the send: state = %q retriable = %v", e.State, e.Retriable)
	}
}

// TestAUnretriableRowIsNeverClaimed pins the review's N3: `retriable` is the fact ADR-014
// leans on, and no test proved it.
func TestAUnretriableRowIsNeverClaimed(t *testing.T) {
	o := seedSendable(t)
	ctx := context.Background()
	res, err := store.EnqueueEmail(ctx, o.db, store.EmailLog{
		MessageID: "unretriable.INV-1@example.com", Recipient: "sam@example.com", Variant: "initial",
	}, time.Now())
	if err != nil {
		t.Fatalf("EnqueueEmail() error = %v", err)
	}
	// A row left queued but marked unretriable, the state FailEmail and MarkEmailBounced
	// produce together. Set it by hand so the predicate is what is under test.
	if _, err := o.db.Exec(`UPDATE email_log SET retriable = 0 WHERE id = ?`, res); err != nil {
		t.Fatalf("mark unretriable: %v", err)
	}
	if _, err := store.ClaimEmail(ctx, o.db, time.Now().Add(24*time.Hour)); !errors.Is(err, store.ErrNoEmailQueued) {
		t.Fatalf("ClaimEmail() error = %v, want ErrNoEmailQueued for a retriable = 0 row", err)
	}
}

// errTestTransient is a plain retriable error for the injected failure.
type errTestTransient string

func (e errTestTransient) Error() string { return string(e) }
