package auth

// Service is the one place a login is decided. Everything security-relevant that
// a request can influence goes through here, so the HTTP handlers stay thin and
// the interesting rules (constant-time compare, dummy hash on an unknown user,
// TOTP replay guard, backoff before the password is even checked) are testable
// without a socket.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// ErrBadCredentials is returned for every failure the caller must not
// distinguish: unknown username, wrong password, missing TOTP code, wrong TOTP
// code. A response that said which one was wrong is a username oracle.
var ErrBadCredentials = errors.New("auth: invalid credentials")

// ErrLockedOut is returned while the backoff is in force (F1.8). It is separate
// from ErrBadCredentials because the page must say "wait 30 seconds" rather than
// "wrong password" — a lockout that looks like a wrong password makes the owner
// try again, which extends it.
type ErrLockedOut struct {
	RetryAfter time.Duration
}

func (e ErrLockedOut) Error() string {
	return fmt.Sprintf("auth: too many attempts, try again in %s", e.RetryAfter.Round(time.Second))
}

// ErrNoAccount is re-exported so the web layer does not have to import store just
// to tell "not bootstrapped" from "wrong password".
var ErrNoAccount = store.ErrNoAccount

// SessionTTLs are the two lifetimes from F1.5.
type SessionTTLs struct {
	// Idle is how long a session survives without activity; it slides on use.
	Idle time.Duration
	// Absolute is the hard cap from creation, whatever the activity.
	Absolute time.Duration
}

// Config is what the Service needs from validated configuration.
type Config struct {
	Params     Params
	TTLs       SessionTTLs
	Disable2FA bool
	// BusinessName labels the otpauth:// URI, so an authenticator shows
	// "caff-invoices: owner" rather than a bare username.
	BusinessName string
	Logger       *slog.Logger
}

// Service performs authentication and session management.
type Service struct {
	db  *sql.DB
	cfg Config
	// dummyHash is verified when the username does not exist, so a login for an
	// unknown user costs the same as one for the real user. Without it the
	// response time is a username oracle regardless of the constant-time compare.
	dummyHash string
}

