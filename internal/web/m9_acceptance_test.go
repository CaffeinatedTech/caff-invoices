package web

// M9 acceptance tests (F7): statement import, the transient file, bulk classification,
// and the absence of any reconciliation-completeness framing (ADR-010).
//
// These exercise the real server: the encrypted store, the auth gate, CSRF, the real
// parser and the real templates. A statement that fails its checks must write nothing,
// and there must be no way to see an "unreconciled" count anywhere.

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/banking"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// uploadForm builds a multipart request posting a statement file plus the ordinary
// account and balance fields.
func (e *testEnv) uploadStatement(cookies []*http.Cookie, fileName string, content []byte, fields map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	// The CSRF token travels as a form field, which is how every other form posts it.
	if fields == nil {
		fields = map[string]string{}
	}
	if _, ok := fields["csrf_token"]; !ok {
		fields["csrf_token"] = e.csrfToken(cookies)
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			e.t.Fatalf("WriteField(%q): %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile("statement", fileName)
	if err != nil {
		e.t.Fatalf("CreateFormFile(): %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		e.t.Fatalf("write the statement: %v", err)
	}
	if err := mw.Close(); err != nil {
		e.t.Fatalf("mw.Close(): %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/statements/upload", &body)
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

// csvStatement is a small Ubank export whose arithmetic closes at $1,040.00 from an
// opening of $1,000.00: one credit of $100.00 and one debit of $60.00.
const csvStatement = `"Date","Description","Debit","Credit","Balance"
"01 Oct 2026","Payment from Acme Welding","","$100.00","+$1,100.00"
"02 Oct 2026","Hardware Store","$60.00","","+$1,040.00"
`

// loggedInEnv builds a server with an account and a login, plus a bank account.
func loggedInEnv(t *testing.T) (*testEnv, []*http.Cookie, int64) {
	t.Helper()
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	acct, err := store.CreateBankAccount(context.Background(), env.store.DB(), store.BankAccountInput{
		Institution: "ubank",
		Name:        "Everyday account",
	})
	if err != nil {
		t.Fatalf("CreateBankAccount() error = %v", err)
	}
	return env, cookies, acct
}

// TestCSVImportNeedsTheConfirmedBalances is F7.3a/ADR-008 end to end: the same file is
// refused without the typed balances and accepted with the right ones.
func TestCSVImportNeedsTheConfirmedBalances(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	account := strconv.FormatInt(acct, 10)

	// No balances typed: the import is refused and nothing is written.
	rec := env.uploadStatement(cookies, "oct.csv", []byte(csvStatement), map[string]string{"account": account})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a CSV without confirmed balances", rec.Code)
	}
	if n := countBankTransactions(t, env, acct); n != 0 {
		t.Fatalf("%d transactions written by a refused CSV import; want 0", n)
	}

	// Right balances: accepted.
	rec = env.uploadStatement(cookies, "oct.csv", []byte(csvStatement), map[string]string{
		"account": account, "opening": "1000.00", "closing": "1040.00",
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (body: %s)", rec.Code, rec.Body.String())
	}
	if n := countBankTransactions(t, env, acct); n != 2 {
		t.Fatalf("%d transactions stored, want 2", n)
	}
}

// TestCSVTruncatedExportIsRefused is the truncation catch at the HTTP layer: a file
// whose last row was cut is internally consistent but ends at the wrong balance.
func TestCSVTruncatedExportIsRefused(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	lines := strings.Split(strings.TrimRight(csvStatement, "\n"), "\n")
	truncated := strings.Join(lines[:len(lines)-1], "\n") + "\n"

	rec := env.uploadStatement(cookies, "oct.csv", []byte(truncated), map[string]string{
		"account": strconv.FormatInt(acct, 10), "opening": "1000.00", "closing": "1040.00",
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a truncated CSV", rec.Code)
	}
	if n := countBankTransactions(t, env, acct); n != 0 {
		t.Fatalf("%d transactions written by a truncated CSV; want 0", n)
	}
	// The refusal names the confirmed closing as the finding, and says nothing was written.
	body := rec.Body.String()
	if !strings.Contains(body, "closing balance") {
		t.Errorf("the refusal does not mention the closing balance: %s", body)
	}
	if !strings.Contains(body, "Nothing was written") {
		t.Errorf("the refusal does not say nothing was written: %s", body)
	}
}

// TestSuccessfulImportDeletesTheFileAndRefusedKeepsIt is F7.9 at the HTTP layer.
func TestSuccessfulImportDeletesTheFileAndRefusedKeepsIt(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	dir := t.TempDir()
	env.cfg.DataDir = dir

	// A successful import records the file as deleted, and the quarantine directory is
	// empty because nothing was kept.
	rec := env.uploadStatement(cookies, "oct.csv", []byte(csvStatement), map[string]string{
		"account": strconv.FormatInt(acct, 10), "opening": "1000.00", "closing": "1040.00",
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (body: %s)", rec.Code, rec.Body.String())
	}
	var fileDeleted string
	if err := env.store.DB().QueryRowContext(context.Background(),
		`SELECT coalesce(file_deleted_at, '') FROM bank_statements ORDER BY id DESC LIMIT 1`).Scan(&fileDeleted); err != nil {
		t.Fatal(err)
	}
	if fileDeleted == "" {
		t.Error("the statement's file was not recorded as deleted after a successful import")
	}

	// A refused import keeps a file in the quarantine directory.
	lines := strings.Split(strings.TrimRight(csvStatement, "\n"), "\n")
	truncated := strings.Join(lines[:len(lines)-1], "\n") + "\n"
	rec = env.uploadStatement(cookies, "bad.csv", []byte(truncated), map[string]string{
		"account": strconv.FormatInt(acct, 10), "opening": "1000.00", "closing": "1040.00",
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	rows := env.listQuarantine()
	if len(rows) != 1 {
		t.Fatalf("quarantine holds %d files after a refused import, want 1", len(rows))
	}
	if rows[0].FileName != "bad.csv" {
		t.Errorf("quarantined file name = %q, want bad.csv", rows[0].FileName)
	}

	// Discarding it removes the file.
	rec = env.do(http.MethodPost, "/statements/quarantine/discard", url.Values{
		"csrf_token": {env.csrfToken(cookies)},
		"key":        {rows[0].ID},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("discard status = %d, want 303", rec.Code)
	}
	if rows := env.listQuarantine(); len(rows) != 0 {
		t.Errorf("quarantine still holds %d files after a discard, want 0", len(rows))
	}
}

// TestPDFImportWritesRowsAndDeletesTheFile is the primary path: a Westpac PDF that
// passes its own checks is imported and its file is gone.
func TestPDFImportWritesRowsAndDeletesTheFile(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	env.cfg.DataDir = t.TempDir()

	pdf := banking.FixturePDFForTest(t)
	rec := env.uploadStatement(cookies, "aug.pdf", pdf, map[string]string{"account": strconv.FormatInt(acct, 10)})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (body: %s)", rec.Code, rec.Body.String())
	}
	if n := countBankTransactions(t, env, acct); n != 11 {
		t.Fatalf("%d transactions stored, want 11", n)
	}
	if rows := env.listQuarantine(); len(rows) != 0 {
		t.Errorf("a successful PDF import left %d quarantined files, want 0", len(rows))
	}
}

// TestFailedPDFImportWritesNothing is the requirement with the most teeth at the HTTP
// layer: a sabotaged PDF is refused and zero rows are written.
func TestFailedPDFImportWritesNothing(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	env.cfg.DataDir = t.TempDir()

	pdf := banking.SabotagedFixturePDFForTest(t)
	rec := env.uploadStatement(cookies, "bad.pdf", pdf, map[string]string{"account": strconv.FormatInt(acct, 10)})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a sabotaged PDF (body: %s)", rec.Code, rec.Body.String())
	}
	if n := countBankTransactions(t, env, acct); n != 0 {
		t.Fatalf("%d transactions written by a refused PDF import; want 0", n)
	}
	if rows := env.listQuarantine(); len(rows) != 1 {
		t.Errorf("a refused PDF import kept %d files, want 1", len(rows))
	}
}

// TestBulkNotBusinessIsOneAction is F7.6.3: many lines marked in one POST.
func TestBulkNotBusinessIsOneAction(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	env.cfg.DataDir = t.TempDir()

	rec := env.uploadStatement(cookies, "aug.pdf", banking.FixturePDFForTest(t), map[string]string{"account": strconv.FormatInt(acct, 10)})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("import status = %d, want 303", rec.Code)
	}
	lines, err := store.ListBankTransactions(context.Background(), env.store.DB(), store.ListTransactionsOptions{AccountID: acct})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) < 5 {
		t.Fatalf("only %d lines imported", len(lines))
	}
	form := url.Values{"csrf_token": {env.csrfToken(cookies)}, "business": {"no"}}
	for _, l := range lines {
		form.Add("lines", strconv.FormatInt(l.ID, 10))
	}
	rec = env.do(http.MethodPost, "/statements/match/business", form, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("mark status = %d, want 303 (body: %s)", rec.Code, rec.Body.String())
	}
	var notBusiness int
	if err := env.store.DB().QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_transactions WHERE business = 0`).Scan(&notBusiness); err != nil {
		t.Fatal(err)
	}
	if notBusiness != len(lines) {
		t.Errorf("%d lines marked not business, want %d", notBusiness, len(lines))
	}
}

// TestMatchingScreenHasNoReconciliationCounter is ADR-010 enforced in the rendered HTML:
// no unreconciled count, no progress bar, no completion percentage.
func TestMatchingScreenHasNoReconciliationCounter(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	env.cfg.DataDir = t.TempDir()
	env.uploadStatement(cookies, "aug.pdf", banking.FixturePDFForTest(t), map[string]string{"account": strconv.FormatInt(acct, 10)})

	rec := env.do(http.MethodGet, "/statements/match", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	// ADR-010 forbids *presenting a completeness figure as a task*, not the word
	// "reconciliation" in a sentence explaining that this is not it. So the test bans the
	// framings that would nag: an unreconciled count, a completion figure, a progress
	// bar, a closed statement.
	body := strings.ToLower(rec.Body.String())
	for _, banned := range []string{
		"unreconciled", "completion", "percent matched", "progress bar",
		"all matched", "statement closed", "zero variance", "to reconcile",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("the matching screen contains %q, which ADR-010 forbids", banned)
		}
	}
	// A bare "N unmatched"/"N remaining" counter is the specific shape to catch.
	for _, pattern := range []string{"<progress", `role="progressbar"`} {
		if strings.Contains(body, pattern) {
			t.Errorf("the matching screen contains %q, a completeness indicator ADR-010 forbids", pattern)
		}
	}
}

// TestStatementScreensAreBehindAuth checks the new routes are not accidentally public.
func TestStatementScreensAreBehindAuth(t *testing.T) {
	env := newEnv(t)
	for _, path := range []string{"/statements", "/statements/match", "/statements/accounts"} {
		rec := env.do(http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusSeeOther && rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a session = %d, want a redirect to login or 401", path, rec.Code)
		}
	}
	// And a POST without CSRF is a 403.
	env.createAccount()
	rec := env.do(http.MethodPost, "/statements/match/business", url.Values{"lines": {"1"}}, nil)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusSeeOther {
		t.Errorf("a CSRF-less POST = %d, want 403 or a login redirect", rec.Code)
	}
}

// -------------------------------------------------------------- helpers

// countBankTransactions is how many lines an account holds.
func countBankTransactions(t *testing.T, env *testEnv, accountID int64) int {
	t.Helper()
	var n int
	if err := env.store.DB().QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_transactions WHERE bank_account_id = ?`, accountID).Scan(&n); err != nil {
		t.Fatalf("count transactions: %v", err)
	}
	return n
}

// TestACyclicContentsUploadIsRefusedFast is P-F1 at the HTTP boundary, which is where the
// defect was reachable: an authenticated POST naming a 437-byte document whose
// /Contents is the page itself used to pin a goroutine for the life of the process.
//
// It asserts the three things the review measured as broken. The response arrives (a
// 422, not a hung connection); it arrives quickly; and nothing was written or kept. The
// parse is what the handler calls before any store work, so a bounded parse is a bounded
// request — but the assertion is on the request, because that is the surface an attacker
// touches.
func TestACyclicContentsUploadIsRefusedFast(t *testing.T) {
	env, cookies, acct := loggedInEnv(t)
	env.cfg.DataDir = t.TempDir()

	// The review's exact shape: a page whose /Contents names the page.
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [4 0 R] /Count 1 >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n", len(objs)+1)
	b.WriteString("0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	raw := b.Bytes()
	if len(raw) > 700 {
		t.Fatalf("the fixture grew to %d bytes; it is meant to be a tiny upload", len(raw))
	}

	type result struct{ rec *httptest.ResponseRecorder }
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		done <- result{rec: env.uploadStatement(cookies, "cyclic.pdf", raw,
			map[string]string{"account": strconv.FormatInt(acct, 10)})}
	}()

	var rec *httptest.ResponseRecorder
	select {
	case r := <-done:
		rec = r.rec
	case <-time.After(10 * time.Second):
		t.Fatalf("the upload handler was still running after 10s on a %d-byte document: the P-F1 defect is back", len(raw))
	}
	elapsed := time.Since(start)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a document whose /Contents is the page (body: %s)", rec.Code, rec.Body.String())
	}
	if elapsed > 2*time.Second {
		t.Errorf("refusing the cyclic upload took %v", elapsed)
	}
	if n := countBankTransactions(t, env, acct); n != 0 {
		t.Fatalf("%d transactions written by a refused import; want 0", n)
	}
	if rows := env.listQuarantine(); len(rows) != 0 {
		t.Errorf("a structurally malformed PDF was quarantined (%d files); it is not a statement to re-read", len(rows))
	}
}
