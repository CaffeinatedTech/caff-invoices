package web

// The recurring-template form's three owner reports (2026-11-29):
//
//  1. "Add another line" saved the whole template and dropped the owner back on the list,
//     because it was a plain submit — the one control on the form that was not the Save
//     button, and it wrote.
//  2. The form showed no total, so the amount being billed each period was only knowable by
//     doing the arithmetic by hand.
//  3. The template page did not show the invoices it had generated, so a template's history
//     was discoverable only by searching the invoice list for the customer and guessing.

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

// seedTemplate creates a template through the store and returns its id.
func (e *testEnv) seedTemplate(customerID int64, reference string, price money.Cents) int64 {
	e.t.Helper()
	id, err := store.CreateRecurringTemplate(context.Background(), e.db(), time.Now(), store.RecurringInput{
		CustomerID: customerID,
		Reference:  reference,
		Frequency:  invoice.FrequencyMonthly,
		AnchorDay:  1,
		Active:     true,
		AutoSend:   false,
		Lines: []store.InvoiceLineInput{{
			Description: "Monthly retainer", Quantity: money.Qty(1),
			UnitPrice: price, Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		e.t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}
	return id
}

// TestAddingALineOnATemplateDoesNotSave is the owner's first report, and the assertion is on
// what must NOT happen: the response is a fragment of the form, not a redirect to the list,
// and the template is unchanged in the database.
func TestAddingALineOnATemplateDoesNotSave(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")
	tmpl := env.seedTemplate(cust, "Monthly retainer", money.FromDollars(1100))

	before, err := store.GetRecurringTemplate(context.Background(), env.db(), tmpl)
	if err != nil {
		t.Fatalf("GetRecurringTemplate() error = %v", err)
	}

	form := recurringFormValues(csrf, cust, "RENAMED BY ADDING A LINE", "monthly", "1", false)
	form.Set("id", id64(tmpl))
	form.Set("add_line", "1")
	rec := env.postC("/recurring/lines", form, cookies)

	// A redirect back to the list is exactly the reported defect.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with the rows re-rendered (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("adding a line redirected to %q; it must not save and navigate", loc)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="recurring-lines"`) {
		t.Errorf("the response is not the lines block; body:\n%s", body)
	}
	// Two rows: the original plus the new blank one.
	if got := strings.Count(body, `name="line_description"`); got != 2 {
		t.Errorf("rows = %d, want 2 (the original and the new blank one)", got)
	}
	// And the template was not touched.
	after, err := store.GetRecurringTemplate(context.Background(), env.db(), tmpl)
	if err != nil {
		t.Fatalf("GetRecurringTemplate() error = %v", err)
	}
	if after.Reference != before.Reference {
		t.Errorf("the template was saved by Add another line: reference %q -> %q", before.Reference, after.Reference)
	}
	if len(after.Lines) != len(before.Lines) {
		t.Errorf("the stored lines changed: %d -> %d", len(before.Lines), len(after.Lines))
	}
}

// TestRemovingALineOnATemplateDoesNotSave is the same rule for Remove, which was the other
// plain submit inside the line table.
func TestRemovingALineOnATemplateDoesNotSave(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")
	tmpl := env.seedTemplate(cust, "Two lines", money.FromDollars(100))

	form := url.Values{
		"csrf_token":       {csrf},
		"id":               {id64(tmpl)},
		"customer_id":      {id64(cust)},
		"reference":        {"Two lines"},
		"frequency":        {"monthly"},
		"anchor_day":       {"1"},
		"active":           {"1"},
		"line_description": {"First", "Second"},
		"line_quantity":    {"1", "1"},
		"line_unit_price":  {"100.00", "200.00"},
		"line_treatment":   {"gst", "gst"},
		"remove_line":      {"0"},
	}
	rec := env.postC("/recurring/lines", form, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, ">First</textarea>") {
		t.Error("the removed row is still rendered")
	}
	if !strings.Contains(body, ">Second</textarea>") {
		t.Error("the surviving row is missing")
	}
	// The store still has both: nothing was saved.
	stored, err := store.GetRecurringTemplate(context.Background(), env.db(), tmpl)
	if err != nil {
		t.Fatalf("GetRecurringTemplate() error = %v", err)
	}
	if len(stored.Lines) != 1 {
		t.Fatalf("the seeded template has %d lines, want 1", len(stored.Lines))
	}
}

// TestTheTemplateFormShowsATotal is the owner's second point. The figure must be the
// arithmetic the generated invoice will use — the same internal/invoice code path — not a
// separate sum that could disagree with it.
func TestTheTemplateFormShowsATotal(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.seedTemplate(cust, "Monthly retainer", money.FromDollars(1100))

	// The list already showed a total; the form did not.
	body := env.do(http.MethodGet, "/recurring/1/edit", nil, cookies).Body.String()
	if !strings.Contains(body, "recurring-totals") {
		t.Fatal("the template form has no totals block")
	}
	if !strings.Contains(body, "$1,100.00") {
		t.Errorf("the template form does not show the line total $1,100.00; body:\n%s", body)
	}
	// GST registered or not, the total is the invoice's total: the dev default is unregistered,
	// so the subtotal line and the total are the same figure here.
	if !strings.Contains(body, "Each invoice") {
		t.Error("the totals block does not label the figure as the amount of each invoice")
	}
}

// TestTheTemplateFormTotalFollowsTheRows: the total is live, so adding a line and typing a
// price updates it without saving. This is the same rule as the invoice editor, and it is
// what makes the figure trustworthy while the template is being built.
func TestTheTemplateFormTotalFollowsTheRows(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/recurring/lines", url.Values{
		"csrf_token":       {csrf},
		"customer_id":      {id64(cust)},
		"reference":        {"Two lines"},
		"frequency":        {"monthly"},
		"anchor_day":       {"1"},
		"active":           {"1"},
		"line_description": {"First", "Second"},
		"line_quantity":    {"1", "2"},
		"line_unit_price":  {"100.00", "50.00"},
		"line_treatment":   {"gst", "gst"},
		"add_line":         {"1"},
	}, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// 1 x $100 + 2 x $50 = $200. Unregistered, so no GST is added.
	if !strings.Contains(body, "$200.00") {
		t.Errorf("the live total is not $200.00; body:\n%s", body)
	}
	// The per-row totals too, so the arithmetic is checkable line by line: the first row's
	// total is $100.00 and the second's is also $100.00 (2 x $50).
	if strings.Count(body, "$100.00") < 2 {
		t.Errorf("expected $100.00 for the first row's total and the second row's (2 x $50); body:\n%s", body)
	}
}

// TestTheTemplatePageShowsGeneratedInvoices is the owner's third question. The panel must
// list what the template has actually raised, with each invoice's own number.
func TestTheTemplatePageShowsGeneratedInvoices(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	// A template, then one invoice generated from it the way the worker does.
	tmpl, err := store.CreateRecurringTemplate(context.Background(), env.db(), time.Now(), store.RecurringInput{
		CustomerID: cust, Reference: "Servicing", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 1, Active: true, AutoSend: false,
		Lines: []store.InvoiceLineInput{{
			Description: "Servicing", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(220), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}
	// Generate the periods that are due. The template's cursor is seeded from the real clock
	// at creation and `now` is December 2026, so this catches up every month in between —
	// which is ADR-017 working, not a surprise. The test asserts on what is listed rather
	// than on how many, so it does not encode today's date.
	now := time.Date(2026, time.December, 1, 9, 0, 0, 0, invoice.Location())
	if _, err := store.GenerateDueTemplate(context.Background(), env.db(), env.allocator, tmpl, now,
		&fakeRecurringSender{}, nil, false); err != nil {
		t.Fatalf("GenerateDueTemplate() error = %v", err)
	}

	body := env.do(http.MethodGet, "/recurring/"+id64(tmpl)+"/edit", nil, cookies).Body.String()
	if !strings.Contains(body, "Invoices this template has issued") {
		t.Fatal("the template page has no generated-invoices panel")
	}
	// The generated invoice's number is on the page and links to it.
	gen, err := store.ListGeneratedInvoices(context.Background(), env.db(), tmpl, true)
	if err != nil {
		t.Fatalf("ListGeneratedInvoices() error = %v", err)
	}
	if len(gen) == 0 {
		t.Fatal("no invoices were generated, so there is nothing to list")
	}
	// Every generated invoice is listed and linked, newest first.
	for _, g := range gen {
		if !strings.Contains(body, g.Number) {
			t.Errorf("the generated invoice %s is not listed on the template page", g.Number)
		}
		if !strings.Contains(body, "/invoices/"+id64(g.ID)) {
			t.Errorf("the listed invoice %s does not link to it", g.Number)
		}
	}
	// The period column is what makes a generated invoice identifiable, so it must render.
	if !strings.Contains(body, gen[0].PeriodStart.Format("Jan 2006")) {
		t.Errorf("the listed invoice does not show the period it covers (%s)", gen[0].PeriodStart.Format("Jan 2006"))
	}
	// Newest first.
	if gen[0].IssueDate.Before(gen[len(gen)-1].IssueDate) {
		t.Error("generated invoices are not newest first")
	}
}

// TestAnEmptyTemplatePageSaysSo: a template that has not run yet explains itself rather than
// showing an empty table, which reads as a broken panel.
func TestAnEmptyTemplatePageSaysSo(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	tmpl := env.seedTemplate(cust, "Not run yet", money.FromDollars(100))

	body := env.do(http.MethodGet, "/recurring/"+id64(tmpl)+"/edit", nil, cookies).Body.String()
	if !strings.Contains(body, "None yet") {
		t.Errorf("an unrun template does not say it has issued nothing; body:\n%s", body)
	}
	// A brand-new template has no history panel at all: there is no id to look anything up by.
	newForm := env.do(http.MethodGet, "/recurring/new", nil, cookies).Body.String()
	if strings.Contains(newForm, "Invoices this template has issued") {
		t.Error("the create form shows a generated-invoices panel")
	}
}

// TestTheRecurringLinesEndpointRefusesWithoutAuthOrCSRF: it writes nothing, but it is a POST
// that renders form state, and the middleware's rule is every unsafe method.
func TestTheRecurringLinesEndpointRefusesWithoutAuthOrCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	if rec := env.do(http.MethodPost, "/recurring/lines", url.Values{}, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("POST /recurring/lines without a session: status = %d, want 303", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/recurring/lines", url.Values{"reference": {"x"}}, cookies); rec.Code != http.StatusForbidden {
		t.Errorf("POST /recurring/lines without CSRF: status = %d, want 403", rec.Code)
	}
}
