package web

// M5 acceptance criteria (docs/requirements.md §9) as requests against the real handler chain.
//
// These exist for the same reason M4's do: the store tests prove the invariants,
// and these prove that the *screens* cannot be used to get around them — a forged
// total, an edit to an issued invoice, a missing CSRF token, a page that leaks
// another customer's invoice.

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// withGST is the Deps option that turns GST registration on for a test, so the
// registered arithmetic is exercised through the same handlers the unregistered
// mode uses (F5a.4: both modes tested).
func withGST(d *Deps) { d.Config.GSTRegistered = true }

// id64 formats an id for a URL, so the acceptance tests read as paths rather than
// as conversions.
func id64(n int64) string { return strconv.FormatInt(n, 10) }

// seedCustomer creates a customer and returns its id.
func (e *testEnv) seedCustomer(name string) int64 {
	e.t.Helper()
	id, err := store.CreateCustomer(context.Background(), e.store.DB(), store.CustomerInput{Name: name})
	if err != nil {
		e.t.Fatalf("CreateCustomer(%q) error = %v", name, err)
	}
	return id
}

// createDraftThroughTheForm posts the editor the way a browser would: one line,
// a customer, dates from the form.
func (e *testEnv) createDraftThroughTheForm(cookies []*http.Cookie, customerID int64, description, quantity, price string) *httptestResponse {
	e.t.Helper()
	return e.postC("/invoices", url.Values{
		"customer_id":      {id64(customerID)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"notes":            {"Thanks."},
		"line_description": {description},
		"line_quantity":    {quantity},
		"line_unit_price":  {price},
		"line_treatment":   {"gst"},
	}, cookies)
}

// TestInvoiceScreensRequireAuthAndCSRF is the M2 gate applied to the new screens:
// ten routes, all refused without a session and without a CSRF token.
func TestInvoiceScreensRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("creating a draft: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	draftID := lastPathID(t, rec.Header().Get("Location"))

	// Every route, authenticated and unauthenticated.
	get := []string{
		"/invoices",
		"/invoices/new",
		"/invoices/" + id64(draftID),
		"/invoices/" + id64(draftID) + "/edit",
	}
	post := []string{
		"/invoices",
		"/invoices/totals",
		"/invoices/" + id64(draftID),
		"/invoices/" + id64(draftID) + "/issue",
		"/invoices/" + id64(draftID) + "/void",
		"/invoices/" + id64(draftID) + "/delete",
	}

	for _, path := range get {
		anon := env.do(http.MethodGet, path, nil, nil)
		if anon.Code != http.StatusSeeOther {
			t.Errorf("GET %s unauthenticated = %d, want a redirect to /login", path, anon.Code)
			continue
		}
		if loc := anon.Header().Get("Location"); loc != "/login" && !strings.HasPrefix(loc, "/login?") {
			t.Errorf("GET %s unauthenticated → %q, want /login", path, loc)
		}
	}
	for _, path := range post {
		// Authenticated but CSRF-less: refused, and nothing changed.
		rec := env.do(http.MethodPost, path, url.Values{"void_reason": {"because"}}, cookies)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without a CSRF token = %d, want 403", path, rec.Code)
		}
		if rec := env.do(http.MethodPost, path, nil, nil); rec.Code != http.StatusSeeOther {
			t.Errorf("POST %s unauthenticated = %d, want a redirect to /login", path, rec.Code)
		}
	}
}

// lastPathID pulls the id out of a "/invoices/7?msg=created" Location.
func lastPathID(t *testing.T, loc string) int64 {
	t.Helper()
	rest := strings.TrimPrefix(loc, "/invoices/")
	if i := strings.IndexAny(rest, "?"); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" {
		t.Fatalf("Location %q is not an invoice url", loc)
	}
	var id int64
	for _, r := range rest {
		if r < '0' || r > '9' {
			t.Fatalf("Location %q is not an invoice url", loc)
		}
		id = id*10 + int64(r-'0')
	}
	return id
}

