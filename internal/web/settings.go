package web

// The authenticated shell's pages: settings, sessions, password, TOTP. (The dashboard,
// which is also the authenticated home, lives in dashboard.go.)

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// settingsPage is the model for settings.html.
type settingsPage struct {
	page
	// TOTPEnabled drives which half of the two-factor section is shown.
	TOTPEnabled bool
	// BreakGlass reports that CAFF_DISABLE_2FA is in force, so the page explains
	// why the second factor is not being asked for.
	BreakGlass bool
	// RecoveryTotal and RecoveryUnused let the page warn before the sheet runs out.
	RecoveryTotal  int
	RecoveryUnused int
	// HashParams is what the stored password hash costs, rendered so the owner can
	// see the configured strength without reading the hash.
	HashParams string
	// Message and Error are set after a POST redirect.
	Message string
	Error   string
	// EmailConfigured and EmailMissing are the SMTP preflight, surfaced here rather than
	// only at the moment a send fails (F10: "a visible warning in the UI when it is
	// unconfigured").
	EmailConfigured bool
	EmailMissing    []string
	// Theme is the saved colour scheme and ThemeOptions the select's closed list. The
	// list is built here rather than in the template so the values are the ones
	// store.ParseTheme accepts and nothing else.
	Theme        string
	ThemeOptions []filterOption
	// Sessions is the live-session list, rendered on this page as well as on
	// /settings/sessions because "where am I signed in?" is a settings question and a
	// second page trip to answer it is friction. The list is a shared partial so the
	// two renders cannot drift.
	Sessions []sessionRow
}

// themeOptions returns the colour-scheme select's options, with selected resolved.
func themeOptions(selected string) []filterOption {
	return []filterOption{
		{Value: string(store.ThemeLight), Label: "Light", Selected: selected != string(store.ThemeDark)},
		{Value: string(store.ThemeDark), Label: "Dark", Selected: selected == string(store.ThemeDark)},
	}
}

// handleSettings renders the settings page.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// One read of the theme per render: the shell already resolved it (page.Theme), and if
	// that read failed it fell back to light. Reading it a second time here was a duplicate
	// query whose "do not present a failure as a choice" comment described a distinction the
	// code did not make — themeOptions("") marks Light either way (M15b review, F10).
	shell := s.shell(r, "Settings")
	model := settingsPage{
		page:       shell,
		BreakGlass: s.auth.TwoFactorDisabled(),
		Theme:      shell.Theme,
	}
	model.ThemeOptions = themeOptions(shell.Theme)
	// The mail preflight lives on this page because "is email configured?" is a question
	// the owner asks from Settings, not from an invoice they just tried to send.
	if s.sender != nil {
		model.EmailConfigured = s.sender.SMTPConfigured()
		model.EmailMissing = s.sender.MissingConfig()
	}

	creds, err := store.CredentialsForUsernameFirst(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "read account for settings", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	model.TOTPEnabled = creds.Account.TOTPEnabled
	if p, err := auth.ParamsOf(creds.PasswordHash); err == nil {
		model.HashParams = p.String()
	}
	if total, unused, err := store.RecoveryCodeRows(ctx, s.st.DB()); err == nil {
		model.RecoveryTotal, model.RecoveryUnused = total, unused
	}
	// The session list, built by the same function /settings/sessions uses. A read
	// failure leaves the section saying so rather than failing the whole page: the
	// settings a person came here to change must still be reachable.
	if rows, err := s.sessionRows(r); err != nil {
		s.logger.ErrorContext(ctx, "list sessions for settings", "err", err)
	} else {
		model.Sessions = rows
	}

	// Messages arrive as query flags rather than as a flash cookie: a redirect to
	// ?saved=password is stateless, cannot be replayed into another session, and
	// survives a refresh without re-submitting anything.
	switch r.URL.Query().Get("msg") {
	case "theme":
		model.Message = "Appearance saved."
	case "password":
		model.Message = "Password changed. Other sessions were signed out."
	case "2fa-enabled":
		model.Message = "Two-factor authentication is on. Store the recovery codes somewhere safe."
	case "2fa-disabled":
		model.Message = "Two-factor authentication is off."
	}
	switch r.URL.Query().Get("err") {
	case "theme":
		model.Error = "Choose a colour scheme from the list."
	case "noaccount":
		model.Error = "There is no account to save that against yet."
	case "password":
		model.Error = "The current password was not correct."
	case "weak":
		model.Error = "The new password does not meet the requirements."
	case "code":
		model.Error = "That code was not correct, or has already been used."
	}

	s.renderPage(w, r, "settings.html", http.StatusOK, model)
}

// sessionsPage is the model for sessions.html.
type sessionsPage struct {
	page
	Sessions []sessionRow
}

// sessionRow is one session, formatted for display.
type sessionRow struct {
	ID        int64
	ClientIP  string
	UserAgent string
	Created   string
	LastSeen  string
	Expires   string
	Current   bool
}

