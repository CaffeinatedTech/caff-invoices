package web

// The dashboard's tests (M15 follow-up). Three things are asserted, in the order a
// reader would ask them:
//
//   - **the page shows what it promises**: unpaid invoices, the 30-day figures, recent
//     payments, upcoming recurring invoices and a customer search, all from real rows
//     written through the real store;
//   - **a paid invoice leaves the list and the totals**: the dashboard's figures are the
//     invoice's own derivation, so recording a payment moves all of them;
//   - **the search endpoint is a read**: it is a GET, it is behind the auth gate, it
//     refuses an oversized query with a message rather than a 500, and a customer's name
//     typed into it cannot become SQL.
//
// The pages are parsed with a real HTML5 parser where the structure matters, the way
// template_structure_test.go does, because a table that is not a table renders fine as
// a string and not at all as a page.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// dashboardBody GETs the dashboard and returns the body.
func (e *testEnv) dashboardBody(cookies []*http.Cookie) string {
	e.t.Helper()
	rec := e.do(http.MethodGet, "/", nil, cookies)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET /: status = %d (%s)", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// seedIssuedWeb creates an issued invoice through the store with an explicit issue
// date, so a test can place it inside or outside the 30-day window.
func (e *testEnv) seedIssuedWeb(customerID int64, issueDate time.Time, total money.Cents) int64 {
	e.t.Helper()
	ctx := context.Background()
	id, err := store.CreateDraft(ctx, e.store.DB(), store.InvoiceDraftInput{
		CustomerID: customerID,
		IssueDate:  issueDate,
		DueDate:    issueDate.AddDate(0, 0, 14),
		Lines: []store.InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1),
			UnitPrice: total, Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		e.t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := store.Issue(ctx, e.store.DB(), e.allocator, id); err != nil {
		e.t.Fatalf("Issue() error = %v", err)
	}
	return id
}

func TestDashboardShowsTheFiveSections(t *testing.T) {
	// GST-registered, so the income figure is exercised as the ex-GST subtotal it is
	// (F8.4). An unregistered business would show the same number twice, which would pass
	// this test for the wrong reason.
	env := newEnv(t, func(d *Deps) { d.Config.GSTRegistered = true })
	env.createAccount()
	cookies := env.login()
	ctx := context.Background()

	cust := env.seedCustomer("Acme Welding")
	today := time.Now().In(invoice.Location())
	// One invoice inside the window, unpaid, so it appears in both the unpaid list and
	// the income figure.
	invID := env.seedIssuedWeb(cust, time.Date(today.Year(), today.Month(), today.Day()-2, 0, 0, 0, 0, invoice.Location()), money.FromDollars(110))
	// A payment, so the recent-payments list and the cash figure are non-zero.
	if _, err := store.RecordPayment(ctx, env.store.DB(), store.PaymentInput{
		InvoiceID: invID, PaidOn: today, Amount: money.FromDollars(40),
		Method: string(store.PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}
	// A recurring template, so the upcoming section has a row.
	if _, err := store.CreateRecurringTemplate(ctx, env.store.DB(), time.Now(), store.RecurringInput{
		CustomerID: cust, Reference: "Monthly retainer", Frequency: invoice.FrequencyMonthly,
		AnchorDay: 1, Active: true, AutoSend: true,
		Lines: []store.InvoiceLineInput{{Description: "Retainer", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(500), Treatment: invoice.TreatmentGST}},
	}); err != nil {
		t.Fatalf("CreateRecurringTemplate() error = %v", err)
	}

	body := env.dashboardBody(cookies)
	for _, want := range []string{
		"Dashboard",
		"Last 30 days",
		"Income",
		"Expenses",
		"Unpaid invoices",
		"Recent payments",
		"Upcoming recurring invoices",
		"Find a customer",
		"/search/customers", // the search input is wired to the endpoint
		"Acme Welding",
		"Monthly retainer",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the dashboard is missing %q", want)
		}
	}
	// The invoice is part-paid, so $70 is still owed. Both halves of the split are on the
	// page: what is owed and what came in.
	if !strings.Contains(body, "$70.00") {
		t.Error("the part-paid invoice's outstanding amount ($70.00) is not on the dashboard")
	}
	if !strings.Contains(body, "$40.00") {
		t.Error("the recent payment ($40.00) is not on the dashboard")
	}
	// $110 GST-inclusive is $100 of income ex GST (F8.4).
	if !strings.Contains(body, "$100.00") {
		t.Error("the window's income is not the ex-GST figure ($100.00)")
	}
}

// TestDashboardStopsShowingAPaidInvoice is the property that matters: this page is where
// a payment is noticed, so an invoice that has been paid must leave it and the totals
// must follow — no stored copy to go stale.
func TestDashboardStopsShowingAPaidInvoice(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	ctx := context.Background()

	cust := env.seedCustomer("Acme Welding")
	today := time.Now().In(invoice.Location())
	invID := env.seedIssuedWeb(cust, time.Date(today.Year(), today.Month(), today.Day()-1, 0, 0, 0, 0, invoice.Location()), money.FromDollars(110))

	before := env.dashboardBody(cookies)
	// The total and the word "owing" are separated by an element boundary, so the
	// assertion is on the figure, with the line quoted in the failure message.
	if line := extractLine(before, "owing"); !strings.Contains(line, "$110.00") {
		t.Fatalf("the unpaid total is not $110.00 before the payment: %s", line)
	}

	if _, err := store.RecordPayment(ctx, env.store.DB(), store.PaymentInput{
		InvoiceID: invID, PaidOn: today, Amount: money.FromDollars(110),
		Method: string(store.PaymentMethodBankTransfer),
	}); err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	after := env.dashboardBody(cookies)
	if !strings.Contains(after, "Nothing is owed") {
		t.Errorf("a fully paid invoice is still counted in the unpaid totals: %s", extractLine(after, "owing"))
	}
	if !strings.Contains(after, "Nothing is owed") {
		t.Error("the unpaid section does not say nothing is owed once the last invoice was paid")
	}
	// The money still happened: the cash figure is not undone by the invoice leaving the
	// unpaid list.
	if !strings.Contains(after, "$110.00") {
		t.Error("the payment disappeared from the dashboard when the invoice was paid off")
	}
}

// extractLine returns the text of the first line in body containing want, for a failure
// message that shows what was rendered instead of what was expected.
func extractLine(body, want string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, want) {
			return strings.TrimSpace(line)
		}
	}
	return "(no line contains " + want + ")"
}

func TestDashboardCustomerSearch(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	// One customer with an email, so the suggestion can be asserted to show it (a name
	// alone would let a template that forgot the email pass).
	ctx := context.Background()
	acme, err := store.CreateCustomer(ctx, env.store.DB(), store.CustomerInput{
		Name: "Acme Welding", Email: "customer@example.com",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}
	env.seedCustomer("Bayside Fabrication")
	env.seedIssuedWeb(acme, time.Now().In(invoice.Location()), money.FromDollars(220))

	rec := env.do(http.MethodGet, "/search/customers?q=acme", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /search/customers?q=acme = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Acme Welding") {
		t.Error("the search did not return Acme Welding")
	}
	if strings.Contains(body, "Bayside") {
		t.Error("the search returned a customer who does not match")
	}
	if !strings.Contains(body, "$220.00 owing") {
		t.Errorf("the suggestion does not say what is owed:\n%s", body)
	}
	if !strings.Contains(body, "customer@example.com") {
		t.Error("the suggestion does not show the customer's email")
	}
	// The response is a fragment: no layout, no nav, no <html>.
	if strings.Contains(body, "<!DOCTYPE html>") || strings.Contains(body, "Sign out") {
		t.Error("the search response is a full page rather than a fragment")
	}
}

func TestDashboardCustomerSearchEdgeCases(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedCustomer("Acme Welding")

	t.Run("one character says keep typing rather than looking broken", func(t *testing.T) {
		rec := env.do(http.MethodGet, "/search/customers?q=a", nil, cookies)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "Keep typing") {
			t.Errorf("a one-character query did not explain itself:\n%s", rec.Body.String())
		}
	})

	t.Run("no match offers to add one", func(t *testing.T) {
		rec := env.do(http.MethodGet, "/search/customers?q=zzzznobody", nil, cookies)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "No customer matches") {
			t.Errorf("an empty result did not say so:\n%s", body)
		}
		if !strings.Contains(body, "/customers/new") {
			t.Error("an empty result did not offer to add a customer")
		}
	})

	t.Run("an oversized query is a message, not a 500", func(t *testing.T) {
		// The bound every other list uses (MaxSearchLen). Before it, an oversized ?q=
		// reached SQLite as a LIKE pattern and surfaced as an unhandled 500 (M13's F1).
		q := url.QueryEscape(strings.Repeat("a", store.MaxSearchLen+50))
		rec := env.do(http.MethodGet, "/search/customers?q="+q, nil, cookies)
		if rec.Code != http.StatusOK {
			t.Fatalf("an oversized search = %d, want 200 with a message (%s)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "characters or fewer") {
			t.Errorf("an oversized search did not explain the limit:\n%s", rec.Body.String())
		}
	})

	t.Run("SQL metacharacters are data, not SQL", func(t *testing.T) {
		rec := env.do(http.MethodGet, "/search/customers?q=%25", nil, cookies)
		if rec.Code != http.StatusOK {
			t.Fatalf("a percent sign in the query = %d (%s)", rec.Code, rec.Body.String())
		}
		// "%" must match nothing (the wildcard is escaped, so it is a literal per cent
		// sign), not every customer.
		if strings.Contains(rec.Body.String(), "Acme Welding") {
			t.Error("a % in the query matched every customer: the LIKE wildcard was not escaped")
		}
	})
}

// TestDashboardSearchIsBehindTheGate is the M2 rule applied to the new route: it is not
// on the public allow-list, so an unauthenticated request redirects to /login and leaks
// nothing.
func TestDashboardSearchIsBehindTheGate(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodGet, "/search/customers?q=acme", nil, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 to /login", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/login" {
		t.Errorf("Location = %q, want /login", got)
	}
	if strings.Contains(rec.Body.String(), "Acme Welding") {
		t.Error("an unauthenticated search response contains a customer name")
	}

	// And it is a GET only: nothing about searching a customer is a write, so a POST is
	// not a route at all.
	rec = env.do(http.MethodPost, "/search/customers", url.Values{"q": {"acme"}}, nil)
	if rec.Code == http.StatusOK {
		t.Error("POST /search/customers is a route; the search must be a GET")
	}
}

// TestDashboardSuggestionRowIsNotProse is the 375 px defect found by measuring rather
// than looking: app.css has an unlayered `li a, p a, …` touch-target rule, and an
// unlayered rule beats Tailwind's layered `.flex`. A suggestion rendered inside an <li>
// computed to `display: inline-block` and shrank to its content, truncating the
// customer's name to "Test…" in a 300 px card. The assertion is about the markup that
// causes it: a suggestion anchor must not be inside a <li> or a <p>.
func TestDashboardSuggestionRowIsNotProse(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedCustomer("Acme Welding")

	rec := env.do(http.MethodGet, "/search/customers?q=acme", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	root := parseHTML(t, rec.Body.String())
	for _, prose := range []string{"li", "p", "dd"} {
		if n := firstElement(root, prose); n != nil {
			// A <p> is allowed for the empty and refused states; only the suggestion
			// list is checked, and that is the only case with an anchor in it.
			if hasAnchorDescendant(n) {
				t.Errorf("a suggestion anchor is inside a <%s>, which app.css styles as prose and de-flexes", prose)
			}
		}
	}
}

func firstElement(root *html.Node, tag string) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found != nil {
			return
		}
		if n.Type == html.ElementNode && n.Data == tag {
			found = n
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

func hasAnchorDescendant(n *html.Node) bool {
	if n.Type == html.ElementNode && n.Data == "a" {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasAnchorDescendant(c) {
			return true
		}
	}
	return false
}

// TestDashboardStructureParsesCleanly parses the page with a real HTML5 parser and
// asserts every submit button is inside the form it means (the defect that made the
// match screen unusable, M14). It also checks the page has no inline event handler,
// which the CSP would block anyway.
func TestDashboardStructureParsesCleanly(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.seedIssuedWeb(cust, time.Now().In(invoice.Location()), money.FromDollars(110))

	body := env.dashboardBody(cookies)
	root := parseHTML(t, body)

	for _, target := range submitTargets(root) {
		if target.action == "" {
			t.Errorf("the %q button submits to no form action", target.label)
		}
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if strings.HasPrefix(a.Key, "on") {
					t.Errorf("<%s %s=%q> is an inline handler, which the CSP blocks", n.Data, a.Key, a.Val)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)

	// The search input is labelled (a screen reader needs a name for a search box), and
	// it is an <input type="search">, which is the control a phone shows a search key for.
	var search *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "id") == "customer-q" {
			search = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(root)
	if search == nil {
		t.Fatal("the dashboard has no customer search input")
	}
	if attr(search, "type") != "search" {
		t.Errorf("the search input type = %q, want search", attr(search, "type"))
	}
	if attr(search, "aria-label") == "" && !labelledBy(root, "customer-q") {
		t.Error("the search input has no accessible name")
	}
}

// labelledBy reports whether a <label for=...> names the element with id.
func labelledBy(root *html.Node, id string) bool {
	found := false
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "label" && attr(n, "for") == id {
			found = true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}
