package store

// The email queue's crash-safety and idempotency rules (F10.7, F10.8, F10.10).
//
// These are store tests because the guarantees are database conditions: a claim that
// cannot be taken twice, an acceptance that cannot be un-written, a suppression that
// cannot be bypassed by a differently-cased address. Testing them through the transport
// would test the transport's error handling instead. The sender's own tests
// (internal/mail) then prove the transport uses these correctly.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

// sqlDB is the handle type the store helpers take.
type sqlDB = sql.DB

// newTestDB returns a migrated encrypted database for the queue tests.
func newTestDB(t *testing.T) *sqlDB {
	t.Helper()
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	t.Cleanup(func() { _ = st.Close() })
	return st.DB()
}

// TestClaimEmailTakesEachRowOnce is the property the whole queue rests on: two workers
// cannot send the same message.
func TestClaimEmailTakesEachRowOnce(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	id := mustEnqueue(t, db, "abc.INV-1@example.com", "sam@example.com")

	first, err := ClaimEmail(ctx, db, time.Now())
	if err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if first.ID != id {
		t.Fatalf("claimed row %d, want %d", first.ID, id)
	}
	if first.State != EmailSending {
		t.Errorf("claimed row state = %q, want %q", first.State, EmailSending)
	}
	if first.Attempts != 1 {
		t.Errorf("attempts = %d after a claim, want 1", first.Attempts)
	}

	// The second claim finds nothing: the row is mid-flight, not ready.
	if _, err := ClaimEmail(ctx, db, time.Now()); !errors.Is(err, ErrNoEmailQueued) {
		t.Fatalf("second ClaimEmail() error = %v, want ErrNoEmailQueued", err)
	}
}

// TestAnAcceptedMessageIsNeverClaimedAgain is F10.7's hard sentence, tested directly: once
// an acceptance is recorded, no code path may pick the row up.
func TestAnAcceptedMessageIsNeverClaimedAgain(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	id := mustEnqueue(t, db, "abc.INV-2@example.com", "sam@example.com")

	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if err := MarkEmailAccepted(ctx, db, id, time.Now()); err != nil {
		t.Fatalf("MarkEmailAccepted() error = %v", err)
	}

	e, err := EmailByID(ctx, db, id)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != EmailSent {
		t.Errorf("state = %q, want %q", e.State, EmailSent)
	}
	if e.SMTPAccepted.IsZero() {
		t.Error("smtp_accepted_at is not recorded")
	}
	if e.SentAt.IsZero() {
		t.Error("sent_at is not recorded")
	}

	// Even with a due time in the past, an accepted row is not claimable.
	if _, err := ClaimEmail(ctx, db, time.Now().Add(24*time.Hour)); !errors.Is(err, ErrNoEmailQueued) {
		t.Fatalf("ClaimEmail() after acceptance error = %v, want ErrNoEmailQueued", err)
	}

	// And FailEmail refuses to turn an acceptance into a failure.
	if _, err := FailEmail(ctx, db, id, errors.New("late failure"), true, time.Now()); !IsAlreadyAccepted(err) {
		t.Fatalf("FailEmail() error = %v, want IsAlreadyAccepted", err)
	}
	e, err = EmailByID(ctx, db, id)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != EmailSent {
		t.Errorf("a failure overrode an acceptance: state = %q", e.State)
	}
}

// TestMarkAcceptedIsIdempotent: recording the same acceptance twice must not change the
// timestamp, because a later timestamp would claim a second acceptance.
func TestMarkAcceptedIsIdempotent(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	id := mustEnqueue(t, db, "abc.INV-3@example.com", "sam@example.com")
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}

	first := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if err := MarkEmailAccepted(ctx, db, id, first); err != nil {
		t.Fatalf("MarkEmailAccepted() error = %v", err)
	}
	if err := MarkEmailAccepted(ctx, db, id, first.Add(time.Hour)); err != nil {
		t.Fatalf("second MarkEmailAccepted() error = %v", err)
	}
	e, err := EmailByID(ctx, db, id)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if !e.SMTPAccepted.Equal(first) {
		t.Errorf("smtp_accepted_at = %v, want the first acceptance %v", e.SMTPAccepted, first)
	}
}

