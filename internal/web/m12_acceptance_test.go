package web

// M12 acceptance tests (F11), through the real server: gate, CSRF, the handler, the store
// and the templates. The store tests prove the generation invariants; these prove the
// screens cannot be used to bypass them and that the failure state is visible.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// recurringForm builds the fields the template form posts.
func recurringFormValues(csrf string, customerID int64, reference, frequency, anchorDay string, autoSend bool) url.Values {
	form := url.Values{
		"csrf_token":       {csrf},
		"customer_id":      {id64(customerID)},
		"reference":        {reference},
		"frequency":        {frequency},
		"anchor_day":       {anchorDay},
		"active":           {"1"},
		"line_description": {"Monthly retainer"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"1100.00"},
		"line_treatment":   {"gst"},
	}
	if autoSend {
		form.Set("auto_send", "1")
	}
	return form
}

// TestRecurringScreensRequireAuthAndCSRF is the M2 gate applied to the new routes, and it
// matters more here than anywhere: a template issues and emails invoices unattended, so an
// unauthenticated write would be a way to mail a customer on demand.
func TestRecurringScreensRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	// Every mutating route refuses a POST with no CSRF token.
	for _, path := range []string{"/recurring", "/recurring/1", "/recurring/1/toggle"} {
		rec := env.do(http.MethodPost, path, url.Values{"reference": {"x"}}, cookies)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without a CSRF token: status = %d, want 403", path, rec.Code)
		}
	}

	// And unauthenticated, every route (read or write) goes to /login.
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/recurring"},
		{http.MethodGet, "/recurring/new"},
		{http.MethodGet, "/recurring/1/edit"},
		{http.MethodPost, "/recurring"},
		{http.MethodPost, "/recurring/1/toggle"},
	} {
		rec := env.do(probe.method, probe.path, nil, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s %s unauthenticated: status = %d, Location = %q; want 303 to /login",
				probe.method, probe.path, rec.Code, rec.Header().Get("Location"))
		}
	}

	// The form renders for a signed-in owner.
	rec := env.do(http.MethodGet, "/recurring/new", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /recurring/new: status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Acme Welding") {
		t.Error("the customer picker does not list the customer")
	}
	// F11.7: auto-send is on by default, so the checkbox is checked.
	if !strings.Contains(body, `name="auto_send" type="checkbox" value="1" checked`) {
		t.Error("auto-send is not on by default (F11.7 is an owner decision, not a preference)")
	}
	_ = cust
}

// TestRecurringTemplateCreatedThroughTheForm is the headline screen test: a real POST
// creates a template, the list shows it, and the next date is computed rather than stored.
func TestRecurringTemplateCreatedThroughTheForm(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Monthly retainer", "monthly", "1", true), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /recurring: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/recurring?msg=created" {
		t.Errorf("Location = %q, want /recurring?msg=created", loc)
	}

	body := env.mustGet(cookies, "/recurring")
	for _, want := range []string{
		"Monthly retainer",
		"Acme Welding",
		"$1,100.00", // the computed total of the template's lines
		"Issued and emailed automatically",
		"Active",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the list is missing %q", want)
		}
	}
}

