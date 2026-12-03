package web

// Unit tests for the small functions whose whole job is a security decision. Each
// was previously only exercised indirectly through a handler test, which passes
// while leaving the one input that matters untested: an attacker-controlled header,
// or a path the mux normalises differently from isPublic.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	webassets "github.com/CaffeinatedTech/caff-invoices/web"
)

// TestClientIP is the S8 test the review focus names directly: rate-limit bypass
// via X-Forwarded-For when the proxy is not trusted.
func TestClientIP(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		trustProxy bool
		want       string
	}{
		{
			name:       "no proxy: forwarded header is ignored",
			remoteAddr: "203.0.113.9:1234",
			headers:    map[string]string{"X-Forwarded-For": "1.2.3.4"},
			trustProxy: false,
			want:       "203.0.113.9",
		},
		{
			name:       "no proxy: X-Real-IP is ignored",
			remoteAddr: "203.0.113.9:1234",
			headers:    map[string]string{"X-Real-IP": "1.2.3.4"},
			trustProxy: false,
			want:       "203.0.113.9",
		},
		{
			name:       "no proxy: both ignored",
			remoteAddr: "203.0.113.9:1234",
			headers: map[string]string{
				"X-Forwarded-For": "1.2.3.4, 5.6.7.8",
				"X-Real-IP":       "9.9.9.9",
			},
			trustProxy: false,
			want:       "203.0.113.9",
		},
		{
			name:       "proxy: rightmost forwarded entry wins over client-supplied",
			remoteAddr: "10.0.0.1:1234",
			// The client sent 1.2.3.4; the proxy appended the real peer 203.0.113.9.
			headers:    map[string]string{"X-Forwarded-For": "1.2.3.4, 203.0.113.9"},
			trustProxy: true,
			want:       "203.0.113.9",
		},
		{
			name:       "proxy: a client-supplied entry to the left is not used",
			remoteAddr: "10.0.0.1:1234",
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.9, 10.0.0.1"},
			trustProxy: true,
			want:       "10.0.0.1",
		},
		{
			name:       "proxy: falls back to X-Real-IP",
			remoteAddr: "10.0.0.1:1234",
			headers:    map[string]string{"X-Real-IP": "203.0.113.9"},
			trustProxy: true,
			want:       "203.0.113.9",
		},
		{
			name:       "proxy: garbage forwarded header falls back to the peer",
			remoteAddr: "10.0.0.1:1234",
			headers:    map[string]string{"X-Forwarded-For": "not-an-ip"},
			trustProxy: true,
			want:       "10.0.0.1",
		},
		{
			name:       "proxy: no headers uses the peer",
			remoteAddr: "10.0.0.1:1234",
			trustProxy: true,
			want:       "10.0.0.1",
		},
		{
			name:       "ipv6 peer has its port stripped",
			remoteAddr: "[2001:db8::1]:1234",
			trustProxy: false,
			want:       "2001:db8::1",
		},
		{
			name:       "ipv6 in X-Forwarded-For",
			remoteAddr: "10.0.0.1:1234",
			headers:    map[string]string{"X-Forwarded-For": "2001:db8::2"},
			trustProxy: true,
			want:       "2001:db8::2",
		},
		{
			name:       "empty RemoteAddr is not an empty key",
			remoteAddr: "",
			trustProxy: false,
			want:       "unknown",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.remoteAddr
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := clientIP(r, tc.trustProxy); got != tc.want {
				t.Errorf("clientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSameOrigin(t *testing.T) {
	const base = "https://invoices.example.com"
	tests := []struct {
		name    string
		origin  string
		referer string
		// site is Sec-Fetch-Site.
		site string
		want bool
	}{
		{"exact origin", "https://invoices.example.com", "", "", true},
		{"origin with a trailing slash", "https://invoices.example.com/", "", "", true},
		{"origin case-insensitive host", "https://INVOICES.example.com", "", "", true},
		{"cross origin", "https://evil.example.com", "", "", false},
		{"origin on a different port", "https://invoices.example.com:8443", "", "", false},
		{"scheme downgrade", "http://invoices.example.com", "", "", false},
		{"no origin, same-origin referer", "", "https://invoices.example.com/invoices/5", "", true},
		{"no origin, cross referer", "", "https://evil.example.com/x", "", false},
		{"origin wins over referer", "https://evil.example.com", "https://invoices.example.com/", "", false},
		{"neither", "", "", "", false},
		{"referer with no scheme", "", "invoices.example.com/x", "", false},

		// The regression: Chrome sends `Origin: null` with no Referer for a
		// same-origin form POST when the page's Referrer-Policy is no-referrer
		// (measured). With Sec-Fetch-Site: same-origin that must still be accepted,
		// or the login is unsubmittable in a real browser. The header policy is
		// same-origin now, but this pins the alternative path so a future policy
		// change cannot silently break login again.
		{"null origin but browser says same-origin", "null", "", "same-origin", true},
		{"null origin, no Sec-Fetch, no referer", "null", "", "", false},
		{"cross-site Sec-Fetch wins over a same-origin referer", "", "https://invoices.example.com/x", "cross-site", false},
		{"cross-site Sec-Fetch wins over a same-origin origin", "https://invoices.example.com", "", "cross-site", false},
		{"same-site is not same-origin", "", "https://invoices.example.com/x", "same-site", false},
		{"Sec-Fetch none with no other headers (a typed URL) is accepted", "", "", "none", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/login", nil)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.referer != "" {
				r.Header.Set("Referer", tc.referer)
			}
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
			}
			if got := sameOrigin(r, base); got != tc.want {
				t.Errorf("sameOrigin(origin=%q, referer=%q) = %v, want %v", tc.origin, tc.referer, got, tc.want)
			}
		})
	}
}

