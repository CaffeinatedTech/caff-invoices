package web

// M11 acceptance tests (F8), through the real server: gate, handlers, templates and
// the CSV. The store tests prove the arithmetic; these prove the *page* — that the
// basis is stated, that GST is not presented as income, that a bad year is refused
// rather than shown as an empty one, and that the CSV is the same figures.

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// seedExpense records an expense on a calendar day through the store.
func (e *testEnv) seedExpense(day string, amount money.Cents, category, description string, vendorID int64) {
	e.t.Helper()
	blobs, err := store.NewBlobStore(e.t.TempDir())
	if err != nil {
		e.t.Fatalf("NewBlobStore() error = %v", err)
	}
	if _, err := store.CreateExpense(context.Background(), e.store.DB(), blobs, e.cfg.GSTRegistered, store.ExpenseInput{
		VendorID: vendorID, SpentOn: day, Amount: amount,
		Category: category, Description: description,
	}); err != nil {
		e.t.Fatalf("CreateExpense(%q) error = %v", description, err)
	}
}

// issueDated creates and issues an invoice dated on a calendar day, through the
// store, so the report has invoices whose year is not the year the test ran.
func (e *testEnv) issueDated(customerID int64, issueDate time.Time, lines ...store.InvoiceLineInput) int64 {
	e.t.Helper()
	ctx := context.Background()
	if len(lines) == 0 {
		lines = []store.InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(110), Treatment: invoice.TreatmentGST,
		}}
	}
	id, err := store.CreateDraft(ctx, e.store.DB(), store.InvoiceDraftInput{
		CustomerID: customerID, IssueDate: issueDate, DueDate: issueDate.AddDate(0, 0, 14),
		Lines: lines,
	})
	if err != nil {
		e.t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := store.Issue(ctx, e.store.DB(), e.allocator, id); err != nil {
		e.t.Fatalf("Issue() error = %v", err)
	}
	return id
}

// reportPageBody GETs the report for a year and returns the HTML.
func (e *testEnv) reportPageBody(cookies []*http.Cookie, fy string) string {
	e.t.Helper()
	path := "/reports"
	if fy != "" {
		path += "?fy=" + url.QueryEscape(fy)
	}
	rec := e.do(http.MethodGet, path, nil, cookies)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s: status = %d (%s)", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// TestReportPageStatesItsBasis is F8.2's labelling requirement: the page says
// accrual, and it says that payments received are a separate figure. This is not
// decoration — a P&L that does not say which basis it is on is a trap, because the
// reader assumes whichever they were taught.
func TestReportPageStatesItsBasis(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.issueDated(cust, sydDay(t, 2026, time.September, 1))

	body := env.reportPageBody(cookies, "2026-27")
	for _, want := range []string{
		"Basis: accrual",
		"issued invoices by issue date",
		"Payments received",
		"not added to income",
		"Net profit",
		"FY2026-27",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("report page is missing %q", want)
		}
	}
}

// TestReportGSTIsSeparateAndNotIncome is F8.4 on the rendered page: the GST section
// exists, it is labelled as not income, and the net profit figure does not include it.
//
// The assertion is on the actual numbers in the HTML, so a template that printed the
// GST-inclusive total as "net profit" fails here rather than looking plausible.
func TestReportGSTIsSeparateAndNotIncome(t *testing.T) {
	env := newEnv(t, withGSTRegistered)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	// $1,100 inc GST, due $1,000 ex.
	env.issueDated(cust, sydDay(t, 2026, time.September, 1), store.InvoiceLineInput{
		Description: "Welding", Quantity: money.Qty(1),
		UnitPrice: money.FromDollars(1100), Treatment: invoice.TreatmentGST,
	})
	// $110 inc GST spending, due $100 ex.
	env.seedExpense("2026-09-02", money.FromDollars(110), "Materials", "Steel", 0)

	body := env.reportPageBody(cookies, "2026-27")
	// Net profit is $1,000 − $100 = $900.00, NOT $990.00 (GST-inclusive both sides)
	// and NOT $1,110.00 (revenue grossed up).
	if !strings.Contains(body, "$900.00") {
		t.Errorf("net profit $900.00 is not on the page (GST must be excluded from it)")
	}
	if strings.Contains(body, "$990.00") {
		t.Error("the page shows $990.00, which is net profit with GST left in")
	}
	for _, want := range []string{
		"GST collected", "$100.00",
		"GST credited", "$10.00",
		"GST net", "$90.00",
		"not income",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the GST section is missing %q", want)
		}
	}
	// The grossed-up revenue must appear only as the "invoiced total, GST included"
	// line, never as the income figure the net profit is computed from.
	if !strings.Contains(body, "Invoiced total, GST included") {
		t.Error("the GST-inclusive invoice total is not labelled")
	}
}

