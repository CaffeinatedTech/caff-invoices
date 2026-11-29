package web

// Login and logout (F1.1, F1.6, F1.8, F1.9).

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// clientIP resolves the rate-limit key for this request (S8).
func (s *Server) clientIP(r *http.Request) string {
	return clientIP(r, s.cfg.TrustProxy)
}

// loginPage is the model for login.html. It embeds the shell model so the layout
// can read Title/Version/SignedIn/CSRF from one place; on this page SignedIn is
// always false and CSRF is empty by design (there is no session to bind it to).
type loginPage struct {
	page
	// NotBootstrapped makes the page say "run bootstrap-admin" instead of showing
	// a form that cannot succeed. It reveals that this instance has no account,
	// which is the one piece of information a bootstrap page must convey — so it
	// is only rendered when there is genuinely no account and the operator is
	// standing at the app for the first time.
	NotBootstrapped bool
	// TOTPEnabled adds the authenticator field. It is derived from the account,
	// so a user who never switched it on never sees the field (F1.10).
	TOTPEnabled bool
	// TurnstileSiteKey renders the widget only when configured.
	TurnstileSiteKey string
	// Error is a safe, human message. It never says whether a username exists.
	Error string
	// RenderedAt is the timestamp the bot timing check measures against.
	RenderedAt string
	// Username is preserved on a failed attempt (Q5: keep entered values).
	Username string
}

// handleLoginPage renders the login form.
func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	// Already signed in? Go to the app rather than showing a form that would
	// replace a working session.
	if token := sessionToken(r, s.secureCookie()); token != "" {
		if _, err := s.auth.AuthenticateSession(r.Context(), token); err == nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}

	page, err := s.loginModel(r, loginPage{})
	if err != nil {
		s.logger.ErrorContext(r.Context(), "build login page", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, r, "login.html", http.StatusOK, page)
}

// loginModel fills in the account-dependent parts of the login page.
//
// It takes the request rather than only a context because the shell needs it for the CSRF
// token and, on a database that has been bootstrapped, the theme read.
//
// The palette comes from the account row even here. An earlier version carried it in a
// hint cookie on the theory that reading the row on an anonymous route was a leak — but
// this function already reads the row twice (AccountExists, then CredentialsForUsernameFirst,
// which loads the hash and secret), so the cookie bought nothing and added a second source
// of truth that could disagree with the row. Deleted at the M15b review's F4.
func (s *Server) loginModel(r *http.Request, model loginPage) (loginPage, error) {
	ctx := r.Context()
	model.page = s.shell(r, "Sign in")
	model.RenderedAt = time.Now().Format(time.RFC3339Nano)
	if model.TurnstileSiteKey == "" {
		model.TurnstileSiteKey = s.cfg.Turnstile.SiteKey
	}

	exists, err := store.AccountExists(ctx, s.st.DB())
	if err != nil {
		return model, err
	}
	if !exists {
		model.NotBootstrapped = true
		return model, nil
	}
	creds, err := store.CredentialsForUsernameFirst(ctx, s.st.DB())
	if err != nil {
		return model, err
	}
	model.TOTPEnabled = creds.Account.TOTPEnabled && !s.auth.TwoFactorDisabled()
	return model, nil
}

