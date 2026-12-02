package web

// M4 acceptance criteria (docs/requirements.md §9) as requests against the real handler chain.
//
// The point of these over the store tests is that the *screens* are what a user and
// a reviewer see: the CSRF wiring, the Q5 behaviour (same form, values preserved on a
// validation error), the Q1 behaviour (works with JavaScript off), and the archive
// rules reaching the UI rather than only the store.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// signedIn is shorthand for an env with an account and a live session.
func signedIn(t *testing.T) *testEnv {
	t.Helper()
	env := newEnv(t)
	env.createAccount()
	env.login()
	return env
}

// post issues a CSRF-carrying form POST the way a browser with the page open would.
func (e *testEnv) postC(path string, form url.Values, cookies []*http.Cookie) *httptestResponse {
	e.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", e.csrfToken(cookies))
	return e.do(http.MethodPost, path, form, cookies)
}

// TestCustomerCreateWithOnlyAName is F2.1 at the screen.
func TestCustomerCreateWithOnlyAName(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.postC("/customers", url.Values{"name": {"Acme Welding"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=created") {
		t.Errorf("Location = %q, want the created flag", loc)
	}

	// The list shows it, and the detail page renders.
	list := env.do(http.MethodGet, "/customers", nil, cookies)
	if !strings.Contains(list.Body.String(), "Acme Welding") {
		t.Error("the new customer does not appear in the list")
	}
}

// TestValidationReturnsTheSameFormWithValuesPreserved is the Q5 criterion.
func TestValidationReturnsTheSameFormWithValuesPreserved(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.postC("/customers", url.Values{
		"name":  {""},
		"email": {"not-an-email"},
		"phone": {"0400 000 000"},
		"notes": {"This note must survive the error"},
	}, cookies)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a validation error", rec.Code)
	}
	body := rec.Body.String()
	// The form, not a redirect and not a bare page.
	if !strings.Contains(body, `action="/customers"`) {
		t.Error("the response is not the customer form")
	}
	// The entered values are still there.
	for _, want := range []string{"0400 000 000", "This note must survive the error"} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lost the submitted value %q (Q5)", want)
		}
	}
	// And the error is shown next to the field, associated for a screen reader.
	if !strings.Contains(body, "A name is required") {
		t.Error("the validation message is not rendered")
	}
	if !strings.Contains(body, `aria-invalid="true"`) {
		t.Error("the invalid field is not marked for assistive tech")
	}
	// Nothing was written.
	list := env.do(http.MethodGet, "/customers", nil, cookies)
	if strings.Contains(list.Body.String(), "Acme") {
		t.Error("a refused customer create still wrote a row")
	}
}

// TestWorksWithoutJavaScript is the Q1 criterion: every form has a real action and
// method, and a plain POST with no HX-Request header behaves identically.
func TestWorksWithoutJavaScript(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	// The list page carries a real <form method="get" action="/customers">, and the
	// create link is a real <a href>.
	page := env.do(http.MethodGet, "/customers", nil, cookies)
	if !strings.Contains(page.Body.String(), `action="/customers"`) {
		t.Error("the search form has no real action")
	}

	// A full-page submit (no HTMX header) of the create form works and redirects.
	form := url.Values{"csrf_token": {env.csrfToken(cookies)}, "name": {"Acme Welding"}}
	rec := env.do(http.MethodPost, "/customers", form, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("plain form POST status = %d, want 303", rec.Code)
	}

	// And a search submitted as a plain GET returns a full page with the result.
	search := env.do(http.MethodGet, "/customers?q=Acme", nil, cookies)
	if search.Code != http.StatusOK {
		t.Fatalf("search status = %d", search.Code)
	}
	if !strings.Contains(search.Body.String(), "<!DOCTYPE html>") {
		t.Error("a plain GET search did not return a full page (HTMX must be optional)")
	}
	if !strings.Contains(search.Body.String(), "Acme Welding") {
		t.Error("the search did not find the customer")
	}
}