// TestReportNotRegisteredSaysGSTNotCollected is F5a.5: an unregistered business gets a
// zero GST section that explains itself, not a hidden one and not a figure.
func TestReportNotRegisteredSaysGSTNotCollected(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.issueDated(cust, sydDay(t, 2026, time.September, 1))

	body := env.reportPageBody(cookies, "2026-27")
	if !strings.Contains(body, "GST not collected") {
		t.Error("the zero GST section does not say why it is zero")
	}
	if strings.Contains(body, "GST credited") && !strings.Contains(body, "$0.00") {
		t.Error("an unregistered business shows a non-zero GST figure")
	}
	if !strings.Contains(body, "The figures above are zero") {
		t.Error("an unregistered business with nothing recorded does not say all its GST figures are zero")
	}
}

// TestReportUnregisteredWithRecordedGSTDoesNotClaimZero is the sentence half of the same
// rule, and it exists because a live drill caught it: flipping CAFF_GST_REGISTERED to
// false on a database whose expenses already carried GST printed "the figures above are
// zero" directly beneath $23.00 of credited GST. A page that contradicts itself in one
// paragraph teaches the reader to distrust the rest of it.
func TestReportUnregisteredWithRecordedGSTDoesNotClaimZero(t *testing.T) {
	env := newEnv(t, withGSTRegistered)
	env.createAccount()
	cookies := env.login()
	// Recorded while registered, so the expense carries GST.
	env.seedExpense("2026-09-02", money.FromDollars(110), "Materials", "Steel", 0)

	// Then the flag is turned off, as a business that deregistered would.
	env.cfg.GSTRegistered = false
	body := env.reportPageBody(cookies, "2026-27")

	if strings.Contains(body, "The figures above are zero") {
		t.Error("the page claims every GST figure is zero while showing recorded GST")
	}
	if !strings.Contains(body, "GST not collected on invoices") {
		t.Error("the page does not distinguish \"charged none\" from \"recorded none\"")
	}
	if !strings.Contains(body, "$10.00") {
		t.Error("the recorded GST is not shown for the record")
	}
}

// TestReportRefusesAnUnknownYear is the M5 lesson applied here: a hand-typed ?fy= must
// not render a plausible empty year, because "no income that year" and "that is not a
// year" are different facts.
func TestReportRefusesAnUnknownYear(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	for _, bad := range []string{"2026-2027", "FY2026-27", "26-27", "2026-28", "nonsense"} {
		rec := env.do(http.MethodGet, "/reports?fy="+url.QueryEscape(bad), nil, cookies)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("GET /reports?fy=%s: status = %d, want 303", bad, rec.Code)
			continue
		}
		if loc := rec.Header().Get("Location"); loc != "/reports?err=fy" {
			t.Errorf("GET /reports?fy=%s: Location = %q, want /reports?err=fy", bad, loc)
		}
	}

	// The redirect target explains itself rather than silently showing another year.
	rec := env.do(http.MethodGet, "/reports?err=fy", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /reports?err=fy: status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not a financial year") {
		t.Error("the refused year produced no explanation on the page")
	}
}

