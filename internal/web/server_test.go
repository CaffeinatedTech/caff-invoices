package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/health"
)

// failingChecker is a Checker that always fails, standing in for the store.
type failingChecker struct{ err error }

func (f failingChecker) Check(context.Context) error { return f.err }

func TestHealthzUnhealthyWithoutDatabase(t *testing.T) {
	srv := newTestServer(t, health.NotConfigured{})
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 while no database is configured", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var body healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v (%q)", err, rec.Body.String())
	}
	if body.Status != "unhealthy" {
		t.Errorf("status field = %q, want unhealthy", body.Status)
	}
	// The reason is not on the wire; it is in the log (see
	// TestHealthzHidesCheckerErrorFromTheWire). The explicit status is the
	// contract with Docker/Coolify.
	if strings.Contains(rec.Body.String(), "database") {
		t.Errorf("body = %q, want no diagnosis on an unauthenticated endpoint", rec.Body.String())
	}
}

func TestHealthzHealthy(t *testing.T) {
	// A checker that succeeds stands in for M1's decrypting read, proving the
	// handler is wired to the seam rather than hardcoded to unhealthy.
	srv := newTestServer(t, stubChecker{})
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body.Status != "ok" {
		t.Errorf("status field = %q, want ok", body.Status)
	}
	if strings.Contains(rec.Body.String(), "error") {
		t.Errorf("body = %q, want no error field when healthy", rec.Body.String())
	}
}

type stubChecker struct{}

func (stubChecker) Check(context.Context) error { return nil }

// TestHealthzHidesCheckerErrorFromTheWire pins the opposite of what this test
// used to assert. /healthz is unauthenticated, and at M1 the checker's failure
// text is the database driver's: a path, "file is not a database", or a cipher
// diagnostic. None of that may reach an anonymous caller (F12.2, S3); it belongs
// in the log.
func TestHealthzHidesCheckerErrorFromTheWire(t *testing.T) {
	const reason = "file is not a database: /var/lib/private/invoices.db"
	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	srv := newTestServerWithLogger(t, failingChecker{err: errors.New(reason)}, logger)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), reason) || strings.Contains(rec.Body.String(), "not a database") {
		t.Fatalf("body leaks the checker's reason: %q", rec.Body.String())
	}
	// The status must still be explicit, so a caller is not inferring health
	// from the HTTP code alone.
	if !strings.Contains(rec.Body.String(), `"status":"unhealthy"`) {
		t.Errorf("body = %q, want an explicit unhealthy status", rec.Body.String())
	}
	// And the operator must still be able to see why.
	if !strings.Contains(logged.String(), "not a database") {
		t.Errorf("reason was not logged, an operator is blind: %q", logged.String())
	}
}

// TestSecurityHeaders covers S7 on both a success and an error response: a 404
// must not be a way to skip the headers.
func TestSecurityHeaders(t *testing.T) {
	srv := newTestServer(t, health.NotConfigured{})

	for _, path := range []string{"/", "/healthz", "/does-not-exist"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

			want := map[string]string{
				"X-Content-Type-Options": "nosniff",
				"X-Frame-Options":        "DENY",
				// S7's intent is that nothing leaks cross-origin; `same-origin` does
				// that and keeps a same-origin form POST's Origin usable (see
				// middleware.go). `no-referrer` broke login in a real browser.
				"Referrer-Policy": "same-origin",
			}
			for header, value := range want {
				if got := rec.Header().Get(header); got != value {
					t.Errorf("%s = %q, want %q", header, got, value)
				}
			}

			csp := rec.Header().Get("Content-Security-Policy")
			if csp == "" {
				t.Fatal("Content-Security-Policy is absent")
			}
			// The whole point of S7's CSP clause is that inline script stays
			// banned; a policy containing unsafe-inline would be theatre.
			if strings.Contains(csp, "unsafe-inline") {
				t.Errorf("CSP allows unsafe-inline: %q", csp)
			}
			for _, directive := range []string{"script-src 'self'", "frame-ancestors 'none'", "object-src 'none'", "base-uri 'self'"} {
				if !strings.Contains(csp, directive) {
					t.Errorf("CSP %q is missing %q", csp, directive)
				}
			}

			if hsts := rec.Header().Get("Strict-Transport-Security"); hsts == "" {
				t.Errorf("Strict-Transport-Security absent for an https base URL")
			}
		})
	}
}

func TestNoHSTSWithoutTLS(t *testing.T) {
	srv := newTestServerWithURL(t, "http://localhost:8080")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("Strict-Transport-Security = %q, want none over plain http", got)
	}
}

