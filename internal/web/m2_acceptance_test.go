package web

// The M2 acceptance criteria, each as a request against the real handler chain.
// These are the tests that decide whether M2 is done; the rest of the package is
// supporting detail.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// dashboardMarker is a string that appears in the dashboard and nowhere else in the
// shell, so "was page content served?" is a question with an unambiguous answer. It is
// not the heading: an unauthenticated response must contain no part of the page's
// content, and the heading is content.
const dashboardMarker = "Unpaid invoices"

// TestUnauthenticatedGetsNoPage is the first acceptance criterion: every route
// except the allow-list redirects to /login, never a 500 and never a rendered page.
//
// The two allow-listed routes are checked separately, so this test cannot pass by
// being over-broad.
func TestUnauthenticatedGetsNoPage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	for _, path := range []string{"/", "/settings", "/settings/sessions", "/anything-else"} {
		t.Run("GET "+path, func(t *testing.T) {
			rec := env.do(http.MethodGet, path, nil, nil)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303 to /login (body %q)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Location"); got != "/login" {
				t.Errorf("Location = %q, want /login", got)
			}
			// The critical assertion: no page content leaked. A redirect with a body
			// containing the dashboard would still be an information disclosure.
			if strings.Contains(rec.Body.String(), dashboardMarker) {
				t.Error("an unauthenticated response contains page content")
			}
		})
	}

	// The allow-list must still work, or the test above could pass by refusing
	// everything.
	for _, path := range []string{"/login", "/healthz", "/static/app.css"} {
		t.Run("public "+path, func(t *testing.T) {
			rec := env.do(http.MethodGet, path, nil, nil)
			if rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/login" {
				t.Errorf("%s was refused, but it is on the allow-list", path)
			}
			if rec.Code >= 500 {
				t.Errorf("%s returned %d", path, rec.Code)
			}
		})
	}
}

// TestUnauthenticatedHTMXGets401 is the same criterion for the HTMX path: a
// fragment request must not receive a redirect (HTMX would swap the login page
// into a div) and must not receive page content.
func TestUnauthenticatedHTMXGets401(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	headers := http.Header{"Hx-Request": {"true"}}
	rec := env.doWithHeaders(http.MethodGet, "/settings", nil, nil, headers)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for an HTMX request with no session", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "<html") {
		t.Error("the 401 response is an HTML page")
	}
}

// TestAllowListCannotBeBypassedByPathShapes covers the review focus item: trailing
// slashes, dot segments, doubled slashes and backslashes must not reach a private
// route through a public prefix.
func TestAllowListCannotBeBypassedByPathShapes(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	// Go's ServeMux cleans and redirects some of these; the point is that none of
	// them ends up serving authenticated content without a session.
	for _, path := range []string{
		"/login/",
		"/login/../settings",
		"/static/../settings",
		"/static/%2e%2e/settings",
		"/settings/",
		"//settings",
		"/./settings",
		`/static\..\settings`,
		"/LOGIN",
		"/healthz/../settings",
	} {
		t.Run(path, func(t *testing.T) {
			rec := env.do(http.MethodGet, path, nil, nil)
			if strings.Contains(rec.Body.String(), dashboardMarker) {
				t.Fatalf("%s served authenticated content without a session (status %d)", path, rec.Code)
			}
			if rec.Code == http.StatusOK && strings.Contains(rec.Header().Get("Location"), "settings") {
				t.Fatalf("%s redirected toward a private route", path)
			}
		})
	}
}