// handleSessions lists the live sessions.
func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	rows, err := s.sessionRows(r)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list sessions", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	model := sessionsPage{page: s.shell(r, "Sessions"), Sessions: rows}
	s.renderPage(w, r, "sessions.html", http.StatusOK, model)
}

// sessionRows formats the live sessions for display. It is one function rather than
// two loops because the Settings page and the Sessions page render the same list, and a
// second copy of this mapping would let "this session" mark the wrong row on one of them.
// The current session is read from the request's context, so a caller with no session
// (which cannot reach either page) simply marks nothing.
func (s *Server) sessionRows(r *http.Request) ([]sessionRow, error) {
	sessions, err := store.ListSessions(r.Context(), s.st.DB())
	if err != nil {
		return nil, err
	}
	current, _ := sessionFrom(r.Context())
	rows := make([]sessionRow, 0, len(sessions))
	for _, sess := range sessions {
		rows = append(rows, sessionRow{
			ID:        sess.ID,
			ClientIP:  sess.ClientIP,
			UserAgent: shorten(sess.UserAgent, 80),
			Created:   formatDisplay(sess.CreatedAt),
			LastSeen:  formatDisplay(sess.LastSeenAt),
			Expires:   formatDisplay(sess.ExpiresAt),
			Current:   sess.ID == current.ID,
		})
	}
	return rows, nil
}