// NewService builds the service. It hashes a throwaway password once so the
// dummy verification has a real cost and a plausible shape.
func NewService(db *sql.DB, cfg Config) (*Service, error) {
	if db == nil {
		return nil, errors.New("auth: service needs a database")
	}
	if err := cfg.Params.Validate(); err != nil {
		return nil, err
	}
	if cfg.TTLs.Idle <= 0 || cfg.TTLs.Absolute <= 0 {
		return nil, errors.New("auth: session lifetimes must be positive")
	}
	if cfg.TTLs.Idle > cfg.TTLs.Absolute {
		return nil, errors.New("auth: idle lifetime must not exceed the absolute cap")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	dummy, err := Hash("caff-invoices-dummy-password", cfg.Params)
	if err != nil {
		return nil, err
	}
	return &Service{db: db, cfg: cfg, dummyHash: dummy}, nil
}

// LoginRequest is one attempt, exactly as the form supplied it.
type LoginRequest struct {
	Username string
	Password string
	// TOTPCode is the authenticator code, if the account has TOTP enabled.
	TOTPCode string
	// RecoveryCode, when set, is accepted instead of TOTPCode (F1.10).
	RecoveryCode string
	ClientIP     string
	UserAgent    string
	// Now is injected so the backoff and the TOTP step are testable without
	// sleeping or freezing the process clock.
	Now time.Time
}

// LoginResult is a successful login.
type LoginResult struct {
	// SessionToken is the plaintext cookie value. It is returned exactly once,
	// here, and only its hash is stored.
	SessionToken string
	// CSRFToken is the plaintext token for the shell's hx-headers and hidden
	// fields.
	CSRFToken string
	SessionID int64
	// RecoveryCodeUsed reports that a recovery code was consumed, so the page can
	// tell the owner to generate a new set.
	RecoveryCodeUsed bool
	// Rehashed reports that the stored hash was upgraded to the configured
	// parameters (F1.2).
	Rehashed bool
}

// Login verifies credentials and creates a session.
//
// The order is deliberate and load-bearing:
//  1. backoff, so a locked-out caller learns nothing about the password;
//  2. password, with a dummy hash on an unknown user so timing does not differ;
//  3. TOTP or a recovery code, with the replay guard advanced only on success.
func (s *Service) Login(ctx context.Context, req LoginRequest) (LoginResult, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}

	if locked, wait := s.lockedOut(ctx, req, now); locked {
		return LoginResult{}, ErrLockedOut{RetryAfter: wait}
	}

	creds, err := store.CredentialsFor(ctx, s.db, req.Username)
	if errors.Is(err, store.ErrNoAccount) {
		// Burn the same time as a real verification, then fail identically.
		_, _, _ = Verify(req.Password, s.dummyHash, s.cfg.Params)
		s.recordFailure(ctx, req)
		return LoginResult{}, ErrBadCredentials
	}
	if err != nil {
		return LoginResult{}, err
	}

	ok, needsRehash, err := Verify(req.Password, creds.PasswordHash, s.cfg.Params)
	if err != nil {
		// A malformed stored hash is corruption, not a wrong password. It is
		// logged and reported as bad credentials to the caller, because the
		// caller is unauthenticated and must not learn the database is broken.
		s.cfg.Logger.ErrorContext(ctx, "stored password hash is malformed", "err", err)
		s.recordFailure(ctx, req)
		return LoginResult{}, ErrBadCredentials
	}
	if !ok {
		s.recordFailure(ctx, req)
		return LoginResult{}, ErrBadCredentials
	}

	// Password is right. The second factor, if any, is checked next.
	recoveryUsed := false
	totpStep := int64(0)
	if creds.Account.TOTPEnabled && !s.cfg.Disable2FA {
		var secondFactorErr error
		recoveryUsed, totpStep, secondFactorErr = s.checkSecondFactor(ctx, creds, req, now)
		if secondFactorErr != nil {
			s.recordFailure(ctx, req)
			return LoginResult{}, ErrBadCredentials
		}
	}

	// Success. Rehash if the stored parameters are weaker than configured.
	rehashed := false
	if needsRehash {
		if h, herr := Hash(req.Password, s.cfg.Params); herr == nil {
			if uerr := store.UpdatePasswordHash(ctx, s.db, h); uerr == nil {
				rehashed = true
			} else {
				s.cfg.Logger.WarnContext(ctx, "could not rehash password", "err", uerr)
			}
		}
	}

	// The TOTP guard is advanced only now, after every other check passed, so a
	// failed login does not consume the code the real user is about to use.
	if totpStep != 0 {
		if advanced, aerr := store.RecordTOTPStep(ctx, s.db, totpStep); aerr != nil {
			s.cfg.Logger.WarnContext(ctx, "could not record TOTP step", "err", aerr)
		} else if !advanced {
			// The row moved between our read and our write: the same code was
			// accepted elsewhere. Treat it as a replay.
			s.cfg.Logger.WarnContext(ctx, "TOTP step was already consumed", "step", totpStep)
			s.recordFailure(ctx, req)
			return LoginResult{}, ErrBadCredentials
		}
	}

	sess, err := s.createSession(ctx, req)
	if err != nil {
		return LoginResult{}, err
	}
	if err := store.RecordLoginAttempt(ctx, s.db, req.ClientIP, req.Username, true); err != nil {
		// A failed audit write must not block a valid login; it is logged.
		s.cfg.Logger.WarnContext(ctx, "could not record a successful login attempt", "err", err)
	}
	s.cfg.Logger.InfoContext(ctx, "login succeeded",
		"username", req.Username, "ip", req.ClientIP,
		"recovery_code", recoveryUsed, "rehashed", rehashed)

	return LoginResult{
		SessionToken:     sess.token,
		CSRFToken:        sess.csrf,
		SessionID:        sess.id,
		RecoveryCodeUsed: recoveryUsed,
		Rehashed:         rehashed,
	}, nil
}