// TestClientSubmittedTotalsAreIgnored is PLAN M5's forged-total criterion. The
// form has no total field, and a request that invents one changes nothing.
func TestClientSubmittedTotalsAreIgnored(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	form := url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Welding"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"110.00"},
		"line_treatment":   {"gst"},
		"csrf_token":       {env.csrfToken(cookies)},
		// Everything a careless implementation would trust:
		"total":      {"0.01"},
		"gst":        {"0.00"},
		"subtotal":   {"0.01"},
		"amount":     {"0.01"},
		"line_total": {"0.01"},
	}
	rec := env.do(http.MethodPost, "/invoices", form, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}

	inv, err := store.GetInvoice(context.Background(), env.store.DB(), lastPathID(t, rec.Header().Get("Location")), true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.Totals.Total.Format() != "$110.00" {
		t.Fatalf("total = %s, want $110.00: a posted total was trusted", inv.Totals.Total.Format())
	}
	if inv.Totals.GST.Format() != "$10.00" {
		t.Errorf("gst = %s, want $10.00", inv.Totals.GST.Format())
	}
}

// TestEditingAnIssuedInvoiceIsRefusedAtEveryRoute is F4.7 at the screens.
func TestEditingAnIssuedInvoiceIsRefusedAtEveryRoute(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))

	if rec := env.postC("/invoices/"+id64(draftID)+"/issue", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("issue: status = %d (%s)", rec.Code, rec.Body.String())
	}
	issued, err := store.GetInvoice(context.Background(), env.store.DB(), draftID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if issued.Number == "" {
		t.Fatal("issuing did not allocate a number")
	}

	// The edit form is a redirect to the detail page, not a form.
	rec = env.do(http.MethodGet, "/invoices/"+id64(draftID)+"/edit", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("GET the editor for an issued invoice = %d, want a redirect", rec.Code)
	}

	// A direct POST to the editor is refused, and the invoice is unchanged.
	form := url.Values{
		"csrf_token":       {env.csrfToken(cookies)},
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Worth more now"},
		"line_quantity":    {"9"},
		"line_unit_price":  {"9999.00"},
		"line_treatment":   {"gst"},
	}
	rec = env.do(http.MethodPost, "/invoices/"+id64(draftID), form, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("POST to an issued invoice = %d, want a redirect explaining why", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=not-draft") {
		t.Errorf("Location = %q, want the not-draft explanation", loc)
	}

	// Deleting it is refused too.
	rec = env.postC("/invoices/"+id64(draftID)+"/delete", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("deleting an issued invoice = %d, want a refusal", rec.Code)
	}

	after, err := store.GetInvoice(context.Background(), env.store.DB(), draftID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if after.Totals != issued.Totals || after.Number != issued.Number {
		t.Fatalf("the issued invoice changed: %+v → %+v", issued.Totals, after.Totals)
	}
}

// TestIssueConfirmationShowsTheNumberThatWillBeAllocated is PLAN M5's requirement
// that the confirmation show the number, not just promise one.
func TestIssueConfirmationShowsTheNumberThatWillBeAllocated(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))

	page := env.do(http.MethodGet, "/invoices/"+id64(draftID), nil, cookies)
	body := page.Body.String()
	if !strings.Contains(body, "INV-2026-0001") {
		t.Fatalf("the issue confirmation does not show the number that will be allocated:\n%s", body)
	}
	// Showing it must not consume it.
	if counts := invoiceCounter(t, env); counts != 1 {
		t.Fatalf("merely viewing the confirmation moved the counter to %d", counts)
	}

	rec = env.postC("/invoices/"+id64(draftID)+"/issue", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("issue: status = %d", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "number=INV-2026-0001") {
		t.Errorf("Location = %q, want the allocated number reported back", loc)
	}
	if counts := invoiceCounter(t, env); counts != 2 {
		t.Errorf("counter = %d after issuing, want 2", counts)
	}
}

// invoiceCounter reads the next sequence value.
func invoiceCounter(t *testing.T, env *testEnv) int64 {
	t.Helper()
	next, err := store.NextInvoiceSequence(context.Background(), env.store.DB())
	if err != nil {
		t.Fatalf("NextInvoiceSequence() error = %v", err)
	}
	return next
}

// TestIssueWithNoLinesIsRefusedInline covers PLAN M5's "refused inline".
func TestIssueWithNoLinesIsRefusedInline(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))
	// Empty the draft the way the editor would: a form with a blank row only.
	rec = env.postC("/invoices/"+id64(draftID), url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {""},
		"line_quantity":    {""},
		"line_unit_price":  {""},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("saving an empty draft: status = %d (%s)", rec.Code, rec.Body.String())
	}

	rec = env.postC("/invoices/"+id64(draftID)+"/issue", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("issue: status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=no-lines") {
		t.Errorf("Location = %q, want the no-lines refusal", loc)
	}

	page := env.do(http.MethodGet, rec.Header().Get("Location"), nil, cookies)
	if !strings.Contains(page.Body.String(), "needs at least one line") {
		t.Error("the no-lines refusal is not explained on the page")
	}
	// Nothing was allocated by the refused attempt.
	if counts := invoiceCounter(t, env); counts != 1 {
		t.Errorf("counter = %d, want 1: a refused issue must not burn a number", counts)
	}
}