// handleRevokeSession revokes one session by id, then returns to the list.
//
// The CSRF token has already been checked by the middleware (this is a POST). The
// id is the only parameter and it is parsed as an integer; there is no path here
// that could revoke "all" by accident.
func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid session", http.StatusBadRequest)
		return
	}
	if err := store.RevokeSession(r.Context(), s.st.DB(), id); err != nil {
		s.logger.ErrorContext(r.Context(), "revoke session", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// Revoking your own current session is a sign-out; go to the login page rather
	// than back to a list that no longer has you in it.
	if current, ok := sessionFrom(r.Context()); ok && current.ID == id {
		clearSessionCookies(w, s.secureCookie())
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/sessions", http.StatusSeeOther)
}

// handleChangePassword changes the password after verifying the current one
// (F1.11). The auth service revokes the other sessions.
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/settings?err=password", http.StatusSeeOther)
		return
	}
	current := r.FormValue("current_password")
	next := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")

	if next != confirm {
		http.Redirect(w, r, "/settings?err=weak", http.StatusSeeOther)
		return
	}

	token := sessionToken(r, s.secureCookie())
	err := s.auth.ChangePassword(r.Context(), current, next, token)
	switch {
	case err == nil:
		http.Redirect(w, r, "/settings?msg=password", http.StatusSeeOther)
	case strings.Contains(err.Error(), "too weak"):
		http.Redirect(w, r, "/settings?err=weak", http.StatusSeeOther)
	case isBadCredentials(err):
		http.Redirect(w, r, "/settings?err=password", http.StatusSeeOther)
	default:
		s.logger.ErrorContext(r.Context(), "change password", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// pendingEnrollment is the half-finished TOTP enrolment, held server-side between
// the "show me the secret" and "here is my first code" steps.
//
// It is stored on the session row's neighbour rather than in the session itself:
// a pending secret is a credential, and the session table's columns are about the
// cookie. The store keeps it in memory keyed by session id — a single process, a
// single user, and a restart mid-enrolment simply means starting over.
type pendingEnrollment struct {
	Secret  string
	Created time.Time
}

// handleEnable2FA starts enrolment: it generates a secret and shows the URI.
func (s *Server) handleEnable2FA(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	creds, err := store.CredentialsForUsernameFirst(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "read account", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if creds.Account.TOTPEnabled {
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}

	// Re-enrolling must require the current password (F1.11), which the confirm
	// step checks; here the session alone is enough to *start* looking at a secret,
	// because nothing is enabled until a code confirms it.
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		s.logger.ErrorContext(ctx, "generate TOTP secret", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	session, _ := sessionFrom(ctx)
	s.pending.Store(session.ID, pendingEnrollment{Secret: secret, Created: time.Now()})

	model := enrollPage{
		page:   s.shell(r, "Enable two-factor"),
		Secret: secret,
		URI:    auth.TOTPURI(s.cfg.BusinessName, creds.Account.Username, secret),
	}
	s.renderPage(w, r, "enroll.html", http.StatusOK, model)
}

// enrollPage is the model for enroll.html.
type enrollPage struct {
	page
	Secret string
	URI    string
	Error  string
}

// handleConfirm2FA finishes enrolment with the first code.
func (s *Server) handleConfirm2FA(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/settings?err=code", http.StatusSeeOther)
		return
	}

	session, ok := sessionFrom(ctx)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	pending, ok := s.pending.Load(session.ID)
	if !ok || time.Since(pending.Created) > 15*time.Minute {
		s.pending.Delete(session.ID)
		http.Redirect(w, r, "/settings?err=code", http.StatusSeeOther)
		return
	}

	// The current password is required to change the second factor (F1.11).
	creds, err := store.CredentialsForUsernameFirst(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "read account", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := s.auth.Authenticate(ctx, r.FormValue("current_password")); err != nil {
		http.Redirect(w, r, "/settings?err=code", http.StatusSeeOther)
		return
	}

	res, verr := auth.VerifyTOTP(pending.Secret, r.FormValue("totp_code"), time.Now(), 0)
	if verr != nil || !res.OK {
		// Re-render the same secret: making the user restart because they mistyped
		// one code is the difference between a feature people use and one they don't.
		model := enrollPage{
			page:   s.shell(r, "Enable two-factor"),
			Secret: pending.Secret,
			URI:    auth.TOTPURI(s.cfg.BusinessName, creds.Account.Username, pending.Secret),
			Error:  "That code was not correct. Check the time on your device and try the current code.",
		}
		s.renderPage(w, r, "enroll.html", http.StatusUnauthorized, model)
		return
	}

	if err := store.EnableTOTP(ctx, s.st.DB(), pending.Secret, res.Step); err != nil {
		s.logger.ErrorContext(ctx, "enable TOTP", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.pending.Delete(session.ID)

	// Issue recovery codes and show them exactly once (F1.10).
	codes, hashes, err := auth.NewRecoveryCodes(auth.RecoveryCodeCount)
	if err != nil {
		s.logger.ErrorContext(ctx, "generate recovery codes", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.ReplaceRecoveryCodes(ctx, s.st.DB(), hashes); err != nil {
		s.logger.ErrorContext(ctx, "store recovery codes", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(ctx, s.st.DB(), "account", 1, "totp-enabled", ""); err != nil {
		s.logger.WarnContext(ctx, "audit totp-enabled", "err", err)
	}

	model := recoveryPage{page: s.shell(r, "Recovery codes"), Codes: codes}
	s.renderPage(w, r, "recovery.html", http.StatusOK, model)
}

// recoveryPage is the model for recovery.html.
type recoveryPage struct {
	page
	Codes []string
}

// handleDisable2FA turns the second factor off after verifying the password and a
// current code (F1.10).
func (s *Server) handleDisable2FA(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/settings?err=code", http.StatusSeeOther)
		return
	}
	creds, err := store.CredentialsForUsernameFirst(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "read account", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// Password first, then a code. Both are required: disabling the second factor
	// is the one action an attacker with a live session most wants.
	if err := s.auth.Authenticate(ctx, r.FormValue("current_password")); err != nil {
		http.Redirect(w, r, "/settings?err=code", http.StatusSeeOther)
		return
	}
	if creds.Account.TOTPEnabled && !s.auth.TwoFactorDisabled() {
		res, verr := auth.VerifyTOTP(creds.TOTPSecret, r.FormValue("totp_code"), time.Now(), creds.Account.LastTOTPStep)
		if verr != nil || !res.OK {
			http.Redirect(w, r, "/settings?err=code", http.StatusSeeOther)
			return
		}
	}

	if err := store.DisableTOTP(ctx, s.st.DB()); err != nil {
		s.logger.ErrorContext(ctx, "disable TOTP", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.ReplaceRecoveryCodes(ctx, s.st.DB(), nil); err != nil {
		s.logger.WarnContext(ctx, "clear recovery codes", "err", err)
	}
	if err := store.Audited(ctx, s.st.DB(), "account", 1, "totp-disabled", ""); err != nil {
		s.logger.WarnContext(ctx, "audit totp-disabled", "err", err)
	}
	http.Redirect(w, r, "/settings?msg=2fa-disabled", http.StatusSeeOther)
}

// formatDisplay renders a timestamp the way the UI shows dates (PLAN UI design
// system): "2 Dec 2026, 3:04 pm".
func formatDisplay(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2 Jan 2006, 3:04 pm")
}

// shorten truncates for display, keeping the ellipsis so a clipped User-Agent does
// not read as a different one.
func shorten(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

// isBadCredentials reports an ErrBadCredentials without importing errors here for
// one call.
func isBadCredentials(err error) bool {
	return err != nil && err.Error() == auth.ErrBadCredentials.Error()
}

// handleSetTheme saves the colour scheme and returns to settings.
//
// A POST with a CSRF token like every other write, because it changes stored state: the
// theme is an account preference, not a cookie, so it is a row update and not something a
// link may do. The value is validated against the closed list before it is stored, so an
// unknown form value never becomes a CSS attribute.
func (s *Server) handleSetTheme(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/settings?err=theme", http.StatusSeeOther)
		return
	}
	theme, err := store.ParseTheme(r.FormValue("theme"))
	if err != nil {
		http.Redirect(w, r, "/settings?err=theme", http.StatusSeeOther)
		return
	}
	if err := store.SetTheme(r.Context(), s.st.DB(), theme); err != nil {
		if errors.Is(err, store.ErrNoAccount) {
			http.Redirect(w, r, "/settings?err=noaccount", http.StatusSeeOther)
			return
		}
		s.logger.ErrorContext(r.Context(), "save theme", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "account", 1, "theme-changed", string(theme)); err != nil {
		s.logger.WarnContext(r.Context(), "audit theme change", "err", err)
	}
	http.Redirect(w, r, "/settings?msg=theme", http.StatusSeeOther)
}
