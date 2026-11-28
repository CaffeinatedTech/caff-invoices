package mail

// The bounce poller against a real store and a fake mailbox (F10.8).
//
// The IMAP client is the only thing behind bounceFetcher, so a fake that returns the
// committed fixtures exercises every decision the poller makes — parse, classify, record,
// dedupe, mark seen — without a server. What is NOT tested here is the IMAP protocol
// conversation itself; that is what the runbook's live drill is for, and it is recorded as
// such rather than claimed.

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// fakeMailbox is a bounceFetcher holding fixture messages.
type fakeMailbox struct {
	messages []fetchedMessage
	seen     []uint32
	fetchErr error
	closed   bool
}

func (f *fakeMailbox) Unseen(_ context.Context, limit int) ([]fetchedMessage, error) {
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	out := f.messages
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeMailbox) MarkSeen(_ context.Context, handle uint32) error {
	f.seen = append(f.seen, handle)
	return nil
}

func (f *fakeMailbox) Close() error { f.closed = true; return nil }

// newPollerWithStore builds an encrypted store with one queued email and a poller over the
// fake mailbox.
func newPollerWithStore(t *testing.T, mailbox *fakeMailbox) (*store.Store, *BouncePoller) {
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
	p, err := NewBouncePoller(PollerConfig{
		Store:   st,
		IMAP:    BounceIMAPConfig{Host: "imap.example.com", Port: 993, User: "bounces", Pass: "placeholder-imap-password", Mailbox: "INBOX"},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Fetcher: mailbox,
		Now:     func() time.Time { return time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewBouncePoller() error = %v", err)
	}
	return st, p
}

// TestPollRecordsAHardBounceAndMarksTheAddress is the F10.8 criterion: a hard-bounce fixture
// marks the address, and the next send is blocked with the reason until overridden.
func TestPollRecordsAHardBounceAndMarksTheAddress(t *testing.T) {
	ctx := context.Background()

	// A real queue row so the bounce can be matched by Message-ID.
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
	if _, err := store.Migrate(ctx, st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("store.Migrate() error = %v", err)
	}
	const messageID = "9f2c1b8e4a6d0c3f5e7a1b2c3d4e5f60.INV-2026-0001@invoices.example.com"
	emailID, err := store.EnqueueEmail(ctx, st.DB(), store.EmailLog{
		MessageID: messageID,
		Recipient: "sam@example.com",
		Variant:   "initial",
	}, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("EnqueueEmail() error = %v", err)
	}

	mailbox := &fakeMailbox{messages: []fetchedMessage{
		{handle: 7, raw: readFixture(t, "bounce-hard-postfix.eml")},
	}}
	p, err := NewBouncePoller(PollerConfig{
		Store:   st,
		IMAP:    BounceIMAPConfig{Host: "imap.example.com", Port: 993, User: "bounces", Pass: "placeholder-imap-password"},
		Fetcher: mailbox,
		Now:     func() time.Time { return time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewBouncePoller() error = %v", err)
	}

	res, err := p.Poll(ctx, 10)
	if err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if res.Parsed != 1 || res.Hard != 1 {
		t.Fatalf("Poll() = %+v, want 1 parsed and 1 hard", res)
	}
	if len(mailbox.seen) != 1 || mailbox.seen[0] != 7 {
		t.Errorf("messages marked seen = %v, want [7]", mailbox.seen)
	}

	bounces, err := store.HardBouncesFor(ctx, st.DB(), "sam@example.com")
	if err != nil {
		t.Fatalf("HardBouncesFor() error = %v", err)
	}
	if len(bounces) != 1 {
		t.Fatalf("hard bounces = %d, want 1", len(bounces))
	}
	if bounces[0].MessageID != messageID {
		t.Errorf("the bounce's Message-ID = %q, want %q", bounces[0].MessageID, messageID)
	}

	// The queue row that produced it is failed and will never be retried.
	e, err := store.EmailByID(ctx, st.DB(), emailID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Retriable {
		t.Error("the hard bounce left the queue row retriable; it must never be resent")
	}
	if !strings.Contains(e.LastError, "hard bounce") {
		t.Errorf("last_error = %q, want it to name the hard bounce", e.LastError)
	}

	// The address is suspect but not suppressed: the next send warns and can be overridden.
	readiness, err := store.ReadinessFor(ctx, st.DB(), "sam@example.com", true, nil)
	if err != nil {
		t.Fatalf("ReadinessFor() error = %v", err)
	}
	if !readiness.HasHardBounce {
		t.Error("the address is not reported as suspect")
	}
	suppressed, err := store.IsSuppressed(ctx, st.DB(), "sam@example.com")
	if err != nil {
		t.Fatalf("IsSuppressed() error = %v", err)
	}
	if suppressed {
		t.Error("a hard bounce silently suppressed the address; a forged DSN must not be able to stop invoices")
	}
}

// TestPollIsIdempotentAcrossRuns: the mailbox is polled repeatedly, so a message read twice
// must not become two bounces.
func TestPollIsIdempotentAcrossRuns(t *testing.T) {
	mailbox := &fakeMailbox{messages: []fetchedMessage{
		{handle: 1, raw: readFixture(t, "bounce-hard-postfix.eml")},
	}}
	st, p := newPollerWithStore(t, mailbox)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := p.Poll(ctx, 10); err != nil {
			t.Fatalf("poll %d error = %v", i+1, err)
		}
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM email_bounces`).Scan(&n); err != nil {
		t.Fatalf("count bounces: %v", err)
	}
	if n != 1 {
		t.Errorf("three polls of one DSN produced %d bounce rows, want 1", n)
	}
}

// TestPollIgnoresACustomerReply: a mailbox is not a bounce-only mailbox.
func TestPollIgnoresACustomerReply(t *testing.T) {
	mailbox := &fakeMailbox{messages: []fetchedMessage{
		{handle: 3, raw: readFixture(t, "not-a-bounce.eml")},
	}}
	st, p := newPollerWithStore(t, mailbox)
	res, err := p.Poll(context.Background(), 10)
	if err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if res.Ignored != 1 || res.Parsed != 0 {
		t.Errorf("Poll() = %+v, want the reply ignored", res)
	}
	if len(mailbox.seen) != 1 {
		t.Error("an ignored message was not marked seen, so it will be re-read every poll")
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM email_bounces`).Scan(&n); err != nil {
		t.Fatalf("count bounces: %v", err)
	}
	if n != 0 {
		t.Errorf("a customer reply produced %d bounce rows", n)
	}
}

// TestPollRecordsASoftBounceWithoutBlocking: a delayed report retries, it does not fail the
// send permanently.
func TestPollRecordsASoftBounceWithoutBlocking(t *testing.T) {
	mailbox := &fakeMailbox{messages: []fetchedMessage{
		{handle: 2, raw: readFixture(t, "bounce-soft-exchange.eml")},
	}}
	st, p := newPollerWithStore(t, mailbox)
	res, err := p.Poll(context.Background(), 10)
	if err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if res.Soft != 1 {
		t.Errorf("Poll() = %+v, want 1 soft", res)
	}
	bounces, err := store.HardBouncesFor(context.Background(), st.DB(), "sam@example.com")
	if err != nil {
		t.Fatalf("HardBouncesFor() error = %v", err)
	}
	if len(bounces) != 0 {
		t.Errorf("a soft bounce was recorded as hard")
	}
}

// TestPollRefusesAnUnconfiguredMailbox: like SMTP, a half-configured mailbox is refused by
// name rather than discovered per poll.
func TestPollRefusesAnUnconfiguredMailbox(t *testing.T) {
	p, err := NewBouncePoller(PollerConfig{
		Store: mustStore(t),
		IMAP:  BounceIMAPConfig{},
	})
	if err != nil {
		t.Fatalf("NewBouncePoller() error = %v", err)
	}
	if p.Configured() {
		t.Error("Configured() = true for an empty config")
	}
	if _, err := p.Poll(context.Background(), 10); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Poll() error = %v, want ErrNotConfigured", err)
	}
}

// TestAFetchFailureIsReportedNotSwallowed: a poll that could not read the mailbox must say
// so, or a bounce nobody saw looks like no bounce.
func TestAFetchFailureIsReportedNotSwallowed(t *testing.T) {
	mailbox := &fakeMailbox{fetchErr: errors.New("connection reset")}
	_, p := newPollerWithStore(t, mailbox)
	_, err := p.Poll(context.Background(), 10)
	if err == nil {
		t.Fatal("Poll() error = nil, want the fetch failure")
	}
	if !strings.Contains(err.Error(), "bounce mailbox") {
		t.Errorf("error = %q, want it to name what failed", err)
	}
}

// mustStore builds a migrated store for a test that only needs one.
func mustStore(t *testing.T) *store.Store {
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
	return st
}