// TestMissingCustomerIsRefusedInline covers the other half of "refused inline".
func TestMissingCustomerIsRefusedInline(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {""},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Welding"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"110.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Choose a customer") {
		t.Error("the missing-customer refusal is not shown")
	}
	if !strings.Contains(body, "110.00") {
		t.Error("the submitted line was lost from the form (Q5)")
	}
}

// TestVoidThroughTheFormKeepsTheNumber is PLAN M5's void criterion at the screen.
func TestVoidThroughTheFormKeepsTheNumber(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))
	if rec := env.postC("/invoices/"+id64(draftID)+"/issue", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("issue: status = %d", rec.Code)
	}

	// A void with no reason is refused, and the invoice is not voided.
	rec = env.postC("/invoices/"+id64(draftID)+"/void", url.Values{"void_reason": {"  "}}, cookies)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=noreason") {
		t.Errorf("Location = %q, want the missing-reason refusal", loc)
	}
	inv, err := store.GetInvoice(context.Background(), env.store.DB(), draftID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.IsVoid() {
		t.Fatal("a refused void still voided the invoice")
	}

	rec = env.postC("/invoices/"+id64(draftID)+"/void", url.Values{"void_reason": {"Wrong customer"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("void: status = %d (%s)", rec.Code, rec.Body.String())
	}
	page := env.do(http.MethodGet, "/invoices/"+id64(draftID), nil, cookies)
	body := page.Body.String()
	if !strings.Contains(body, "INV-2026-0001") {
		t.Error("the voided invoice lost its number on the page")
	}
	if !strings.Contains(body, "Wrong customer") {
		t.Error("the void reason is not shown")
	}
}

// TestTheListFiltersAndRendersTotals is the list criterion: FY and status
// filters work through the query string, and a total on the list is the same
// number as on the detail page.
func TestTheListFiltersAndRendersTotals(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	for _, date := range []struct{ issue, due string }{
		{"2026-06-30", "2026-07-14"}, // FY2025-26
		{"2026-07-01", "2026-07-15"}, // FY2026-27
	} {
		rec := env.postC("/invoices", url.Values{
			"customer_id":      {id64(cust)},
			"issue_date":       {date.issue},
			"due_date":         {date.due},
			"line_description": {"Welding"},
			"line_quantity":    {"1"},
			"line_unit_price":  {"110.00"},
			"line_treatment":   {"gst"},
		}, cookies)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("create draft: status = %d (%s)", rec.Code, rec.Body.String())
		}
		env.postC("/invoices/"+id64(lastPathID(t, rec.Header().Get("Location")))+"/issue", nil, cookies)
	}

	fy := env.do(http.MethodGet, "/invoices?fy=2025-26", nil, cookies)
	if got := strings.Count(fy.Body.String(), "INV-2026-"); got != 1 {
		t.Errorf("FY2025-26 listed %d invoices, want 1:\n%s", got, fy.Body.String())
	}
	all := env.do(http.MethodGet, "/invoices", nil, cookies)
	if got := strings.Count(all.Body.String(), "INV-2026-"); got != 2 {
		t.Errorf("the unfiltered list shows %d invoices, want 2", got)
	}
	// The total on the list is the derived one, formatted the same way.
	if !strings.Contains(all.Body.String(), "$110.00") {
		t.Error("the list does not show the invoice total")
	}
	// An unknown status is a cleared filter, not a 500 and not an empty page.
	bad := env.do(http.MethodGet, "/invoices?status=nonsense", nil, cookies)
	if bad.Code != http.StatusOK {
		t.Errorf("an unknown status filter = %d, want 200", bad.Code)
	}
}

// TestDraftEditorRecomputesTotalsWithoutSaving is the live-total path: the partial
// carries the server's arithmetic and writes nothing.
func TestDraftEditorRecomputesTotalsWithoutSaving(t *testing.T) {
	env := newEnv(t, withGST)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices/totals", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Hours"},
		"line_quantity":    {"1.5"},
		"line_unit_price":  {"100.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"$150.00", "$136.36", "$13.64"} {
		if !strings.Contains(body, want) {
			t.Errorf("the recalculation is missing %s:\n%s", want, body)
		}
	}
	// It is a fragment, not a page: no layout, no <html>.
	if strings.Contains(body, "<html") {
		t.Error("the recalculation returned a whole page instead of a fragment")
	}
	// And it saved nothing.
	var n int
	if err := env.store.DB().QueryRow(`SELECT count(*) FROM invoices`).Scan(&n); err != nil {
		t.Fatalf("count invoices: %v", err)
	}
	if n != 0 {
		t.Errorf("the recalculation wrote %d invoice(s)", n)
	}
}

