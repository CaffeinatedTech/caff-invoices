package web

// M8 acceptance criteria (docs/requirements.md §9) as requests against the real handler chain.
//
// The store tests prove the invariants; these prove the *screens* cannot be used to
// get around them: a payment posted to a voided invoice, a budget for the derived
// status arriving without a status write, a delete without CSRF, an overpayment
// presented as an error, or a page that claims "paid" when a payment was refused.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// issueThroughTheForm creates a draft and issues it, returning the invoice id. It
// goes through the real routes so the issued-at and number state is whatever
// production would produce.
func (e *testEnv) issueThroughTheForm(cookies []*http.Cookie, customerID int64, description, quantity, price string) int64 {
	e.t.Helper()
	rec := e.createDraftThroughTheForm(cookies, customerID, description, quantity, price)
	id := lastPathID(e.t, rec.Header().Get("Location"))
	rec = e.postC("/invoices/"+id64(id)+"/issue", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("issue: status = %d (%s)", rec.Code, rec.Body.String())
	}
	return id
}

// invoicePage GETs an invoice and returns the body, failing on a non-200.
func (e *testEnv) invoicePage(cookies []*http.Cookie, id int64) string {
	e.t.Helper()
	rec := e.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET /invoices/%d: status = %d (%s)", id, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// storeInvoice reads the invoice the way a handler would, for assertions on the
// derived figures rather than on rendered text.
func (e *testEnv) storeInvoice(id int64) store.Invoice {
	e.t.Helper()
	inv, err := store.GetInvoice(context.Background(), e.store.DB(), id, e.cfg.GSTRegistered)
	if err != nil {
		e.t.Fatalf("GetInvoice(%d) error = %v", id, err)
	}
	return inv
}

// TestPaymentScreensRequireAuthAndCSRF is the M2 gate applied to the new routes.
func TestPaymentScreensRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "110.00")

	// CSRF-less POSTs are refused on every mutating payment route.
	for _, path := range []string{
		"/invoices/" + id64(id) + "/payments",
		"/payments/1/delete",
	} {
		rec := env.do(http.MethodPost, path, url.Values{"amount": {"10.00"}}, cookies)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without a CSRF token: status = %d, want 403", path, rec.Code)
		}
	}

	// And without a session, everything redirects to /login.
	for _, probe := range []struct {
		method, path string
	}{
		{http.MethodGet, "/payments"},
		{http.MethodPost, "/invoices/" + id64(id) + "/payments"},
		{http.MethodPost, "/payments/1/delete"},
	} {
		rec := env.do(probe.method, probe.path, nil, nil)
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/login") {
			t.Errorf("%s %s unauthenticated: status = %d, location = %q", probe.method, probe.path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// TestRecordingPaymentsThroughTheFormMovesTheStatus is the headline criterion at
// the screen: two partials that sum to the total read `paid`, and nothing writes a
// status.
func TestRecordingPaymentsThroughTheFormMovesTheStatus(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "110.00")

	// The invoice page offers the form and says what is outstanding.
	body := env.invoicePage(cookies, id)
	if !strings.Contains(body, "Record a payment") {
		t.Fatal("the invoice page does not offer a payment form on an issued invoice")
	}

	for _, amount := range []string{"60.00", "50.00"} {
		rec := env.postC("/invoices/"+id64(id)+"/payments", url.Values{
			"amount":  {amount},
			"paid_on": {"2026-12-01"},
			"method":  {"bank-transfer"},
		}, cookies)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("recording %s: status = %d (%s)", amount, rec.Code, rec.Body.String())
		}
	}

	if got := env.storeInvoice(id); got.Status != invoice.StatusPaid {
		t.Errorf("after two partials summing to the total Status = %q, want paid", got.Status)
	}
	body = env.invoicePage(cookies, id)
	if !strings.Contains(body, "Paid in full") {
		t.Error("the invoice page does not say the invoice is paid in full")
	}
	if !strings.Contains(body, "matched") && !strings.Contains(body, "Delete") {
		t.Error("the payments panel does not list the recorded payments")
	}

	// The payments screen total is the sum of what is shown, so a wrong total is a
	// number nobody can reconcile. The review's M20 mutation (sum the wrong field /
	// drop PaymentTotal) survived, which is why this is pinned here.
	rec := env.do(http.MethodGet, "/payments", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /payments: status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "$110.00") {
		t.Errorf("the payments list total is not $110.00:\n%s", rec.Body.String())
	}

	// Recording a payment writes an audit row (the review's M15 mutation survived).
	var audits int
	if err := env.store.DB().QueryRow(
		`SELECT count(*) FROM audit_log WHERE entity = 'invoice' AND entity_id = ? AND action = 'payment-recorded'`,
		id).Scan(&audits); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if audits != 2 {
		t.Errorf("payment-recorded audit rows = %d, want 2 (one per payment)", audits)
	}
}

