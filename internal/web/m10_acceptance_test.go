package web

// M10 acceptance tests (F6, F7.6.1, F7.6.2, F7.6.3), through the real server: gate,
// CSRF, handlers, store and templates. A test that calls the store directly proves the
// store; these prove the feature a person can reach.

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/banking"
	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// withDataDir points the server at a real data directory so receipts can be stored.
func withDataDir(dir string) func(*Deps) {
	return func(d *Deps) { d.Config.DataDir = dir }
}

// withGSTRegistered turns the GST flag on for one env.
func withGSTRegistered(d *Deps) { d.Config.GSTRegistered = true }

// uploadExpense POSTs the expense form with a multipart body, including an optional
// receipt, exactly as a browser would.
func (e *testEnv) uploadExpense(path string, fields url.Values, cookies []*http.Cookie, receiptName string, receipt []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, vs := range fields {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	if receiptName != "" {
		fw, err := mw.CreateFormFile("receipt", receiptName)
		if err != nil {
			e.t.Fatalf("CreateFormFile() error = %v", err)
		}
		if _, err := fw.Write(receipt); err != nil {
			e.t.Fatalf("writing the receipt: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		e.t.Fatalf("closing the multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Origin", testBaseURL)
	req.RemoteAddr = "203.0.113.9:54321"
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.Handler().ServeHTTP(rec, req)
	return rec
}

// minimalPDF is a byte string that sniffs as a PDF and is small enough to store.
func minimalPDF() []byte { return []byte("%PDF-1.4\n% synthetic receipt for tests\n%%EOF\n") }

// TestRecordingAnExpenseThroughTheForm is the headline acceptance test: a real form POST
// creates a row with the right cents, and the list shows it.
func TestRecordingAnExpenseThroughTheForm(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.do(http.MethodPost, "/expenses", url.Values{
		"csrf_token":  {csrf},
		"description": {"Welding gas"},
		"spent_on":    {"2026-08-10"},
		"amount":      {"129.95"},
		"category":    {"Materials"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /expenses = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}

	list, err := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("stored %d expenses, want 1", len(list))
	}
	if got := list[0].Amount; got != money.Cents(12995) {
		t.Errorf("amount = %d cents, want 12995", int64(got))
	}
	// Not registered: GST must be zero (F6.2).
	if !list[0].GST.IsZero() {
		t.Errorf("GST = %s with the business unregistered, want $0.00", list[0].GST.Format())
	}

	page := env.do(http.MethodGet, "/expenses", nil, cookies)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /expenses = %d", page.Code)
	}
	if !strings.Contains(page.Body.String(), "Welding gas") {
		t.Error("the new expense is not on the list")
	}
	if !strings.Contains(page.Body.String(), "$129.95") {
		t.Error("the amount is not rendered in dollars")
	}
	if !strings.Contains(page.Body.String(), "GST not collected") {
		t.Error("an unregistered business's expense screen does not say GST is not collected (F5a.5)")
	}
}

// TestGSTFollowsTheRegistrationFlagAtTheScreen: the same form, two configurations.
func TestGSTFollowsTheRegistrationFlagAtTheScreen(t *testing.T) {
	env := newEnv(t, withGSTRegistered)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.do(http.MethodPost, "/expenses", url.Values{
		"csrf_token":  {csrf},
		"description": {"Materials"},
		"spent_on":    {"2026-08-10"},
		"amount":      {"110.00"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /expenses = %d (%s)", rec.Code, rec.Body.String())
	}
	list, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	if len(list) != 1 {
		t.Fatalf("stored %d expenses, want 1", len(list))
	}
	if got := list[0].GST; got != money.FromDollars(10) {
		t.Errorf("GST of $110.00 with the business registered = %s, want $10.00", got.Format())
	}

	form := env.do(http.MethodGet, "/expenses/new", nil, cookies)
	if !strings.Contains(form.Body.String(), "one eleventh") {
		t.Error("the registered form does not explain the GST default")
	}
}

// TestAnUnregisteredBusinessIsNotOfferedAGSTField keeps a field that can only hold zero
// off the screen entirely.
func TestAnUnregisteredBusinessIsNotOfferedAGSTField(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	form := env.do(http.MethodGet, "/expenses/new", nil, cookies)
	body := form.Body.String()
	if strings.Contains(body, `name="gst"`) {
		t.Error("an unregistered business is offered a GST input")
	}
	if !strings.Contains(body, "GST not collected") {
		t.Error("the form does not explain why there is no GST field")
	}
}

// TestAReceiptIsStoredAndServedAsAnAttachment covers F6.4 and S10 end to end: upload by
// magic bytes, stored under a generated key, served as an attachment with nosniff.
func TestAReceiptIsStoredAndServedAsAnAttachment(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.uploadExpense("/expenses", url.Values{
		"csrf_token":  {csrf},
		"description": {"Materials with a receipt"},
		"spent_on":    {"2026-08-10"},
		"amount":      {"55.00"},
	}, cookies, "../../evil.pdf", minimalPDF())
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /expenses = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}

	list, err := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].HasReceipt() {
		t.Fatalf("the receipt was not stored (expenses = %d)", len(list))
	}
	key := list[0].ReceiptKey
	if !store.ValidBlobKey(key) {
		t.Fatalf("stored key %q is not an opaque hex key", key)
	}

	rec = env.do(http.MethodGet, "/receipts/"+key, nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /receipts/%s = %d", key, rec.Code)
	}
	h := rec.Header()
	if got := h.Get("Content-Type"); got != "application/pdf" {
		t.Errorf("Content-Type = %q, want application/pdf", got)
	}
	if cd := h.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
		t.Errorf("Content-Disposition = %q, want an attachment (S10)", cd)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("the receipt response is missing X-Content-Type-Options: nosniff")
	}
	if !bytes.Equal(rec.Body.Bytes(), minimalPDF()) {
		t.Error("the served bytes are not the uploaded bytes")
	}
}

// TestANonPDFReceiptIsRefusedByItsBytes is the S10 rule: the extension and the client's
// type are irrelevant.
func TestANonPDFReceiptIsRefusedByItsBytes(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.uploadExpense("/expenses", url.Values{
		"csrf_token":  {csrf},
		"description": {"Sketchy upload"},
		"spent_on":    {"2026-08-10"},
		"amount":      {"10.00"},
	}, cookies, "invoice.pdf", []byte("#!/bin/sh\nrm -rf /\n"))
	if rec.Code == http.StatusSeeOther {
		t.Fatal("a shell script renamed to .pdf was accepted")
	}
	if !strings.Contains(rec.Body.String(), "must be a PDF or an image") {
		t.Errorf("the refusal does not say why: %s", rec.Body.String())
	}
	list, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	if len(list) != 0 {
		t.Errorf("a refused upload still created %d expense rows", len(list))
	}
}

// TestAReceiptNeedsAuth: the download route is not on the allow-list.
func TestAReceiptNeedsAuth(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	env.uploadExpense("/expenses", url.Values{
		"csrf_token": {csrf}, "description": {"x"}, "spent_on": {"2026-08-10"}, "amount": {"1.00"},
	}, cookies, "r.pdf", minimalPDF())
	list, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	if len(list) != 1 {
		t.Fatal("no expense was stored")
	}

	rec := env.do(http.MethodGet, "/receipts/"+list[0].ReceiptKey, nil, nil)
	if rec.Code == http.StatusOK {
		t.Fatal("a receipt was served to an unauthenticated request")
	}
}

// TestATraversalKeyIsNotAReceipt keeps the path guard at the boundary.
func TestATraversalKeyIsNotAReceipt(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	for _, key := range []string{
		"../app.db", "..%2fapp.db", "0000000000000000000000000000000",
		strings.Repeat("0", 33), strings.Repeat("A", 32),
	} {
		rec := env.do(http.MethodGet, "/receipts/"+key, nil, cookies)
		if rec.Code == http.StatusOK {
			t.Errorf("key %q was served", key)
		}
	}
}

// TestExpenseScreensRequireAuthAndCSRF checks the gate and the token on every new route.
func TestExpenseScreensRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	// No session: every route redirects to the login page.
	for _, path := range []string{"/expenses", "/expenses/new"} {
		rec := env.do(http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/login") {
			t.Errorf("GET %s without a session = %d %q, want a redirect to /login", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	// No token: a mutation is refused.
	for _, path := range []string{"/expenses", "/expenses/1", "/expenses/1/delete"} {
		rec := env.do(http.MethodPost, path, url.Values{"description": {"x"}, "amount": {"1.00"}, "spent_on": {"2026-08-10"}}, cookies)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without a CSRF token = %d, want 403", path, rec.Code)
		}
	}
	// A mutation with the token works, proving the refusal above was the token and not
	// something else.
	rec := env.do(http.MethodPost, "/expenses", url.Values{
		"csrf_token": {csrf}, "description": {"ok"}, "spent_on": {"2026-08-10"}, "amount": {"1.00"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /expenses with a token = %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestAnExpenseListFiltersByFYAndCategory is F6.3's filtering, at the screen.
func TestAnExpenseListFiltersByFYAndCategory(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	for _, f := range []url.Values{
		{"spent_on": {"2026-06-30"}, "description": {"Old year"}, "amount": {"10.00"}, "category": {"Office"}},
		{"spent_on": {"2026-07-01"}, "description": {"New year"}, "amount": {"20.00"}, "category": {"Materials"}},
	} {
		f.Set("csrf_token", csrf)
		if rec := env.do(http.MethodPost, "/expenses", f, cookies); rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /expenses = %d (%s)", rec.Code, rec.Body.String())
		}
	}

	old := env.do(http.MethodGet, "/expenses?fy=2025-26", nil, cookies)
	if body := old.Body.String(); !strings.Contains(body, "Old year") || strings.Contains(body, "New year") {
		t.Error("the FY filter does not isolate 30 June from 1 July")
	}
	materials := env.do(http.MethodGet, "/expenses?category=Materials", nil, cookies)
	if body := materials.Body.String(); !strings.Contains(body, "New year") || strings.Contains(body, "Old year") {
		t.Error("the category filter does not isolate the Materials expense")
	}
}

// TestAMatchedExpenseCannotBeDeletedFromTheScreen keeps the store's rule visible at the
// screen instead of a 500.
func TestAMatchedExpenseCannotBeDeletedFromTheScreen(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	ctx := context.Background()

	// An account, a statement with one debit, and an expense created from it.
	accountID, err := store.CreateBankAccount(ctx, env.store.DB(), store.BankAccountInput{
		Institution: "westpac", Name: "Everyday account",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := []store.BankTransactionInput{{
		Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
		Description: "Transfer out", Amount: money.FromDollars(-100),
		Balance: money.FromDollars(900), HasBalance: true,
	}}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: accountID, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.Local),
		PeriodEnd:   time.Date(2026, time.August, 31, 0, 0, 0, 0, time.Local),
		Opening:     money.FromDollars(1000), Closing: money.FromDollars(900),
		SourceFileName: "aug.pdf", Rows: rows,
	}); err != nil {
		t.Fatal(err)
	}

	// Record the expense through the form, from the debit (F7.6.2's flow).
	lines, _ := store.ListBankTransactions(ctx, env.store.DB(), store.ListTransactionsOptions{AccountID: accountID})
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	rec := env.do(http.MethodPost, "/expenses", url.Values{
		"csrf_token":        {csrf},
		"description":       {"Transfer out"},
		"spent_on":          {"2026-08-03"},
		"amount":            {"100.00"},
		"match_transaction": {strconvItoa(lines[0].ID)},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /expenses from a debit = %d (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=matched") {
		t.Errorf("redirect = %q, want the matched confirmation", loc)
	}

	// It is linked, and the delete is refused with a message rather than a 500.
	expenses, _ := store.ListExpenses(ctx, env.store.DB(), store.ExpenseFilters{})
	if len(expenses) != 1 {
		t.Fatalf("got %d expenses, want 1", len(expenses))
	}
	matches, err := store.MatchesForTransaction(ctx, env.store.DB(), lines[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].ExpenseID != expenses[0].ID {
		t.Fatalf("the expense was not linked to the line: %+v", matches)
	}

	rec = env.do(http.MethodPost, "/expenses/"+strconvItoa(expenses[0].ID)+"/delete", url.Values{
		"csrf_token": {csrf},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete of a matched expense = %d, want a redirect with a message", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=") {
		t.Errorf("redirect = %q, want an error message", loc)
	}
	if _, err := store.GetExpense(ctx, env.store.DB(), expenses[0].ID); err != nil {
		t.Error("the matched expense was deleted anyway")
	}
}

// TestMatchingAPaymentThroughTheScreen is F4: the store function had no route, and now
// the form posts to one.
func TestMatchingAPaymentThroughTheScreen(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	ctx := context.Background()

	// A customer, an issued invoice, a recorded payment, and a statement credit.
	customerID, err := store.CreateCustomer(ctx, env.store.DB(), store.CustomerInput{Name: "Acme Welding"})
	if err != nil {
		t.Fatal(err)
	}
	invoiceID := newIssuedInvoiceForTest(t, env, customerID, money.FromDollars(500))
	paymentID, err := store.RecordPayment(ctx, env.store.DB(), store.PaymentInput{
		InvoiceID: invoiceID, Amount: money.FromDollars(500),
		PaidOn: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local), Method: string(store.PaymentMethodBankTransfer),
	})
	if err != nil {
		t.Fatalf("RecordPayment() error = %v", err)
	}

	accountID, err := store.CreateBankAccount(ctx, env.store.DB(), store.BankAccountInput{
		Institution: "westpac", Name: "Everyday account",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := []store.BankTransactionInput{{
		Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
		Description: "Payment from Acme Welding", Amount: money.FromDollars(500),
		Balance: money.FromDollars(1500), HasBalance: true,
	}}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: accountID, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.Local),
		PeriodEnd:   time.Date(2026, time.August, 31, 0, 0, 0, 0, time.Local),
		Opening:     money.FromDollars(1000), Closing: money.FromDollars(1500),
		SourceFileName: "aug.pdf", Rows: rows,
	}); err != nil {
		t.Fatal(err)
	}
	lines, _ := store.ListBankTransactions(ctx, env.store.DB(), store.ListTransactionsOptions{AccountID: accountID})
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}

	// The screen offers the exact-amount payment as a suggestion (F7.7).
	page := env.do(http.MethodGet, "/statements/match", nil, cookies)
	body := page.Body.String()
	if !strings.Contains(body, "/statements/match/payment") {
		t.Fatal("the matching screen has no form that posts a match (F4)")
	}
	if !strings.Contains(body, "Exact amount") {
		t.Error("the exact-amount suggestion is not marked")
	}

	rec := env.do(http.MethodPost, "/statements/match/payment", url.Values{
		"csrf_token": {csrf},
		"line":       {strconvItoa(lines[0].ID)},
		"payment":    {strconvItoa(paymentID)},
		"amount":     {"500.00"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /statements/match/payment = %d (%s)", rec.Code, rec.Body.String())
	}

	matches, err := store.MatchesForTransaction(ctx, env.store.DB(), lines[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].PaymentID != paymentID {
		t.Fatalf("the payment was not linked: %+v", matches)
	}

	// And the un-match form is reachable and works.
	page = env.do(http.MethodGet, "/statements/match", nil, cookies)
	if !strings.Contains(page.Body.String(), "/statements/match/unmatch") {
		t.Fatal("a matched line does not render its un-match form")
	}
	rec = env.do(http.MethodPost, "/statements/match/unmatch", url.Values{
		"csrf_token": {csrf},
		"match":      {strconvItoa(matches[0].ID)},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /statements/match/unmatch = %d", rec.Code)
	}
	after, _ := store.MatchesForTransaction(ctx, env.store.DB(), lines[0].ID)
	if len(after) != 0 {
		t.Error("the match survived an un-match")
	}
}

// TestACreditCannotMatchAPaymentAlreadySpent is F5 at the screen: the second attempt is
// refused with a message rather than creating a second link.
func TestACreditCannotMatchAPaymentAlreadySpent(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	ctx := context.Background()

	customerID, _ := store.CreateCustomer(ctx, env.store.DB(), store.CustomerInput{Name: "Acme Welding"})
	invoiceID := newIssuedInvoiceForTest(t, env, customerID, money.FromDollars(500))
	paymentID, err := store.RecordPayment(ctx, env.store.DB(), store.PaymentInput{
		InvoiceID: invoiceID, Amount: money.FromDollars(500), PaidOn: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
		Method: string(store.PaymentMethodBankTransfer),
	})
	if err != nil {
		t.Fatal(err)
	}
	accountID, _ := store.CreateBankAccount(ctx, env.store.DB(), store.BankAccountInput{
		Institution: "westpac", Name: "Everyday account",
	})
	rows := []store.BankTransactionInput{
		{Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
			Description: "Deposit A", Amount: money.FromDollars(500), Balance: money.FromDollars(1500), HasBalance: true},
		{Seq: 2, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
			Description: "Deposit B", Amount: money.FromDollars(500), Balance: money.FromDollars(2000), HasBalance: true},
	}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: accountID, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.Local),
		PeriodEnd:   time.Date(2026, time.August, 31, 0, 0, 0, 0, time.Local),
		Opening:     money.FromDollars(1000), Closing: money.FromDollars(2000),
		SourceFileName: "aug.pdf", Rows: rows,
	}); err != nil {
		t.Fatal(err)
	}
	lines, _ := store.ListBankTransactions(ctx, env.store.DB(), store.ListTransactionsOptions{AccountID: accountID})
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}

	for i, l := range lines {
		rec := env.do(http.MethodPost, "/statements/match/payment", url.Values{
			"csrf_token": {csrf}, "line": {strconvItoa(l.ID)},
			"payment": {strconvItoa(paymentID)}, "amount": {"500.00"},
		}, cookies)
		if i == 0 && rec.Code != http.StatusSeeOther {
			t.Fatalf("the first match = %d", rec.Code)
		}
		if i == 1 {
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("the second attempt = %d, want a redirect", rec.Code)
			}
			if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=") {
				t.Errorf("second match redirect = %q, want a refusal message", loc)
			}
		}
	}
	var count int
	if err := env.store.DB().QueryRow(`SELECT count(*) FROM bank_matches WHERE payment_id = ?`, paymentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("bank_matches for one payment = %d, want 1 (F5)", count)
	}
}

// TestTheAccountNumberIsMaskedOnScreen is the M9 review's F6 / AGENTS.md 6.
func TestTheAccountNumberIsMaskedOnScreen(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.do(http.MethodPost, "/statements/accounts", url.Values{
		"csrf_token":     {csrf},
		"name":           {"Everyday account"},
		"institution":    {"westpac"},
		"bsb":            {"000-000"},
		"account_number": {"12345678"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /statements/accounts = %d (%s)", rec.Code, rec.Body.String())
	}

	page := env.do(http.MethodGet, "/statements/accounts", nil, cookies)
	body := page.Body.String()
	if strings.Contains(body, "12345678") {
		t.Error("the full account number is rendered on the accounts screen")
	}
	if !strings.Contains(body, "·678") {
		t.Error("the masked account number (last three digits) is not shown")
	}
}

// TestADebitOffersTheOneActionExpense is F7.6.2's entry point at the screen.
func TestADebitOffersTheOneActionExpense(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	ctx := context.Background()

	accountID, _ := store.CreateBankAccount(ctx, env.store.DB(), store.BankAccountInput{
		Institution: "westpac", Name: "Everyday account",
	})
	rows := []store.BankTransactionInput{{
		Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
		Description: "BUNNINGS 4021", Amount: money.Cents(-12680),
		Balance: money.Cents(87320), HasBalance: true,
	}}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: accountID, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.Local),
		PeriodEnd:   time.Date(2026, time.August, 31, 0, 0, 0, 0, time.Local),
		Opening:     money.FromDollars(1000), Closing: money.Cents(87320),
		SourceFileName: "aug.pdf", Rows: rows,
	}); err != nil {
		t.Fatal(err)
	}
	lines, _ := store.ListBankTransactions(ctx, env.store.DB(), store.ListTransactionsOptions{AccountID: accountID})

	// The matching screen offers the action.
	page := env.do(http.MethodGet, "/statements/match", nil, cookies)
	if !strings.Contains(page.Body.String(), "from_transaction="+strconvItoa(lines[0].ID)) {
		t.Fatal("a debit does not offer the one-action expense (F7.6.2)")
	}

	// The form is pre-filled from the line.
	form := env.do(http.MethodGet, "/expenses/new?from_transaction="+strconvItoa(lines[0].ID), nil, cookies)
	body := form.Body.String()
	for _, want := range []string{"BUNNINGS 4021", "126.80", "2026-08-03"} {
		if !strings.Contains(body, want) {
			t.Errorf("the pre-filled form is missing %q", want)
		}
	}
}

// TestACreditCannotBecomeAnExpense keeps the two halves of F7.6 apart.
func TestACreditCannotBecomeAnExpense(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	ctx := context.Background()

	accountID, _ := store.CreateBankAccount(ctx, env.store.DB(), store.BankAccountInput{
		Institution: "westpac", Name: "Everyday account",
	})
	rows := []store.BankTransactionInput{{
		Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
		Description: "Deposit", Amount: money.FromDollars(500),
		Balance: money.FromDollars(1500), HasBalance: true,
	}}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: accountID, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.Local),
		PeriodEnd:   time.Date(2026, time.August, 31, 0, 0, 0, 0, time.Local),
		Opening:     money.FromDollars(1000), Closing: money.FromDollars(1500),
		SourceFileName: "aug.pdf", Rows: rows,
	}); err != nil {
		t.Fatal(err)
	}
	lines, _ := store.ListBankTransactions(ctx, env.store.DB(), store.ListTransactionsOptions{AccountID: accountID})

	rec := env.do(http.MethodGet, "/expenses/new?from_transaction="+strconvItoa(lines[0].ID), nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("a credit was accepted as an expense: %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=") {
		t.Errorf("redirect = %q, want a refusal", loc)
	}
}

// newIssuedInvoiceForTest creates and issues an invoice for the total, returning its id.
func newIssuedInvoiceForTest(t *testing.T, env *testEnv, customerID int64, total money.Cents) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := store.CreateDraft(ctx, env.store.DB(), store.InvoiceDraftInput{
		CustomerID: customerID,
		IssueDate:  sydDateInTest(2026, time.August, 1),
		DueDate:    sydDateInTest(2026, time.August, 31),
		Lines: []store.InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1), UnitPrice: total,
			Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	if _, err := store.Issue(ctx, env.store.DB(), env.Server.allocator, id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return id
}

// sydDateInTest is a calendar date in the business timezone.
func sydDateInTest(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, invoice.Location())
}

// strconvItoa is a tiny alias so the test bodies read as amounts and ids, not as
// conversions.
func strconvItoa(n int64) string { return strconv.FormatInt(n, 10) }

// TestARefusedCreateKeepsTheBankLineLink is the review's F3 pinned.
//
// Before the fix, a refusal re-rendered the form without `match_transaction`, so the retry
// looked identical, succeeded, and recorded an expense that was not matched to the line
// the owner came from — the one-action promise (F7.6.2) degrading to two steps that
// looked like one.
func TestARefusedCreateKeepsTheBankLineLink(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)
	ctx := context.Background()

	accountID, _ := store.CreateBankAccount(ctx, env.store.DB(), store.BankAccountInput{
		Institution: "westpac", Name: "Everyday account",
	})
	rows := []store.BankTransactionInput{{
		Seq: 1, Date: time.Date(2026, time.August, 3, 0, 0, 0, 0, time.Local),
		Description: "BUNNINGS 4021", Amount: money.Cents(-12680),
		Balance: money.Cents(87320), HasBalance: true,
	}}
	if _, err := store.ImportStatement(ctx, env.store.DB(), store.StatementImport{
		BankAccountID: accountID, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: time.Date(2026, time.August, 1, 0, 0, 0, 0, time.Local),
		PeriodEnd:   time.Date(2026, time.August, 31, 0, 0, 0, 0, time.Local),
		Opening:     money.FromDollars(1000), Closing: money.Cents(87320),
		SourceFileName: "aug.pdf", Rows: rows,
	}); err != nil {
		t.Fatal(err)
	}
	lines, _ := store.ListBankTransactions(ctx, env.store.DB(), store.ListTransactionsOptions{AccountID: accountID})
	lineID := strconvItoa(lines[0].ID)

	// A refused submit: GST larger than the amount.
	rec := env.uploadExpense("/expenses", url.Values{
		"csrf_token":        {csrf},
		"description":       {"BUNNINGS 4021"},
		"spent_on":          {"2026-08-03"},
		"amount":            {"126.80"},
		"gst":               {"200.00"},
		"match_transaction": {lineID},
		"match_amount":      {"126.80"},
		"match_date":        {"3 Aug 2026"},
		"match_description": {"BUNNINGS 4021"},
	}, cookies, "", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an oversized GST = %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `name="match_transaction" value="`+lineID+`"`) {
		t.Fatal("the refused form lost the bank-line link (F3): a retry would record an unmatched expense")
	}
	if !strings.Contains(body, "Record and match") {
		t.Error("the refused form no longer says it will match")
	}
	if n, _ := store.ListExpenses(ctx, env.store.DB(), store.ExpenseFilters{}); len(n) != 0 {
		t.Errorf("a refused submit created %d expenses", len(n))
	}
}

// TestAnOversizedUploadBodyIsRefusedBeforeItIsRead is the review's F1 pinned.
//
// ParseMultipartForm's argument is memory, not total bytes, so without MaxBytesReader the
// whole body is read and spooled to the temp directory before any size check. The
// assertion is therefore on how much of the body the handler actually *read*, not on the
// status code: the store's own 10 MiB check refuses the receipt either way, so a status
// assertion would pass with no cap at all (verified — it did).
//
// This is the shape the review used, and it is the only shape that can fail when the cap
// is removed.
func TestAnOversizedUploadBodyIsRefusedBeforeItIsRead(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf_token", csrf)
	_ = mw.WriteField("description", "huge")
	_ = mw.WriteField("spent_on", "2026-08-10")
	_ = mw.WriteField("amount", "10.00")
	fw, err := mw.CreateFormFile("receipt", "big.pdf")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("A"), 24<<20)...))
	_ = mw.Close()

	total := body.Len()
	if total <= maxRequestBody {
		t.Fatalf("the test body (%d) is not over the cap (%d)", total, maxRequestBody)
	}

	counter := &countingReader{r: bytes.NewReader(body.Bytes())}
	req := httptest.NewRequest(http.MethodPost, "/expenses", counter)
	req.ContentLength = int64(total)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Origin", testBaseURL)
	req.RemoteAddr = "203.0.113.9:54321"
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	env.Handler().ServeHTTP(rec, req)

	if rec.Code == http.StatusSeeOther {
		t.Fatal("an oversized body was accepted")
	}
	if n, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{}); len(n) != 0 {
		t.Errorf("an oversized upload created %d expenses", len(n))
	}
	// The point: the handler stopped reading near the cap instead of swallowing the body.
	if counter.n > maxRequestBody+(1<<20) {
		t.Errorf("the handler read %d bytes of a %d-byte body before refusing; the middleware cap is not bounding the read", counter.n, total)
	}
}