// TestAddALineAddsARowWithoutSaving covers the one interactive control in the
// editor, and that it is a real submit (Q1).
func TestAddALineAddsARowWithoutSaving(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.postC("/invoices/totals", url.Values{
		"add_line":         {"1"},
		"line_description": {"First"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"10.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if got := strings.Count(body, `name="line_description"`); got != 2 {
		t.Fatalf("the table has %d description inputs, want 2 (the old row and a new one)", got)
	}
	// The button is a submit, so it works without HTMX.
	if !strings.Contains(body, `formaction="/invoices/totals"`) {
		t.Error("the add-a-line control is not a real submit")
	}
}

// TestTheDocumentPreviewMatchesTheArithmetic is F4.10/F5a.3 at the page: the GST
// line, the heading and the payment details must all say the same thing the
// arithmetic does, in both registration modes.
func TestTheDocumentPreviewMatchesTheArithmetic(t *testing.T) {
	for _, tc := range []struct {
		name          string
		opts          []func(*Deps)
		wantHeading   string
		wantGSTLine   string
		wantBankParts bool
	}{
		{"unregistered", nil, "Invoice", "GST not collected", true},
		{"registered", []func(*Deps){withGST}, "Tax invoice", "GST (10%)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t, tc.opts...)
			env.createAccount()
			cookies := env.login()
			cust := env.seedCustomer("Acme Welding")

			rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
			id := lastPathID(t, rec.Header().Get("Location"))
			env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)

			body := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()
			if !strings.Contains(body, tc.wantHeading) {
				t.Errorf("the page never says %q", tc.wantHeading)
			}
			if !strings.Contains(body, tc.wantGSTLine) {
				t.Errorf("the page never says %q", tc.wantGSTLine)
			}
			if strings.Contains(body, "Tax invoice") && tc.wantHeading == "Invoice" {
				t.Error("an unregistered business's page claims to be a tax invoice")
			}
		})
	}
}

// TestADraftShowsNoNumberAndNoPaymentDetails: a draft has no document, so printing
// the bank details on it invites a payment against a page nobody was sent.
func TestADraftShowsNoNumberAndNoPaymentDetails(t *testing.T) {
	env := newEnv(t, func(d *Deps) {
		d.Config.Business = BusinessIdentity{
			Name: "Acme Welding", ABN: "12 345 678 901",
			BSB: "000-000", AccountNo: "000000", AccountName: "Acme Welding",
		}
	})
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	id := lastPathID(t, rec.Header().Get("Location"))
	body := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()

	if strings.Contains(body, "000000") {
		t.Error("a draft page prints the bank account number")
	}
	// The only number on the page is the preview of what issuing would allocate;
	// no stored number exists yet, and the heading says so.
	if !strings.Contains(body, "Draft invoice") {
		t.Error("the draft page does not say it is a draft")
	}
	if !strings.Contains(body, "Issuing it will allocate") {
		t.Error("the draft page does not preview the number it would get")
	}

	// Once issued, the payment details are there, because that is the document.
	env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)
	body = env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()
	if !strings.Contains(body, "000000") {
		t.Error("an issued invoice does not print the payment details (F9.4)")
	}
	if !strings.Contains(body, "INV-2026-0001") {
		t.Error("an issued invoice does not print its number")
	}
}

