package worker

// The loop's obligations (F12.7, F10.7): it drains on a tick, it does not die on a
// transient failure, and it stops cleanly on a cancelled context.
//
// A real sender over a real encrypted store with the recording transport, and a timer
// short enough that the test finishes in milliseconds. The point is the loop, not the send:
// the send's own semantics are tested in internal/mail.

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/mail"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// workerFixture is a store with one queued invoice email and a sender that records.
type workerFixture struct {
	store     *store.Store
	sender    *mail.Sender
	transport *mail.FakeTransport
	emailID   int64
}

func newWorkerFixture(t *testing.T) *workerFixture {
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
	ctx := context.Background()
	if _, err := store.Migrate(ctx, st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("store.Migrate() error = %v", err)
	}

	customerID, err := store.CreateCustomer(ctx, st.DB(), store.CustomerInput{Name: "Acme Pty Ltd", Email: "sam@example.com"})
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}
	draft, err := store.CreateDraft(ctx, st.DB(), store.InvoiceDraftInput{
		CustomerID: customerID,
		IssueDate:  time.Date(2026, 11, 30, 0, 0, 0, 0, invoice.Location()),
		DueDate:    time.Date(2026, 12, 14, 0, 0, 0, 0, invoice.Location()),
		Lines: []store.InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1), UnitPrice: money.FromDollars(1210), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	alloc, err := invoice.NewAllocator(store.NewSequencer(st.DB()), invoice.NumberLayout)
	if err != nil {
		t.Fatalf("NewAllocator() error = %v", err)
	}
	if _, err := store.Issue(ctx, st.DB(), alloc, draft); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if _, err := store.StoreDocument(ctx, st.DB(), store.DocumentInput{
		InvoiceID: draft, GeneratorVersion: 1,
		Filename: "2026-0001-Acme-Pty-Ltd-INV.pdf",
		Bytes:    []byte("%PDF-1.4\n% synthetic\n%%EOF\n"),
	}); err != nil {
		t.Fatalf("StoreDocument() error = %v", err)
	}

	transport := mail.NewFakeTransport()
	sender, err := mail.NewSender(mail.SenderConfig{
		Store:     st,
		Transport: transport,
		SMTP: mail.SMTPConfig{
			Host: "smtp.example.com", Port: 587, User: "invoices@invoices.example.com",
			Pass: "placeholder-smtp-password", From: "Acme Welding <invoices@invoices.example.com>",
		},
		Identity: mail.Identity{
			Seller: mail.Seller{Name: "Acme Welding", ABN: "12345678901"},
		},
		GSTRegistered: true,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewSender() error = %v", err)
	}
	emailID, err := store.EnqueueEmail(ctx, st.DB(), store.EmailLog{
		InvoiceID:  draft,
		MessageID:  "worker.INV-2026-0001@invoices.example.com",
		Recipient:  "sam@example.com",
		Variant:    "initial",
		DocumentID: 1,
	}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("EnqueueEmail() error = %v", err)
	}
	return &workerFixture{store: st, sender: sender, transport: transport, emailID: emailID}
}

// TestTheLoopSendsAQueuedEmailAndStopsCleanly is F12.7's graceful-shutdown requirement
// plus the drain.
func TestTheLoopSendsAQueuedEmailAndStopsCleanly(t *testing.T) {
	f := newWorkerFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var logged syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Deps{
			Store:  f.store,
			Sender: f.sender,
			Logger: slog.New(slog.NewJSONHandler(&logged, nil)),
			Intervals: Intervals{
				EmailQueue:  10 * time.Millisecond,
				BouncePoll:  time.Hour, // no poller configured; the ticker is not even started
				MaxPerDrain: 5,
			},
		})
	}()

	// Wait for the send rather than for a fixed sleep, so the test is not timing-fragile.
	deadline := time.Now().Add(5 * time.Second)
	for f.transport.Count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.transport.Count() != 1 {
		t.Fatalf("the loop sent %d messages, want 1", f.transport.Count())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v, want nil on a cancelled context", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not stop when its context was cancelled")
	}
	if !logged.Contains("worker stopped cleanly") {
		t.Errorf("the log does not record a clean stop:\n%s", logged.String())
	}
	// And the row is accepted, not left mid-flight.
	//
	// This waits for the terminal state rather than reading it once. The transport records the
	// send *before* the acceptance is written, so reading the row the instant Count() reaches 1
	// catches the row mid-transition and reported `sending` intermittently — a real race in the
	// test, measured from a cold clone. Polling for the outcome the loop is meant to reach is
	// what the test actually cares about.
	deadline = time.Now().Add(5 * time.Second)
	var e store.EmailLog
	for {
		var err error
		e, err = store.EmailByID(context.Background(), f.store.DB(), f.emailID)
		if err != nil {
			t.Fatalf("EmailByID() error = %v", err)
		}
		if e.State == store.EmailSent || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if e.State != store.EmailSent {
		t.Errorf("state = %q, want %q (the loop never recorded the acceptance)", e.State, store.EmailSent)
	}
}

// TestTheLoopSurvivesAFailedTick: a transient failure must not end the process, because a
// supervisor restarting it in a loop is worse than a delayed send.
func TestTheLoopSurvivesAFailedTick(t *testing.T) {
	f := newWorkerFixture(t)
	f.transport.FailWith(errTestFailure("relay unavailable"), 1, false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Deps{
			Store:  f.store,
			Sender: f.sender,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Intervals: Intervals{
				EmailQueue:  10 * time.Millisecond,
				BouncePoll:  time.Hour,
				MaxPerDrain: 5,
			},
		})
	}()

	// The first attempt fails; the row is requeued with a backoff, so the loop keeps
	// running without sending. What is asserted is that Run has NOT returned: a failed
	// tick is not a dead loop.
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("Run() returned after one failed send: %v", err)
	default:
	}

	// The row is queued for a later attempt rather than failed permanently.
	e, err := store.EmailByID(context.Background(), f.store.DB(), f.emailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != store.EmailQueued || !e.Retriable {
		t.Errorf("after a transient failure: state = %q retriable = %v, want queued and retriable", e.State, e.Retriable)
	}
	cancel()
	<-done
}

// TestRunOnceReportsWhatItDid is the drill path's contract: one pass, an honest count.
func TestRunOnceReportsWhatItDid(t *testing.T) {
	f := newWorkerFixture(t)
	summary, err := RunOnce(context.Background(), Deps{
		Store:  f.store,
		Sender: f.sender,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if summary.QueueRows != 1 {
		t.Errorf("QueueRows = %d, want 1", summary.QueueRows)
	}
	if summary.Result.Sent != 1 {
		t.Errorf("Sent = %d, want 1", summary.Result.Sent)
	}
	if f.transport.Count() != 1 {
		t.Errorf("the transport saw %d messages", f.transport.Count())
	}
}

// TestRunRefusesToStartWithoutItsDependencies keeps a misconfiguration a startup error.
func TestRunRefusesToStartWithoutItsDependencies(t *testing.T) {
	if err := Run(context.Background(), Deps{}); err == nil {
		t.Error("Run() with no store or logger error = nil, want a refusal")
	}
}

// syncBuffer is a goroutine-safe strings.Builder, for a logger written from the loop while
// the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b = append(s.b, p...)
	return len(p), nil
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.b)
}

func (s *syncBuffer) Contains(sub string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(sub) == 0 || containsSub(string(s.b), sub)
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// errTestFailure is a plain error for the injected transient failure.
type errTestFailure string

func (e errTestFailure) Error() string { return string(e) }