// TestRecoverInFlightAfterACrashSplitsByAcceptance is PLAN M7's "both branches tested"
// criterion for the crash case.
func TestRecoverInFlightAfterACrashSplitsByAcceptance(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	// Row 1: claimed, acceptance recorded, then the process died.
	accepted := mustEnqueue(t, db, "crash-accepted.INV-4@example.com", "sam@example.com")
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if err := MarkEmailAccepted(ctx, db, accepted, time.Now()); err != nil {
		t.Fatalf("MarkEmailAccepted() error = %v", err)
	}

	// Row 2: claimed, no acceptance — the crash happened inside the transport.
	inFlight := mustEnqueue(t, db, "crash-inflight.INV-5@example.com", "sam@example.com")
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}

	// A third row that was never claimed stays queued and is not touched.
	untouched := mustEnqueue(t, db, "never-claimed.INV-6@example.com", "sam@example.com")

	nAccepted, nRequeued, err := RecoverInFlight(ctx, db, time.Now(), 0)
	if err != nil {
		t.Fatalf("RecoverInFlight() error = %v", err)
	}
	if nAccepted != 0 {
		// The accepted row was already moved to 'sent' by MarkEmailAccepted, so it is not
		// 'sending' any more. That is the common crash shape: acceptance recorded first.
		t.Logf("recovered %d accepted rows (expected 0 here: acceptance had already moved it)", nAccepted)
	}
	if nRequeued != 1 {
		t.Fatalf("requeued = %d, want 1 (the in-flight row with no acceptance)", nRequeued)
	}

	e, err := EmailByID(ctx, db, inFlight)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != EmailQueued {
		t.Errorf("the in-flight row's state = %q, want %q so it is retried", e.State, EmailQueued)
	}
	e, err = EmailByID(ctx, db, accepted)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != EmailSent {
		t.Errorf("the accepted row's state = %q, want %q so it is never resent", e.State, EmailSent)
	}
	e, err = EmailByID(ctx, db, untouched)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != EmailQueued {
		t.Errorf("the untouched row's state = %q, want %q", e.State, EmailQueued)
	}
}

// TestRecoveryTreatsAnAcceptanceAsSentEvenWithNoSentAt covers the narrow window where the
// process died between writing the acceptance and writing the state. Treating that row as
// sent is the only choice that cannot double-send.
func TestRecoveryTreatsAnAcceptanceAsSentEvenWithNoSentAt(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	id := mustEnqueue(t, db, "window.INV-7@example.com", "sam@example.com")
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	// Simulate the partial write directly: acceptance recorded, state still 'sending'.
	if _, err := db.Exec(`UPDATE email_log SET smtp_accepted_at = ? WHERE id = ?`,
		formatTime(time.Now()), id); err != nil {
		t.Fatalf("simulate a partial write: %v", err)
	}

	accepted, _, err := RecoverInFlight(ctx, db, time.Now(), 0)
	if err != nil {
		t.Fatalf("RecoverInFlight() error = %v", err)
	}
	if accepted != 1 {
		t.Fatalf("accepted = %d, want 1", accepted)
	}
	e, err := EmailByID(ctx, db, id)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.State != EmailSent {
		t.Errorf("state = %q, want %q", e.State, EmailSent)
	}
	if e.SentAt.IsZero() {
		t.Error("sent_at was not backfilled from the acceptance")
	}
}