// checkSecondFactor verifies either a recovery code or a TOTP code. Exactly one
// of them has to succeed; supplying both is not an error, the recovery code wins
// because it is single-use and the owner typing it wants in.
func (s *Service) checkSecondFactor(ctx context.Context, creds store.Credentials, req LoginRequest, now time.Time) (recoveryUsed bool, totpStep int64, err error) {
	if code := NormalizeRecoveryCode(req.RecoveryCode); code != "" {
		used, cerr := store.ConsumeRecoveryCode(ctx, s.db, HashToken(code))
		if cerr != nil {
			return false, 0, cerr
		}
		if !used {
			return false, 0, ErrBadCredentials
		}
		s.remainingRecoveryCodes(ctx)
		return true, 0, nil
	}

	res, verr := VerifyTOTP(creds.TOTPSecret, req.TOTPCode, now, creds.Account.LastTOTPStep)
	if verr != nil {
		return false, 0, verr
	}
	if !res.OK {
		if res.Replayed {
			s.cfg.Logger.WarnContext(ctx, "TOTP code replayed", "ip", req.ClientIP, "step", res.Step)
		}
		return false, 0, ErrBadCredentials
	}
	return false, res.Step, nil
}

// remainingRecoveryCodes logs a warning when the sheet is nearly spent. It
// deliberately logs only a count.
func (s *Service) remainingRecoveryCodes(ctx context.Context) {
	_, unused, err := store.RecoveryCodeRows(ctx, s.db)
	if err != nil {
		return
	}
	if unused <= 2 {
		s.cfg.Logger.WarnContext(ctx, "recovery codes are nearly exhausted", "unused", unused)
	}
}

// session is what createSession returns.
type session struct {
	id    int64
	token string
	csrf  string
}

// createSession mints both tokens, stores their hashes, and returns the
// plaintext to the caller exactly once.
func (s *Service) createSession(ctx context.Context, req LoginRequest) (session, error) {
	token, err := NewToken()
	if err != nil {
		return session{}, err
	}
	csrf, err := NewCSRFToken()
	if err != nil {
		return session{}, err
	}
	now := time.Now()
	if !req.Now.IsZero() {
		now = req.Now
	}
	id, err := store.CreateSession(ctx, s.db, store.NewSession{
		TokenHash:         HashToken(token),
		CSRFTokenHash:     HashToken(csrf),
		ClientIP:          req.ClientIP,
		UserAgent:         truncate(req.UserAgent, 255),
		ExpiresAt:         now.Add(s.cfg.TTLs.Idle),
		AbsoluteExpiresAt: now.Add(s.cfg.TTLs.Absolute),
	})
	if err != nil {
		return session{}, err
	}
	return session{id: id, token: token, csrf: csrf}, nil
}

// lockedOut consults both keys from F1.8 and takes the stricter answer.
func (s *Service) lockedOut(ctx context.Context, req LoginRequest, now time.Time) (bool, time.Duration) {
	since := now.Add(-AttemptWindow)
	limit := 50

	var worst time.Duration
	lockedAny := false
	for _, key := range []RateLimitKey{
		{Kind: "ip", Value: req.ClientIP},
		{Kind: "username", Value: req.Username},
	} {
		if key.Value == "" {
			continue
		}
		var (
			attempts []store.LoginAttempt
			err      error
		)
		if key.Kind == "ip" {
			attempts, err = store.RecentAttempts(ctx, s.db, key.Value, "", since, limit)
		} else {
			attempts, err = store.RecentAttempts(ctx, s.db, "", key.Value, since, limit)
		}
		if err != nil {
			// A database error here must not be a free pass. Failing open on the
			// rate limiter is how a transient error becomes a brute-force window,
			// so the login is refused and the error is logged.
			s.cfg.Logger.ErrorContext(ctx, "could not read login attempts", "err", err)
			return true, time.Minute
		}
		failures, last := ConsecutiveFailures(toAuthAttempts(attempts), now)
		locked, wait := Lockout(failures, last, now)
		if locked {
			lockedAny = true
			if wait > worst {
				worst = wait
			}
		}
	}
	return lockedAny, worst
}

// toAuthAttempts converts the store's attempt rows into the policy package's
// type. It is a small explicit copy rather than a shared type so internal/auth
// does not depend on the shape of a database row.
func toAuthAttempts(rows []store.LoginAttempt) []Attempt {
	out := make([]Attempt, len(rows))
	for i, r := range rows {
		out[i] = Attempt{At: r.At, Username: r.Username, ClientIP: r.ClientIP, Succeeded: r.Succeeded}
	}
	return out
}