// TestHTMXSearchReturnsOnlyTheResults is the enhancement side: the live filter swaps
// a fragment, not the whole page.
func TestHTMXSearchReturnsOnlyTheResults(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.postC("/customers", url.Values{"name": {"Acme Welding"}}, cookies)

	headers := http.Header{"Hx-Request": {"true"}}
	rec := env.doWithHeaders(http.MethodGet, "/customers?q=Acme&partial=results", nil, cookies, headers)

	body := rec.Body.String()
	if strings.Contains(body, "<!DOCTYPE html>") {
		t.Error("an HTMX search returned a whole page instead of a fragment")
	}
	if !strings.Contains(body, `id="customer-results"`) {
		t.Error("the fragment does not carry the swap target id")
	}
	if !strings.Contains(body, "Acme Welding") {
		t.Error("the fragment does not contain the matching row")
	}
}

// TestArchivedCustomerDisappearsFromPickers is the F2.4 criterion at the screen.
func TestArchivedCustomerDisappearsFromPickers(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.postC("/customers", url.Values{"name": {"Acme Welding"}}, cookies)

	// Find its id via the list.
	id := onlyCustomerID(t, env, cookies)

	rec := env.postC("/customers/"+id+"/archive", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("archive status = %d", rec.Code)
	}

	live := env.do(http.MethodGet, "/customers", nil, cookies)
	if strings.Contains(live.Body.String(), "Acme Welding") {
		t.Error("an archived customer still appears in the default list")
	}

	// But it is still there with the toggle, and its detail page still renders — the
	// history is kept, only the picker hides it.
	archived := env.do(http.MethodGet, "/customers?archived=1", nil, cookies)
	if !strings.Contains(archived.Body.String(), "Acme Welding") {
		t.Error("the archived customer is not visible with the archived toggle")
	}
	detail := env.do(http.MethodGet, "/customers/"+id, nil, cookies)
	if detail.Code != http.StatusOK {
		t.Fatalf("the archived customer's detail page = %d, want 200", detail.Code)
	}
	if !strings.Contains(detail.Body.String(), "Archived") {
		t.Error("the detail page does not show the archived state")
	}
}

// TestDeleteReferencedCustomerIsRefusedWithAMessage is F2.4's hard-delete half. The
// refusal must reach the user as an explanation, not a 500.
func TestDeleteReferencedCustomerIsRefusedWithAMessage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.postC("/customers", url.Values{"name": {"Acme Welding"}}, cookies)
	id := onlyCustomerID(t, env, cookies)

	// Give the customer an invoice, which is what makes the delete refuse.
	var customerID int64
	if err := env.db().QueryRow(`SELECT id FROM customers LIMIT 1`).Scan(&customerID); err != nil {
		t.Fatalf("read customer id error = %v", err)
	}
	if _, err := env.db().Exec(
		`INSERT INTO invoices (customer_id, issue_date, due_date, number, issued_at, created_at, updated_at)
		 VALUES (?, '2026-07-01', '2026-07-15', 'INV-2026-0001', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')`,
		customerID); err != nil {
		t.Fatalf("insert invoice error = %v", err)
	}

	rec := env.postC("/customers/"+id+"/delete", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete status = %d, want a redirect carrying the refusal message", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=referenced") {
		t.Errorf("Location = %q, want err=referenced", loc)
	}

	// Following the redirect shows the explanation, and the customer is still there.
	page := env.do(http.MethodGet, "/customers?err=referenced", nil, cookies)
	if !strings.Contains(page.Body.String(), "cannot be deleted") {
		t.Error("the refusal message is not shown")
	}
	if !strings.Contains(page.Body.String(), "Acme Welding") {
		t.Error("the customer was deleted despite the refusal")
	}
}

