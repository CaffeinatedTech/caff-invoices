// Package web is the HTTP layer: routing, middleware and handlers.
package web

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/health"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
	webassets "github.com/CaffeinatedTech/caff-invoices/web"
)

// Config is what the HTTP layer needs from the validated process
// configuration. It is a narrow struct rather than config.Config so this
// package cannot reach settings it has no business reading.
type Config struct {
	// BaseURL is the public origin, e.g. https://invoices.example.com. It
	// decides whether cookies are Secure (and __Host- prefixed), whether HSTS is
	// sent, and which Origin a login POST must come from.
	BaseURL string
	// Version is rendered in the page footer.
	Version string
	// TrustProxy gates X-Forwarded-* for rate limiting (S8).
	TrustProxy bool
	// BusinessName labels the TOTP URI and the shell.
	BusinessName string
	// Turnstile is the optional bot mitigation. Empty means off.
	Turnstile struct {
		SiteKey string
		Secret  string
	}
	// SessionAbsolute is how long a session can live at all; it sizes the cookie.
	SessionAbsolute time.Duration
}

// Server holds the dependencies the handlers need.
type Server struct {
	cfg     Config
	logger  *slog.Logger
	checker health.Checker
	render  *webassets.Renderer
	auth    *auth.Service
	// st is the encrypted store. Handlers call the typed store helpers with
	// st.DB() rather than writing SQL here, so every query in the app lives in one
	// package (AGENTS.md: one package per aggregate, handwritten SQL, no ORM).
	st        *store.Store
	sessions  sessionTTLs
	turnstile turnstileClient
	// pending holds half-finished TOTP enrolments (see pending.go).
	pending pendingStore
	handler http.Handler
}

// sessionTTLs is what the cookie sizing and the auth service agree on.
type sessionTTLs struct {
	Idle     time.Duration
	Absolute time.Duration
}

// Deps is everything New needs. It is a struct rather than a long argument list so
// a future dependency is added in one place.
type Deps struct {
	Config  Config
	Logger  *slog.Logger
	Checker health.Checker
	// Auth is the authentication service. Nil is refused: a server without auth
	// would have to skip the gate, and a gate that can be absent is not a gate.
	Auth *auth.Service
	// Store is the open encrypted database.
	Store *store.Store
	// SessionIdle and SessionAbsolute mirror the auth service's TTLs so the cookies
	// and the rows agree.
	SessionIdle     time.Duration
	SessionAbsolute time.Duration
	// Turnstile is optional; nil disables the check.
	Turnstile turnstileClient
}

// New builds a Server and its routing table.
func New(deps Deps) (*Server, error) {
	renderer, err := webassets.NewRenderer()
	if err != nil {
		return nil, err
	}
	staticFS, err := webassets.Static()
	if err != nil {
		return nil, err
	}
	if deps.Auth == nil {
		return nil, errNoAuth
	}
	if deps.Store == nil {
		return nil, errNoStore
	}

	s := &Server{
		cfg:       deps.Config,
		logger:    deps.Logger,
		checker:   deps.Checker,
		render:    renderer,
		auth:      deps.Auth,
		st:        deps.Store,
		sessions:  sessionTTLs{Idle: deps.SessionIdle, Absolute: deps.SessionAbsolute},
		turnstile: deps.Turnstile,
	}
	s.handler = s.routes(staticFS)
	return s, nil
}

// errNoAuth and errNoStore are returned by New when it is asked to build a server
// without the thing that makes it safe: a server without an auth service would
// skip the gate, and one without a store cannot answer anything.
var (
	errNoAuth  = errors.New("web: New needs an auth service; a server without one would skip the authentication gate")
	errNoStore = errors.New("web: New needs an open store")
)

// Handler returns the fully wrapped handler, ready for http.Server.
//
// Order, outside in:
//
//	securityHeaders → requestID → requestLogger → recoverPanic → auth → routes
//
// auth is inside the logger so a refused request is still logged, and inside
// recoverPanic so a panic in the gate is a 500 rather than a dropped connection.
func (s *Server) Handler() http.Handler {
	return middlewareChain(s.handler, s.cfg, s.logger)
}

// routes builds the mux. Every route here goes through authMiddleware; which of
// them are public is decided by publicRoutes in authmw.go and nowhere else.
func (s *Server) routes(staticFS fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.handleLogout)

	mux.HandleFunc("GET /{$}", s.handleHome)

	mux.HandleFunc("GET /customers", s.handleCustomersList)
	mux.HandleFunc("GET /customers/new", s.handleCustomerNew)
	mux.HandleFunc("POST /customers", s.handleCustomerCreate)
	mux.HandleFunc("GET /customers/{id}", s.handleCustomerDetail)
	mux.HandleFunc("GET /customers/{id}/edit", s.handleCustomerEdit)
	mux.HandleFunc("POST /customers/{id}", s.handleCustomerUpdate)
	mux.HandleFunc("POST /customers/{id}/archive", s.handleCustomerArchive)
	mux.HandleFunc("POST /customers/{id}/restore", s.handleCustomerRestore)
	mux.HandleFunc("POST /customers/{id}/delete", s.handleCustomerDelete)

	mux.HandleFunc("GET /vendors", s.handleVendorsList)
	mux.HandleFunc("GET /vendors/new", s.handleVendorNew)
	mux.HandleFunc("POST /vendors", s.handleVendorCreate)
	mux.HandleFunc("GET /vendors/{id}/edit", s.handleVendorEdit)
	mux.HandleFunc("POST /vendors/{id}", s.handleVendorUpdate)
	mux.HandleFunc("POST /vendors/{id}/archive", s.handleVendorArchive)
	mux.HandleFunc("POST /vendors/{id}/restore", s.handleVendorRestore)
	mux.HandleFunc("POST /vendors/{id}/delete", s.handleVendorDelete)

	mux.HandleFunc("GET /settings", s.handleSettings)
	mux.HandleFunc("GET /settings/sessions", s.handleSessions)
	mux.HandleFunc("POST /settings/sessions/{id}/revoke", s.handleRevokeSession)
	mux.HandleFunc("POST /settings/password", s.handleChangePassword)
	mux.HandleFunc("POST /settings/2fa/enable", s.handleEnable2FA)
	mux.HandleFunc("POST /settings/2fa/confirm", s.handleConfirm2FA)
	mux.HandleFunc("POST /settings/2fa/disable", s.handleDisable2FA)

	mux.HandleFunc("GET /static/{name}", staticHandler(staticFS))
	return s.authMiddleware(mux)
}

// staticHandler serves one file from the embedded static directory.
//
// It replaces http.FileServerFS deliberately. That handler serves a generated
// directory index for /static/ (string-built HTML, which S6 wants none of
// anywhere, even for a listing) and will serve anything that happens to be
// embedded. An exact-name handler cannot list, cannot serve a subdirectory, and
// keeps the public asset surface to the files the layout actually references.
func staticHandler(staticFS fs.FS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		// "{name}" does not match a slash, and these two rejections close the
		// remaining shapes: a dot-only name and an escaped separator.
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			http.NotFound(w, r)
			return
		}
		f, err := staticFS.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, name, time.Time{}, f.(io.ReadSeeker))
	}
}