// TestDraftCustomerPickerOmitsArchived is F2.4 reaching M5: an archived customer
// is not offered for a new invoice, but their existing invoices still render.
func TestDraftCustomerPickerOmitsArchived(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedCustomer("Acme Welding")
	archived := env.seedCustomer("Old Customer Ltd")

	rec := env.createDraftThroughTheForm(cookies, archived, "Historical job", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))
	env.postC("/invoices/"+id64(draftID)+"/issue", nil, cookies)
	if err := store.ArchiveCustomer(context.Background(), env.store.DB(), archived); err != nil {
		t.Fatalf("ArchiveCustomer() error = %v", err)
	}

	page := env.do(http.MethodGet, "/invoices/new", nil, cookies)
	body := page.Body.String()
	if strings.Contains(body, "Old Customer Ltd") {
		t.Error("an archived customer is offered in the picker")
	}
	if !strings.Contains(body, "Acme Welding") {
		t.Error("an active customer is missing from the picker")
	}

	// The historical invoice still renders, with its customer's name on it.
	detail := env.do(http.MethodGet, "/invoices/"+id64(draftID), nil, cookies)
	if detail.Code != http.StatusOK {
		t.Fatalf("the archived customer's invoice = %d, want 200", detail.Code)
	}
	if !strings.Contains(detail.Body.String(), "Old Customer Ltd") {
		t.Error("the archived customer's invoice lost its customer")
	}
}

// TestInvoicePagesAreEscaped is the M4 XSS lesson applied here: a customer name and
// a line description are user data and must not become markup.
func TestInvoicePagesAreEscaped(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer(`<script>alert("customer")</script>`)

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {`<script>alert("line")</script>`},
		"line_quantity":    {"1"},
		"line_unit_price":  {"110.00"},
		"line_treatment":   {"gst"},
		"notes":            {`<img src=x onerror="alert(1)">`},
	}, cookies)
	draftID := lastPathID(t, rec.Header().Get("Location"))

	for _, path := range []string{"/invoices", "/invoices/" + id64(draftID)} {
		body := env.do(http.MethodGet, path, nil, cookies).Body.String()
		if strings.Contains(body, "<script>alert") || strings.Contains(body, "<img src=x") {
			t.Errorf("%s rendered raw user markup", path)
		}
		if !strings.Contains(body, "&lt;script&gt;") && path != "/invoices" {
			t.Logf("%s did not contain the escaped form either; checking text only", path)
		}
	}
}

// TestNonDraftCannotBeForgedByPostingToTheEditor: a draft id is the only thing the
// editor trusts, so a posted "issued=1" must not do anything.
func TestIssuedAndVoidFlagsCannotBeForged(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Welding"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"110.00"},
		"line_treatment":   {"gst"},
		// Fields a careless handler might read:
		"issued_at":   {"2026-11-27T00:00:00Z"},
		"voided_at":   {"2026-11-27T00:00:00Z"},
		"number":      {"INV-2026-0999"},
		"id":          {"4242"},
		"status":      {"paid"},
		"amount_paid": {"11000"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}

	var (
		number   *string
		issuedAt *string
		paid     int64
	)
	id := lastPathID(t, rec.Header().Get("Location"))
	if err := env.store.DB().QueryRow(`SELECT number, issued_at FROM invoices WHERE id = ?`, id).Scan(&number, &issuedAt); err != nil {
		t.Fatalf("read invoice row: %v", err)
	}
	if err := env.store.DB().QueryRow(`SELECT coalesce(sum(amount_cents),0) FROM payments WHERE invoice_id = ?`, id).Scan(&paid); err != nil {
		t.Fatalf("read payments: %v", err)
	}
	if number != nil || issuedAt != nil {
		t.Error("a posted issued_at or number was stored")
	}
	if paid != 0 {
		t.Error("a posted amount_paid created a payment")
	}
	if id == 4242 {
		t.Error("a posted id was honoured")
	}
}