// TestAFailureRetriesUntilTheBudgetIsSpent is the bounded-retries half of F10.7.
func TestAFailureRetriesUntilTheBudgetIsSpent(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	id := mustEnqueue(t, db, "retry.INV-8@example.com", "sam@example.com")

	now := time.Now()
	for attempt := 1; attempt <= MaxSendAttempts; attempt++ {
		if _, err := ClaimEmail(ctx, db, now); err != nil {
			t.Fatalf("attempt %d: ClaimEmail() error = %v", attempt, err)
		}
		if _, err := FailEmail(ctx, db, id, errors.New("relay said 451"), false, now); err != nil {
			t.Fatalf("attempt %d: FailEmail() error = %v", attempt, err)
		}
		// Move the clock past the backoff so the next claim is allowed: the row is
		// queued with a next_attempt_at in the future.
		now = now.Add(8 * time.Hour)
	}

	e, err := EmailByID(ctx, db, id)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Retriable {
		t.Errorf("after %d attempts the row is still retriable", e.Attempts)
	}
	if e.State != EmailFailed {
		t.Errorf("state = %q, want %q after the budget is spent", e.State, EmailFailed)
	}
	if _, err := ClaimEmail(ctx, db, now.Add(48*time.Hour)); !errors.Is(err, ErrNoEmailQueued) {
		t.Errorf("ClaimEmail() after the budget error = %v, want ErrNoEmailQueued", err)
	}
}

// TestAPermanentFailureIsNeverRetried: a 5xx must not be retried, and a hard bounce is
// permanent from the first attempt.
func TestAPermanentFailureIsNeverRetried(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	id := mustEnqueue(t, db, "perm.INV-9@example.com", "sam@example.com")
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if _, err := FailEmail(ctx, db, id, errors.New("550 user unknown"), true, time.Now()); err != nil {
		t.Fatalf("FailEmail() error = %v", err)
	}
	e, err := EmailByID(ctx, db, id)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Retriable || e.State != EmailFailed {
		t.Errorf("a permanent failure left state = %q retriable = %v", e.State, e.Retriable)
	}
}

// TestDuplicateMessageIDIsRefused: the queue holds one row per Message-ID, which is what
// makes a double-submitted form one send.
func TestDuplicateMessageIDIsRefused(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	mustEnqueue(t, db, "dup.INV-10@example.com", "sam@example.com")
	_, err := EnqueueEmail(ctx, db, EmailLog{
		MessageID: "dup.INV-10@example.com",
		Recipient: "sam@example.com",
		Variant:   "initial",
	}, time.Now())
	if !errors.Is(err, ErrDuplicateMessageID) {
		t.Fatalf("EnqueueEmail() with a duplicate id error = %v, want ErrDuplicateMessageID", err)
	}
}

