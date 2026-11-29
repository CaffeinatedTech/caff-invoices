package store

// Recurring-invoice generation tests (M12, F11). These are the PLAN's acceptance criteria,
// plus the two failure modes that cost money: a duplicate for one period, and an invoice
// that was never delivered looking delivered.
//
// The clock is injected everywhere. A scheduler whose period arithmetic can only be tested
// by waiting a month is a scheduler nobody tests.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// fakeSender is the delivery seam, recording what it was asked to do.
type fakeSender struct {
	// held is non-empty to simulate a reason not to send.
	held string
	// err forces Decide to fail, for the transaction-rollback test.
	err error
	// queued records the invoice ids that were queued.
	queued []int64
}

func (f *fakeSender) Decide(_ context.Context, _ Execer, invoiceID int64, _ string, _ int64, _ time.Duration) (SendOutcome, error) {
	if f.err != nil {
		return SendOutcome{}, f.err
	}
	if f.held != "" {
		return SendOutcome{Held: f.held}, nil
	}
	f.queued = append(f.queued, invoiceID)
	return SendOutcome{EmailID: invoiceID}, nil
}

// newTemplate creates a monthly template for a customer, anchored on the 1st, active and
// auto-sending.
func newTemplate(t *testing.T, db *sql.DB, customerID int64, now time.Time) int64 {
	t.Helper()
	id, err := CreateRecurringTemplate(context.Background(), db, now, RecurringInput{
		CustomerID: customerID,
		Reference:  "Monthly retainer",
		Frequency:  invoice.FrequencyMonthly,
		AnchorDay:  1,
		Active:     true,
		AutoSend:   true,
		Lines: []InvoiceLineInput{{
			Description: "Monthly retainer", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(1100), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}
	return id
}

// generate runs one generation pass for a template.
func generate(t *testing.T, db *sql.DB, templateID int64, now time.Time, send SendDecision) GenerationResult {
	t.Helper()
	res, err := GenerateDueTemplate(context.Background(), db, newAllocator(t, db), templateID, now, send)
	if err != nil {
		t.Fatalf("GenerateDueTemplate() error = %v", err)
	}
	return res
}

// TestRecurringRunTwiceGeneratesOneInvoice is F11.4 and PLAN's first acceptance criterion:
// running the scheduler twice for the same period produces one invoice.
//
// The second run is the one that matters. The first could be correct by luck; the second
// exercises both defences at once — the template's advanced cursor and the UNIQUE index on
// (recurring_template_id, period_start).
func TestRecurringRunTwiceGeneratesOneInvoice(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)
	send := &fakeSender{}

	first := generate(t, db, tmpl, now, send)
	if !first.Generated || first.Skipped != 0 {
		t.Fatalf("first run = generated %v, skipped %d; want generated with nothing skipped",
			first.Generated, first.Skipped)
	}
	if first.Number != "RINV-2026-0001" {
		t.Errorf("number = %q, want RINV-2026-0001 (F11.3)", first.Number)
	}

	second := generate(t, db, tmpl, now, send)
	if second.Generated {
		t.Errorf("the second run generated a second invoice for January (number %q)", second.Number)
	}

	var count int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM invoices WHERE recurring_template_id = ?`, tmpl).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("invoices for the template = %d, want exactly 1", count)
	}
}

// TestTwelveMonthlyRunsProduceTwelveRInvoices is PLAN's second acceptance criterion: a
// monthly template over twelve fake months produces twelve invoices numbered R…, and the
// sequence advances normally for a manual invoice issued in between.
func TestTwelveMonthlyRunsProduceTwelveRInvoices(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	start := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, start)
	send := &fakeSender{}
	alloc := newAllocator(t, db)

	var numbers []string
	for i := 0; i < 12; i++ {
		month := start.AddDate(0, i, 0)
		res, err := GenerateDueTemplate(context.Background(), db, alloc, tmpl, month, send)
		if err != nil {
			t.Fatalf("month %d: GenerateDueTemplate() error = %v", i, err)
		}
		if !res.Generated {
			t.Fatalf("month %d: nothing generated", i)
		}
		numbers = append(numbers, res.Number)

		// A manual invoice in between, to prove the sequence is shared rather than a
		// separate recurring counter.
		if i == 5 {
			id := newDraft(t, db, cust)
			num, err := Issue(context.Background(), db, alloc, id)
			if err != nil {
				t.Fatalf("manual issue: %v", err)
			}
			if strings.HasPrefix(num.Rendered, "R") {
				t.Errorf("a manual invoice got the recurring prefix: %s", num.Rendered)
			}
		}
	}

	if len(numbers) != 12 {
		t.Fatalf("generated %d invoices, want 12", len(numbers))
	}
	for _, n := range numbers {
		if !strings.HasPrefix(n, "RINV-") {
			t.Errorf("recurring number %q does not carry the R prefix (F11.3)", n)
		}
	}
	// Descending duplicates would mean the allocator handed out a number twice; the
	// numbers must all differ and be in month order.
	seen := map[string]bool{}
	for _, n := range numbers {
		if seen[n] {
			t.Errorf("number %q generated twice", n)
		}
		seen[n] = true
	}
	// And the sequence advanced: the last recurring number's sequence is 12 or more,
	// because a manual invoice consumed one in between.
	last := numbers[len(numbers)-1]
	if last == "RINV-2026-0012" {
		t.Errorf("last number is %q, so the manual invoice did not advance the shared sequence", last)
	}
}

// TestCatchUpAcrossTwoPeriodsGeneratesOneAndWarns is F11.5 and PLAN's fourth criterion: a
// container down across two periods generates one catch-up invoice and reports the skipped
// periods.
func TestCatchUpAcrossTwoPeriodsGeneratesOneAndWarns(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	start := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, start)
	send := &fakeSender{}

	// January generated normally.
	if res := generate(t, db, tmpl, start, send); !res.Generated {
		t.Fatal("January was not generated")
	}

	// The container is down for February and March, and restarts in April.
	april := sydDate(t, 2026, time.April, 2)
	res := generate(t, db, tmpl, april, send)
	if !res.Generated {
		t.Fatal("no catch-up invoice was generated in April")
	}
	if want := sydDate(t, 2026, time.April, 1); !res.PeriodStart.Equal(want) {
		t.Errorf("catch-up period = %s, want April (the most recent due period)",
			res.PeriodStart.Format("2006-01-02"))
	}
	// Skipped counts February and March: the periods that will never be invoiced.
	if res.Skipped != 2 {
		t.Errorf("skipped = %d, want 2 (February and March)", res.Skipped)
	}

	// Exactly two invoices exist: January and April. No back-fill.
	var count int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM invoices WHERE recurring_template_id = ?`, tmpl).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("invoices = %d, want 2 (no back-fill of February or March)", count)
	}
}