func TestTooFast(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		renderedAt string
		want       bool
	}{
		{"missing", "", true},
		{"unparseable", "yesterday", true},
		{"rendered now", now.Format(time.RFC3339Nano), true},
		{"rendered 100ms ago", now.Add(-100 * time.Millisecond).Format(time.RFC3339Nano), true},
		// Measured in Chrome: a physical fill-and-click takes ~720ms. The floor must
		// never reject that, which is why it is 400ms and not one second.
		{"rendered 720ms ago (a real click)", now.Add(-720 * time.Millisecond).Format(time.RFC3339Nano), false},
		{"rendered 5s ago", now.Add(-5 * time.Second).Format(time.RFC3339Nano), false},
		{"rendered in the future", now.Add(time.Hour).Format(time.RFC3339Nano), true},
		{"rendered a day ago", now.Add(-25 * time.Hour).Format(time.RFC3339Nano), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tooFast(tc.renderedAt, now); got != tc.want {
				t.Errorf("tooFast(%q) = %v, want %v", tc.renderedAt, got, tc.want)
			}
		})
	}
}

func TestHoneypotFilled(t *testing.T) {
	tests := map[string]bool{
		"":                     false,
		"   ":                  false,
		"https://spam.example": true,
		"a":                    true,
	}
	for value, want := range tests {
		r := httptest.NewRequest(http.MethodPost, "/login", nil)
		r.PostForm = map[string][]string{honeypotField: {value}}
		if got := honeypotFilled(r); got != want {
			t.Errorf("honeypotFilled(%q) = %v, want %v", value, got, want)
		}
	}
}

// TestIsCleanPath is the allow-list's second line: isPublic calls it before any
// prefix match, so a path the mux would normalise cannot be matched as public.
func TestIsCleanPath(t *testing.T) {
	clean := []string{"/", "/login", "/static/app.css", "/settings/sessions/123/revoke", "/a/b/c"}
	dirty := []string{"", "login", "//", "/./x", "/../x", "/a/../b", "/a//b", `/a\b`, "/a/./b"}
	for _, p := range clean {
		if !isCleanPath(p) {
			t.Errorf("isCleanPath(%q) = false, want true", p)
		}
	}
	for _, p := range dirty {
		if isCleanPath(p) {
			t.Errorf("isCleanPath(%q) = true, want false", p)
		}
	}
}

