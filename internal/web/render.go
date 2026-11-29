package web

// Page rendering and the shared page model.

import (
	"context"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// page is the shared shell model every template receives. Page-specific models
// embed or accompany it; the layout reads only these fields, which keeps one
// definition of "signed in as" rather than one per page.
type page struct {
	Title   string
	Version string
	// SignedIn drives the shell's nav and the logout button.
	SignedIn bool
	// Username and CSRF are only set for an authenticated page. CSRF is the
	// plaintext token, re-derived from the cookie by the shell's hx-headers and
	// every form's hidden field (F1.7).
	Username string
	CSRF     string
	// BusinessName labels the shell.
	BusinessName string
	// Theme is the allow-listed colour scheme written to <html data-theme="…">. It is
	// resolved from the account row here, on every render, so the correct palette is in
	// the first byte: a script reading localStorage would paint the wrong theme for a
	// frame and would not work at all with JavaScript off (Q1).
	Theme string
}

// shell builds the common part of a page model from the request's session.
func (s *Server) shell(r *http.Request, title string) page {
	return s.shellFor(r.Context(), r, title)
}

// shellFor builds the shell fields. The request is needed for the CSRF token; it is a
// parameter rather than the only entry point because a future caller with a context but no
// request should not have to invent one.
func (s *Server) shellFor(ctx context.Context, r *http.Request, title string) page {
	p := page{
		Title:        title,
		Version:      s.cfg.Version,
		BusinessName: s.cfg.BusinessName,
		// Default before the read, so a page always has a palette even if the row cannot
		// be read (the login page on a database that has not been bootstrapped yet).
		Theme: string(store.ThemeLight),
	}
	if _, ok := sessionFrom(ctx); ok {
		p.SignedIn = true
		if r != nil {
			p.CSRF = csrfFromRequest(r, s.secureCookie())
		}
	}
	// The palette is the account row's, on every page including the sign-in screen: the
	// preference is account-wide, and the login page already reads the row for the username
	// and the 2FA flag. A read failure leaves the light default rather than failing the
	// render — the palette is not worth a 500, and light is the safe answer.
	if theme, err := store.ReadTheme(ctx, s.st.DB()); err != nil {
		s.logger.WarnContext(ctx, "read theme preference", "err", err)
	} else {
		p.Theme = string(theme)
	}
	return p
}

// csrfFromRequest reads the CSRF cookie, which holds the token the browser was
// given at login. It is HttpOnly and is not a secret from the server — the server
// holds only its hash — but rendering it into the page is what lets HTMX and forms
// present it back.
func csrfFromRequest(r *http.Request, secure bool) string {
	c, err := r.Cookie(csrfCookieName(secure))
	if err != nil {
		return ""
	}
	return c.Value
}

// renderPage renders a page template with a status code and the page-cache
// headers a login-bearing page needs.
//
// It renders into a buffer first so a template error cannot emit half a page with
// a 200 already on the wire, which is the difference between a diagnosable 500 and
// a corrupted page the browser caches.
func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, template string, status int, data any) {
	var buf strings.Builder
	if err := s.render.Render(&buf, template, data); err != nil {
		s.logger.ErrorContext(r.Context(), "render page", "template", template, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(buf.String()))
}