// TestReportCSVMatchesThePage is F8.5's acceptance criterion. Both are rendered from
// one store value, so this asserts the *content* agrees — the cents columns and the
// figures a human reads — rather than hoping two calculations stay in step.
func TestReportCSVMatchesThePage(t *testing.T) {
	env := newEnv(t, withGSTRegistered)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.issueDated(cust, sydDay(t, 2026, time.September, 1))
	env.issueDated(cust, sydDay(t, 2026, time.September, 2))
	env.seedExpense("2026-09-03", money.FromDollars(220), "Materials", "Steel", 0)
	env.seedExpense("2026-09-04", money.FromDollars(33), "", "Sundries", 0)

	rec := env.do(http.MethodGet, "/reports.csv?fy=2026-27", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /reports.csv: status = %d (%s)", rec.Code, rec.Body.String())
	}
	for header, want := range map[string]string{
		"Content-Type":           "text/csv; charset=utf-8",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="profit-and-loss-2026-27.csv"`) {
		t.Errorf("Content-Disposition = %q, want a descriptive attachment filename", cd)
	}

	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("the export is not valid CSV: %v", err)
	}
	find := func(section, item string) []string {
		for _, row := range records {
			if len(row) >= 2 && row[0] == section && row[1] == item {
				return row
			}
		}
		return nil
	}

	// Income: 2 × $110 = $220 inc GST, $200 ex, $20 GST.
	if row := find("income", "Sales (ex GST)"); row == nil {
		t.Error("the CSV has no income line")
	} else if row[3] != "20000" || row[4] != "$200.00" {
		t.Errorf("CSV income = cents %q / %q, want 20000 / $200.00", row[3], row[4])
	}

	// Expenses: 220 + 33 = 253 inc, GST 20 + 3 = 23, ex 230.
	if row := find("expenses", "Total expenses (inc GST)"); row == nil {
		t.Error("the CSV has no expense total")
	} else if row[3] != "25300" || row[4] != "$253.00" {
		t.Errorf("CSV expense total = cents %q / %q, want 25300 / $253.00", row[3], row[4])
	}

	// Net: 200.00 ex income − 230.00 ex expenses = −$30.00.
	net := find("expenses", "Net profit")
	if net == nil {
		t.Fatal("the CSV has no net profit line")
	}
	if net[4] != "-$30.00" {
		t.Errorf("CSV net profit = %q, want -$30.00", net[4])
	}

	// The same figures on the page.
	page := env.reportPageBody(cookies, "2026-27")
	for _, want := range []string{"-$30.00", "$200.00", "$253.00"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page is missing %q, which the CSV states", want)
		}
	}

	// The category breakdown is there, including the uncategorised row, and adds up.
	materials := find("expenses", "Materials")
	uncategorised := find("expenses", "Uncategorised")
	if materials == nil || uncategorised == nil {
		t.Fatalf("the CSV category breakdown is incomplete: materials=%v uncategorised=%v",
			materials, uncategorised)
	}
	if materials[3] != "22000" || uncategorised[3] != "3300" {
		t.Errorf("category cents = %q and %q, want 22000 and 3300", materials[3], uncategorised[3])
	}
}

// TestReportCSVExcludesVoidedAndDraftInvoices is the excluded half, on the export: a
// spreadsheet must not contain revenue the page does not.
func TestReportCSVExcludesVoidedAndDraftInvoices(t *testing.T) {
	// Registered, so "ex GST" is a real subtraction and the assertion distinguishes a
	// $110 invoice ($100 ex) from the draft's $999 and the voided invoice's $110.
	env := newEnv(t, withGSTRegistered)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	day := sydDay(t, 2026, time.September, 1)
	env.issueDated(cust, day)
	voided := env.issueDated(cust, day)
	if err := store.Void(context.Background(), env.store.DB(), voided, "Raised in error"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}
	if _, err := store.CreateDraft(context.Background(), env.store.DB(), store.InvoiceDraftInput{
		CustomerID: cust, IssueDate: day, DueDate: day.AddDate(0, 0, 14),
		Lines: []store.InvoiceLineInput{{
			Description: "Draft", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(999), Treatment: invoice.TreatmentGST,
		}},
	}); err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}

	rec := env.do(http.MethodGet, "/reports.csv?fy=2026-27", nil, cookies)
	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("the export is not valid CSV: %v", err)
	}
	for _, row := range records {
		if len(row) >= 2 && row[0] == "income" && row[1] == "Sales (ex GST)" {
			// One $110 invoice: $100 ex GST.
			if row[3] != "10000" {
				t.Errorf("CSV income = %q cents, want 10000 (draft and voided excluded)", row[3])
			}
			if row[2] != "1" {
				t.Errorf("CSV invoice count = %q, want 1", row[2])
			}
			return
		}
	}
	t.Fatal("the CSV has no income line")
}

// TestReportScreensAreBehindAuth is the M2 gate applied to the new routes, and the
// reason a P&L belongs behind it: it is the whole business's finances on one page.
func TestReportScreensAreBehindAuth(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	for _, path := range []string{"/reports", "/reports.csv", "/reports?fy=2026-27"} {
		rec := env.do(http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s unauthenticated: status = %d, want 303 to /login", path, rec.Code)
			continue
		}
		if loc := rec.Header().Get("Location"); loc != "/login" {
			t.Errorf("GET %s unauthenticated: Location = %q, want /login", path, loc)
		}
	}
}

// TestReportNavLinkExists is a small test for a defect this project has had three
// times: a working screen reachable only by typing its URL. The nav is the only route
// a person discovers a page by, so a new page the nav does not link is not delivered.
func TestReportNavLinkExists(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	rec := env.do(http.MethodGet, "/", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `href="/reports"`) {
		t.Error("the nav does not link to /reports")
	}
}

// TestReportDrillThroughKeepsTheYear pins the link from a figure to the rows behind it.
// The comment in the handler claims the link and the total come from the same definition
// of "that year"; a mutation dropping the fy parameter from the link survived the rest of
// the suite, which means the claim was only a comment. A link to every issued invoice
// from a FY-specific total is the drift this test exists to stop.
func TestReportDrillThroughKeepsTheYear(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.issueDated(cust, sydDay(t, 2026, time.September, 1))
	// An expense, so the category breakdown renders and its links can be checked:
	// without one there are no links and the assertion below would pass vacuously.
	env.seedExpense("2026-09-02", money.FromDollars(220), "Materials", "Steel", 0)

	body := env.reportPageBody(cookies, "2026-27")
	if !strings.Contains(body, `href="/invoices?fy=2026-27"`) {
		t.Error("the income drill-through does not filter by the year the total covers")
	}
	if !strings.Contains(body, "fy=2026-27&amp;category=Materials") {
		t.Error("an expense category link does not carry the report's year")
	}
}

// TestReportNoInlineEventHandlers keeps the CSP promise on the new page: a print
// button wired with onclick would be silently dead in a browser, which is exactly the
// M5 defect that cost a confirmation dialog everywhere in the app.
func TestReportNoInlineEventHandlers(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.issueDated(cust, sydDay(t, 2026, time.September, 1))

	body := env.reportPageBody(cookies, "2026-27")
	for _, attr := range []string{" onclick=", " onsubmit=", " onload=", " onchange="} {
		if strings.Contains(body, attr) {
			t.Errorf("the report page carries an inline event handler (%q), which the CSP blocks", attr)
		}
	}
}

// TestReportEmptyYearIsHonest: a year with no data renders the empty states rather
// than a page of zeros that looks like a real return.
func TestReportEmptyYearIsHonest(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	body := env.reportPageBody(cookies, "2020-21")
	for _, want := range []string{"No expenses recorded in FY2020-21", "No income in FY2020-21"} {
		if !strings.Contains(body, want) {
			t.Errorf("an empty year is missing %q", want)
		}
	}
	// And the net profit is a real zero, printed as a figure.
	if !strings.Contains(body, "$0.00") {
		t.Error("an empty year shows no net profit figure")
	}
}

// sydDay builds a midnight-Sydney date for a fixture.
func sydDay(t *testing.T, y int, m time.Month, d int) time.Time {
	t.Helper()
	return time.Date(y, m, d, 0, 0, 0, 0, invoice.Location())
}