// TestSuppressionIsAbsoluteAndCaseInsensitive is F10.10: a request is honoured
// immediately, and a differently-cased address does not slip past.
func TestSuppressionIsAbsoluteAndCaseInsensitive(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	if err := Suppress(ctx, db, "Sam@Example.COM", "asked to stop"); err != nil {
		t.Fatalf("Suppress() error = %v", err)
	}
	for _, addr := range []string{"sam@example.com", "SAM@EXAMPLE.COM", "Sam@Example.com"} {
		suppressed, err := IsSuppressed(ctx, db, addr)
		if err != nil {
			t.Fatalf("IsSuppressed(%q) error = %v", addr, err)
		}
		if !suppressed {
			t.Errorf("IsSuppressed(%q) = false; a differently-cased address slipped past", addr)
		}
	}
	// A different address is untouched.
	if ok, _ := IsSuppressed(ctx, db, "other@example.com"); ok {
		t.Error("an unrelated address is suppressed")
	}

	// Clearing it is explicit and makes the address sendable again, and a later
	// suppression is a new row rather than a resurrection of the old one.
	if err := Unsuppress(ctx, db, "sam@example.com"); err != nil {
		t.Fatalf("Unsuppress() error = %v", err)
	}
	if ok, _ := IsSuppressed(ctx, db, "sam@example.com"); ok {
		t.Error("the address is still suppressed after being cleared")
	}
	if err := Suppress(ctx, db, "sam@example.com", "asked again"); err != nil {
		t.Fatalf("re-Suppress() error = %v", err)
	}
	rows, err := ListSuppressions(ctx, db)
	if err != nil {
		t.Fatalf("ListSuppressions() error = %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("active suppressions = %d, want 1 (the cleared row is history)", len(rows))
	}
}

// TestSuppressionRefusesSomethingThatIsNotAnAddress keeps a typo out of the list that
// refuses mail.
func TestSuppressionRefusesSomethingThatIsNotAnAddress(t *testing.T) {
	db := newTestDB(t)
	for _, bad := range []string{"", "not-an-address", "two words@example.com", "sam@nodot"} {
		if err := Suppress(context.Background(), db, bad, ""); err == nil {
			t.Errorf("Suppress(%q) error = nil, want a refusal", bad)
		}
	}
}

// TestBounceDedupesOnMessageAndRecipient: the mailbox is polled repeatedly, so the same
// DSN is seen more than once. One bounce is one row, or the owner is warned repeatedly
// about an event they already saw.
func TestBounceDedupesOnMessageAndRecipient(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	logID := mustEnqueue(t, db, "bounce.INV-11@example.com", "sam@example.com")

	b := Bounce{
		MessageID:      "bounce.INV-11@example.com",
		Recipient:      "sam@example.com",
		Classification: BounceHard,
		StatusCode:     "5.1.1",
		Diagnostic:     "550 user unknown",
	}
	first, err := RecordBounce(ctx, db, b)
	if err != nil {
		t.Fatalf("RecordBounce() error = %v", err)
	}
	second, err := RecordBounce(ctx, db, b)
	if err != nil {
		t.Fatalf("second RecordBounce() error = %v", err)
	}
	if first != second {
		t.Errorf("a repeated DSN produced rows %d and %d, want the same row", first, second)
	}

	// The hard bounce is matched to the send by Message-ID.
	var matched int64
	if err := db.QueryRow(`SELECT coalesce(email_log_id, 0) FROM email_bounces WHERE id = ?`, first).Scan(&matched); err != nil {
		t.Fatalf("read the bounce: %v", err)
	}
	if matched != logID {
		t.Errorf("the bounce matched email_log %d, want %d", matched, logID)
	}

	// And it makes the address suspect, which is what the next send warns about.
	bounces, err := HardBouncesFor(ctx, db, "sam@example.com")
	if err != nil {
		t.Fatalf("HardBouncesFor() error = %v", err)
	}
	if len(bounces) != 1 {
		t.Errorf("hard bounces = %d, want 1", len(bounces))
	}
}

// TestAHardBounceStopsTheRetryButDoesNotSuppressTheCustomer is the distinction the M7
// review focus asks about: a bounced send must not be retried, and a forged bounce must not
// be able to silently stop a real customer's invoices.
func TestAHardBounceStopsTheRetryButDoesNotSuppressTheCustomer(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	logID := mustEnqueue(t, db, "hb.INV-12@example.com", "sam@example.com")
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if err := MarkEmailBounced(ctx, db, logID, "sam@example.com", "550 no such user", time.Now()); err != nil {
		t.Fatalf("MarkEmailBounced() error = %v", err)
	}

	e, err := EmailByID(ctx, db, logID)
	if err != nil {
		t.Fatalf("EmailByID() error = %v", err)
	}
	if e.Retriable || e.State != EmailFailed {
		t.Errorf("a hard bounce left state = %q retriable = %v", e.State, e.Retriable)
	}
	if _, err := ClaimEmail(ctx, db, time.Now().Add(24*time.Hour)); !errors.Is(err, ErrNoEmailQueued) {
		t.Errorf("a hard-bounced row was claimed again: %v", err)
	}

	// The customer is NOT suppressed: the address may be fixed, and the UI warns with an
	// explicit override instead.
	suppressed, err := IsSuppressed(ctx, db, "sam@example.com")
	if err != nil {
		t.Fatalf("IsSuppressed() error = %v", err)
	}
	if suppressed {
		t.Error("a hard bounce silently suppressed the customer; an override must be possible (F10.8)")
	}
}

// TestReadinessNamesEveryReasonASendWouldBeRefused keeps the UI and the send path honest
// about the same facts.
func TestReadinessNamesEveryReasonASendWouldBeRefused(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	// No address.
	r, err := ReadinessFor(ctx, db, "", true, nil)
	if err != nil {
		t.Fatalf("ReadinessFor() error = %v", err)
	}
	if !r.NoAddress || r.CanSendImmediately() {
		t.Errorf("no address: %+v", r)
	}
	if r.Blocking() == "" {
		t.Error("no address produced no blocking reason")
	}

	// Suppressed.
	if err := Suppress(ctx, db, "sam@example.com", ""); err != nil {
		t.Fatalf("Suppress() error = %v", err)
	}
	r, err = ReadinessFor(ctx, db, "sam@example.com", true, nil)
	if err != nil {
		t.Fatalf("ReadinessFor() error = %v", err)
	}
	if !r.Suppressed || r.CanSendImmediately() {
		t.Errorf("suppressed: %+v", r)
	}
	if err := Unsuppress(ctx, db, "sam@example.com"); err != nil {
		t.Fatalf("Unsuppress() error = %v", err)
	}

	// SMTP not configured.
	r, err = ReadinessFor(ctx, db, "sam@example.com", false, []string{"CAFF_SMTP_HOST"})
	if err != nil {
		t.Fatalf("ReadinessFor() error = %v", err)
	}
	if r.SMTPConfigured || r.CanSendImmediately() {
		t.Errorf("unconfigured SMTP: %+v", r)
	}

	// A hard bounce is a warning, not a refusal: it does not clear CanSendImmediately
	// because the override is a caller decision, but it is reported.
	if _, err := RecordBounce(ctx, db, Bounce{
		MessageID: "x@example.com", Recipient: "sam@example.com",
		Classification: BounceHard, Diagnostic: "550 user unknown",
	}); err != nil {
		t.Fatalf("RecordBounce() error = %v", err)
	}
	r, err = ReadinessFor(ctx, db, "sam@example.com", true, nil)
	if err != nil {
		t.Fatalf("ReadinessFor() error = %v", err)
	}
	if !r.HasHardBounce {
		t.Error("the hard bounce was not reported")
	}
	if r.LastBounceReason == "" {
		t.Error("no bounce reason was carried to the warning")
	}
	if r.Blocking() != "" {
		t.Errorf("a hard bounce produced a blocking reason %q; it must be an overridable warning", r.Blocking())
	}
}

// TestPendingEmailCountCountsWorkNotProgress is ADR-010's rule applied to the queue: a
// count of what is waiting, never a percentage of a population.
func TestPendingEmailCountCountsWorkNotProgress(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if n, err := PendingEmailCount(ctx, db); err != nil || n != 0 {
		t.Fatalf("PendingEmailCount() = %d, %v; want 0, nil", n, err)
	}
	id := mustEnqueue(t, db, "count.INV-13@example.com", "sam@example.com")
	if n, err := PendingEmailCount(ctx, db); err != nil || n != 1 {
		t.Fatalf("PendingEmailCount() = %d, %v; want 1, nil", n, err)
	}
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if err := MarkEmailAccepted(ctx, db, id, time.Now()); err != nil {
		t.Fatalf("MarkEmailAccepted() error = %v", err)
	}
	if n, err := PendingEmailCount(ctx, db); err != nil || n != 0 {
		t.Fatalf("PendingEmailCount() after sending = %d, %v; want 0, nil", n, err)
	}
}

// mustEnqueue queues one email and returns its id.
func mustEnqueue(t *testing.T, db *sqlDB, messageID, recipient string) int64 {
	t.Helper()
	id, err := EnqueueEmail(context.Background(), db, EmailLog{
		MessageID: messageID,
		Recipient: recipient,
		Variant:   "initial",
	}, time.Now())
	if err != nil {
		t.Fatalf("EnqueueEmail(%q) error = %v", messageID, err)
	}
	return id
}

// TestQueuedEmailRefusesEmptyFacts keeps a queue row that cannot be sent out of the table.
func TestQueuedEmailRefusesEmptyFacts(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if _, err := EnqueueEmail(ctx, db, EmailLog{Recipient: "sam@example.com"}, time.Now()); err == nil {
		t.Error("an email with no Message-ID was queued; F10.4 requires one recorded before sending")
	}
	if _, err := EnqueueEmail(ctx, db, EmailLog{MessageID: "x@example.com"}, time.Now()); err == nil {
		t.Error("an email with no recipient was queued")
	}
}

// TestAPermanentSendFailureKeepsTheInvoiceOnBothSurfaces is M14's F11.7 fix.
//
// `UnsentReason` and `UnsentInvoices` both used to treat *any* email_log row as "handled", so an
// invoice that failed to send permanently disappeared from the invoice page's hold notice and
// from the recurring screen's list — while also never being delivered. F11.7: "a failed send
// never silently disappears … an invoice that exists but was not delivered must never look
// delivered."
func TestAPermanentSendFailureKeepsTheInvoiceOnBothSurfaces(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	// The template's cursor starts in August, so one pass generates one period and the
	// assertions below are about one invoice rather than about catch-up, which has its own
	// tests.
	tmpl := newTemplate(t, db, cust, sydDate(t, 2026, time.August, 1))

	// An invoice generated and held (no address), then a manual send that fails for good.
	res := generate(t, db, tmpl, sydDate(t, 2026, time.August, 3), &fakeSender{held: "no address"})
	if res.InvoiceID == 0 {
		t.Fatal("nothing generated")
	}

	id, err := EnqueueEmail(ctx, db, EmailLog{
		InvoiceID: res.InvoiceID, MessageID: "m1", Recipient: "customer@example.com", Variant: "initial",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := FailEmail(ctx, db, id, errors.New("550 5.1.1 user unknown"), true, time.Now()); err != nil {
		t.Fatalf("FailEmail() error = %v", err)
	}

	reason, err := UnsentReason(ctx, db, res.InvoiceID)
	if err != nil {
		t.Fatalf("UnsentReason() error = %v", err)
	}
	if !strings.Contains(reason, "550") {
		t.Errorf("hold reason = %q, want the server's diagnostic so the owner can act on it", reason)
	}

	list, err := UnsentInvoices(ctx, db, 10, true)
	if err != nil {
		t.Fatalf("UnsentInvoices() error = %v", err)
	}
	found := false
	for _, inv := range list {
		if inv.ID == res.InvoiceID {
			found = true
		}
	}
	if !found {
		t.Fatalf("the undelivered invoice is missing from the list (%d rows); nobody would ever know", len(list))
	}

	// And a delivered one drops off both surfaces, so the list stays specific rather than
	// becoming a permanent roster.
	acceptedID, err := EnqueueEmail(ctx, db, EmailLog{
		InvoiceID: res.InvoiceID, MessageID: "m2", Recipient: "customer@example.com", Variant: "resend",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimEmail(ctx, db, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := MarkEmailAccepted(ctx, db, acceptedID, time.Now()); err != nil {
		t.Fatalf("MarkEmailAccepted() error = %v", err)
	}
	if reason, _ := UnsentReason(ctx, db, res.InvoiceID); reason != "" {
		t.Errorf("an accepted send still reports a hold: %q", reason)
	}
	if list, _ := UnsentInvoices(ctx, db, 10, true); len(list) != 0 {
		t.Errorf("a delivered invoice is still listed as undelivered (%d rows)", len(list))
	}
}