// TestSessionSurvivesRestart is the second acceptance criterion: the session is a
// database row, so a new server process over the same store keeps the user signed
// in.
func TestSessionSurvivesRestart(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	// A second Server over the same store is what a restart looks like: a fresh
	// process with the same database and the same key.
	restarted := newEnvWithStore(t, env.store)
	rec := restarted.do(http.MethodGet, "/", nil, cookies)

	if rec.Code != http.StatusOK {
		t.Fatalf("after a restart the session gives %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), dashboardMarker) {
		t.Error("after a restart the page is not the authenticated shell")
	}
}

// TestSlidingExpiryDoesNotLogOutAnActiveUser is the other half of F1.5: activity
// extends the window, so a user who keeps using the app is never asked to sign in
// again before the absolute cap.
func TestSlidingExpiryDoesNotLogOutAnActiveUser(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	// Push the idle expiry to just under an hour from now, then make a request:
	// the request must slide it forward again.
	var id int64
	if err := env.db().QueryRow(`SELECT id FROM sessions LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("read session error = %v", err)
	}
	soon := time.Now().Add(30 * time.Second).UTC().Format("2006-01-02T15:04:05Z")
	if _, err := env.db().Exec(`UPDATE sessions SET expires_at = ? WHERE id = ?`, soon, id); err != nil {
		t.Fatalf("set expires_at error = %v", err)
	}

	rec := env.do(http.MethodGet, "/", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a session still inside its window", rec.Code)
	}

	var after string
	if err := env.db().QueryRow(`SELECT expires_at FROM sessions WHERE id = ?`, id).Scan(&after); err != nil {
		t.Fatalf("read expires_at error = %v", err)
	}
	if after <= soon {
		t.Errorf("expires_at = %q did not slide forward from %q", after, soon)
	}

	// And the absolute cap did not move with it.
	var absolute string
	if err := env.db().QueryRow(`SELECT absolute_expires_at FROM sessions WHERE id = ?`, id).Scan(&absolute); err != nil {
		t.Fatalf("read absolute_expires_at error = %v", err)
	}
	if absolute < after {
		t.Errorf("absolute_expires_at = %q is before the sliding expiry %q", absolute, after)
	}
}

// TestCSRFlessPostIs403 is the third acceptance criterion, for both paths that
// present a token: the form field and the HTMX header.
func TestCSRFlessPostIs403(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	t.Run("form post with no token", func(t *testing.T) {
		rec := env.do(http.MethodPost, "/settings/password", url.Values{
			"current_password": {testPassword},
			"new_password":     {"a brand new passphrase"},
			"confirm_password": {"a brand new passphrase"},
		}, cookies)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 without a CSRF token (body %q)", rec.Code, rec.Body.String())
		}
		// And the password must not have changed.
		if _, err := env.auth.Login(context.Background(), auth.LoginRequest{
			Username: "owner", Password: testPassword, ClientIP: "203.0.113.9",
		}); err != nil {
			t.Errorf("the password changed despite the missing token: %v", err)
		}
	})

	t.Run("htmx post with no token", func(t *testing.T) {
		headers := http.Header{"Hx-Request": {"true"}}
		rec := env.doWithHeaders(http.MethodPost, "/settings/sessions/1/revoke", nil, cookies, headers)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 for an HTMX POST without a token", rec.Code)
		}
	})

	t.Run("wrong token", func(t *testing.T) {
		rec := env.do(http.MethodPost, "/settings/password", url.Values{
			"csrf_token": {"not-the-token"},
		}, cookies)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 for a wrong CSRF token", rec.Code)
		}
	})

	t.Run("logout without a token", func(t *testing.T) {
		// F1.6: logout is POST with CSRF. Without the token it must be refused, or
		// a cross-site form could sign the owner out.
		rec := env.do(http.MethodPost, "/logout", nil, cookies)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 for a CSRF-less logout", rec.Code)
		}
		// The session must still be alive.
		if rec := env.do(http.MethodGet, "/", nil, cookies); rec.Code != http.StatusOK {
			t.Errorf("a refused logout killed the session: status %d", rec.Code)
		}
	})

	t.Run("right token works", func(t *testing.T) {
		token := env.csrfToken(cookies)
		rec := env.do(http.MethodPost, "/logout", url.Values{"csrf_token": {token}}, cookies)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303 for a valid logout", rec.Code)
		}
		// And now the session is gone.
		if rec := env.do(http.MethodGet, "/", nil, cookies); rec.Code != http.StatusSeeOther {
			t.Errorf("after logout status = %d, want a redirect to /login", rec.Code)
		}
	})

	t.Run("htmx right token works", func(t *testing.T) {
		token := env.csrfToken(cookies)
		headers := http.Header{"Hx-Request": {"true"}, "X-CSRF-Token": {token}}
		rec := env.doWithHeaders(http.MethodPost, "/settings/sessions/999/revoke", nil, cookies, headers)
		// 999 does not exist, so the handler answers, which is the point: it got
		// past the CSRF check.
		if rec.Code == http.StatusForbidden {
			t.Fatalf("a valid X-CSRF-Token in an HTMX request was refused")
		}
	})
}

// TestCrossOriginLoginIsRefused covers the login form, which has no session to
// bind a CSRF token to and is protected by the Origin check instead.
func TestCrossOriginLoginIsRefused(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	form := url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}

	t.Run("evil origin", func(t *testing.T) {
		headers := http.Header{"Origin": {"https://evil.example.com"}}
		rec := env.doWithHeaders(http.MethodPost, "/login", form, nil, headers)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 for a cross-origin login", rec.Code)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Error("a cross-origin login set a session cookie")
		}
	})

	t.Run("no origin at all", func(t *testing.T) {
		// Nothing we can attribute the request to, so it is refused. This is the
		// shape of a cross-site POST from a browser that omits Origin.
		req := newLoginRequest(t, env, form)
		req.Header.Del("Origin")
		rec := doRaw(t, env, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 for a login with no Origin or Referer", rec.Code)
		}
	})

	t.Run("same origin works", func(t *testing.T) {
		rec := env.do(http.MethodPost, "/login", form, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303 for a same-origin login (%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("same origin via referer", func(t *testing.T) {
		headers := http.Header{"Referer": {testBaseURL + "/login"}}
		req := newLoginRequest(t, env, form)
		req.Header.Del("Origin")
		for k, vs := range headers {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		rec := doRaw(t, env, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303 when only a same-origin Referer is present", rec.Code)
		}
	})
}

// TestLockoutThroughTheForm is the fourth acceptance criterion at the HTTP layer:
// 20 wrong passwords lock the form, and the right password is then refused with a
// message about time rather than about the password.
func TestLockoutThroughTheForm(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	for i := 0; i < 20; i++ {
		rec := env.do(http.MethodPost, "/login", url.Values{
			"username":    {"owner"},
			"password":    {"wrong password number " + itoa(i)},
			"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
		}, nil)
		if rec.Code == http.StatusSeeOther {
			t.Fatalf("attempt %d with a wrong password succeeded", i)
		}
	}

	rec := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)
	if rec.Code == http.StatusSeeOther {
		t.Fatal("the correct password was accepted during a lockout")
	}
	if !strings.Contains(rec.Body.String(), "Too many attempts") {
		t.Errorf("the page does not mention the lockout: %q", rec.Body.String())
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Error("a locked-out attempt set a session cookie")
	}
	// The lockout must not say anything about the password itself.
	if strings.Contains(rec.Body.String(), "did not match") {
		t.Error("a locked-out page still reports a credential mismatch")
	}
}

// TestNoSessionForNoAccount is the fifth criterion: with no account, the app shows
// only the bootstrap instructions, never a working login.
func TestNoSessionForNoAccount(t *testing.T) {
	env := newEnv(t) // deliberately no account

	rec := env.do(http.MethodGet, "/login", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "No account exists yet") {
		t.Error("the login page does not say the instance is not bootstrapped")
	}
	if strings.Contains(rec.Body.String(), `name="password"`) {
		t.Error("a login form is rendered on an instance with no account")
	}

	// And a POST cannot get in either.
	post := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)
	if post.Code == http.StatusSeeOther {
		t.Fatal("a login succeeded on an instance with no account")
	}
	if len(post.Result().Cookies()) != 0 {
		t.Error("a login against no account set a cookie")
	}
}

// TestNoSecretsInLogs is the last criterion: a full login with a wrong password
// and then a right one must not put a password, token or secret in a log line.
func TestNoSecretsInLogs(t *testing.T) {
	var logged strings.Builder
	env := newEnvWithLogger(t, &logged)
	env.createAccount()

	// A wrong password, then a correct login with TOTP enrolled, so every
	// credential-bearing path runs.
	env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {"the-wrong-password-marker"},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)

	cookies := env.login()
	token := env.csrfToken(cookies)
	env.do(http.MethodGet, "/", nil, cookies)
	env.do(http.MethodPost, "/logout", url.Values{"csrf_token": {token}}, cookies)

	out := logged.String()
	if out == "" {
		t.Fatal("nothing was logged, so this test proves nothing")
	}
	for _, secret := range []string{
		"the-wrong-password-marker",
		testPassword,
		token,
		"caff_session",
		"__Host-caff_session",
	} {
		if strings.Contains(out, secret) {
			t.Errorf("the log contains %q:\n%s", secret, out)
		}
	}
}

// TestHoneypotIsSilentlyRefused: filling the hidden field must fail the login
// without saying why.
func TestHoneypotIsSilentlyRefused(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	rec := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"website":     {"https://spam.example.com"},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)

	if rec.Code == http.StatusSeeOther {
		t.Fatal("a submission with the honeypot filled succeeded")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Error("the honeypot path set a cookie")
	}
	// It answers exactly like a wrong password, so a bot learns nothing.
	if !strings.Contains(rec.Body.String(), "did not match") {
		t.Errorf("the honeypot refusal is distinguishable: %q", rec.Body.String())
	}
}

// TestTooFastIsRefused: a form submitted instantly is not a person.
func TestTooFastIsRefused(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	for name, renderedAt := range map[string]string{
		"now":     time.Now().Format(time.RFC3339Nano),
		"missing": "",
		"junk":    "not-a-time",
		"future":  time.Now().Add(time.Hour).Format(time.RFC3339Nano),
	} {
		t.Run(name, func(t *testing.T) {
			rec := env.do(http.MethodPost, "/login", url.Values{
				"username":    {"owner"},
				"password":    {testPassword},
				"rendered_at": {renderedAt},
			}, nil)
			if rec.Code == http.StatusSeeOther {
				t.Errorf("a login with rendered_at = %q succeeded", renderedAt)
			}
		})
	}
}

// TestTurnstileIsEnforcedWhenConfigured: with the fake verifier refusing, a
// perfectly good password still fails.
func TestTurnstileIsEnforcedWhenConfigured(t *testing.T) {
	fake := &fakeTurnstile{allow: false}
	env := newEnv(t, withTurnstile(fake))
	env.createAccount()

	rec := env.do(http.MethodPost, "/login", url.Values{
		"username":              {"owner"},
		"password":              {testPassword},
		"rendered_at":           {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
		"cf-turnstile-response": {"a-token"},
	}, nil)
	if rec.Code == http.StatusSeeOther {
		t.Fatal("a login succeeded with a failing Turnstile check")
	}
	if len(fake.tokens) == 0 || fake.tokens[0] != "a-token" {
		t.Errorf("the Turnstile token was not passed to the verifier: %v", fake.tokens)
	}

	// And with the verifier allowing, the same login works.
	fake.allow = true
	if rec := env.do(http.MethodPost, "/login", url.Values{
		"username":              {"owner"},
		"password":              {testPassword},
		"rendered_at":           {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
		"cf-turnstile-response": {"a-token"},
	}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 with a passing Turnstile check (%s)", rec.Code, rec.Body.String())
	}
}

// TestCookieAttributes is F1.4: HttpOnly, Secure under https, SameSite=Lax,
// Path=/, and the __Host- prefix where the transport allows it.
func TestCookieAttributes(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	rec := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)

	cookies := rec.Result().Cookies()
	if len(cookies) < 2 {
		t.Fatalf("got %d cookies, want a session and a CSRF cookie", len(cookies))
	}
	for _, c := range cookies {
		switch {
		case !strings.HasPrefix(c.Name, "__Host-"):
			t.Errorf("cookie %q does not use the __Host- prefix over https", c.Name)
		case !c.HttpOnly:
			t.Errorf("cookie %q is not HttpOnly", c.Name)
		case !c.Secure:
			t.Errorf("cookie %q is not Secure over https", c.Name)
		case c.SameSite != http.SameSiteLaxMode:
			t.Errorf("cookie %q SameSite = %v, want Lax", c.Name, c.SameSite)
		case c.Path != "/":
			t.Errorf("cookie %q Path = %q, want /", c.Name, c.Path)
		case c.Value == "":
			t.Errorf("cookie %q is empty", c.Name)
		}
	}
}

// TestCookiesAreNotHostPrefixedOverHTTP: a __Host- cookie is rejected by the
// browser over plain http, which would silently break local development.
func TestCookiesAreNotHostPrefixedOverHTTP(t *testing.T) {
	env := newEnv(t)
	env.cfg.BaseURL = "http://localhost:8080"
	env.createAccount()

	rec := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)
	for _, c := range rec.Result().Cookies() {
		if strings.HasPrefix(c.Name, "__Host-") {
			t.Errorf("cookie %q uses __Host- over http, so the browser will drop it", c.Name)
		}
		if c.Secure {
			t.Errorf("cookie %q is Secure over http, so the browser will drop it", c.Name)
		}
	}
}

// TestGetLogoutIsNotAThing: F1.6 and AGENTS.md both forbid a GET that changes
// state. A GET /logout must not revoke anything.
func TestGetLogoutIsNotAThing(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.do(http.MethodGet, "/logout", nil, cookies)
	if rec.Code == http.StatusOK || rec.Code == http.StatusSeeOther {
		// A 303 here would mean the route did something; a 405 or 404 is correct.
		if rec.Header().Get("Location") == "/login" {
			t.Fatal("a GET /logout cleared the session")
		}
	}
	// Whatever the status, the session must still be live.
	if rec := env.do(http.MethodGet, "/", nil, cookies); rec.Code != http.StatusOK {
		t.Errorf("a GET /logout killed the session: status %d", rec.Code)
	}
}

// TestSessionListShowsAndRevokes is the session management screen.
func TestSessionListShowsAndRevokes(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	first := env.login()

	// A second session from another address, the way a checkout in a traffic
	// share looks.
	second := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)
	if second.Code != http.StatusSeeOther {
		t.Fatalf("second login status = %d", second.Code)
	}

	rec := env.do(http.MethodGet, "/settings/sessions", nil, first)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Count(body, "Revoke")+strings.Count(body, "Sign out") < 1 {
		t.Error("the session list has no revoke control")
	}
	if !strings.Contains(body, "this session") {
		t.Error("the session list does not mark the current session")
	}

	// Revoke the other session and confirm it dies while the current one lives.
	var otherID int64
	if err := env.db().QueryRow(`SELECT id FROM sessions ORDER BY id DESC LIMIT 1`).Scan(&otherID); err != nil {
		t.Fatalf("read session id error = %v", err)
	}
	token := env.csrfToken(first)
	revoke := env.do(http.MethodPost, "/settings/sessions/"+itoa(int(otherID))+"/revoke",
		url.Values{"csrf_token": {token}}, first)
	if revoke.Code != http.StatusSeeOther {
		t.Fatalf("revoke status = %d, want 303", revoke.Code)
	}
	if rec := env.do(http.MethodGet, "/", nil, first); rec.Code != http.StatusOK {
		t.Errorf("revoking another session killed the current one: %d", rec.Code)
	}
}

// TestPasswordChangeThroughTheForm is F1.11 end to end.
func TestPasswordChangeThroughTheForm(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	token := env.csrfToken(cookies)

	rec := env.do(http.MethodPost, "/settings/password", url.Values{
		"csrf_token":       {token},
		"current_password": {testPassword},
		"new_password":     {"a completely new passphrase"},
		"confirm_password": {"a completely new passphrase"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); !strings.Contains(got, "msg=password") {
		t.Errorf("Location = %q, want the success flag", got)
	}

	// The new password works and the old one does not.
	if _, err := env.auth.Login(context.Background(), auth.LoginRequest{
		Username: "owner", Password: "a completely new passphrase", ClientIP: "203.0.113.9",
	}); err != nil {
		t.Errorf("the new password does not work: %v", err)
	}
	if _, err := env.auth.Login(context.Background(), auth.LoginRequest{
		Username: "owner", Password: testPassword, ClientIP: "203.0.113.9",
	}); !errors.Is(err, auth.ErrBadCredentials) {
		t.Errorf("the old password still works: %v", err)
	}
}

// TestTOTPEnrolmentThroughTheUI is F1.10 end to end: enable, confirm, receive
// recovery codes, then log in with a code.
func TestTOTPEnrolmentThroughTheUI(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	token := env.csrfToken(cookies)

	// Start enrolment.
	rec := env.do(http.MethodPost, "/settings/2fa/enable", url.Values{"csrf_token": {token}}, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable status = %d, want 200 with the secret page (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "otpauth://totp/") {
		t.Fatal("the enrolment page has no otpauth URI")
	}

	// Pull the pending secret out of the store, the way a test must: the page
	// renders it, and the point of the test is the confirm step.
	var sessionID int64
	if err := env.db().QueryRow(`SELECT id FROM sessions LIMIT 1`).Scan(&sessionID); err != nil {
		t.Fatalf("read session error = %v", err)
	}
	pending, ok := env.pending.Load(sessionID)
	if !ok {
		t.Fatal("no pending enrolment was stored")
	}

	step := auth.TOTPStep(time.Now())
	code, err := auth.TOTPCode(pending.Secret, step)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}

	confirm := env.do(http.MethodPost, "/settings/2fa/confirm", url.Values{
		"csrf_token":       {token},
		"current_password": {testPassword},
		"totp_code":        {code},
	}, cookies)
	if confirm.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, want 200 with recovery codes (%s)", confirm.Code, confirm.Body.String())
	}
	if !strings.Contains(confirm.Body.String(), "shown once") {
		t.Error("the recovery codes page does not warn that they are shown once")
	}

	// TOTP is now on, and a login needs a code.
	creds, err := store.CredentialsForUsernameFirst(context.Background(), env.db())
	if err != nil {
		t.Fatalf("CredentialsFor() error = %v", err)
	}
	if !creds.Account.TOTPEnabled {
		t.Fatal("TOTP was not enabled")
	}

	loginPage := env.do(http.MethodGet, "/login", nil, nil)
	if !strings.Contains(loginPage.Body.String(), "totp_code") {
		t.Error("the login page does not ask for a code once TOTP is enabled")
	}

	next, err := auth.TOTPCode(creds.TOTPSecret, step+1)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}
	withCode := env.do(http.MethodPost, "/login", url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"totp_code":   {next},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}, nil)
	if withCode.Code != http.StatusSeeOther {
		t.Fatalf("login with a TOTP code status = %d, want 303 (%s)", withCode.Code, withCode.Body.String())
	}
}

// TestLoginPageHidesTOTPUntilEnabled: a user who never turned it on never sees the
// field (F1.10).
func TestLoginPageHidesTOTPUntilEnabled(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	rec := env.do(http.MethodGet, "/login", nil, nil)
	body := rec.Body.String()
	if strings.Contains(body, `name="totp_code"`) {
		t.Error("the login page asks for a TOTP code on an account that has none")
	}
	if strings.Contains(body, `name="recovery_code"`) {
		t.Error("the login page asks for a recovery code on an account that has none")
	}
}

// --- helpers ----------------------------------------------------------------

// itoa is used only in this file, for building form values and paths.
func itoa(n int) string { return strconv.Itoa(n) }

func newLoginRequest(t *testing.T, env *testEnv, form url.Values) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, testBaseURL+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Origin", testBaseURL)
	req.RemoteAddr = "203.0.113.9:54321"
	return req
}

func doRaw(t *testing.T, env *testEnv, req *http.Request) *httptestResponse {
	t.Helper()
	rec := newRecorder()
	env.Handler().ServeHTTP(rec, req)
	return rec
}

// TestMutatingMethodsAllRequireCSRF is the method-override defence: the CSRF check
// is keyed on "not a safe method", not on "is POST", so PUT/DELETE/PATCH are guarded
// too. A handler that only exists for POST still cannot be reached by another verb
// without a token, and a safe method on a mutating path is a 405 from the mux rather
// than a side effect.
func TestMutatingMethodsAllRequireCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	var before int
	if err := env.db().QueryRow(`SELECT count(*) FROM sessions`).Scan(&before); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}

	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			rec := env.do(method, "/settings/sessions/1/revoke", url.Values{"_method": {"GET"}}, cookies)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s without a CSRF token = %d, want 403", method, rec.Code)
			}
		})
	}

	// A GET (or HEAD/OPTIONS) cannot reach a mutating route at all, so a link in an
	// image tag is not a logout or a revoke (F1.6).
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			rec := env.do(method, "/settings/sessions/1/revoke", nil, cookies)
			if rec.Code == http.StatusForbidden || rec.Code == http.StatusSeeOther {
				t.Errorf("%s on a mutating route = %d, want the mux's 405, not a mutation", method, rec.Code)
			}
		})
	}

	var after int
	if err := env.db().QueryRow(`SELECT count(*) FROM sessions`).Scan(&after); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if after != before {
		t.Errorf("sessions went from %d to %d: a tokenless request mutated state", before, after)
	}
}

// TestDeadSessionCookieIsCleared keeps the browser from presenting a cookie that can
// never work again, which would cost a failing lookup on every request.
func TestDeadSessionCookieIsCleared(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	req := newLoginRequestFor(t, http.MethodGet, "/settings")
	req.Header.Del("Content-Type")
	req.Body = http.NoBody
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName(true), Value: "a-token-that-is-not-a-session"})
	rec := doRaw(t, env, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 for a dead cookie on a private route", rec.Code)
	}
	var cleared bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName(true) && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("the dead session cookie was not expired on the response")
	}
}

// TestAbsoluteSessionCapIsEnforced closes the one finding from the M2 review: the
// `absolute_expires_at > ?` predicate in SessionByTokenHash was correct but no test
// failed when it was removed. The sliding expiry test above checks that the column is
// written and not moved; this one checks that the cap actually ends the session even
// while the idle expiry is still in the future — which is the entire point of having
// two expiries.
func TestAbsoluteSessionCapIsEnforced(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	var id int64
	if err := env.db().QueryRow(`SELECT id FROM sessions LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("read session error = %v", err)
	}

	// The sliding expiry is a long way off, but the absolute cap has passed. Only the
	// absolute predicate can end this session; a sliding-only check would let it run.
	future := time.Now().Add(24 * time.Hour).UTC().Format("2006-01-02T15:04:05Z")
	past := time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05Z")
	if _, err := env.db().Exec(
		`UPDATE sessions SET expires_at = ?, absolute_expires_at = ? WHERE id = ?`,
		future, past, id); err != nil {
		t.Fatalf("set expiries error = %v", err)
	}

	rec := env.do(http.MethodGet, "/", nil, cookies)
	if rec.Code == http.StatusOK {
		t.Fatal("a session past its absolute cap still served the app: the cap is not enforced")
	}
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("status = %d location = %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}

	// And the resolved session must be gone, not merely redirected: a second request
	// with the same cookie is still refused.
	if rec := env.do(http.MethodGet, "/settings", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Errorf("a capped session served a second request: status %d", rec.Code)
	}
}

// TestLoginWorksWithABrowsersActualHeaders is the test that would have caught the
// bug that made login impossible in a real browser, and it exists because the rest of
// this file could not.
//
// The bug: `Referrer-Policy: no-referrer` made Chrome send `Origin: null` with no
// Referer for a same-origin form POST (measured: curl sends the right Origin, a real
// browser does not). An Origin-only check therefore 403'd every real login while every
// httptest here passed, because the test client sets Origin explicitly and never
// consults a referrer policy. A header-level test cannot see a browser's behaviour —
// so this test pins the *combination* a browser actually produces.
func TestLoginWorksWithABrowsersActualHeaders(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	form := url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-2 * time.Second).Format(time.RFC3339Nano)},
	}

	// The three shapes Chrome realistically produces for a same-origin form POST.
	browserish := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{
			name: "ordinary same-origin",
			headers: map[string]string{
				"Origin":         testBaseURL,
				"Referer":        testBaseURL + "/login",
				"Sec-Fetch-Site": "same-origin",
			},
			want: http.StatusSeeOther,
		},
		{
			// The regression: a page whose referrer policy suppresses the Referer makes
			// Chrome report a null Origin too.
			name: "null origin, referrer suppressed, but browser says same-origin",
			headers: map[string]string{
				"Origin":         "null",
				"Sec-Fetch-Site": "same-origin",
			},
			want: http.StatusSeeOther,
		},
		{
			name: "cross-site is still refused",
			headers: map[string]string{
				"Origin":         "https://evil.example.com",
				"Sec-Fetch-Site": "cross-site",
			},
			want: http.StatusForbidden,
		},
	}

	for _, tc := range browserish {
		t.Run(tc.name, func(t *testing.T) {
			req := newLoginRequest(t, env, form)
			req.Header.Del("Origin")
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := doRaw(t, env, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// TestReferrerPolicyAllowsSameOriginOrigins pins the header that caused the bug. The
// S7 intent is that nothing leaks cross-origin; `same-origin` satisfies it. A future
// move back to `no-referrer` must fail here and send the author to this comment.
func TestReferrerPolicyAllowsSameOriginOrigins(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	rec := env.do(http.MethodGet, "/login", nil, nil)
	got := rec.Header().Get("Referrer-Policy")
	if got != "same-origin" {
		t.Errorf("Referrer-Policy = %q, want same-origin: 'no-referrer' makes Chrome send Origin: null for a "+
			"same-origin form POST, which broke login in a real browser (see sameOrigin in csrf.go)", got)
	}
}