// TestYearlyOnLeapDayIssuesOnTwentyEighth is PLAN's third criterion, end to end through the
// database: a yearly template anchored on 29 February issues on 28 February in a non-leap
// year, once, and the invoice's own date says so.
func TestYearlyOnLeapDayIssuesOnceOnTwentyEighth(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	// Created in the leap year, anchored on 29 February.
	created := sydDate(t, 2024, time.February, 1)
	id, err := CreateRecurringTemplate(context.Background(), db, created, RecurringInput{
		CustomerID: cust, Reference: "Annual service", Frequency: invoice.FrequencyYearly,
		AnchorDay: 29, Active: true, AutoSend: true,
		Lines: []InvoiceLineInput{{
			Description: "Annual service", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(440), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}
	send := &fakeSender{}

	// The leap year's own period: 29 February 2024 exists.
	res := generate(t, db, id, sydDate(t, 2024, time.February, 29), send)
	if !res.Generated {
		t.Fatal("the 2024 period was not generated")
	}

	// 2025: 28 February. A naive time.AddDate would issue on 1 March, and the period
	// cursor would then never line up with a February again.
	now := sydDate(t, 2025, time.February, 28)
	res = generate(t, db, id, now, send)
	if !res.Generated {
		t.Fatal("the 2025 period was not generated on 28 February")
	}
	inv, err := GetInvoice(context.Background(), db, res.InvoiceID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if want := sydDate(t, 2025, time.February, 28); !inv.IssueDate.Equal(want) {
		t.Errorf("2025 invoice is dated %s, want 28 February (F11.6)",
			inv.IssueDate.Format("2006-01-02"))
	}

	// And running again in February or early March 2025 generates nothing.
	if again := generate(t, db, id, sydDate(t, 2025, time.March, 1), send); again.Generated {
		t.Errorf("a second invoice was generated in 2025 (%q)", again.Number)
	}
}

// TestGeneratedInvoiceSnapshotsTheTemplatesPrices is PLAN's fifth criterion: editing the
// template afterwards does not change an invoice already generated (F11.2).
func TestGeneratedInvoiceSnapshotsTheTemplatesPrices(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)
	send := &fakeSender{}

	res := generate(t, db, tmpl, now, send)
	if !res.Generated {
		t.Fatal("nothing generated")
	}
	before, err := GetInvoice(context.Background(), db, res.InvoiceID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if want := money.FromDollars(1100); before.Totals.Total != want {
		t.Fatalf("generated total = %s, want %s", before.Totals.Total.Format(), want.Format())
	}

	// The owner raises the retainer to $1,320.
	if err := UpdateRecurringTemplate(context.Background(), db, now, tmpl, RecurringInput{
		CustomerID: cust, Reference: "Monthly retainer", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 1, Active: true, AutoSend: true,
		Lines: []InvoiceLineInput{{
			Description: "Monthly retainer", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(1320), Treatment: invoice.TreatmentGST,
		}},
	}); err != nil {
		t.Fatalf("UpdateRecurringTemplate() error = %v", err)
	}

	after, err := GetInvoice(context.Background(), db, res.InvoiceID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if after.Totals.Total != before.Totals.Total {
		t.Errorf("the template edit changed an already-issued invoice: %s -> %s",
			before.Totals.Total.Format(), after.Totals.Total.Format())
	}

	// The NEXT period uses the new price, which is what makes the snapshot a snapshot
	// rather than a copy that never updates.
	next := generate(t, db, tmpl, sydDate(t, 2026, time.February, 1), send)
	if !next.Generated {
		t.Fatal("February was not generated")
	}
	inv, err := GetInvoice(context.Background(), db, next.InvoiceID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if want := money.FromDollars(1320); inv.Totals.Total != want {
		t.Errorf("February total = %s, want the new price %s", inv.Totals.Total.Format(), want.Format())
	}
}

// TestHeldInvoiceIsIssuedAndFlagged is F11.7's compensating control, and the one this whole
// milestone exists to get right: an invoice that exists but was not delivered must never
// look delivered.
func TestHeldInvoiceIsIssuedAndFlagged(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)

	res := generate(t, db, tmpl, now, &fakeSender{held: "This address is on the suppression list."})
	if !res.Generated {
		t.Fatal("a held invoice was not issued; F11.7 says it is issued and flagged, not skipped")
	}
	if res.Held == "" {
		t.Error("the hold reason was not reported")
	}
	if res.QueuedEmailID != 0 {
		t.Error("a held invoice reported a queued email")
	}

	// The invoice is real: numbered, readable, and with the right total.
	inv, err := GetInvoice(context.Background(), db, res.InvoiceID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.Number == "" {
		t.Error("the held invoice has no number")
	}
	if !inv.IsDraft() == false {
		t.Error("the held invoice is still a draft")
	}

	// And the reason is recorded against it, so the screen can say why.
	var detail string
	if err := db.QueryRowContext(context.Background(),
		`SELECT coalesce(detail, '') FROM audit_log
		  WHERE entity = 'invoice' AND entity_id = ? AND action = 'recurring-unsent'
		  ORDER BY id DESC LIMIT 1`, res.InvoiceID).Scan(&detail); err != nil {
		t.Fatalf("the hold reason was not recorded: %v", err)
	}
	if !strings.Contains(detail, "suppression") {
		t.Errorf("recorded reason = %q, want the suppression sentence", detail)
	}
}

// TestGenerationRollsBackWithTheSend is F11.7's same-transaction promise: if the delivery
// decision fails, there is no issued invoice left behind. An invoice nobody was told about
// is the failure the requirement's compensating control exists to prevent.
func TestGenerationRollsBackWithTheSend(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)

	_, err := GenerateDueTemplate(context.Background(), db, newAllocator(t, db), tmpl, now,
		&fakeSender{err: errors.New("the queue is unavailable")})
	if err == nil {
		t.Fatal("GenerateDueTemplate() succeeded despite the send seam failing")
	}

	var invoices, queue int
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM invoices`).Scan(&invoices); err != nil {
		t.Fatal(err)
	}
	if invoices != 0 {
		t.Errorf("invoices = %d after a failed generation, want 0 (the whole thing must roll back)", invoices)
	}
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM email_log`).Scan(&queue); err != nil {
		t.Fatal(err)
	}
	if queue != 0 {
		t.Errorf("email_log rows = %d, want 0", queue)
	}
	// The cursor did not advance either, so the period is still owed.
	tmplAfter, err := GetRecurringTemplate(context.Background(), db, tmpl)
	if err != nil {
		t.Fatalf("GetRecurringTemplate() error = %v", err)
	}
	if want := sydDate(t, 2026, time.January, 1); !tmplAfter.NextIssueDate.Equal(want) {
		t.Errorf("cursor advanced to %s despite the rollback",
			tmplAfter.NextIssueDate.Format("2006-01-02"))
	}

	// A retry with a working seam generates it once, with the number the failed attempt
	// never kept.
	send := &fakeSender{}
	res := generate(t, db, tmpl, now, send)
	if !res.Generated {
		t.Fatal("the retry did not generate the invoice")
	}
	if res.Number != "RINV-2026-0001" {
		t.Errorf("retry number = %q, want RINV-2026-0001 (the failed attempt allocated nothing)", res.Number)
	}
}

// TestPausedTemplateDoesNotFire keeps a disabled template from generating: a paused
// subscription must not start sending invoices because the scheduler ran.
func TestPausedTemplateDoesNotFire(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)
	if err := SetTemplateActive(context.Background(), db, tmpl, false); err != nil {
		t.Fatalf("SetTemplateActive() error = %v", err)
	}

	// Even a year later: the cursor is stale but the template is paused.
	res := generate(t, db, tmpl, sydDate(t, 2027, time.June, 1), &fakeSender{})
	if res.Generated {
		t.Errorf("a paused template generated an invoice (%q)", res.Number)
	}

	// And DueTemplates agrees, so the worker does not even fetch it.
	ids, err := DueTemplates(context.Background(), db, sydDate(t, 2027, time.June, 1))
	if err != nil {
		t.Fatalf("DueTemplates() error = %v", err)
	}
	if len(ids) != 0 {
		t.Errorf("DueTemplates returned %v for a paused template", ids)
	}
}

// TestConcurrentGenerationProducesOneInvoice is F11.4 under the condition it exists for: two
// workers, or a redeploy that briefly runs both. The UNIQUE index is the authority, and this
// test is what proves the index — not the cursor check — is load-bearing.
func TestConcurrentGenerationProducesOneInvoice(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)

	// One allocator per goroutine, which is what two processes look like.
	const racers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created int
		errs    []error
	)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := GenerateDueTemplate(context.Background(), db, newAllocatorNoFail(t, db), tmpl, now, &fakeSender{})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if res.Generated {
				created++
			}
		}()
	}
	wg.Wait()

	if len(errs) > 0 {
		t.Logf("concurrent failures (acceptable: the loser of the race reports a conflict or a busy database): %v", errs)
	}
	if created != 1 {
		t.Errorf("%d goroutines generated an invoice, want exactly 1", created)
	}

	var count int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM invoices WHERE recurring_template_id = ?`, tmpl).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("invoices = %d, want 1", count)
	}
}

// TestOnePeriodOneInvoiceEvenWithTheSameAnchorTwice is F11.4's index directly: two inserts
// for the same (template, period) are refused by the database, not by a check that a future
// caller could bypass.
func TestOnePeriodOneInvoiceEvenWithTheSameAnchorTwice(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)

	// Bypass the generation path entirely: insert the row the way a buggy future caller
	// might, and confirm the schema refuses the second.
	insert := func() error {
		_, err := db.ExecContext(ctx,
			`INSERT INTO invoices (customer_id, recurring_template_id, period_start, number,
			                       issue_date, due_date, issued_at, created_at, updated_at)
			 VALUES (?, ?, '2026-01-01', 'RINV-TEST-' || abs(random() % 100000),
			         '2026-01-01', '2026-01-15', '2026-01-01T00:00:00Z',
			         '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			cust, tmpl)
		return err
	}
	if err := insert(); err != nil {
		t.Fatalf("first insert failed: %v", err)
	}
	if err := insert(); err == nil {
		t.Error("a second invoice for the same period was accepted; the UNIQUE index is not doing its job")
	}
}