func TestRequestIDHeader(t *testing.T) {
	srv := newTestServer(t, health.NotConfigured{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	// A client-supplied id must not be echoed back: that would let a caller
	// forge log correlation.
	req.Header.Set("X-Request-ID", "client-chosen-value")

	srv.Handler().ServeHTTP(rec, req)

	got := rec.Header().Get("X-Request-ID")
	if got == "" {
		t.Fatal("X-Request-ID is absent")
	}
	if got == "client-chosen-value" {
		t.Fatal("X-Request-ID echoed the client's value")
	}
	if len(got) != 32 {
		t.Errorf("X-Request-ID = %q, want 32 hex characters", got)
	}
}

func TestHomePageRenders(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	rec := env.do(http.MethodGet, "/", nil, cookies)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"<!DOCTYPE html>", "caff-invoices", "/static/app.css", "/static/htmx.min.js"} {
		if !strings.Contains(body, want) {
			t.Errorf("body is missing %q", want)
		}
	}
	// Q1: the page content must be in the served HTML, not fetched by script. The
	// heading used to be the placeholder's "Signed in"; it is now the dashboard's first
	// section, which is content no client script produces.
	for _, want := range []string{"Dashboard", "Unpaid invoices", "Last 30 days"} {
		if !strings.Contains(body, want) {
			t.Errorf("page content is not server-rendered: %q absent from the response", want)
		}
	}
	// The signed-in shell carries the CSRF token for hx-headers and the logout form.
	if !strings.Contains(body, "X-CSRF-Token") {
		t.Error("the shell does not carry the CSRF token for HTMX requests")
	}
}

func TestStaticAssetsAreServed(t *testing.T) {
	srv := newTestServer(t, health.NotConfigured{})

	for _, path := range []string{"/static/htmx.min.js", "/static/app.css"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if rec.Body.Len() == 0 {
				t.Error("body is empty")
			}
		})
	}
}

func TestStaticMigrationDocIsNotPublished(t *testing.T) {
	// web/static/README.md is provenance documentation. It must not be served:
	// the embed is narrowed to *.js and *.css for exactly this reason, and a
	// regression that widened it to the whole directory would otherwise pass
	// every other test in this file.
	srv := newTestServer(t, health.NotConfigured{})
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/README.md", nil))

	if rec.Code == http.StatusOK {
		t.Fatalf("static README is published (status %d); narrow the //go:embed pattern", rec.Code)
	}
}

func TestStaticPathTraversalIsRefused(t *testing.T) {
	srv := newTestServer(t, health.NotConfigured{})
	rec := httptest.NewRecorder()

	// http.FileServerFS rejects ".." escapes; assert it rather than assume it.
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/../internal/web/server.go", nil))

	if rec.Code == http.StatusOK {
		t.Fatalf("traversal returned 200 with %q", rec.Body.String())
	}
}

func TestRecoverPanicReturns500(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	boom := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	h := middlewareChain(boom, Config{BaseURL: "https://invoices.example.com"}, logger)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/anything", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("body leaks the panic value: %q", rec.Body.String())
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Error("a panicked request lost the security headers")
	}
}

// TestRecoverPanicDoesNotAppendToAPartialResponse covers the case the handler
// panicked after it had already written: appending "internal server error" to a
// half-rendered page produces something that looks like page content.
func TestRecoverPanicDoesNotAppendToAPartialResponse(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	half := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body>half a page"))
		panic("after the write")
	})
	h := middlewareChain(half, Config{BaseURL: "https://invoices.example.com"}, logger)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want the original 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "internal server error") {
		t.Errorf("body had a 500 message appended to a partial page: %q", rec.Body.String())
	}
}

// TestTurnstileCSPOnlyWhenConfigured is the bug a review found and no behaviour test
// would have: the Turnstile widget is a remote script and an iframe, so with the
// default `script-src 'self'` policy the browser blocks it and a login with Turnstile
// enabled can NEVER pass. The policy is widened only when a site key is configured,
// so the default deployment keeps the strict policy.
func TestTurnstileCSPOnlyWhenConfigured(t *testing.T) {
	t.Run("default policy blocks nothing remote", func(t *testing.T) {
		srv := newTestServer(t, health.NotConfigured{})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))

		csp := rec.Header().Get("Content-Security-Policy")
		if strings.Contains(csp, "cloudflare") {
			t.Errorf("the default CSP permits Cloudflare with no Turnstile configured: %q", csp)
		}
		if !strings.Contains(csp, "script-src 'self';") {
			t.Errorf("the default CSP is not the strict one: %q", csp)
		}
	})

	t.Run("configured Turnstile is permitted and nothing else is loosened", func(t *testing.T) {
		srv := newTestServerWithTurnstile(t, "1x00000000000000000000AA")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))

		csp := rec.Header().Get("Content-Security-Policy")
		for _, want := range []string{
			"script-src 'self' https://challenges.cloudflare.com;",
			"connect-src 'self' https://challenges.cloudflare.com;",
			"frame-src https://challenges.cloudflare.com",
		} {
			if !strings.Contains(csp, want) {
				t.Errorf("CSP is missing %q when Turnstile is configured: %q", want, csp)
			}
		}
		// The destructive-widening check: no 'unsafe-inline', and frame-ancestors is
		// still 'none' (a Turnstile iframe is frame-src, not a relaxation of who may
		// frame this page).
		if strings.Contains(csp, "unsafe-inline") {
			t.Errorf("enabling Turnstile introduced 'unsafe-inline': %q", csp)
		}
		if !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("enabling Turnstile weakened frame-ancestors: %q", csp)
		}
		if !strings.Contains(csp, "object-src 'none'") {
			t.Errorf("enabling Turnstile weakened object-src: %q", csp)
		}
	})
}

// TestTurnstileWidgetAndCSPAgree keeps the template and the header from drifting:
// if the template renders the widget, the header must permit it.
func TestTurnstileWidgetAndCSPAgree(t *testing.T) {
	srv := newTestServerWithTurnstile(t, "1x00000000000000000000AA")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))

	body := rec.Body.String()
	csp := rec.Header().Get("Content-Security-Policy")
	if strings.Contains(body, "challenges.cloudflare.com") && !strings.Contains(csp, "challenges.cloudflare.com") {
		t.Error("the login page loads the Turnstile widget but the CSP forbids it: the widget cannot run")
	}
}
