package web

// The test harness: a real encrypted store, a real auth service, and a server built
// the way production builds it. Tests must not bypass encryption or the gate, or
// they prove nothing about the path a request actually takes.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/health"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// testParams is the real algorithm at a test-friendly cost.
var testParams = auth.Params{
	MemoryKiB:   auth.MinimumParams.MemoryKiB,
	Time:        auth.MinimumParams.Time,
	Parallelism: auth.MinimumParams.Parallelism,
}

const (
	testPassword = "correct horse battery staple"
	testBaseURL  = "https://invoices.example.com"
)

// testEnv is a running server plus the pieces a test needs to inspect.
type testEnv struct {
	*Server
	t     *testing.T
	store *store.Store
	auth  *auth.Service
}

// newEnv builds a migrated encrypted store, an account, and a Server.
func newEnv(t *testing.T, opts ...func(*Deps)) *testEnv {
	t.Helper()

	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	return newEnvWithStore(t, st, opts...)
}

// newEnvWithStore builds the server around an existing store, for tests that want
// to control what the database already holds.
func newEnvWithStore(t *testing.T, st *store.Store, opts ...func(*Deps)) *testEnv {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	svc, err := auth.NewService(st.DB(), auth.Config{
		Params: testParams,
		TTLs:   auth.SessionTTLs{Idle: time.Hour, Absolute: 2 * time.Hour},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}

	deps := Deps{
		Config: Config{
			BaseURL:         testBaseURL,
			Version:         "test",
			BusinessName:    "Acme Welding",
			SessionAbsolute: 2 * time.Hour,
			// A temp data directory, so a test that exercises the statement quarantine
			// never writes into the repo and a test that does not still has one.
			DataDir: t.TempDir(),
		},
		Logger:          logger,
		Checker:         st,
		Auth:            svc,
		Store:           st,
		SessionIdle:     time.Hour,
		SessionAbsolute: 2 * time.Hour,
		Sequencer:       store.NewSequencer(st.DB()),
	}
	for _, opt := range opts {
		opt(&deps)
	}
	// The auth service must use the same logger the Deps ended up with, so a test
	// that swaps in a capturing logger sees internal/auth's lines too.
	svc, err = auth.NewService(st.DB(), auth.Config{
		Params: testParams,
		TTLs:   auth.SessionTTLs{Idle: time.Hour, Absolute: 2 * time.Hour},
		Logger: deps.Logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	deps.Auth = svc

	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	env := &testEnv{Server: srv, t: t, store: st, auth: svc}

	return env
}

// createAccount inserts the single account with testPassword.
func (e *testEnv) createAccount() {
	e.t.Helper()
	if _, err := store.CreateAccount(context.Background(), e.store.DB(),
		"owner", e.hashPassword(testPassword)); err != nil {
		e.t.Fatalf("CreateAccount() error = %v", err)
	}
}

func (e *testEnv) hashPassword(password string) string {
	e.t.Helper()
	h, err := auth.Hash(password, testParams)
	if err != nil {
		e.t.Fatalf("Hash() error = %v", err)
	}
	return h
}

// login signs in through the real form and returns the cookies a browser would
// hold, so a test is exercising the same path a user does.
func (e *testEnv) login() []*http.Cookie {
	e.t.Helper()
	form := url.Values{
		"username":    {"owner"},
		"password":    {testPassword},
		"rendered_at": {time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
	}
	rec := e.do(http.MethodPost, "/login", form, nil)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("login: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		e.t.Fatal("login set no cookies")
	}
	return cookies
}

// csrfToken returns the CSRF token from the login cookies.
func (e *testEnv) csrfToken(cookies []*http.Cookie) string {
	for _, c := range cookies {
		if strings.HasSuffix(c.Name, "caff_csrf") {
			return c.Value
		}
	}
	e.t.Fatal("no CSRF cookie in the login response")
	return ""
}

// do issues a request with cookies and an optional form body.
func (e *testEnv) do(method, path string, form url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
	return e.doWithHeaders(method, path, form, cookies, nil)
}

func (e *testEnv) doWithHeaders(method, path string, form url.Values, cookies []*http.Cookie, headers http.Header) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "text/html")
	// Same-origin by default: a test that wants a cross-origin attempt says so.
	req.Header.Set("Origin", testBaseURL)
	req.RemoteAddr = "203.0.113.9:54321"
	// Set, not Add: a test that supplies Origin must override the same-origin
	// default rather than send two values (Header.Get returns the first, which
	// would silently make a cross-origin test same-origin).
	for k, vs := range headers {
		req.Header.Del(k)
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.Handler().ServeHTTP(rec, req)
	return rec
}

// db exposes the database for assertions.
func (e *testEnv) db() *sql.DB { return e.store.DB() }

// fakeTurnstile is a Turnstile verifier a test controls.
type fakeTurnstile struct {
	mu     sync.Mutex
	allow  bool
	err    error
	tokens []string
}

func (f *fakeTurnstile) Verify(_ context.Context, token, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	return f.allow, f.err
}

// withTurnstile installs a fake Turnstile on the server.
func withTurnstile(f *fakeTurnstile) func(*Deps) {
	return func(d *Deps) { d.Turnstile = f }
}

// newTestServer is the M0-era helper kept for the tests that only exercise
// middleware and static assets: a server with a store but no account.
func newTestServer(t *testing.T, checker health.Checker) *Server {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	deps := Deps{Config: Config{BaseURL: testBaseURL, Version: "test"}, Checker: checker, Store: st, Sequencer: store.NewSequencer(st.DB())}
	svc, err := auth.NewService(st.DB(), auth.Config{
		Params: testParams,
		TTLs:   auth.SessionTTLs{Idle: time.Hour, Absolute: 2 * time.Hour},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	deps.Auth = svc
	deps.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	deps.SessionIdle, deps.SessionAbsolute = time.Hour, 2*time.Hour

	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}

// newTestServerWithLogger is newTestServer with a caller-supplied logger, for the
// tests that assert on what was logged.
func newTestServerWithLogger(t *testing.T, checker health.Checker, logger *slog.Logger) *Server {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	svc, err := auth.NewService(st.DB(), auth.Config{
		Params: testParams,
		TTLs:   auth.SessionTTLs{Idle: time.Hour, Absolute: 2 * time.Hour},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	srv, err := New(Deps{
		Config:          Config{BaseURL: testBaseURL, Version: "test"},
		Logger:          logger,
		Checker:         checker,
		Auth:            svc,
		Store:           st,
		SessionIdle:     time.Hour,
		SessionAbsolute: 2 * time.Hour,
		Sequencer:       store.NewSequencer(st.DB()),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}

// newTestServerWithURL builds a server with a specific base URL, for the tests
// that assert on cookie or HSTS behaviour.
func newTestServerWithURL(t *testing.T, baseURL string) *Server {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := auth.NewService(st.DB(), auth.Config{
		Params: testParams,
		TTLs:   auth.SessionTTLs{Idle: time.Hour, Absolute: 2 * time.Hour},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	srv, err := New(Deps{
		Config:          Config{BaseURL: baseURL, Version: "test"},
		Logger:          logger,
		Checker:         health.NotConfigured{},
		Auth:            svc,
		Store:           st,
		SessionIdle:     time.Hour,
		SessionAbsolute: 2 * time.Hour,
		Sequencer:       store.NewSequencer(st.DB()),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}

// newEnvWithLogger builds the env with a logger that writes to w, for the tests
// that assert on what is not logged.
func newEnvWithLogger(t *testing.T, w io.Writer) *testEnv {
	t.Helper()
	return newEnv(t, func(d *Deps) {
		// The logger must be shared with the auth service, or a secret logged by
		// internal/auth would not be seen by this test.
		d.Logger = slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
}

// httptestResponse aliases the recorder so the acceptance test reads clearly.
type httptestResponse = httptest.ResponseRecorder

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

// newLoginRequestFor builds a bare request with the same-origin default but no
// form, for tests that need a request they can mutate before sending.
func newLoginRequestFor(t *testing.T, method, path string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Origin", testBaseURL)
	req.RemoteAddr = "203.0.113.9:54321"
	return req
}

// newTestServerWithTurnstile builds a server with a Turnstile site key configured,
// for the CSP and widget tests.
func newTestServerWithTurnstile(t *testing.T, siteKey string) *Server {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := auth.NewService(st.DB(), auth.Config{
		Params: testParams,
		TTLs:   auth.SessionTTLs{Idle: time.Hour, Absolute: 2 * time.Hour},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	cfg := Config{BaseURL: testBaseURL, Version: "test"}
	cfg.Turnstile.SiteKey = siteKey
	srv, err := New(Deps{
		Config:          cfg,
		Logger:          logger,
		Checker:         health.NotConfigured{},
		Auth:            svc,
		Store:           st,
		SessionIdle:     time.Hour,
		SessionAbsolute: 2 * time.Hour,
		Sequencer:       store.NewSequencer(st.DB()),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}