// TestInvoiceDetail404sForAMissingInvoice: an unknown id is a 404, not a blank
// page and not a 500.
func TestInvoiceDetail404sForAMissingInvoice(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	for _, path := range []string{"/invoices/9999", "/invoices/9999/edit"} {
		if rec := env.do(http.MethodGet, path, nil, cookies); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
	for _, path := range []string{"/invoices/9999", "/invoices/9999/issue", "/invoices/9999/void", "/invoices/9999/delete"} {
		form := url.Values{"csrf_token": {env.csrfToken(cookies)}, "void_reason": {"x"}}
		if rec := env.do(http.MethodPost, path, form, cookies); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}
	// A non-numeric id is a 400 from pathID, before any store call.
	if rec := env.do(http.MethodGet, "/invoices/abc", nil, cookies); rec.Code != http.StatusBadRequest {
		t.Errorf("GET /invoices/abc = %d, want 400", rec.Code)
	}
}

// TestInvoicesAppearOnTheCustomerPage is the M4 panel being filled.
func TestInvoicesAppearOnTheCustomerPage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))
	env.postC("/invoices/"+id64(draftID)+"/issue", nil, cookies)

	page := env.do(http.MethodGet, "/customers/"+id64(cust), nil, cookies)
	body := page.Body.String()
	if !strings.Contains(body, "INV-2026-0001") {
		t.Error("the customer page does not list their invoice")
	}
	if !strings.Contains(body, "$110.00") {
		t.Error("the customer page does not show the invoice total")
	}
}

// TestInvoiceListSearchIsParameterised: the search box is a form value and must
// not become SQL (nor a wildcard match for everything).
func TestInvoiceListSearchIsParameterised(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedCustomer("Acme Welding")

	for _, q := range []string{"%", "_", "' OR 1=1 --", `"`} {
		rec := env.do(http.MethodGet, "/invoices?q="+url.QueryEscape(q), nil, cookies)
		if rec.Code != http.StatusOK {
			t.Errorf("search %q = %d, want 200", q, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "SQL") || strings.Contains(rec.Body.String(), "syntax error") {
			t.Errorf("search %q leaked a SQL error", q)
		}
	}
}

// TestDraftDeleteRemovesTheDraftAndKeepsTheCounter: deleting an abandoned draft
// must not leave a gap, because no number was ever allocated for it.
func TestDraftDeleteRemovesTheDraftAndKeepsTheCounter(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))
	if rec := env.postC("/invoices/"+id64(draftID)+"/delete", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := env.do(http.MethodGet, "/invoices/"+id64(draftID), nil, cookies); rec.Code != http.StatusNotFound {
		t.Errorf("the deleted draft still renders (%d)", rec.Code)
	}
	if counts := invoiceCounter(t, env); counts != 1 {
		t.Errorf("counter = %d after deleting a draft, want 1", counts)
	}

	// And the same number is still available for the next real invoice.
	rec = env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	next := lastPathID(t, rec.Header().Get("Location"))
	rec = env.postC("/invoices/"+id64(next)+"/issue", nil, cookies)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "number=INV-2026-0001") {
		t.Errorf("Location = %q, want INV-2026-0001: a draft never held a number", loc)
	}
}

// TestStaleDraftAfterAFailedValidationKeepsTheValues is Q5 at the invoice editor:
// an unparseable quantity returns the same form with the description intact.
func TestStaleDraftAfterAFailedValidationKeepsTheValues(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Welding the gate"},
		"line_quantity":    {"not-a-number"},
		"line_unit_price":  {"110.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Welding the gate") {
		t.Error("the description was lost from the returned form")
	}
	if !strings.Contains(body, "not-a-number") {
		t.Error("the bad quantity was lost from the returned form")
	}
	if !strings.Contains(body, "That is not a quantity") {
		t.Error("the parse error is not explained")
	}
	var n int
	if err := env.store.DB().QueryRow(`SELECT count(*) FROM invoices`).Scan(&n); err != nil {
		t.Fatalf("count invoices: %v", err)
	}
	if n != 0 {
		t.Errorf("an invalid draft wrote %d invoice(s)", n)
	}
}

