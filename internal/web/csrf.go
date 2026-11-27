package web

// CSRF (F1.7, S6). A per-session token, stored only as a SHA-256 hash on the
// session row, presented either as a hidden form field or — for HTMX — as the
// `X-CSRF-Token` header that the shell attaches with hx-headers.
//
// Both paths must work and both must be checked. The common mistake is to guard
// the form path and forget that an HTMX POST is also a state-changing request
// from a cookie-bearing browser.

import (
	"mime"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
)

// csrfHeader is what the shell sends with every HTMX request.
const csrfHeader = "X-CSRF-Token"

// csrfFormField is the hidden input every form carries.
const csrfFormField = "csrf_token"

// safeMethod reports whether a method is exempt from CSRF.
//
// GET, HEAD and OPTIONS are the only exempt ones, and that is a statement about
// this app's routing rather than a general truth: every GET route here is a read.
// A GET that changes state is a defect in its own right (AGENTS.md), not something
// this exemption is meant to permit.
func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// presentedCSRF returns the token the request offered, header first.
//
// The header is checked first because an HTMX request carries both (the form is a
// real form with a hidden field), and either is acceptable — they are the same
// value. Reading the header first also means an HTMX request does not need its
// body parsed just to be authorised.
func presentedCSRF(r *http.Request) string {
	if token := r.Header.Get(csrfHeader); token != "" {
		return token
	}
	if token := r.FormValue(csrfFormField); token != "" {
		return token
	}
	return ""
}

// checkCSRF validates the presented token against the session's stored hash.
//
// It is called by the auth middleware for every mutating request that has a
// session, so a handler cannot forget it: there is no per-route opt-in and no
// per-route opt-out. The only exemption is the login form itself, which has no
// session yet and is instead protected by the origin check below.
func checkCSRF(r *http.Request, sessionCSRFHash string) bool {
	return auth.ValidCSRF(sessionCSRFHash, presentedCSRF(r))
}

// sameOrigin reports whether a request with no session (the login form) came from
// the app's own origin.
//
// The login POST has no CSRF token to check, because there is no session to bind
// one to. The replacement controls, in order, are:
//
//  1. Sec-Fetch-Site: same-origin. A browser sets this to "cross-site" for a form on
//     another origin, and a cross-site page cannot forge it. This is the primary
//     check for exactly the case this exists to stop.
//  2. The Origin/Referer pair matching CAFF_BASE_URL.
//
// **Why both, and why not Origin alone.** Measured in Chrome: with
// `Referrer-Policy: no-referrer` a same-origin form POST sends `Origin: null` and no
// Referer, which is the same shape a cross-site request has. An Origin-only check
// therefore rejected every real login. The header policy is now `same-origin` (the
// S7 intent — nothing leaks cross-origin — kept, and that bug gone), and
// Sec-Fetch-Site is checked first so a browser's own statement is preferred to
// parsing a header the page's policy can suppress.
//
// A request with no Sec-Fetch-* and no Origin/Referer is refused. A non-browser
// client is not the threat model; a browser that says nothing is one this cannot
// authorise.
func sameOrigin(r *http.Request, baseURL string) bool {
	// A browser that states the request is cross-site is refused outright, whatever
	// the other headers say.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}

	if origin := r.Header.Get("Origin"); origin != "" && origin != "null" {
		return strings.EqualFold(trimSlash(origin), trimSlash(baseURL))
	}
	if referer := refererOrigin(r.Header.Get("Referer")); referer != "" {
		return strings.EqualFold(trimSlash(referer), trimSlash(baseURL))
	}
	// No usable origin information. A modern browser that reached this point already
	// told us it was same-origin via Sec-Fetch-Site, which it cannot be tricked into
	// doing cross-site; that is enough. Without even that, refuse.
	return r.Header.Get("Sec-Fetch-Site") == "same-origin"
}

// refererOrigin reduces a Referer to scheme://host, so a login from the app's own
// page passes regardless of which path it came from.
func refererOrigin(referer string) string {
	if referer == "" {
		return ""
	}
	scheme, rest, ok := strings.Cut(referer, "://")
	if !ok {
		return ""
	}
	host, _, _ := strings.Cut(rest, "/")
	return scheme + "://" + host
}

func trimSlash(s string) string { return strings.TrimSuffix(s, "/") }

// wantsHTML reports whether this request is a browser navigation or form post, as
// opposed to an HTMX partial or a probe. It decides between a redirect to /login
// and a bare 401, which is the difference between a usable app and a page that
// looks broken when a session expires mid-navigation.
func wantsHTML(r *http.Request) bool {
	if r.Header.Get("HX-Request") == "true" {
		return false
	}
	accept := r.Header.Get("Accept")
	if accept == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(accept)
	if err != nil {
		return true
	}
	return mediaType == "text/html" || mediaType == "*/*"
}