// mustGet GETs a path and returns the body, failing on a non-200.
func (e *testEnv) mustGet(cookies []*http.Cookie, path string) string {
	e.t.Helper()
	rec := e.do(http.MethodGet, path, nil, cookies)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s: status = %d (%s)", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// TestRecurringRefusalKeepsTheAutoSendChoice is the M10 review's F3 lesson applied to this
// screen: a refused submit must not quietly change the delivery policy. Untick auto-send, post
// a bad reference, and the re-rendered form must still have it unticked — otherwise the retry
// silently turns a draft-only template into one that emails a customer by itself.
func TestRecurringRefusalKeepsTheAutoSendChoice(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	form := recurringFormValues(csrf, cust, "", "monthly", "1", false) // no reference
	rec := env.do(http.MethodPost, "/recurring", form, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a missing reference (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, `name="auto_send" type="checkbox" value="1" checked`) {
		t.Error("the refused form came back with auto-send ticked, so a retry would email the customer")
	}
	if !strings.Contains(body, "A name is required") && !strings.Contains(body, "Give the template a name") {
		t.Error("the refusal does not say what is wrong")
	}
	// The line the owner typed is still there. The description is a textarea, so its content
	// is element text rather than a value attribute.
	if !strings.Contains(body, ">Monthly retainer</textarea>") {
		t.Error("the refused form lost the line description")
	}
}

// TestRecurringTemplateRefusesAMisTypedPrice is the M5 defect, checked at this screen: a
// price that does not parse must be a refusal, not a $0.00 line. A template generates that
// invoice unattended, so the same mistake here would be worse.
func TestRecurringTemplateRefusesAMisTypedPrice(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	form := recurringFormValues(csrf, cust, "Monthly retainer", "monthly", "1", true)
	form.Set("line_unit_price", "1,50") // money.Parse refuses this
	rec := env.do(http.MethodPost, "/recurring", form, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a price that does not parse (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "That is not an amount") {
		t.Error("the refusal does not name the price field")
	}

	// And nothing was stored, so no template can generate a $0.00 invoice.
	var count int
	if err := env.db().QueryRowContext(context.Background(),
		`SELECT count(*) FROM recurring_invoices`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("templates = %d after a refused submit, want 0", count)
	}
}

// TestPauseThroughTheFormStopsGeneration is the requirement a customer would notice: pausing
// must actually stop invoices, not merely grey a badge.
func TestPauseThroughTheFormStopsGeneration(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Retainer", "monthly", "1", true), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d (%s)", rec.Code, rec.Body.String())
	}
	templates, err := store.ListRecurringTemplates(context.Background(), env.store.DB())
	if err != nil || len(templates) != 1 {
		t.Fatalf("ListRecurringTemplates() = %d, %v", len(templates), err)
	}
	id := templates[0].ID

	rec = env.do(http.MethodPost, "/recurring/"+id64(id)+"/toggle", url.Values{
		"csrf_token": {csrf}, "action": {"pause"},
	}, cookies)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/recurring?msg=paused" {
		t.Fatalf("pause: status = %d, Location = %q", rec.Code, rec.Header().Get("Location"))
	}

	after, err := store.GetRecurringTemplate(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Active {
		t.Error("the template is still active after a pause")
	}
	if body := env.mustGet(cookies, "/recurring"); !strings.Contains(body, "Paused") {
		t.Error("the list does not show the template as paused")
	}

	// A paused template generates nothing, a year later.
	send := &fakeRecurringSender{}
	res, err := store.GenerateDueTemplate(context.Background(), env.store.DB(), env.allocator, id,
		time.Now().AddDate(1, 0, 0), send, nil, false)
	if err != nil {
		t.Fatalf("GenerateDueTemplate() error = %v", err)
	}
	if res.Generated {
		t.Errorf("a paused template generated %q", res.Number)
	}
}

// fakeRecurringSender is a delivery seam that queues everything, for the web tests.
type fakeRecurringSender struct{ queued int }

func (f *fakeRecurringSender) Decide(_ context.Context, _ store.Execer, invoiceID int64, _ string, _ int64, _ time.Duration) (store.SendOutcome, error) {
	f.queued++
	return store.SendOutcome{EmailID: invoiceID}, nil
}

// TestHeldInvoiceIsVisibleOnTheInvoicePageAndTheList is F11.7's "must never look delivered",
// checked where a person would look: the invoice's own page and the recurring screen.
func TestHeldInvoiceIsVisibleOnTheInvoicePageAndTheList(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Retainer", "monthly", "1", true), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d", rec.Code)
	}
	templates, err := store.ListRecurringTemplates(context.Background(), env.store.DB())
	if err != nil || len(templates) != 1 {
		t.Fatalf("ListRecurringTemplates() = %d, %v", len(templates), err)
	}

	// Generate with a hold: the customer has no email address, which is the most common real
	// cause and needs no suppression fixture.
	res, err := store.GenerateDueTemplate(context.Background(), env.store.DB(), env.allocator,
		templates[0].ID, time.Now(), &holdingSender{reason: "No billing email address for this customer."}, nil, false)
	if err != nil {
		t.Fatalf("GenerateDueTemplate() error = %v", err)
	}
	if !res.Generated || res.Held == "" {
		t.Fatalf("generated = %v, held = %q; want an issued invoice with a hold reason",
			res.Generated, res.Held)
	}

	// The invoice page says so, prominently.
	page := env.invoicePage(cookies, res.InvoiceID)
	if !strings.Contains(page, "issued but not emailed") {
		t.Error("the invoice page does not say the invoice was not emailed")
	}
	if !strings.Contains(page, "No billing email address") {
		t.Error("the invoice page does not carry the reason")
	}

	// The recurring screen lists it, which is the place an owner checks after setting a
	// template to send itself.
	list := env.mustGet(cookies, "/recurring")
	if !strings.Contains(list, "Issued but not emailed") {
		t.Error("the recurring screen does not list the held invoice")
	}
	if !strings.Contains(list, res.Number) {
		t.Errorf("the held list does not name the invoice %q", res.Number)
	}
	// And its amount is the invoice's, not a zero: the first version of this list printed
	// $0.00 for a $1,100 invoice because it scanned rows without deriving their totals — a
	// list of amounts that are all zero is worse than no list, and it was found by the drill.
	if strings.Contains(list, "$0.00") {
		t.Error("the held list shows a zero amount for a real invoice")
	}
	if !strings.Contains(list, "$1,100.00") {
		t.Error("the held list does not show the invoice's total")
	}

	// And once an email is queued for it, it stops looking held — the derivation is what makes
	// that true without a second write. The row is inserted directly because the point is the
	// derivation, not the queueing path (which M7 tests).
	if _, err := env.db().ExecContext(context.Background(),
		`INSERT INTO email_log (invoice_id, message_id, recipient, variant, state,
		                        attempts, next_attempt_at, retriable, created_at, updated_at)
		 VALUES (?, '<test@invoices.example.com>', 'customer@example.com', 'initial', 'queued',
		         0, '2026-01-01T00:00:00Z', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		res.InvoiceID); err != nil {
		t.Fatalf("queuing an email for the held invoice: %v", err)
	}
	if reason, err := store.UnsentReason(context.Background(), env.store.DB(), res.InvoiceID); err != nil {
		t.Fatal(err)
	} else if reason != "" {
		t.Errorf("the invoice still looks held (%q) after an email was queued", reason)
	}
	// And it leaves BOTH surfaces — the banner and the list. The M12 review found this
	// property was the sentence a commit message leaned on and nothing asserted: the mutation
	// that made the list ignore the email row survived the whole suite.
	if page := env.invoicePage(cookies, res.InvoiceID); strings.Contains(page, "issued but not emailed") {
		t.Error("the invoice page still shows the not-emailed banner after an email was queued")
	}
	if list := env.mustGet(cookies, "/recurring"); strings.Contains(list, "Issued but not emailed") {
		t.Error("the recurring screen still lists the invoice after an email was queued")
	}
	if list := env.mustGet(cookies, "/recurring"); strings.Contains(list, res.Number) {
		t.Error("the recurring screen still names a now-queued invoice in its held list")
	}
}

// holdingSender is a delivery seam that always holds, for the visibility test.
type holdingSender struct{ reason string }

func (h *holdingSender) Decide(context.Context, store.Execer, int64, string, int64, time.Duration) (store.SendOutcome, error) {
	return store.SendOutcome{Held: h.reason}, nil
}

// TestRecurringListShowsTheComputedNextDate pins the derive-don't-store rule: the date the
// page shows is the schedule's answer, so it cannot disagree with what the scheduler will do.
func TestRecurringListShowsTheComputedNextDate(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	// Anchored on the 31st, created now: the next issue date must be a real date in this
	// month, clamped (31 April does not exist).
	rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Retainer", "monthly", "31", true), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d (%s)", rec.Code, rec.Body.String())
	}
	tmpl, err := store.ListRecurringTemplates(context.Background(), env.store.DB())
	if err != nil || len(tmpl) != 1 {
		t.Fatalf("ListRecurringTemplates() = %d, %v", len(tmpl), err)
	}
	want := tmpl[0].Schedule().IssueDateFor(tmpl[0].NextIssueDate)
	body := env.mustGet(cookies, "/recurring")
	if !strings.Contains(body, want.Format("2 Jan 2006")) {
		t.Errorf("the list does not show the computed next date %s", want.Format("2 Jan 2006"))
	}
	// And that date is inside the month the cursor points at, i.e. it was clamped rather than
	// rolled over.
	if want.Month() != tmpl[0].NextIssueDate.Month() {
		t.Errorf("next date %s left the period month %s",
			want.Format("2006-01-02"), tmpl[0].NextIssueDate.Format("2006-01"))
	}
}

// TestRecurringTemplatesDoNotChangeIssuedInvoices is F11.2 at the screen: editing a template
// after it generated an invoice must leave that invoice exactly as it was.
func TestRecurringTemplatesDoNotChangeIssuedInvoices(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Retainer", "monthly", "1", true), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d", rec.Code)
	}
	templates, err := store.ListRecurringTemplates(context.Background(), env.store.DB())
	if err != nil || len(templates) != 1 {
		t.Fatalf("ListRecurringTemplates() = %d, %v", len(templates), err)
	}
	id := templates[0].ID
	res, err := store.GenerateDueTemplate(context.Background(), env.store.DB(), env.allocator, id,
		time.Now(), &fakeRecurringSender{}, nil, false)
	if err != nil || !res.Generated {
		t.Fatalf("GenerateDueTemplate() = generated %v, %v", res.Generated, err)
	}
	before := env.storeInvoice(res.InvoiceID)

	// Edit the template through the form, raising the price to $2,200.
	form := recurringFormValues(csrf, cust, "Retainer", "monthly", "1", true)
	form.Set("line_unit_price", "2200.00")
	rec = env.do(http.MethodPost, "/recurring/"+id64(id), form, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update: status = %d (%s)", rec.Code, rec.Body.String())
	}

	after := env.storeInvoice(res.InvoiceID)
	if after.Totals.Total != before.Totals.Total {
		t.Errorf("the template edit changed an issued invoice: %s -> %s",
			before.Totals.Total.Format(), after.Totals.Total.Format())
	}
	if after.Number != before.Number {
		t.Errorf("the template edit changed the invoice number: %s -> %s", before.Number, after.Number)
	}
	if before.Totals.Total != money.FromDollars(1100) {
		t.Errorf("the original invoice was %s, want $1,100.00", before.Totals.Total.Format())
	}
}

// TestRecurringGenerationProducesAValidInvoice is the end-to-end shape check: a generated
// invoice is an ordinary invoice, with an R number, a stored PDF and the right totals — the
// things a customer sees.
func TestRecurringGenerationProducesAValidInvoice(t *testing.T) {
	env := newEnv(t, withGSTRegistered)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Retainer", "monthly", "1", true), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d", rec.Code)
	}
	templates, err := store.ListRecurringTemplates(context.Background(), env.store.DB())
	if err != nil || len(templates) != 1 {
		t.Fatalf("ListRecurringTemplates() = %d, %v", len(templates), err)
	}
	res, err := store.GenerateDueTemplate(context.Background(), env.store.DB(), env.allocator,
		templates[0].ID, time.Now(), &fakeRecurringSender{}, nil, false)
	if err != nil || !res.Generated {
		t.Fatalf("GenerateDueTemplate() = generated %v, %v", res.Generated, err)
	}

	inv := env.storeInvoice(res.InvoiceID)
	if !strings.HasPrefix(inv.Number, "R"+invoice.NumberLayout[:3]) {
		t.Errorf("number = %q, want an R-prefixed INV number (F11.3)", inv.Number)
	}
	if inv.IsDraft() {
		t.Error("the generated invoice is a draft")
	}
	if want := money.FromDollars(1100); inv.Totals.Total != want {
		t.Errorf("total = %s, want %s", inv.Totals.Total.Format(), want.Format())
	}
	if want := money.FromDollars(100); inv.Totals.GST != want {
		t.Errorf("GST = %s, want %s", inv.Totals.GST.Format(), want.Format())
	}
	// It is payable: not void, not a draft, and its derived status is issued-ish.
	if inv.Status == invoice.StatusDraft || inv.Status == invoice.StatusVoid {
		t.Errorf("status = %s, want a payable status", inv.Status)
	}
}

// TestRecurringListWarnsWhenThereIsNoSenderAtAll is the M12 review's P2 banner inversion.
// `SenderConfigured: s.sender == nil || …` reported "configured" when there was no sender at
// all, so the "Email is not configured on this server" banner was suppressed in exactly the
// configuration where it is most true.
//
// The harness builds a server with no sender (mail is unconfigured by default in tests), so
// this asserts the banner appears in that state.
func TestRecurringListWarnsWhenThereIsNoSenderAtAll(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	csrf := env.csrfToken(cookies)
	if rec := env.do(http.MethodPost, "/recurring", recurringFormValues(csrf, cust, "Retainer", "monthly", "1", true), cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d (%s)", rec.Code, rec.Body.String())
	}

	body := env.mustGet(cookies, "/recurring")
	if !strings.Contains(body, "Email is not configured on this server") {
		t.Error("the warning is missing with no sender configured, which is exactly when it matters")
	}
}
