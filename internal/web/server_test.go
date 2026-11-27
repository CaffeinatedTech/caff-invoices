package web

import (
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

// newTestServer builds a server with a discard logger and the given checker.
func newTestServer(t *testing.T, checker health.Checker) *Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(Config{BaseURL: "https://invoices.example.com", Version: "test"}, logger, checker)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}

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
	if !strings.Contains(body.Error, "no database") {
		t.Errorf("error field = %q, want it to say there is no database", body.Error)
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
	if body.Error != "" {
		t.Errorf("error field = %q, want empty when healthy", body.Error)
	}
}

type stubChecker struct{}

func (stubChecker) Check(context.Context) error { return nil }

func TestHealthzReportsCheckerError(t *testing.T) {
	srv := newTestServer(t, failingChecker{err: errors.New("wrong database key")})
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "wrong database key") {
		t.Errorf("body = %q, want the checker's reason", rec.Body.String())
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
				"Referrer-Policy":        "no-referrer",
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
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(Config{BaseURL: "http://localhost:8080"}, logger, health.NotConfigured{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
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
	srv := newTestServer(t, health.NotConfigured{})
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"<!DOCTYPE html>", "caff-invoices", "/static/app.css", "/static/htmx.min.js"} {
		if !strings.Contains(body, want) {
			t.Errorf("body is missing %q", want)
		}
	}
	// Q1: the page content must be in the served HTML, not fetched by script.
	// Asserting on the heading text is the honest check — it proves the server
	// rendered it, not that some client-side code would have.
	if !strings.Contains(body, "Scaffold only") {
		t.Error("page content is not server-rendered: heading absent from the response")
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
