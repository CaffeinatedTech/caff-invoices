package web

// Cookie handling for the session and its CSRF companion (F1.4).
//
// Both cookies are HttpOnly and SameSite=Lax. The session token is HttpOnly
// because no script needs it and a stolen one is a session. The CSRF cookie is
// *also* HttpOnly, which is a deliberate departure from the classic
// double-submit pattern: the token is not read by client script, it is rendered
// into the page by the server and served back in a header or a form field, so
// hiding it from JavaScript costs nothing and keeps it away from an XSS payload
// that might otherwise read and exfiltrate it.

import (
	"net/http"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
)

// secureCookie reports whether cookies may use the Secure flag and the __Host-
// prefix. It is true exactly when the configured base URL is https: a __Host-
// cookie is discarded by the browser over plain http, which would silently break
// local development rather than fail loudly.
func (s *Server) secureCookie() bool {
	return hasPrefixFold(s.cfg.BaseURL, "https://")
}

// sessionToken reads the session cookie.
func sessionToken(r *http.Request, secure bool) string {
	c, err := r.Cookie(auth.SessionCookieName(secure))
	if err != nil {
		return ""
	}
	return c.Value
}

// setSessionCookies writes both cookies after a successful login.
//
// MaxAge follows the absolute cap, not the idle TTL: the sliding expiry is enforced
// by the row, and a cookie that outlives it only means one wasted lookup. The
// cookie must not expire *while* the session is still valid, or the owner is logged
// out early for a reason the UI cannot explain.
func (s *Server) setSessionCookies(w http.ResponseWriter, token, csrf string, absolute time.Duration) {
	secure := s.secureCookie()
	maxAge := int(absolute.Seconds())
	if maxAge <= 0 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName(secure),
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CSRFCookieName(secure),
		Value:    csrf,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// csrfCookieName is the name of the CSRF companion cookie for a given transport.
func csrfCookieName(secure bool) string { return auth.CSRFCookieName(secure) }

// clearSessionCookies expires both cookies. A dead session must not leave a cookie
// the browser keeps presenting, because every request would then pay for a failing
// lookup before being refused.
func clearSessionCookies(w http.ResponseWriter, secure bool) {
	for _, name := range []string{auth.SessionCookieName(secure), auth.CSRFCookieName(secure)} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
			Expires:  time.Unix(0, 0),
		})
	}
}

// hasPrefixFold is a case-insensitive prefix test for the scheme, without pulling
// strings.ToLower into a hot path or allocating.
func hasPrefixFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c, p := s[i], prefix[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if 'A' <= p && p <= 'Z' {
			p += 'a' - 'A'
		}
		if c != p {
			return false
		}
	}
	return true
}