// countingReader counts what was actually read from the request body.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// TestATamperedReceiptIsNotServed is the review's F2 pinned: the recorded checksum is what
// makes a receipt a five-year record rather than a file.
func TestATamperedReceiptIsNotServed(t *testing.T) {
	dir := t.TempDir()
	env := newEnv(t, withDataDir(dir))
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.uploadExpense("/expenses", url.Values{
		"csrf_token": {csrf}, "description": {"Materials"},
		"spent_on": {"2026-08-10"}, "amount": {"50.00"},
	}, cookies, "r.pdf", minimalPDF())
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("upload = %d (%s)", rec.Code, rec.Body.String())
	}
	list, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	if len(list) != 1 || !list[0].HasReceipt() {
		t.Fatal("no receipt was stored")
	}
	key := list[0].ReceiptKey

	// The good bytes serve.
	if rec := env.do(http.MethodGet, "/receipts/"+key, nil, cookies); rec.Code != http.StatusOK {
		t.Fatalf("GET the untouched receipt = %d", rec.Code)
	}

	// Change the bytes on disk, as corruption or tampering would.
	path := filepath.Join(dir, "blobs", key+".bin")
	if err := os.WriteFile(path, append(minimalPDF(), []byte("TAMPERED")...), 0o600); err != nil {
		t.Fatal(err)
	}

	rec = env.do(http.MethodGet, "/receipts/"+key, nil, cookies)
	if rec.Code == http.StatusOK {
		t.Fatal("a tampered receipt was served as if it were the record (F2)")
	}
}