// TestOverpaymentIsShownAsAFlagNotAnError is F5.3 at the screen.
func TestOverpaymentIsShownAsAFlagNotAnError(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "100.00")

	rec := env.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":  {"150.00"},
		"paid_on": {"2026-12-01"},
		"method":  {"cash"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("overpaying: status = %d (%s)", rec.Code, rec.Body.String())
	}

	inv := env.storeInvoice(id)
	if !inv.Overpaid {
		t.Error("the overpayment is not flagged on the stored invoice")
	}
	if inv.Totals.Total != money.FromDollars(100) {
		t.Errorf("the invoice total moved to %s on an overpayment", inv.Totals.Total.Format())
	}
	body := env.invoicePage(cookies, id)
	if !strings.Contains(body, "More has been received") {
		t.Error("the page does not explain that the extra is flagged, not absorbed")
	}
	if strings.Contains(body, "role=\"alert\">That is not") {
		t.Error("the overpayment was presented as an error")
	}
}

// TestPaymentOnAVoidedInvoiceIsRefusedAtTheScreen: the voided invoice shows no form
// and, if one is posted anyway, the store's refusal is a sentence.
func TestPaymentOnAVoidedInvoiceIsRefusedAtTheScreen(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "100.00")

	rec := env.postC("/invoices/"+id64(id)+"/void", url.Values{"void_reason": {"wrong customer"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("void: status = %d (%s)", rec.Code, rec.Body.String())
	}

	body := env.invoicePage(cookies, id)
	if strings.Contains(body, "Record a payment") {
		t.Error("a voided invoice offers a payment form; it is not payable")
	}
	if !strings.Contains(body, "not payable") {
		t.Error("the voided invoice does not say why it cannot take a payment")
	}

	// A forged POST is refused by the store and reported, not silently accepted.
	rec = env.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":  {"100.00"},
		"paid_on": {"2026-12-01"},
		"method":  {"cash"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("forged payment: status = %d, want a 303 back to the invoice", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=pay-void") {
		t.Errorf("forged payment Location = %q, want err=pay-void", loc)
	}
	if got := env.storeInvoice(id).AmountPaid; !got.IsZero() {
		t.Errorf("a refused payment still counted: AmountPaid = %s", got.Format())
	}
}

// TestPaymentOnADraftIsRefusedAtTheScreen: no form on a draft, and a forged POST is
// refused with the reason.
func TestPaymentOnADraftIsRefusedAtTheScreen(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	rec := env.createDraftThroughTheForm(cookies, cust, "Job", "1", "100.00")
	id := lastPathID(t, rec.Header().Get("Location"))

	body := env.invoicePage(cookies, id)
	if strings.Contains(body, "Record a payment") {
		t.Error("a draft offers a payment form; it has no number and was sent to nobody")
	}

	rec = env.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":  {"100.00"},
		"paid_on": {"2026-12-01"},
		"method":  {"cash"},
	}, cookies)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=pay-draft") {
		t.Errorf("forged draft payment Location = %q, want err=pay-draft", loc)
	}
}

// TestValidationKeepsThePaymentFormValues is the Q5 rule at the panel: a bad amount
// comes back in the same form with the typed value kept and a message on the field.
func TestValidationKeepsThePaymentFormValues(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "100.00")

	rec := env.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":    {"1,50"}, // a real typo the money parser refuses
		"paid_on":   {"2026-12-01"},
		"method":    {"cash"},
		"reference": {"REF-9"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a bad amount: status = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "That is not an amount") {
		t.Error("the amount error is not shown next to the field")
	}
	if !strings.Contains(body, `value="1,50"`) {
		t.Error("the typed amount was not preserved in the re-rendered form")
	}
	if !strings.Contains(body, `value="REF-9"`) {
		t.Error("the typed reference was not preserved")
	}
	if got := env.storeInvoice(id).AmountPaid; !got.IsZero() {
		t.Errorf("a refused payment was recorded: AmountPaid = %s", got.Format())
	}
}

