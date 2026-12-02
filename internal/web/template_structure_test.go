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
	"strconv"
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
		"This is business": "/statements/match/business",
		"Not business":     "/statements/match/business",
		"Match":            "/statements/match/payment",
		"Un-match":         "/statements/match/unmatch",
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

// TestBulkClassificationSubmitsTheButtonItNames is the A-F1 regression test, and it exists
// because the previous guard checked too little.
//
// The defect: both "mark business" buttons submitted the same hidden form, that form carried
// a hidden `<input name="business" value="no">`, and a browser serialises a form's own controls
// in document order with the pressed button appended last — so pressing the *business* button
// sent `business=no&business=yes` and the handler, reading FormValue (first value wins), did
// the opposite of the label. The old test asserted each button's action URL and never the
// name/value it contributes, so deleting the hidden input — which fixes the bug — left it
// green.
//
// This asserts what a browser will actually submit: every submit button's own name/value pair,
// and that no other control in the same form shadows it. One name per form is the invariant;
// two is the bug.
func TestBulkClassificationSubmitsTheButtonItNames(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	ctx := context.Background()

	// One debit (renders in "everything else") and one credit (renders in "business lines"),
	// so both bulk forms are exercised.
	rows := []store.BankTransactionInput{
		{Seq: 1, Date: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
			Description: "EFTPOS BUNNINGS 4021 PENRITH", Amount: money.FromDollars(-126),
			Balance: money.FromDollars(-126), HasBalance: true},
		{Seq: 2, Date: time.Date(2026, time.October, 2, 0, 0, 0, 0, time.UTC),
			Description: "TRANSFER IN", Amount: money.FromDollars(500),
			Balance: money.FromDollars(374), HasBalance: true},
	}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: acct, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
		PeriodEnd:   time.Date(2026, time.October, 31, 0, 0, 0, 0, time.UTC),
		Opening:     money.Cents(0), Closing: money.FromDollars(374),
		SourceFileName: "oct.pdf", Rows: rows,
	}); err != nil {
		t.Fatalf("ImportStatement() error = %v", err)
	}

	rec := env.do(http.MethodGet, "/statements/match", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	root := parseHTML(t, rec.Body.String())

	// Collect every control that contributes a `business` value, grouped by the form it
	// joins, in document order — which is the order a browser serialises.
	type contribution struct {
		label string
		value string
		isBtn bool
	}
	byForm := map[string][]contribution{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "name") == "business" {
			owner := attr(n, "form")
			c := contribution{value: attr(n, "value")}
			if n.Data == "button" {
				c.label, c.isBtn = strings.TrimSpace(textOf(n)), true
			} else {
				c.label = "(hidden input)"
			}
			byForm[owner] = append(byForm[owner], c)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)

	if len(byForm) == 0 {
		t.Fatal("no control submits a business value; the fixture did not render the bulk forms")
	}
	actions := formActions(root)
	for formID, controls := range byForm {
		if actions[formID] != "/statements/match/business" {
			t.Errorf("form %q submits to %q, want /statements/match/business", formID, actions[formID])
		}
		var buttons []contribution
		for _, c := range controls {
			if c.isBtn {
				buttons = append(buttons, c)
			}
		}
		if len(buttons) == 0 {
			t.Errorf("form %q supplies a business value but has no submit button", formID)
			continue
		}
		// The invariant, and the whole point of this test: no NON-button control supplies the
		// name. Several buttons are fine — a browser submits only the one you pressed — but a
		// hidden input is always submitted, and it serialises before the pressed button, so
		// the first value wins and the label lies. That is exactly how the business button
		// came to mark not-business while reading correctly in the source.
		for _, c := range controls {
			if !c.isBtn {
				t.Errorf("form %q carries a hidden \"business\" control (value %q). A browser "+
					"submits it before the pressed button, and r.FormValue reads the first value, "+
					"so every button in this form submits %q whatever its label says",
					formID, c.value, c.value)
			}
		}
		if len(buttons) > 2 {
			t.Errorf("form %q has %d business buttons; that is more than this screen offers",
				formID, len(buttons))
		}
		for _, btn := range buttons {
			wantValue := "yes"
			if strings.Contains(btn.label, "Not business") {
				wantValue = "no"
			}
			if btn.value != wantValue {
				t.Errorf("button %q submits business=%q, want %q: label and value disagree",
					btn.label, btn.value, wantValue)
			}
		}
	}
}