// TestAServedReceiptFilenameIsNotTheUploadedName is the review's F6.
func TestAServedReceiptFilenameIsNotTheUploadedName(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.uploadExpense("/expenses", url.Values{
		"csrf_token": {csrf}, "description": {"Materials"},
		"spent_on": {"2026-08-10"}, "amount": {"50.00"},
	}, cookies, "../../evil.pdf", minimalPDF())
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("upload = %d (%s)", rec.Code, rec.Body.String())
	}
	list, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{})
	key := list[0].ReceiptKey

	rec = env.do(http.MethodGet, "/receipts/"+key, nil, cookies)
	cd := rec.Header().Get("Content-Disposition")
	want := `attachment; filename="receipt-` + key[:8] + `.pdf"`
	if cd != want {
		t.Errorf("Content-Disposition = %q, want %q (the served name must come from the key, not the upload)", cd, want)
	}
	if strings.Contains(cd, "evil") {
		t.Error("the uploaded filename reached the Content-Disposition header")
	}
}

// TestAnEmptyReceiptIsReportedNotEmptyIsSilentlyDropped is the review's N-7.
//
// A chosen-but-empty file used to be treated as "no attachment": the expense saved without
// it and the page said nothing, so an owner who believed they had attached the receipt lost
// it with no way to tell.
func TestAnEmptyReceiptIsReportedNotSilentlyDropped(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	rec := env.uploadExpense("/expenses", url.Values{
		"csrf_token": {csrf}, "description": {"Materials"},
		"spent_on": {"2026-08-10"}, "amount": {"50.00"},
	}, cookies, "empty.pdf", []byte{})
	if rec.Code == http.StatusSeeOther {
		t.Fatal("an empty receipt was accepted as if it were an attachment")
	}
	if !strings.Contains(rec.Body.String(), "empty") {
		t.Errorf("the refusal does not say the file was empty: %q", rec.Body.String())
	}
	if n, _ := store.ListExpenses(context.Background(), env.store.DB(), store.ExpenseFilters{}); len(n) != 0 {
		t.Errorf("an empty receipt created %d expense rows", len(n))
	}
}