// TestTemplateCursorIsAPeriodStart keeps the stored cursor a period start. If it ever holds
// an issue date (the 15th, say), the anchor-day arithmetic would be computed from a
// mid-month date and the period identity would drift.
func TestTemplateCursorIsAPeriodStart(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	// Created on the 20th, anchored on the 25th.
	created := sydDate(t, 2026, time.March, 20)
	id, err := CreateRecurringTemplate(context.Background(), db, created, RecurringInput{
		CustomerID: cust, Reference: "Mid-month", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 25, Active: true, AutoSend: true,
		Lines: []InvoiceLineInput{{
			Description: "Service", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(100), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}
	tmpl, err := GetRecurringTemplate(context.Background(), db, id)
	if err != nil {
		t.Fatalf("GetRecurringTemplate() error = %v", err)
	}
	if want := sydDate(t, 2026, time.March, 1); !tmpl.NextIssueDate.Equal(want) {
		t.Errorf("cursor = %s, want the period start 2026-03-01 (not the issue date)",
			tmpl.NextIssueDate.Format("2006-01-02"))
	}

	// The 25th is not yet here, so a run on the 20th does nothing; on the 25th it generates
	// an invoice dated the 25th.
	if res := generate(t, db, id, created, &fakeSender{}); res.Generated {
		t.Error("the template fired before its anchor day")
	}
	res := generate(t, db, id, sydDate(t, 2026, time.March, 25), &fakeSender{})
	if !res.Generated {
		t.Fatal("the template did not fire on its anchor day")
	}
	inv, err := GetInvoice(context.Background(), db, res.InvoiceID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if want := sydDate(t, 2026, time.March, 25); !inv.IssueDate.Equal(want) {
		t.Errorf("invoice dated %s, want the anchor day 2026-03-25",
			inv.IssueDate.Format("2006-01-02"))
	}
}

// newAllocatorNoFail is newAllocator that is safe to call from a goroutine before the
// goroutine starts failing the test (t.Fatalf is not allowed off the test goroutine).
func newAllocatorNoFail(t *testing.T, db *sql.DB) *invoice.Allocator {
	alloc, err := invoice.NewAllocator(invoiceSequencer{ex: db}, invoice.NumberLayout)
	if err != nil {
		panic(err)
	}
	return alloc
}

// TestStaleCursorDoesNotDuplicateORRetryForever is the case the UNIQUE index actually
// covers, and the reason both defences exist.
//
// In normal operation the cursor and the invoice are written in one transaction, so the
// second run sees an advanced cursor and finds nothing due — the index is never reached. But
// a cursor can be stale in ways a transaction cannot prevent: restoring a database whose
// `recurring_invoices` row predates its `invoices` rows (a backup taken between two
// statements of different transactions, or a hand-edit), or a future caller that forgets to
// advance it.
//
// Then the index is the thing that stops a second invoice, and the generation path must turn
// that refusal into "advance past the period" rather than into an error loop that re-tries
// the same period every tick forever.
func TestStaleCursorDoesNotDuplicateORRetryForever(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	cust := minimalCustomer(t, db, "Acme Welding")
	now := sydDate(t, 2026, time.January, 1)
	tmpl := newTemplate(t, db, cust, now)
	send := &fakeSender{}

	if res := generate(t, db, tmpl, now, send); !res.Generated {
		t.Fatal("January was not generated")
	}

	// Rewind the cursor as a restore would: the invoice for January exists, the template
	// says January is still owed.
	if _, err := db.ExecContext(ctx,
		`UPDATE recurring_invoices SET next_issue_date = '2026-01-01' WHERE id = ?`, tmpl); err != nil {
		t.Fatal(err)
	}

	// The run must not fail, and must not create a second January invoice.
	res := generate(t, db, tmpl, now, send)
	if res.Generated {
		t.Errorf("a stale cursor produced a second invoice for January (%q)", res.Number)
	}

	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM invoices WHERE recurring_template_id = ?`, tmpl).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("invoices = %d, want 1 (the index must refuse the duplicate)", count)
	}

	// And the cursor moved on, so the next tick does not retry the same period for ever.
	tmplAfter, err := GetRecurringTemplate(ctx, db, tmpl)
	if err != nil {
		t.Fatal(err)
	}
	if want := sydDate(t, 2026, time.February, 1); !tmplAfter.NextIssueDate.Equal(want) {
		t.Errorf("cursor = %s after a refused duplicate, want February (advanced, not stuck)",
			tmplAfter.NextIssueDate.Format("2006-01-02"))
	}

	// The following month still generates normally.
	if res := generate(t, db, tmpl, sydDate(t, 2026, time.February, 1), send); !res.Generated {
		t.Error("February was not generated after the cursor recovered")
	}
}
