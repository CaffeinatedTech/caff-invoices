package web

// The invoice detail page's three panel rules, from the owner's 2026-11-29 feedback:
//
//  1. voiding is a disclosure, not a panel open on every issued invoice;
//  2. the record-a-payment form is not shown once there is nothing left to pay;
//  3. recording (or deleting) a payment renders the PDF again, so the document says
//     what has been received and carries the PAID mark when it is settled (F9.6).
//
// These are asserted on the rendered page and on the stored documents rather than on
// strings in the handlers, because the first two are presentation rules and the third is a
// fact about the database (a new document version exists) that no handler-level assertion
// would notice.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// payInvoice records a payment through the real route.
func (e *testEnv) payInvoice(cookies []*http.Cookie, id int64, amount string) {
	e.t.Helper()
	rec := e.postC("/invoices/"+id64(id)+"/payments", url.Values{
		"amount":  {amount},
		"paid_on": {"2026-11-29"},
		"method":  {string(store.PaymentMethodBankTransfer)},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("record a payment of %s: status = %d (%s)", amount, rec.Code, rec.Body.String())
	}
}

// currentDoc returns the invoice's current stored document and its bytes.
func (e *testEnv) currentDoc(id int64) (store.InvoiceDocument, []byte) {
	e.t.Helper()
	doc, data, err := store.CurrentDocument(context.Background(), e.db(), id)
	if err != nil {
		e.t.Fatalf("CurrentDocument(%d) error = %v", id, err)
	}
	return doc, data
}

// TestRecordingAPaymentRendersTheDocumentAgain is F9.6's core: the stored PDF says what has
// been paid, and a second payment adds a version rather than overwriting the first.
func TestRecordingAPaymentRendersTheDocumentAgain(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Welding", "1", "110.00")

	issued, issuedBytes := env.currentDoc(id)
	if issued.Version != 1 {
		t.Fatalf("the issued document is version %d, want 1", issued.Version)
	}

	env.payInvoice(cookies, id, "50.00")
	afterPartial, partialBytes := env.currentDoc(id)
	if afterPartial.Version != 2 {
		t.Fatalf("version after a payment = %d, want 2 (appended, not replaced)", afterPartial.Version)
	}
	if string(partialBytes) == string(issuedBytes) {
		t.Fatal("a payment did not change the document's bytes; the PDF still shows the pre-payment figures")
	}

	env.payInvoice(cookies, id, "60.00")
	afterPaid, paidBytes := env.currentDoc(id)
	if afterPaid.Version != 3 {
		t.Fatalf("version after the settling payment = %d, want 3", afterPaid.Version)
	}
	if string(paidBytes) == string(partialBytes) {
		t.Fatal("settling the invoice did not change the document; the PAID mark is missing")
	}

	// Every earlier version is still readable: the customer's copy is reproducible (F9.1).
	for _, v := range []int{1, 2, 3} {
		if _, _, err := store.DocumentAtVersion(context.Background(), env.db(), id, v); err != nil {
			t.Errorf("version %d is not readable after re-rendering: %v", v, err)
		}
	}
}

// TestDeletingAPaymentRendersTheDocumentAgain: a deleted payment changes the balance back, so
// the document must follow. The store's content-hash identity means this can legitimately
// re-mark an earlier version current rather than adding a fourth — what matters is that the
// current bytes no longer claim the payment.
func TestDeletingAPaymentRendersTheDocumentAgain(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	_, issuedBytes := env.currentDoc(id)

	env.payInvoice(cookies, id, "50.00")
	_, paidBytes := env.currentDoc(id)
	if string(paidBytes) == string(issuedBytes) {
		t.Fatal("the payment did not change the document")
	}

	// Delete the payment through the real route.
	body := env.invoicePage(cookies, id)
	pid := paymentIDFromPage(t, body)
	rec := env.postC("/payments/"+id64(pid)+"/delete", url.Values{
		"next": {"invoice"}, "reason": {"recorded against the wrong invoice"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete the payment: status = %d (%s)", rec.Code, rec.Body.String())
	}

	current, currentBytes := env.currentDoc(id)
	if string(currentBytes) == string(paidBytes) {
		t.Fatal("the current document still shows the deleted payment")
	}
	// It is allowed to be the original bytes re-marked current; what must be true is that the
	// current document is the one with no payment on it.
	if current.IsCurrent != true {
		t.Error("the re-marked document is not marked current")
	}
}

// paymentIDFromPage finds the first deletable payment's id on the invoice page.
func paymentIDFromPage(t *testing.T, body string) int64 {
	t.Helper()
	const marker = `action="/payments/`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("no payment delete form on the page; body:\n%s", body)
	}
	rest := body[i+len(marker):]
	slash := strings.Index(rest, "/delete")
	if slash < 0 {
		t.Fatal("malformed delete action")
	}
	var id int64
	for _, r := range rest[:slash] {
		if r < '0' || r > '9' {
			t.Fatalf("payment id %q is not numeric", rest[:slash])
		}
		id = id*10 + int64(r-'0')
	}
	return id
}

// TestThePaymentFormDisappearsWhenNothingIsOwing is the owner's second point: "when the
// invoice is paid there is no need to see it."
//
// It is asserted on the presence of the amount input rather than on the disclosure, because
// the input is what a payment would be typed into: a form that is merely collapsed is still
// a form someone can open and double-pay with.
func TestThePaymentFormDisappearsWhenNothingIsOwing(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Welding", "1", "110.00")

	// Unpaid: offered.
	if !strings.Contains(env.invoicePage(cookies, id), `name="amount"`) {
		t.Fatal("an unpaid invoice does not offer the payment form")
	}

	// Part-paid: still offered, because the next instalment is the normal case.
	env.payInvoice(cookies, id, "50.00")
	if !strings.Contains(env.invoicePage(cookies, id), `name="amount"`) {
		t.Error("a part-paid invoice does not offer the payment form")
	}

	// Paid: gone, and the page says so in words instead.
	env.payInvoice(cookies, id, "60.00")
	body := env.invoicePage(cookies, id)
	if strings.Contains(body, `name="amount"`) {
		t.Error("a paid invoice still offers the payment form")
	}
	if !strings.Contains(body, "Paid in full") {
		t.Error("a paid invoice does not say it is paid in full")
	}
	// The history is still there: hiding the form must not hide the payments.
	if !strings.Contains(body, "$50.00") || !strings.Contains(body, "$60.00") {
		t.Error("the payment history is missing from a paid invoice")
	}
}

// TestAnOverpaymentKeepsTheFormAway: overpaid is settled (F5.3), so there is nothing to pay
// and nothing to offer.
func TestAnOverpaymentKeepsTheFormAway(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Welding", "1", "110.00")

	env.payInvoice(cookies, id, "150.00")
	body := env.invoicePage(cookies, id)
	if strings.Contains(body, `name="amount"`) {
		t.Error("an overpaid invoice still offers the payment form")
	}
	if !strings.Contains(body, "overpaid") {
		t.Error("an overpaid invoice is not flagged as overpaid")
	}
}

// TestVoidingIsBehindADisclosure is the owner's first point. The panel must not be open on
// every issued invoice, and it must still be reachable — and must re-open itself when the
// reason was refused, or a refusal would hide the field it is complaining about.
func TestVoidingIsBehindADisclosure(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	id := env.issueThroughTheForm(cookies, cust, "Welding", "1", "110.00")

	body := env.invoicePage(cookies, id)
	doc := parseHTML(t, body)
	// Exactly one disclosure on an unpaid issued invoice: the void panel. (The payment form
	// is its own disclosure, so this asserts the void one by its summary text.)
	var voidDetails *html.Node
	for _, d := range findAllTag(doc, "details") {
		if strings.Contains(textOf(d), "Voiding keeps the number") {
			voidDetails = d
		}
	}
	if voidDetails == nil {
		t.Fatal("the void panel is not a disclosure")
	}
	if _, open := findAttr(voidDetails, "open"); open {
		t.Error("the void disclosure renders open; it should start collapsed")
	}
	if !strings.Contains(textOf(voidDetails), "Void this invoice") {
		t.Error("there is no way to void an issued invoice at all")
	}

	// A refused void (no reason) comes back with the disclosure open and the field marked.
	// The refusal is a redirect carrying ?err=noreason, so the page under test is the one
	// that URL renders — following the redirect's Location is what a browser does, and the
	// test helper does not, which is why the earlier version of this test looked at the
	// wrong page.
	rec := env.postC("/invoices/"+id64(id)+"/void", url.Values{"void_reason": {""}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("void without a reason: status = %d, want 303", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "err=noreason") {
		t.Fatalf("a refused void redirected to %q, want an ?err=noreason flag", loc)
	}
	refused := env.do(http.MethodGet, loc, nil, cookies)
	if refused.Code != http.StatusOK {
		t.Fatalf("GET %s: status = %d", loc, refused.Code)
	}
	after := refused.Body.String()
	if !strings.Contains(after, "open>") {
		t.Error("a refused void did not open the disclosure, so its error message is hidden")
	}
	if !strings.Contains(after, `aria-invalid="true"`) {
		t.Error("the refused void did not mark the reason field")
	}

	// And a draft has no void panel at all: a draft is deleted, not voided.
	draft := env.createDraftThroughTheForm(cookies, cust, "Draft job", "1", "10.00")
	draftID := lastPathID(t, draft.Header().Get("Location"))
	draftBody := env.invoicePage(cookies, draftID)
	if strings.Contains(draftBody, "Void this invoice") {
		t.Error("a draft offers the void panel; a draft is deleted instead")
	}
}

// findAttr returns an element's attribute value and whether it was present.
func findAttr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}