// TestDeletingAPaymentRestoresTheStatus is F5.5 at the screen.
func TestDeletingAPaymentRestoresTheStatus(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "100.00")

	rec := env.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":  {"100.00"},
		"paid_on": {"2026-12-01"},
		"method":  {"cash"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("record: status = %d", rec.Code)
	}
	if got := env.storeInvoice(id); got.Status != invoice.StatusPaid {
		t.Fatalf("precondition: Status = %q, want paid", got.Status)
	}

	paymentID := env.onlyPaymentID(id)
	rec = env.postC("/payments/"+id64(paymentID)+"/delete", url.Values{"next": {"invoice"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=deleted") {
		t.Errorf("delete Location = %q, want msg=deleted", loc)
	}
	if got := env.storeInvoice(id); got.Status != invoice.StatusIssued {
		t.Errorf("Status after deleting the only payment = %q, want issued", got.Status)
	}

	// The soft-deleted payment is still on the page, marked deleted (F5.5): a row that
	// vanished would make "it used to say paid" unanswerable, and the form must come
	// back so the invoice can be paid again. The independent M8 review's M22 mutation
	// (never mark a payment deleted on the page) survived, which is why this is pinned.
	body := env.invoicePage(cookies, id)
	if !strings.Contains(body, "deleted ") {
		t.Error("the deleted payment is not shown as deleted on the invoice page")
	}
	if !strings.Contains(body, "Record a payment") {
		t.Error("the payment form did not come back after the only payment was deleted")
	}
}

// TestPaymentsListShowsTheTotalAndLinksToInvoices: the screen a payment list exists
// for.
func TestPaymentsListShowsTheTotalAndLinksToInvoices(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "100.00")

	rec := env.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":    {"42.50"},
		"paid_on":   {"2026-12-01"},
		"method":    {"bank-transfer"},
		"reference": {"OSKO 123"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("record: status = %d", rec.Code)
	}

	rec = env.do(http.MethodGet, "/payments", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /payments: status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"$42.50", "OSKO 123", "INV-2026-0001", "Acme Welding"} {
		if !strings.Contains(body, want) {
			t.Errorf("the payments list does not contain %q", want)
		}
	}
}

// onlyPaymentID returns the single non-deleted payment id for an invoice.
func (e *testEnv) onlyPaymentID(invoiceID int64) int64 {
	e.t.Helper()
	rows, err := store.ListPaymentsForInvoice(context.Background(), e.store.DB(), invoiceID)
	if err != nil {
		e.t.Fatalf("ListPaymentsForInvoice() error = %v", err)
	}
	var live []store.Payment
	for _, p := range rows {
		if !p.Deleted() {
			live = append(live, p)
		}
	}
	if len(live) != 1 {
		e.t.Fatalf("live payments for invoice %d = %d, want 1", invoiceID, len(live))
	}
	return live[0].ID
}

// TestEveryPaymentFieldErrorIsVisible pins what the independent M8 review found:
// a too-long reference or note returned a 422 with the message nowhere on the page,
// because the template only rendered errors for amount/paid_on/method. A refusal
// the page does not show is indistinguishable from a broken form.
func TestEveryPaymentFieldErrorIsVisible(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Job", "1", "100.00")

	cases := []struct{ name, field, value, want string }{
		{"reference", "reference", strings.Repeat("A", 250), "reference must be"},
		{"notes", "notes", strings.Repeat("n", 2100), "Notes must be"},
	}
	for _, c := range cases {
		form := url.Values{
			"amount":  {"10.00"},
			"paid_on": {"2026-12-01"},
			"method":  {"cash"},
			c.field:   {c.value},
		}
		rec := env.postC("/invoices/"+id64(id)+"/payments", form, cookies)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status = %d, want 422", c.name, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, c.want) {
			t.Errorf("%s: the refusal message %q is not rendered on the page", c.name, c.want)
		}
		if !strings.Contains(body, `id="f_payment_`+c.field+`"`) || !strings.Contains(body, `id="f_payment_`+c.field+`_err"`) {
			t.Errorf("%s: the error is not associated with the field (aria-describedby)", c.name)
		}
	}
}