// TestIssueRefusesAVoidedInvoice: a voided invoice cannot be issued again, and its
// number is not handed out twice.
func TestIssueRefusesAVoidedInvoice(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	id := lastPathID(t, rec.Header().Get("Location"))
	env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)
	env.postC("/invoices/"+id64(id)+"/void", url.Values{"void_reason": {"Wrong amount"}}, cookies)

	rec = env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=not-draft") {
		t.Errorf("Location = %q, want the not-draft refusal for a voided invoice", loc)
	}
	inv, err := store.GetInvoice(context.Background(), env.store.DB(), id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.Number != "INV-2026-0001" {
		t.Errorf("number = %q, want the original INV-2026-0001", inv.Number)
	}
	if counts := invoiceCounter(t, env); counts != 2 {
		t.Errorf("counter = %d, want 2: a refused re-issue must not allocate", counts)
	}
}

// TestInvoiceStoreRefusalIsNotASilentNoOp guards the failure mode that would make
// every test above pass vacuously: a store function that refuses by doing nothing.
func TestInvoiceStoreRefusalIsNotASilentNoOp(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	id := lastPathID(t, rec.Header().Get("Location"))
	env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)

	// An issue of an already-issued invoice must error, not silently succeed.
	_, err := store.Issue(context.Background(), env.store.DB(), env.allocator, id)
	if !errors.Is(err, store.ErrInvoiceNotDraft) {
		t.Fatalf("store.Issue(issued) = %v, want ErrInvoiceNotDraft", err)
	}
}

// TestAnUnparseablePriceIsRefusedNotStoredAsZero is the M5 review's F1, and it is the
// worst defect the milestone had: money.Parse refuses "1,50", the editor recorded the
// error and then appended the zero value, so a $150.00 quote became a legal $0.00 line,
// saved without a message, and could be issued as a numbered $0.00 invoice.
//
// The test is per-price rather than one case, because the original bug was invisible
// for exactly one of them (a negative price) and that is what made it look covered.
func TestAnUnparseablePriceIsRefusedNotStoredAsZero(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	// Each case names the message it must produce: "-110.00" parses fine and is
	// refused by the store for being negative, while "$-5.00" does not parse at all.
	for _, tc := range []struct{ price, want string }{
		{"1,50", "That is not an amount"},
		{"abc", "That is not an amount"},
		{"", "That is not an amount"},
		{"11O.00", "That is not an amount"},
		{"110.0.0", "That is not an amount"},
		{"1 100.00", "That is not an amount"},
		{"$-5.00", "That is not an amount"},
		{"-110.00", "cannot be negative"},
	} {
		price, want := tc.price, tc.want
		t.Run(price, func(t *testing.T) {
			rec := env.postC("/invoices", url.Values{
				"customer_id":      {id64(cust)},
				"issue_date":       {"2026-11-27"},
				"due_date":         {"2026-12-11"},
				"line_description": {"Welding"},
				"line_quantity":    {"1"},
				"line_unit_price":  {price},
				"line_treatment":   {"gst"},
			}, cookies)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("price %q: status = %d, want 422 (it was stored as $0.00 before the fix)", price, rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, want) {
				t.Errorf("the reason is not explained next to the field (want %q)", want)
			}
			// Q5: the value the owner typed comes back, not a blank.
			if price != "" && !strings.Contains(body, html.EscapeString(price)) && !strings.Contains(body, price) {
				t.Errorf("the submitted price %q was lost from the returned form", price)
			}
		})
	}

	var n int
	if err := env.store.DB().QueryRow(`SELECT count(*) FROM invoices`).Scan(&n); err != nil {
		t.Fatalf("count invoices: %v", err)
	}
	if n != 0 {
		t.Fatalf("%d invoice(s) were written by refused posts", n)
	}
}

// TestAPriceWithABadDigitIsNotSilentlyFree is the end-to-end form of F1: the invoice
// must never exist, because once issued it is immutable and the only correction is a
// void, which leaves a gap the owner has to explain.
func TestAPriceWithABadDigitIsNotSilentlyFree(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_description": {"Welding"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"1,50"}, // meant 150.00
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	// Nothing to issue, and the counter is untouched, so no number was burned.
	var n int
	if err := env.store.DB().QueryRow(`SELECT count(*) FROM invoices`).Scan(&n); err != nil {
		t.Fatalf("count invoices: %v", err)
	}
	if n != 0 {
		t.Fatalf("an invoice was created from a mis-typed price (%d rows)", n)
	}
	if next := invoiceCounter(t, env); next != 1 {
		t.Errorf("counter = %d, want 1: no number was allocated", next)
	}
}