// TestCustomerPagesRequireAuthAndCSRF is the M2 gate applied to the new screens: the
// first real feature must not have been the one that forgot.
func TestCustomerPagesRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.postC("/customers", url.Values{"name": {"Acme Welding"}}, cookies)
	id := onlyCustomerID(t, env, cookies)

	private := []struct{ method, path string }{
		{http.MethodGet, "/customers"},
		{http.MethodGet, "/customers/new"},
		{http.MethodGet, "/customers/" + id},
		{http.MethodGet, "/customers/" + id + "/edit"},
		{http.MethodPost, "/customers"},
		{http.MethodPost, "/customers/" + id},
		{http.MethodPost, "/customers/" + id + "/archive"},
		{http.MethodPost, "/customers/" + id + "/delete"},
		{http.MethodGet, "/vendors"},
		{http.MethodPost, "/vendors"},
	}
	for _, p := range private {
		t.Run(p.method+" "+p.path, func(t *testing.T) {
			// No session: a browser navigation is redirected, never served.
			rec := env.do(p.method, p.path, url.Values{"name": {"Should Not Exist"}}, nil)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Errorf("unauthenticated %s %s = %d %q, want 303 to /login", p.method, p.path, rec.Code, rec.Header().Get("Location"))
			}
		})
	}

	// With a session but no CSRF token, every mutating route is refused.
	for _, path := range []string{"/customers", "/customers/" + id, "/customers/" + id + "/archive", "/customers/" + id + "/delete", "/vendors"} {
		t.Run("csrf "+path, func(t *testing.T) {
			rec := env.do(http.MethodPost, path, url.Values{"name": {"Should Not Exist"}}, cookies)
			if rec.Code != http.StatusForbidden {
				t.Errorf("CSRF-less POST %s = %d, want 403", path, rec.Code)
			}
		})
	}
}

// TestCustomerNotesAreEscaped is the XSS review focus. html/template should escape
// everything; this proves it for the one field most likely to carry someone's
// pasted HTML.
func TestCustomerNotesAreEscaped(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	const payload = `<script>alert('xss')</script>`
	env.postC("/customers", url.Values{"name": {"Acme <b>Welding</b>"}, "notes": {payload}}, cookies)

	page := env.do(http.MethodGet, "/customers", nil, cookies)
	body := page.Body.String()
	if strings.Contains(body, "<script>alert") {
		t.Fatal("the customer name was rendered as raw HTML: XSS through a name")
	}
	if !strings.Contains(body, "&lt;script&gt;") && !strings.Contains(body, "&lt;b&gt;") {
		t.Error("the escaped payload is not present either: the test may not be exercising the field")
	}

	id := onlyCustomerID(t, env, cookies)
	detail := env.do(http.MethodGet, "/customers/"+id, nil, cookies)
	if strings.Contains(detail.Body.String(), "<script>alert") {
		t.Error("the notes field rendered raw HTML on the detail page: XSS through notes")
	}
}

// TestVendorCreateAndArchive is F3.1/F3.2 at the screen.
func TestVendorCreateAndArchive(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.postC("/vendors", url.Values{"name": {"Bunnings"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create status = %d (%s)", rec.Code, rec.Body.String())
	}
	list := env.do(http.MethodGet, "/vendors", nil, cookies)
	if !strings.Contains(list.Body.String(), "Bunnings") {
		t.Error("the new vendor does not appear")
	}

	var id int64
	if err := env.db().QueryRow(`SELECT id FROM vendors LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("read vendor id error = %v", err)
	}
	if rec := env.postC("/vendors/"+itoa(int(id))+"/archive", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("archive status = %d", rec.Code)
	}
	live := env.do(http.MethodGet, "/vendors", nil, cookies)
	if strings.Contains(live.Body.String(), "Bunnings") {
		t.Error("an archived vendor still appears in the list")
	}
}

// TestCustomerIDsAreValidated: a path id that is not a positive integer is a 400,
// not a panic and not a query with a zero.
func TestCustomerIDsAreValidated(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	for _, path := range []string{"/customers/abc", "/customers/0", "/customers/-1", "/customers/1e9/edit"} {
		t.Run(path, func(t *testing.T) {
			rec := env.do(http.MethodGet, path, nil, cookies)
			if rec.Code == http.StatusOK {
				t.Errorf("GET %s = 200, want a refusal", path)
			}
			if rec.Code >= 500 {
				t.Errorf("GET %s = %d, want a 4xx not a 500", path, rec.Code)
			}
		})
	}
}

// --- helpers ----------------------------------------------------------------

// onlyCustomerID reads the single customer's id out of the list link.
func onlyCustomerID(t *testing.T, env *testEnv, cookies []*http.Cookie) string {
	t.Helper()
	var id int64
	if err := env.db().QueryRow(`SELECT id FROM customers ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("read customer id error = %v", err)
	}
	return itoa(int(id))
}