// TestIsPublicMatchesOnlyTheAllowList pins the list itself: each entry is public, and
// a representative private path is not. The complementary half — that the middleware
// enforces it — is in m2_acceptance_test.go.
func TestIsPublicMatchesOnlyTheAllowList(t *testing.T) {
	public := []struct{ method, path string }{
		{http.MethodGet, "/healthz"},
		{http.MethodGet, "/login"},
		{http.MethodPost, "/login"},
		{http.MethodGet, "/static/app.css"},
		{http.MethodGet, "/static/htmx.min.js"},
		{http.MethodGet, "/manifest.webmanifest"},
		{http.MethodGet, "/favicon.ico"},
	}
	for _, p := range public {
		r := httptest.NewRequest(p.method, p.path, nil)
		if !isPublic(r) {
			t.Errorf("isPublic(%s %s) = false, want true", p.method, p.path)
		}
	}

	private := []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/settings"},
		{http.MethodGet, "/settings/sessions"},
		{http.MethodPost, "/logout"},
		{http.MethodGet, "/logout"},
		{http.MethodPost, "/settings/password"},
		{http.MethodGet, "/invoices"},
		{http.MethodGet, "/static/../settings"},
		{http.MethodGet, "/login/../settings"},
		{http.MethodGet, "/LOGIN"},
		{http.MethodGet, "/login/"},
	}
	for _, p := range private {
		r := httptest.NewRequest(p.method, p.path, nil)
		if isPublic(r) {
			t.Errorf("isPublic(%s %s) = true, want false", p.method, p.path)
		}
	}

	// A method not on the list is not public even on a public path shape.
	r := httptest.NewRequest(http.MethodDelete, "/healthz", nil)
	if isPublic(r) {
		t.Error("DELETE /healthz is public, want false")
	}
}

// TestNoInlineEventHandlersAnywhere is S7/S6 enforced mechanically: the CSP forbids
// inline script, so an on* attribute in a template is a control that silently does
// nothing in a browser. That is exactly what happened to every confirm dialog (the
// Archive/Delete/Void buttons fired without asking) and it was only visible in a
// real browser, because httptest does not enforce CSP.
//
// It scans the template *sources* rather than one rendered page, because the M5
// review showed the cost of the narrower version: the original checked only
// /customers/{id}, so reintroducing the same bug on the Issue form left the whole
// suite green. A per-page test is a test that the next page will not be covered by.
func TestNoInlineEventHandlersAnywhere(t *testing.T) {
	root := filepath.Join("..", "..", "web", "templates")
	paths, err := filepath.Glob(filepath.Join(root, "*.html"))
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	for _, dir := range []string{"pages", "partials"} {
		more, err := filepath.Glob(filepath.Join(root, dir, "*.html"))
		if err != nil {
			t.Fatalf("glob %s: %v", dir, err)
		}
		paths = append(paths, more...)
	}
	if len(paths) < 10 {
		t.Fatalf("found %d templates at %s — the test is not looking at the tree", len(paths), root)
	}

	// on\w+= catches onsubmit/onclick/onchange/oninput/onload/onerror and any future
	// one. Comment lines are skipped: prose about the rule is not an attribute, and a
	// comment mentioning `onsubmit` appears in confirm.html deliberately.
	attr := regexp.MustCompile(`\bon[a-z]+\s*=`)
	for _, path := range paths {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "{{/*") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			if attr.MatchString(line) {
				t.Errorf("%s:%d carries an inline handler, which the CSP blocks: %s", path, i+1, trimmed)
			}
		}
	}
}

