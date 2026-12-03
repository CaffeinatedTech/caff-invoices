package web

// The authentication gate (F1.1, PLAN M2). Deny-by-default: a route is public
// only by being named in publicRoutes; everything else requires a live session.
//
// This is the opposite wiring from the common pattern ("add auth to the routes
// that need it"), and the reason is that the common pattern fails silently. A new
// handler is unauthenticated the day it is written, and nobody notices until data
// is already exposed. Here a new handler 401s until it is deliberately added to
// the allow-list, which is a loud, immediate, testable failure.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
)

// The allow-list. Every entry is a route that is public on purpose, and each one
// comes with the reason it is safe:
//
//	GET  /healthz    a probe cannot log in, and it returns no data (F12.3)
//	GET  /login      the login form, which is how a session is obtained
//	POST /login      the submission itself
//	GET  /static/*   CSS, the vendored HTMX file and the app icons; public by definition
//	GET  /manifest.webmanifest  the install manifest; a browser fetches it
//	                while deciding whether the page can be installed, which can be
//	                before a session exists. It carries the business name and nothing else.
//	GET  /favicon.ico a 404-shaped nicety, no data
//
// There is no /logout entry: logout is a POST with a CSRF token, so it requires a
// session. There is no bootstrap screen either — bootstrap is a CLI subcommand
// (F1.1), which is stronger than a web page could be.
var publicRoutes = []struct {
	method  string
	pattern string
	// exact is true for a pattern that must match the whole path, false for a
	// prefix match (only /static/).
	exact bool
}{
	{http.MethodGet, "/healthz", true},
	{http.MethodHead, "/healthz", true},
	{http.MethodGet, "/login", true},
	{http.MethodHead, "/login", true},
	{http.MethodPost, "/login", true},
	{http.MethodGet, "/static/", false},
	{http.MethodHead, "/static/", false},
	{http.MethodGet, "/manifest.webmanifest", true},
	{http.MethodHead, "/manifest.webmanifest", true},
	{http.MethodGet, "/favicon.ico", true},
}

// isPublic reports whether a request may proceed without a session.
//
// The comparison is on r.URL.Path, not on the mux's matched pattern, so a path the
// mux would normalise (a trailing slash, a repeated separator, a dot segment)
// cannot slip past here. Go's ServeMux already redirects and cleans those, but the
// check must not depend on which handler has run.
func isPublic(r *http.Request) bool {
	// Reject anything that is not a canonical path before matching. A path with a
	// dot-segment or a backslash is never a route this app serves, and treating it
	// as "not obviously public" is the safe default.
	if !isCleanPath(r.URL.Path) {
		return false
	}
	for _, route := range publicRoutes {
		if r.Method != route.method {
			continue
		}
		if route.exact {
			if r.URL.Path == route.pattern {
				return true
			}
			continue
		}
		if strings.HasPrefix(r.URL.Path, route.pattern) {
			return true
		}
	}
	return false
}

// isCleanPath rejects the shapes that make string-prefix matching unsafe: a dot
// segment anywhere, a backslash, or a doubled slash. /static/../data is the
// classic attempt to reach a private path through a public prefix, and Go's mux
// would 301 it — but a 301 to /data would then be an authenticated URL reached via
// a public one, which is fine, while a 301 to /login/../../data is not obviously
// fine to anyone reading this later. Refusing the shape outright is simpler to
// reason about than a rule about where it redirects to.
func isCleanPath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	if strings.Contains(p, `\`) || strings.Contains(p, "//") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// sessionContextKey is private so nothing outside this package can claim a session
// by writing to the context.
type sessionContextKey struct{}

// sessionFrom returns the authenticated session, if any.
func sessionFrom(ctx context.Context) (auth.Session, bool) {
	s, ok := ctx.Value(sessionContextKey{}).(auth.Session)
	return s, ok
}

// authMiddleware enforces F1.1 and F1.7.
//
// For a request with a live session it attaches the session — including the CSRF
// hash — to the context, and for a mutating method it validates the CSRF token
// before the handler runs. For a request without one it either lets it through
// (public route) or refuses it, redirecting a browser navigation to /login and
// answering an HTMX or API request with 401 (so a fragment never renders as a
// login page inside a div).
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := sessionToken(r, s.secureCookie())

		if token == "" {
			if isPublic(r) {
				next.ServeHTTP(w, r)
				return
			}
			s.refuseUnauthenticated(w, r)
			return
		}

		session, err := s.auth.AuthenticateSession(r.Context(), token)
		switch {
		case err == nil:
			// Cap the body HERE, before the CSRF check, because checkCSRF reads the form
			// and reading the form parses (and spools) the whole body with Go's 32 MB
			// default. A handler-level MaxBytesReader is too late: measured, the
			// middleware had already read the full 25 MB body by the time the handler
			// installed its own cap.
			//
			// The largest body any route accepts is a receipt (10 MiB) or a statement
			// (8 MiB), so one constant covers every route with room for framing. A route
			// that legitimately needs more should say so here rather than raise this
			// silently for all of them.
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
			// A live session. Public routes still work for a logged-in user
			// (visiting /login redirects to the app, which is handled there).
			if !safeMethod(r.Method) && !checkCSRF(r, session.CSRFToken) {
				s.refuseCSRF(w, r)
				return
			}
			ctx := context.WithValue(r.Context(), sessionContextKey{}, session)
			next.ServeHTTP(w, r.WithContext(ctx))

		case errors.Is(err, sql.ErrNoRows):
			// No live session: expired, revoked, or never existed. Clear the dead
			// cookie so the browser stops sending it, then behave as unauthenticated.
			clearSessionCookies(w, s.secureCookie())
			if isPublic(r) {
				next.ServeHTTP(w, r)
				return
			}
			s.refuseUnauthenticated(w, r)

		default:
			// The store failed. Failing open here would serve authenticated pages
			// on a database error; failing closed is the only safe answer, and a 503
			// tells the operator it is them, not their password.
			s.logger.ErrorContext(r.Context(), "session lookup failed", "err", err)
			http.Error(w, "internal server error", http.StatusServiceUnavailable)
		}
	})
}

// refuseUnauthenticated redirects a navigation and 401s anything else.
func (s *Server) refuseUnauthenticated(w http.ResponseWriter, r *http.Request) {
	if wantsHTML(r) {
		// 303, not 302: the browser must re-issue as GET, so a POST to a protected
		// route cannot be replayed against /login.
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// HTMX would swap this into the target element if it were HTML; a bare 401
	// makes htmx fire its error event, which the shell handles by reloading so the
	// user lands on the login page properly.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte("not signed in\n"))
}

// refuseCSRF answers a mutating request whose token did not match.
func (s *Server) refuseCSRF(w http.ResponseWriter, r *http.Request) {
	s.logger.WarnContext(r.Context(), "CSRF token rejected",
		"method", r.Method, "path", r.URL.Path, "ip", s.clientIP(r))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte("form expired, reload the page and try again\n"))
}