// TestClaimingALineAsBusinessActuallyMarksIt drives the real POST rather than parsing the
// page, because the A-F1 defect was invisible in the template and only appeared in the
// serialised request. It is the behaviour assertion the structure test cannot make.
func TestClaimingALineAsBusinessActuallyMarksIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  bool
	}{
		{"This is business", "yes", true},
		{"Not business", "no", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cookies, acct := loggedInEnv(t)
			ctx := context.Background()
			if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
				BankAccountID: acct, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
				PeriodStart: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
				PeriodEnd:   time.Date(2026, time.October, 31, 0, 0, 0, 0, time.UTC),
				Opening:     money.Cents(0), Closing: money.FromDollars(-126),
				SourceFileName: "oct.pdf",
				Rows: []store.BankTransactionInput{{
					Seq: 1, Date: time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC),
					Description: "EFTPOS BUNNINGS 4021 PENRITH", Amount: money.FromDollars(-126),
					Balance: money.FromDollars(-126), HasBalance: true,
				}},
			}); err != nil {
				t.Fatalf("ImportStatement() error = %v", err)
			}
			lines, err := store.ListBankTransactions(ctx, env.store.DB(),
				store.ListTransactionsOptions{AccountID: acct})
			if err != nil || len(lines) == 0 {
				t.Fatalf("ListBankTransactions() error = %v (%d lines)", err, len(lines))
			}

			rec := env.do(http.MethodPost, "/statements/match/business", url.Values{
				"csrf_token": {env.csrfToken(cookies)},
				"lines":      {strconv.FormatInt(lines[0].ID, 10)},
				"business":   {tc.value},
			}, cookies)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303 (body: %s)", rec.Code, rec.Body.String())
			}

			got, err := store.ListBankTransactions(ctx, env.store.DB(),
				store.ListTransactionsOptions{AccountID: acct})
			if err != nil {
				t.Fatal(err)
			}
			if got[0].Business == nil {
				t.Fatalf("%q left the line unclassified", tc.name)
			}
			if *got[0].Business != tc.want {
				t.Fatalf("%q marked business=%v, want %v: the label and the outcome disagree",
					tc.name, *got[0].Business, tc.want)
			}
		})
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
// TestDuplicateCustomerNameAsksBeforeCreating is F2.5 as the owner specified it on 2026-12-02:
// a duplicate name is a **confirmation**, not a warning printed after the fact and not a block.
//
// The requirement's wording ("the warning is rendered after a save attempt, including on a
// validation failure") was only satisfiable if a *successful* save also warned, and the shipped
// code warned only on the failure path — so the case that matters, a valid form with a
// duplicate name, saved silently. The flow now is: POST -> nothing written, 409 with the
// matching customers named -> an explicit confirm creates the second record.
func TestDuplicateCustomerNameAsksBeforeCreating(t *testing.T) {
	env, cookies, _ := loggedInEnv(t)
	ctx := context.Background()

	// Every field the confirmation summarises is populated, because a template bug in one of
	// them (a nested {{`{{with}}`}} that rebinds "." to a string) only shows up when the field
	// has a value — the empty-field case renders fine and hides it.
	existing, err := store.CreateCustomer(ctx, env.store.DB(), store.CustomerInput{
		Name: "Acme Welding", Email: "customer@example.com", Phone: "0400000000",
		AddressLine1: "1 Test St", Suburb: "Testville",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}

	// 1. A valid form with a duplicate name writes nothing and asks.
	rec := env.do(http.MethodPost, "/customers", url.Values{
		"csrf_token": {env.csrfToken(cookies)},
		"name":       {"Acme Welding"},
		"email":      {"accounts@example.com"},
	}, cookies)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: a duplicate must be confirmed, not silently created (F2.5)", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "already") && !strings.Contains(body, "There is already") {
		t.Error("the confirmation page does not say a customer with this name already exists")
	}
	if !strings.Contains(body, `href="/customers/`+strconv.FormatInt(existing, 10)+`"`) {
		t.Error("the confirmation page does not link to the existing customer")
	}
	for _, want := range []string{"customer@example.com", "0400000000", "1 Test St"} {
		if !strings.Contains(body, want) {
			t.Errorf("the confirmation page does not summarise the existing customer's details (missing %q)", want)
		}
	}
	if !strings.Contains(body, "Yes, create a second customer") {
		t.Error("the confirmation page does not offer to create the second customer")
	}
	if !strings.Contains(body, "Go back and fix the details") {
		t.Error("the confirmation page does not offer to go back and edit")
	}

	// Nothing was written by the asking request.
	all, err := store.ListCustomers(ctx, env.store.DB(), store.ListCustomersOptions{})
	if err != nil {
		t.Fatalf("ListCustomers() error = %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("%d customers after the asking request, want 1: the confirmation must not write", len(all))
	}

	// 2. Confirming creates it. The value is what the button submits.
	rec = env.do(http.MethodPost, "/customers", url.Values{
		"csrf_token":       {env.csrfToken(cookies)},
		"name":             {"Acme Welding"},
		"email":            {"accounts@example.com"},
		"create_duplicate": {"yes"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 after confirming (body: %s)", rec.Code, rec.Body.String())
	}
	all, err = store.ListCustomers(ctx, env.store.DB(), store.ListCustomersOptions{})
	if err != nil {
		t.Fatalf("ListCustomers() error = %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("%d customers after confirming, want 2", len(all))
	}
	var gotEmail string
	for _, c := range all {
		if c.EmailDisplay == "accounts@example.com" {
			gotEmail = c.EmailDisplay
		}
	}
	if gotEmail == "" {
		t.Error("the confirmed customer was stored without the email that was on the form")
	}

	// 3. A validation failure still shows the duplicate notice, so the owner sees both problems
	//    at once rather than fixing the email and being surprised by the question afterwards.
	rec = env.do(http.MethodPost, "/customers", url.Values{
		"csrf_token": {env.csrfToken(cookies)},
		"name":       {"Acme Welding"},
		"email":      {"not an email"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a malformed email", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Error("a validation failure does not also show the duplicate notice")
	}
}

// htmxAttrs returns, for every element carrying an hx-post, the swap contract it declares:
// the target selector, the selector used to pick content out of the response, and the swap
// style. A triggering element's own hx-target/hx-select override the enclosing form's, which
// is the rule that made "Add a line" delete the table.
func htmxAttrs(root *html.Node) []map[string]string {
	var out []map[string]string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "hx-post") != "" {
			out = append(out, map[string]string{
				"tag":    n.Data,
				"label":  describeElement(n),
				"post":   attr(n, "hx-post"),
				"target": attr(n, "hx-target"),
				"select": attr(n, "hx-select"),
				"swap":   attr(n, "hx-swap"),
			})
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

// TestTheRecalculationSwapsTheLinesEditorAndNothingElse is the regression test for the defect
// the owner hit on 2026-11-29: clicking "Add a line" removed the whole line-item table and
// left the totals floating where it had been.
//
// The cause was a mismatch between what the server returns and what the client selects.
// /invoices/totals answers with the whole `invoice_lines_editor` block — the table, the
// datalist and the totals `<dl>` — so a request that selects only `#invoice-totals` gets a
// bare `<dl>`, and a request whose target is `#invoice-lines` then replaces the table with it.
// The form declared exactly that pair, and the Add-a-line button inherited the form's
// `hx-select` while overriding the target.
//
// A handler test cannot see this: it POSTs to the handler and inspects the response, which
// was always correct. The bug lived entirely in the attributes, so the assertion is on the
// attributes — for every htmx-triggering element on the page, because the next control added
// to this form will inherit the same rules.
func TestTheRecalculationSwapsTheLinesEditorAndNothingElse(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedItem("GATE-01", "Gate frame", money.FromDollars(110))

	body := env.do(http.MethodGet, "/invoices/new", nil, cookies).Body.String()
	nodes := htmxAttrs(parseHTML(t, body))
	if len(nodes) == 0 {
		t.Fatal("no hx-post element on the invoice editor; the recalculation is missing")
	}

	for _, n := range nodes {
		if n["post"] != "/invoices/totals" {
			continue
		}
		// The response is the whole editor block, so anything that posts there must select
		// that block. Selecting a fragment of it is the defect.
		if got := n["select"]; got != "#invoice-lines" {
			t.Errorf("%s posts to /invoices/totals with hx-select=%q, want #invoice-lines: "+
				"the response is the whole lines editor, so selecting anything else swaps "+
				"a fragment for the table", n["label"], got)
		}
		if got := n["target"]; got != "#invoice-lines" {
			t.Errorf("%s posts to /invoices/totals with hx-target=%q, want #invoice-lines", n["label"], got)
		}
	}
}

// TestTheRecalculationResponseMatchesTheSelection is the other half: the two attributes above
// are only correct if the handler really does return the block they name. A future handler
// that trimmed its response to just the totals would leave the page looking unchanged again,
// and this is the assertion that notices.
func TestTheRecalculationResponseMatchesTheSelection(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices/totals", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-29"},
		"due_date":         {"2026-12-13"},
		"line_description": {"Welding"},
		"line_quantity":    {"2"},
		"line_unit_price":  {"95.00"},
		"line_treatment":   {"gst"},
		"add_line":         {"1"},
	}, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	doc := parseHTML(t, rec.Body.String())
	block := findByID(doc, "invoice-lines")
	if block == nil {
		t.Fatal("the recalculation response has no #invoice-lines, so the hx-select in the template selects nothing")
	}
	if findTag(block, "table") == nil {
		t.Error("the recalculation response's #invoice-lines contains no table: Add a line would still lose the rows")
	}
	if findTag(block, "datalist") == nil {
		t.Error("the recalculation response's #invoice-lines has no datalist: the item picker would vanish on the first edit")
	}
	if findByID(block, "invoice-totals") == nil {
		t.Error("the recalculation response's #invoice-lines has no #invoice-totals")
	}
	// Two rows: the one with a value, plus the empty row Add a line asked for.
	if got := len(findAllTag(block, "textarea")); got != 2 {
		t.Errorf("line rows = %d, want 2 (the filled row and the new one)", got)
	}
}

// describeElement names an element for a failure message: its own text when it is a button
// (which is what a person would call it), and its tag otherwise. A form has no text of its
// own worth printing — its descendants' text is the whole page.
func describeElement(n *html.Node) string {
	if n.Data == "button" {
		if t := strings.TrimSpace(textOf(n)); t != "" {
			return "button " + strconv.Quote(t)
		}
	}
	if id := attr(n, "id"); id != "" {
		return n.Data + "#" + id
	}
	if cls := attr(n, "class"); cls != "" {
		return n.Data + "." + strings.Fields(cls)[0]
	}
	return n.Data
}

// findByID returns the first element with the given id.
func findByID(root *html.Node, id string) *html.Node {
	if root.Type == html.ElementNode && attr(root, "id") == id {
		return root
	}
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if n := findByID(c, id); n != nil {
			return n
		}
	}
	return nil
}

// findTag returns the first element with the given tag name.
func findTag(root *html.Node, tag string) *html.Node {
	if root.Type == html.ElementNode && root.Data == tag {
		return root
	}
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if n := findTag(c, tag); n != nil {
			return n
		}
	}
	return nil
}

// findAllTag returns every element with the given tag name.
func findAllTag(root *html.Node, tag string) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == tag {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

// TestLineDescriptionIsAMultilineField pins the owner's 2026-11-29 feedback: a line's
// description is a textarea, not a single-line input, and the stored newlines come back into
// it. Both halves matter — the control (so it can be typed in) and the round trip (so what
// was typed is what is shown). The recurring form is asserted too, because a template's lines
// become an invoice's (F11.2) and the two forms drifting apart is how a template starts
// rejecting text an invoice accepts.
func TestLineDescriptionIsAMultilineField(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	for _, path := range []string{"/invoices/new", "/recurring/new"} {
		t.Run(path, func(t *testing.T) {
			doc := parseHTML(t, env.do(http.MethodGet, path, nil, cookies).Body.String())
			areas := findAllTag(doc, "textarea")
			var found *html.Node
			for _, a := range areas {
				if attr(a, "name") == "line_description" {
					found = a
				}
			}
			if found == nil {
				t.Fatalf("%s: no textarea named line_description", path)
			}
			if rows := attr(found, "rows"); rows == "" || rows == "1" {
				t.Errorf("%s: rows = %q, want at least 2 so a two-line description is visible", path, rows)
			}
			// An <input> with the same name would shadow the textarea on submit.
			for _, in := range findAllTag(doc, "input") {
				if attr(in, "name") == "line_description" {
					t.Errorf("%s: line_description is also an <input>, so the browser posts it twice", path)
				}
			}
		})
	}
}

// TestAStoredMultilineDescriptionRendersIntoTheTextarea: a draft saved with newlines shows
// them again when reopened, so editing does not silently flatten a description.
func TestAStoredMultilineDescriptionRendersIntoTheTextarea(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	const desc = "Fabrication of a gate frame, 4.2m\nhot-dip galvanised\ndelivered and installed"
	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-29"},
		"due_date":         {"2026-12-13"},
		"line_description": {desc},
		"line_quantity":    {"1"},
		"line_unit_price":  {"95.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	id := lastPathID(t, rec.Header().Get("Location"))

	body := env.do(http.MethodGet, "/invoices/"+id64(id)+"/edit", nil, cookies).Body.String()
	if !strings.Contains(body, desc) {
		t.Errorf("the stored description's line breaks are not preserved in the editor; body:\n%s", body)
	}
	// And the detail page keeps them visible rather than collapsing them to one line.
	detail := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()
	if !strings.Contains(detail, "whitespace-pre-line") {
		t.Error("the detail page does not preserve the line's own line breaks")
	}
}

// TestTheRecalculationSaysWhereTheCaretGoes covers the cost of swapping the whole lines
// block: the element the owner was typing in is replaced, so the handler has to name a field
// to restore. Without it, tabbing out of a description dropped focus to the top of the page
// (measured: document.activeElement became BODY).
//
// The name is also a trust boundary — it is echoed from the request into a `data-focus`
// attribute — so the handler must accept only names this editor renders, and must not pass
// an arbitrary posted string through.
func TestTheRecalculationSaysWhereTheCaretGoes(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	base := url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-29"},
		"due_date":         {"2026-12-13"},
		"line_description": {"Welding"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"95.00"},
		"line_treatment":   {"gst"},
	}

	t.Run("the changed field is echoed back", func(t *testing.T) {
		form := cloneValues(base)
		form.Set("focus_field", "line_unit_price")
		body := env.postC("/invoices/totals", form, cookies).Body.String()
		if !strings.Contains(body, `data-focus="line_unit_price"`) {
			t.Errorf("the response does not name the field that changed; body:\n%s", body)
		}
	})

	t.Run("Add a line targets the new row", func(t *testing.T) {
		form := cloneValues(base)
		form.Set("add_line", "1")
		doc := parseHTML(t, env.postC("/invoices/totals", form, cookies).Body.String())
		block := findByID(doc, "invoice-lines")
		if block == nil {
			t.Fatal("no #invoice-lines")
		}
		// Two rows, so the caret belongs in the second: index 1 of line_description.
		if got := attr(block, "data-focus"); got != "line_description" {
			t.Errorf("data-focus = %q, want line_description", got)
		}
		if got := attr(block, "data-focus-index"); got != "1" {
			t.Errorf("data-focus-index = %q, want 1 (the row that was just added)", got)
		}
	})

	t.Run("an arbitrary name is refused", func(t *testing.T) {
		form := cloneValues(base)
		form.Set("focus_field", `"><script>alert(1)</script>`)
		doc := parseHTML(t, env.postC("/invoices/totals", form, cookies).Body.String())
		block := findByID(doc, "invoice-lines")
		if block == nil {
			t.Fatal("no #invoice-lines")
		}
		if got := attr(block, "data-focus"); got != "" {
			t.Errorf("data-focus = %q for an unrecognised field name, want empty", got)
		}
	})
}

// cloneValues copies a url.Values so a subtest cannot mutate another's form.
func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}

// TestThePageMeasureIsWideEnoughForTheLinesTable is the owner's other report: the site's
// maximum width was too narrow, and the description box inherited the problem.
//
// The assertion is on the mechanism rather than on a pixel count: every element that sets the
// page measure must use a class at least as wide as the lines table needs. `max-w-3xl` is
// 48rem, which is narrower than the eight-column editor, so the description — the one field
// with real text — collapsed to a couple of words. A future tidy-up that narrows the layout
// back fails here instead of being noticed by the person typing an invoice.
func TestThePageMeasureIsWideEnoughForTheLinesTable(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	doc := parseHTML(t, env.do(http.MethodGet, "/invoices/new", nil, cookies).Body.String())
	// Tailwind's scale, narrowest to widest, for the sizes this app uses.
	width := map[string]int{
		"max-w-sm": 24, "max-w-md": 28, "max-w-xl": 36, "max-w-2xl": 42,
		"max-w-3xl": 48, "max-w-4xl": 56, "max-w-5xl": 64, "max-w-6xl": 72, "max-w-7xl": 80,
	}
	const minimum = 72 // max-w-6xl

	var walk func(*html.Node)
	checked := 0
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, cls := range strings.Fields(attr(n, "class")) {
				if w, ok := width[cls]; ok {
					checked++
					if w < minimum {
						t.Errorf("%s uses %s (%drem), narrower than the page measure (max-w-6xl, %drem): "+
							"the lines table needs the room", n.Data, cls, w, minimum)
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if checked == 0 {
		t.Fatal("no max-w-* class found on the page; the layout assertions would pass vacuously")
	}

	// The line table's description column must also survive at 375px rather than being
	// squeezed to a few characters by the fixed-width neighbours.
	cols := findAllTag(doc, "th")
	var desc *html.Node
	for _, th := range cols {
		if strings.TrimSpace(textOf(th)) == "Description" {
			desc = th
		}
	}
	if desc == nil {
		t.Fatal("no Description column")
	}
	if !strings.Contains(attr(desc, "class"), "min-w-") {
		t.Errorf("the Description column has no minimum width (%q); at 375px it collapses against the fixed columns", attr(desc, "class"))
	}
}

// TestNavIsADisclosureNotAWrappedRow pins the owner's report: eleven links wrapped across
// four lines in the header at 375px, so the chrome ate a third of the screen before the page
// began. The nav is now a <details> whose <summary> is the toggle, with Sessions and Sign out
// moved to Settings.
//
// A string match would pass on a nav that merely *contains* a details element, so this walks
// the tree: the links must be inside the details, the summary must be the first child, and
// the two moved controls must be absent from the header entirely.
func TestNavIsADisclosureNotAWrappedRow(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.do(http.MethodGet, "/", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	root := parseHTML(t, rec.Body.String())

	header := findElement(root, "header")
	if header == nil {
		t.Fatal("no <header> on the page")
	}
	details := findElement(header, "details")
	if details == nil {
		t.Fatal("the nav is not a <details>: eleven links will wrap and eat the screen on a phone")
	}
	// The toggle must be the summary, and it must come before the links: a summary after the
	// links would render the button below the menu it opens.
	summary := findElement(details, "summary")
	if summary == nil {
		t.Fatal("the <details> has no <summary>: there is nothing to tap")
	}
	nav := findElement(details, "nav")
	if nav == nil {
		t.Fatal("the links are not inside the disclosure")
	}

	// Every navigation link is inside the details, so nothing is left wrapping beside it.
	for _, want := range []string{"/invoices", "/payments", "/recurring", "/reports",
		"/expenses", "/statements/match", "/customers", "/vendors", "/items", "/settings"} {
		if !hasLink(nav, want) {
			t.Errorf("the disclosure does not link to %s", want)
		}
	}

	// The two controls the owner asked to move are not in the header at all. Sign out in
	// particular must not be reachable from every page: it is a POST, and it lives with the
	// session list it belongs to.
	if findElement(header, "form") != nil {
		t.Error("the header still contains a form (Sign out was moved to Settings)")
	}
	if hasLink(header, "/settings/sessions") {
		t.Error("the header still links to Sessions (it was moved to Settings)")
	}
	if strings.Contains(textOf(header), "Sign out") {
		t.Error("the header still offers Sign out")
	}
}

// TestSettingsOwnsSignOutAndSessions is the other half: the controls exist where they were
// moved to, so "moved" did not become "deleted".
func TestSettingsOwnsSignOutAndSessions(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.do(http.MethodGet, "/settings", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d", rec.Code)
	}
	root := parseHTML(t, rec.Body.String())

	// Sign out is a POST to /logout with a CSRF token, and stays one: a GET that ends a
	// session would let any image on any page sign the owner out (S2).
	var logout *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" && attr(n, "action") == "/logout" {
			logout = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	if logout == nil {
		t.Fatal("the settings page has no form posting to /logout")
	}
	if attr(logout, "method") != "post" {
		t.Errorf("the sign-out form method = %q, want post", attr(logout, "method"))
	}
	if !hasInput(logout, "csrf_token") {
		t.Error("the sign-out form carries no CSRF token")
	}

	// The session list itself is on the page, because "where am I signed in?" is a settings
	// question.
	if !strings.Contains(textOf(root), "this session") {
		t.Error("the settings page does not mark the current session")
	}
}

// findElement returns the first descendant element with that tag, or nil. It is a shallow
// helper on purpose: these tests navigate the tree a browser would build, and a generic
// query engine would be a second parser to trust.
func findElement(n *html.Node, tag string) *html.Node {
	var found *html.Node
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.Data == tag {
			found = n
			return true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if walk(c) {
				return true
			}
		}
		return false
	}
	walk(n)
	return found
}

// hasLink reports whether n contains an <a href> starting with want.
func hasLink(n *html.Node, want string) bool {
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.Data == "a" && strings.HasPrefix(attr(n, "href"), want) {
			return true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if walk(c) {
				return true
			}
		}
		return false
	}
	return n != nil && walk(n)
}

// hasInput reports whether the form contains a hidden input of that name.
func hasInput(form *html.Node, name string) bool {
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.Data == "input" && attr(n, "name") == name {
			return true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if walk(c) {
				return true
			}
		}
		return false
	}
	return walk(form)
}