// TestDestructiveFormsCarryAConfirmationMessage checks the other half: every form
// that voids, deletes or archives must carry the attribute the delegated listener
// reads. A form that swapped data-confirm for something else would pass the scan
// above and silently stop asking.
func TestDestructiveFormsCarryAConfirmationMessage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	// A draft and an issued invoice, so both the draft controls and the void form
	// are on a rendered page.
	draft := lastPathID(t, env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00").Header().Get("Location"))
	issued := lastPathID(t, env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00").Header().Get("Location"))
	env.postC("/invoices/"+id64(issued)+"/issue", nil, cookies)

	for _, tc := range []struct {
		page     string
		mustHave []string
	}{
		{"/customers/" + id64(cust), []string{`data-confirm="Delete this customer permanently`, `data-confirm="Archive this customer`}},
		{"/invoices/" + id64(draft), []string{`data-confirm="Issue this invoice`, `data-confirm="Delete this draft`}},
		{"/invoices/" + id64(issued), []string{`data-confirm="Void this invoice`}},
	} {
		body := env.do(http.MethodGet, tc.page, nil, cookies).Body.String()
		for _, want := range tc.mustHave {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not carry %s, so that button does not ask", tc.page, want)
			}
		}
	}

	// And the listener that reads the attribute is served.
	js := env.do(http.MethodGet, "/static/app.js", nil, nil).Body.String()
	if !strings.Contains(js, "data-confirm") {
		t.Error("/static/app.js does not read data-confirm, so nothing asks before deleting")
	}
}

// TestConfirmationStillWorksThroughTheDelegatedListener is the behavioural half of
// the inline-handler bug: the attribute the form carries is one a listener actually
// reads. A template that renamed it to data-confirm-me, or dropped it while removing
// onsubmit, would pass the test above and silently stop asking.
func TestConfirmationStillWorksThroughTheDelegatedListener(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	body := env.do(http.MethodGet, "/customers/"+id64(cust), nil, cookies).Body.String()
	if !strings.Contains(body, `action="/customers/1/delete"`) {
		t.Fatal("the delete form is not on the page, so this test proves nothing")
	}
	// The form that deletes must carry a message, and the script that reads it must
	// be served. Both halves are asserted, because either alone is a dead control.
	if !strings.Contains(body, `data-confirm="Delete this customer permanently`) {
		t.Error("the delete form carries no confirmation message")
	}
	js := env.do(http.MethodGet, "/static/app.js", nil, nil).Body.String()
	if !strings.Contains(js, "getAttribute('data-confirm')") {
		t.Error("/static/app.js does not read data-confirm, so nothing asks before deleting")
	}
}

// TestStaticHandlerRefusesHostileNamesDirectly is the M13 review's F3. The path guard in
// staticHandler was tested only through the mux and the auth middleware, which reject
// `/static/../x` and `/static\..\x` before the handler runs — so deleting the handler's own
// guard left the suite green. This calls the handler *directly*, which is the only way to
// exercise the branch the comment on it argues for.
func TestStaticHandlerRefusesHostileNamesDirectly(t *testing.T) {
	staticFS, err := webassets.Static()
	if err != nil {
		t.Fatalf("webassets.Static() error = %v", err)
	}
	handler := staticHandler(staticFS)

	cases := []struct {
		name string
		code int
	}{
		{"app.css", http.StatusOK},
		{"", http.StatusNotFound},
		{".", http.StatusNotFound},
		{"..", http.StatusNotFound},
		{"../app.css", http.StatusNotFound},
		{`..\app.css`, http.StatusNotFound},
		{`a\b.css`, http.StatusNotFound},
		{"/app.css", http.StatusNotFound},
		{"nope.css", http.StatusNotFound},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/static/"+c.name, nil)
		req.SetPathValue("name", c.name)
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != c.code {
			t.Errorf("staticHandler(%q) = %d, want %d", c.name, rec.Code, c.code)
		}
	}
}