// recordFailure stores a failed attempt. A storage error is logged, not returned:
// the login has already failed, and turning that into a 500 would tell an
// attacker they found something interesting.
func (s *Service) recordFailure(ctx context.Context, req LoginRequest) {
	if err := store.RecordLoginAttempt(ctx, s.db, req.ClientIP, req.Username, false); err != nil {
		s.cfg.Logger.WarnContext(ctx, "could not record a failed login attempt", "err", err)
	}
}

// Session is a resolved, live session plus the CSRF token to compare against.
type Session struct {
	ID        int64
	CSRFToken string
	ClientIP  string
}

// AuthenticateSession resolves a cookie token to a live session and slides its
// expiry.
func (s *Service) AuthenticateSession(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, sql.ErrNoRows
	}
	stored, csrfHash, err := store.SessionByTokenHash(ctx, s.db, HashToken(token))
	if err != nil {
		return Session{}, err
	}
	// The sliding expiry never exceeds the absolute cap, which TouchSession
	// enforces in SQL as well.
	next := time.Now().Add(s.cfg.TTLs.Idle)
	if next.After(stored.AbsoluteExpiresAt) {
		next = stored.AbsoluteExpiresAt
	}
	if err := store.TouchSession(ctx, s.db, stored.ID, next); err != nil {
		s.cfg.Logger.WarnContext(ctx, "could not touch session", "err", err)
	}

	// The CSRF value handed on is its *hash*: callers compare hashes of the
	// presented token against this, so the raw secret never leaves the cookie and
	// the form field it was put in.
	return Session{ID: stored.ID, CSRFToken: csrfHash, ClientIP: stored.ClientIP}, nil
}

// Logout revokes one session.
func (s *Service) Logout(ctx context.Context, sessionID int64) error {
	return store.RevokeSession(ctx, s.db, sessionID)
}

// ChangePassword verifies the current password and replaces the hash. Every other
// session is revoked: a password change must not leave an attacker's cookie live
// (F1.11's intent).
func (s *Service) ChangePassword(ctx context.Context, current, next, keepSessionToken string) error {
	if err := ValidatePasswordStrength(next); err != nil {
		return err
	}
	creds, err := store.CredentialsForUsernameFirst(ctx, s.db)
	if err != nil {
		return err
	}
	ok, _, err := Verify(current, creds.PasswordHash, s.cfg.Params)
	if err != nil {
		return err
	}
	if !ok {
		return ErrBadCredentials
	}
	hash, err := Hash(next, s.cfg.Params)
	if err != nil {
		return err
	}
	if err := store.UpdatePasswordHash(ctx, s.db, hash); err != nil {
		return err
	}

	// Keep the session that made the change, revoke the rest.
	keepID := int64(0)
	if keepSessionToken != "" {
		if st, _, serr := store.SessionByTokenHash(ctx, s.db, HashToken(keepSessionToken)); serr == nil {
			keepID = st.ID
		}
	}
	if err := store.RevokeAllSessionsExcept(ctx, s.db, keepID); err != nil {
		return err
	}
	return store.Audited(ctx, s.db, "account", 1, "password-changed", "")
}

// truncate bounds a stored string. User-Agent is attacker-controlled and has no
// length limit in HTTP, so storing it whole is a small write amplification.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

// TwoFactorDisabled reports whether the break-glass setting is in force. The web
// layer needs it to decide whether to render the authenticator field at all: a
// field that is displayed but cannot be checked (because 2FA is bypassed) would
// lock the owner out of their own break-glass path.
func (s *Service) TwoFactorDisabled() bool { return s.cfg.Disable2FA }

// Params exposes the configured hashing cost, so the web layer can verify a
// current password (change password, disable TOTP) with the same parameters the
// service uses rather than duplicating the configuration.
func (s *Service) Params() Params { return s.cfg.Params }

// Authenticate verifies a password alone, for a re-authentication prompt that is
// not a login. It deliberately does not create a session or touch the attempt
// log: the caller already has one.
func (s *Service) Authenticate(ctx context.Context, password string) error {
	creds, err := store.CredentialsForUsernameFirst(ctx, s.db)
	if err != nil {
		return err
	}
	ok, _, err := Verify(password, creds.PasswordHash, s.cfg.Params)
	if err != nil {
		return err
	}
	if !ok {
		return ErrBadCredentials
	}
	return nil
}