// TestALineOverTheCapIsRefusedAtTheBoundary is the M5 review's F3. The cap lived only
// in ComputeTotals (the read path), so a single fat-fingered price was accepted,
// numbered, made permanent, and then made /invoices, /customers/{id} and every status
// filter return 500 with no way in the app to correct or delete it.
func TestALineOverTheCapIsRefusedAtTheBoundary(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	for _, tc := range []struct {
		name        string
		qty, price  string
		wantRefusal bool
	}{
		{"exactly the cap", "1", "10000000000.00", false},
		{"one cent over", "1", "10000000000.01", true},
		{"small price, huge quantity", "999999", "999999.00", true},
		{"eleven digits", "1", "100000000000", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.postC("/invoices", url.Values{
				"customer_id":      {id64(cust)},
				"issue_date":       {"2026-11-27"},
				"due_date":         {"2026-12-11"},
				"line_description": {"Absurd"},
				"line_quantity":    {tc.qty},
				"line_unit_price":  {tc.price},
				"line_treatment":   {"gst"},
			}, cookies)
			if tc.wantRefusal {
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422 for a line over the cap", rec.Code)
				}
				if !strings.Contains(rec.Body.String(), "limit for one line") {
					t.Error("the refusal does not name the limit")
				}
				return
			}
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303: exactly the cap is legal", rec.Code)
			}
		})
	}

	// The point of the fix: the list still works, because no unreadable row exists.
	if rec := env.do(http.MethodGet, "/invoices", nil, cookies); rec.Code != http.StatusOK {
		t.Fatalf("/invoices = %d, want 200", rec.Code)
	}
	if rec := env.do(http.MethodGet, "/customers/"+id64(cust), nil, cookies); rec.Code != http.StatusOK {
		t.Fatalf("/customers = %d, want 200", rec.Code)
	}
}

// TestVoidIsReachableFromThePage is the M5 review's F4: the void form rendered a
// button with no reason field, so the only Void in the app always failed with "give a
// reason" and offered nowhere to type one. Cancelling an invoice needed curl.
func TestVoidIsReachableFromThePage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	id := lastPathID(t, rec.Header().Get("Location"))
	env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)

	body := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()
	if !strings.Contains(body, `name="void_reason"`) {
		t.Fatal("the void form has no reason field, so voiding cannot succeed")
	}
	if !strings.Contains(body, `data-confirm="Void this invoice`) {
		t.Error("the void button does not ask before cancelling")
	}

	// And the round trip through the real form voids it.
	rec = env.postC("/invoices/"+id64(id)+"/void", url.Values{"void_reason": {"Wrong customer"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("void: status = %d", rec.Code)
	}
	inv, err := store.GetInvoice(context.Background(), env.store.DB(), id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if !inv.IsVoid() || inv.VoidReason != "Wrong customer" {
		t.Fatalf("invoice is not voided with its reason: void=%v reason=%q", inv.IsVoid(), inv.VoidReason)
	}
	// The void form is gone once it is void.
	body = env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()
	if strings.Contains(body, `name="void_reason"`) {
		t.Error("a voided invoice still offers the void form")
	}
}

// TestABlankVoidReasonKeepsWhatWasTyped is Q5 on the void form, which the review found
// was unreachable; a form that comes back blank would be almost as bad.
func TestABlankVoidReasonKeepsWhatWasTyped(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	id := lastPathID(t, rec.Header().Get("Location"))
	env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)

	rec = env.postC("/invoices/"+id64(id)+"/void", url.Values{"void_reason": {"   "}}, cookies)
	if !strings.Contains(rec.Header().Get("Location"), "err=noreason") {
		t.Fatalf("Location = %q, want the missing-reason flag", rec.Header().Get("Location"))
	}
	body := env.do(http.MethodGet, rec.Header().Get("Location"), nil, cookies).Body.String()
	if !strings.Contains(body, "Give a reason") {
		t.Error("the refusal is not explained")
	}
	if !strings.Contains(body, `aria-invalid="true"`) {
		t.Error("the field is not marked invalid")
	}
}