// handleLogin processes a submission.
//
// Every failure below returns the same message to the page for the credential
// checks, because the differences (unknown user, wrong password, wrong code) are
// exactly what an attacker wants to learn. The two exceptions are deliberate: a
// lockout says "wait", and a bot check says it failed, because neither reveals
// anything about the password.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	// A login form is a body; cap it so a huge POST cannot be used as a memory
	// amplifier before any check runs.
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		s.loginError(w, r, "The form could not be read. Please try again.", "")
		return
	}

	// F1.9: the origin check, the honeypot and the timing check all run before a
	// password is touched. Each is cheap and each costs an attacker a retry.
	if !sameOrigin(r, s.cfg.BaseURL) {
		s.logger.WarnContext(r.Context(), "login rejected: cross-origin submission",
			"ip", s.clientIP(r))
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if honeypotFilled(r) {
		s.logger.WarnContext(r.Context(), "login rejected: honeypot field was filled",
			"ip", s.clientIP(r))
		// Answer exactly like a wrong password: telling a bot it was detected
		// only teaches it to avoid the field.
		s.loginError(w, r, "That username and password did not match.", r.FormValue("username"))
		return
	}
	if tooFast(r.FormValue(formRenderField), time.Now()) {
		s.logger.WarnContext(r.Context(), "login rejected: submitted faster than a human",
			"ip", s.clientIP(r))
		s.loginError(w, r, "That username and password did not match.", r.FormValue("username"))
		return
	}
	if ok, err := s.verifyTurnstile(r); err != nil || !ok {
		if err != nil {
			s.logger.ErrorContext(r.Context(), "turnstile verification failed", "err", err)
		}
		s.loginError(w, r, "The bot check did not pass. Please reload and try again.", r.FormValue("username"))
		return
	}

	req := auth.LoginRequest{
		Username:     strings.TrimSpace(r.FormValue("username")),
		Password:     r.FormValue("password"),
		TOTPCode:     r.FormValue("totp_code"),
		RecoveryCode: r.FormValue("recovery_code"),
		ClientIP:     s.clientIP(r),
		UserAgent:    r.UserAgent(),
		Now:          time.Now(),
	}

	res, err := s.auth.Login(r.Context(), req)
	if err == nil {
		s.setSessionCookies(w, res.SessionToken, res.CSRFToken, s.sessions.Absolute)
		// A fresh session must land on a page that shows the new state, not on a
		// cached login form.
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	var locked auth.ErrLockedOut
	switch {
	case errors.As(err, &locked):
		// The message is deliberately about time, not about credentials.
		s.loginError(w, r, "Too many attempts. Try again in "+humanDuration(locked.RetryAfter)+".", req.Username)
	case errors.Is(err, auth.ErrBadCredentials):
		s.loginError(w, r, "That username and password did not match.", req.Username)
	default:
		s.logger.ErrorContext(r.Context(), "login failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// loginError re-renders the login page with a message, preserving the username.
// It never sets a cookie and never creates a session.
func (s *Server) loginError(w http.ResponseWriter, r *http.Request, message, username string) {
	w.Header().Set("Cache-Control", "no-store")
	page, err := s.loginModel(r, loginPage{Error: message, Username: username})
	if err != nil {
		s.logger.ErrorContext(r.Context(), "build login page", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// 401 for a bad credential, 200 for a form that could not be read: the status
	// is for the client, and a browser renders the same page either way.
	status := http.StatusUnauthorized
	if message == "" {
		status = http.StatusBadRequest
	}
	s.renderPage(w, r, "login.html", status, page)
}

// verifyTurnstile runs the optional bot check. It returns (true, nil) when the
// feature is off, so the caller does not have to know.
func (s *Server) verifyTurnstile(r *http.Request) (bool, error) {
	if s.turnstile == nil {
		return true, nil
	}
	return s.turnstile.Verify(r.Context(), r.FormValue("cf-turnstile-response"), s.clientIP(r))
}

// handleLogout revokes the session and clears the cookie. It is POST-only (F1.6):
// a GET logout is a link an attacker can put in an image tag.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	session, ok := sessionFrom(r.Context())
	if ok {
		if err := s.auth.Logout(r.Context(), session.ID); err != nil {
			s.logger.WarnContext(r.Context(), "could not revoke session at logout", "err", err)
		}
	}
	clearSessionCookies(w, s.secureCookie())
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// humanDuration renders a wait the way a person would read it, with a floor of one
// second so the page never says "0 seconds".
func humanDuration(d time.Duration) string {
	if d < time.Second {
		d = time.Second
	}
	if d < time.Minute {
		s := int(d.Round(time.Second).Seconds())
		if s == 1 {
			return "1 second"
		}
		return strconv.Itoa(s) + " seconds"
	}
	minutes := int((d + time.Minute - 1) / time.Minute)
	if minutes == 1 {
		return "1 minute"
	}
	return strconv.Itoa(minutes) + " minutes"
}
