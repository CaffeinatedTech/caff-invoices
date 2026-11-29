package web

// Template structure tests (M14). These do not assert on a string; they parse the
// rendered page with a real HTML5 parser and assert on the tree a browser would build.
//
// This file exists because of a defect no handler test could see: `match.html` wrapped its
// tables in a bulk `<form>`, and `line_actions` — which is a set of forms — was rendered
// inside that table. A `<form>` element may not contain another, so the HTML parser drops
// the inner ones, and every per-line button (Un-match, Match, Match another amount)
// submitted to `/statements/match/business` instead. Matching a credit to a payment, the
// one action F7.6.1 exists for, could not be done from the UI at all. Every handler test
// passed, because a handler test POSTs to the handler.
//
// The rule asserted here is general rather than a list of known endpoints: every submit
// button in the rendered document must be associated with a form, and that form's action
// must be the one the button's handler expects. A nested form cannot satisfy that.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/CaffeinatedTech/caff-invoices/internal/banking"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// parseHTML parses body the way a browser does, so a nested form is dropped rather than
// quietly ignored by a string match.
func parseHTML(t *testing.T, body string) *html.Node {
	t.Helper()
	n, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("html.Parse() error = %v", err)
	}
	return n
}

// attr returns an element's attribute value, or "".
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// formID builds the id → action map for every <form> element in the document, which is
// exactly the set a browser could submit. A dropped nested form is absent from this map.
func formActions(root *html.Node) map[string]string {
	out := map[string]string{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" {
			if id := attr(n, "id"); id != "" {
				out[id] = attr(n, "action")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

// submitTargets returns every submit button in document order with the action of the form
// it would submit — resolved by the HTML rule (ancestor form, or the one named by its
// `form` attribute). A button with no form is a dead control and is reported as such.
func submitTargets(root *html.Node) []struct{ label, action string } {
	actions := formActions(root)
	var out []struct{ label, action string }
	var walk func(*html.Node, string)
	walk = func(n *html.Node, enclosing string) {
		if n.Type == html.ElementNode && n.Data == "form" {
			// Track the ancestor's action directly: a per-line form need not carry an id,
			// and keying on ids alone would report every such button as formless.
			enclosing = attr(n, "action")
		}
		if n.Type == html.ElementNode && n.Data == "button" && attr(n, "type") == "submit" {
			target := enclosing
			if named := attr(n, "form"); named != "" {
				target = actions[named]
			}
			out = append(out, struct{ label, action string }{
				label:  strings.TrimSpace(textOf(n)),
				action: target,
			})
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, enclosing)
		}
	}
	walk(root, "")
	return out
}

// textOf collects an element's descendant text.
func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// TestEverySubmitButtonSubmitsToItsOwnEndpoint is the rule, applied to the matching screen,
// which is where it was broken.
//
// The expected action per button label is stated explicitly, because that is the thing a
// person using the screen believes is happening. "Match" that posts to a bulk
// classification endpoint is not a cosmetic bug: it silently refuses, and the line stays
// unmatched.
func TestEverySubmitButtonSubmitsToItsOwnEndpoint(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	ctx := context.Background()

	// A credit line with a payment that could match it: this is the branch that renders the
	// per-line Match forms, so it is the branch that was unreachable in a browser.
	rows := []store.BankTransactionInput{{
		Seq: 1, Date: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
		Description: "Payment from Acme Welding", Amount: money.FromDollars(110),
		Balance: money.FromDollars(110), HasBalance: true,
	}}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: acct, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
		PeriodEnd:   time.Date(2026, time.October, 31, 0, 0, 0, 0, time.UTC),
		Opening:     money.Cents(0), Closing: money.FromDollars(110),
		SourceFileName: "oct.pdf", Rows: rows,
	}); err != nil {
		t.Fatalf("ImportStatement() error = %v", err)
	}
	// An issued invoice with a matching payment, created the way the app creates one, so the
	// screen offers it as a candidate.
	custID, err := store.CreateCustomer(ctx, env.store.DB(), store.CustomerInput{
		Name: "Acme Welding", Email: "customer@example.com",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}
	invID := env.issueThroughTheForm(cookies, custID, "Welding", "1", "110.00")
	if _, err := store.RecordPayment(ctx, env.store.DB(), store.PaymentInput{
		InvoiceID: invID, PaidOn: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
		Amount: money.FromDollars(110), Method: string(store.PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	rec := env.do(http.MethodGet, "/statements/match", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	root := parseHTML(t, rec.Body.String())

	targets := submitTargets(root)
	if len(targets) == 0 {
		t.Fatal("no submit buttons found at all; the fixture did not render the branch under test")
	}

	want := map[string]string{
		"Mark selected not business": "/statements/match/business",
		"Mark selected business":     "/statements/match/business",
		"Match":                      "/statements/match/payment",
		"Un-match":                   "/statements/match/unmatch",
	}
	var sawMatch bool
	for _, tg := range targets {
		label := strings.Join(strings.Fields(tg.label), " ")
		expected, known := want[label]
		if !known {
			continue
		}
		if tg.action == "" {
			t.Errorf("%q is a submit button with no form; in a browser it does nothing", label)
			continue
		}
		if tg.action != expected {
			t.Errorf("%q submits to %s, want %s — a nested form was dropped by the parser",
				label, tg.action, expected)
		}
		if label == "Match" {
			sawMatch = true
		}
	}
	if !sawMatch {
		t.Error("the matching screen rendered no per-line Match button, so a credit cannot be matched from the UI")
	}

	// Q2: an amount field is focused on load, and it carries a next-line target so the flow
	// advances. Without autofocus the "type an amount, press Enter" flow needs a click first.
	if !strings.Contains(rec.Body.String(), "autofocus") {
		t.Error("no field is focused on the matching screen, so keyboard matching starts with a mouse")
	}
	if !strings.Contains(rec.Body.String(), `name="next"`) {
		t.Error("the match forms carry no next-line target, so Enter does not advance")
	}

	// The structural invariant, stated once: no <form> element is a descendant of another.
	if n := nestedFormCount(root); n != 0 {
		t.Errorf("%d nested form(s) in the rendered page; the HTML parser drops them, so their controls submit the wrong endpoint", n)
	}
}

// nestedFormCount counts form elements that have another form as an ancestor.
func nestedFormCount(root *html.Node) int {
	n := 0
	var walk func(*html.Node, bool)
	walk = func(node *html.Node, inside bool) {
		if node.Type == html.ElementNode && node.Data == "form" {
			if inside {
				n++
			}
			inside = true
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inside)
		}
	}
	walk(root, false)
	return n
}

// TestDuplicateCustomerNameWarns is M14's F2.5 fix, and it is a completeness test rather than
// a behaviour change: `store.DuplicateNames` was written and tested at M4, `customerForm`
// declared a `Duplicates` field, and `customer_form.html` rendered a warning block — but no
// handler ever called the store function, so the field was always nil and the warning could
// never appear. A feature whose three parts are all present and never joined is the shape of
// defect a string-based template test cannot see.
func TestDuplicateCustomerNameWarns(t *testing.T) {
	env, cookies, _ := loggedInEnv(t)
	ctx := context.Background()

	if _, err := store.CreateCustomer(ctx, env.store.DB(), store.CustomerInput{
		Name: "Acme Welding", Email: "customer@example.com",
	}); err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}

	// A second customer with the same name is accepted (advisory, not a block) and the form
	// it comes back with names the first.
	rec := env.do(http.MethodPost, "/customers", url.Values{
		"csrf_token": {env.csrfToken(cookies)},
		"name":       {"Acme Welding"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303: a duplicate name must not be refused (F2.5)", rec.Code)
	}

	// The warning path: a validation failure re-renders the form, and that render carries the
	// duplicate notice. Provoke a failure with an unusable email alongside the duplicate name.
	rec = env.do(http.MethodPost, "/customers", url.Values{
		"csrf_token": {env.csrfToken(cookies)},
		"name":       {"Acme Welding"},
		"email":      {"not an email"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a malformed email", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "already exists") {
		t.Errorf("the form does not warn about the existing customer with this name (status %d)", rec.Code)
	}
	if !strings.Contains(body, "warning, not a block") {
		t.Error("the warning does not say it is advisory")
	}
}
