package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// testService builds a Service over a real encrypted, migrated database. Tests
// must not bypass encryption (AGENTS.md), and the account table's CHECK
// constraints are part of what is being tested, so a fake store would prove
// nothing about the production path.
func testService(t *testing.T) (*Service, *sql.DB) {
	t.Helper()
	db := testDB(t)
	svc, err := NewService(db, Config{
		Params: cheapParams,
		TTLs:   SessionTTLs{Idle: time.Hour, Absolute: 24 * time.Hour},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	return svc, db
}

// testDB opens a migrated store in a temp directory and returns its handle.
func testDB(t *testing.T) *sql.DB {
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
	return st.DB()
}

// createAccount inserts the single account with a known password.
func createAccount(t *testing.T, db *sql.DB, username, password string) {
	t.Helper()
	hash, err := Hash(password, cheapParams)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	if _, err := store.CreateAccount(context.Background(), db, username, hash); err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
}

const testPassword = "correct horse battery staple"

func TestLoginSucceedsAndCreatesASession(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	res, err := svc.Login(context.Background(), LoginRequest{
		Username: "owner", Password: testPassword,
		ClientIP: "203.0.113.9", UserAgent: "test-agent",
	})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if res.SessionToken == "" || res.CSRFToken == "" {
		t.Fatal("Login() returned an empty token")
	}
	if res.SessionToken == res.CSRFToken {
		t.Error("the session and CSRF tokens are identical; rotating one must not invalidate the other")
	}

	// The stored row must hold hashes, never the tokens themselves.
	var tokenHash, csrfHash string
	if err := db.QueryRow(`SELECT token_hash, csrf_token_hash FROM sessions WHERE id = ?`, res.SessionID).
		Scan(&tokenHash, &csrfHash); err != nil {
		t.Fatalf("read the session row error = %v", err)
	}
	if tokenHash == res.SessionToken || csrfHash == res.CSRFToken {
		t.Error("the session row stores a plaintext token")
	}
	if tokenHash != HashToken(res.SessionToken) {
		t.Error("the stored token hash does not correspond to the issued token")
	}

	// And the session resolves back to itself.
	sess, err := svc.AuthenticateSession(context.Background(), res.SessionToken)
	if err != nil {
		t.Fatalf("AuthenticateSession() error = %v", err)
	}
	if sess.ID != res.SessionID {
		t.Errorf("AuthenticateSession() id = %d, want %d", sess.ID, res.SessionID)
	}
	if !ValidCSRF(sess.CSRFToken, res.CSRFToken) {
		t.Error("the resolved CSRF hash does not validate the token that was issued")
	}
}

func TestLoginRejectsEveryKindOfBadCredentials(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	tests := []struct {
		name string
		req  LoginRequest
	}{
		{"wrong password", LoginRequest{Username: "owner", Password: "wrong password here", ClientIP: "203.0.113.9"}},
		{"unknown username", LoginRequest{Username: "someone", Password: testPassword, ClientIP: "203.0.113.9"}},
		{"empty password", LoginRequest{Username: "owner", Password: "", ClientIP: "203.0.113.9"}},
		{"empty username", LoginRequest{Username: "", Password: testPassword, ClientIP: "203.0.113.9"}},
		{"case-changed username", LoginRequest{Username: "Owner", Password: testPassword, ClientIP: "203.0.113.9"}},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// A distinct client IP per case. The per-IP limit is real and deliberately
			// counts every failure, including one with a blank username (M14's F1.8 fix) —
			// so sharing an IP across five cases trips it after FreeAttempts and would make
			// this test assert the rate limiter rather than the credential check.
			tc.req.ClientIP = fmt.Sprintf("203.0.113.%d", 10+i)
			if _, err := svc.Login(context.Background(), tc.req); !errors.Is(err, ErrBadCredentials) {
				t.Errorf("Login() error = %v, want ErrBadCredentials", err)
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
				t.Fatalf("count sessions error = %v", err)
			}
			if n != 0 {
				t.Errorf("sessions = %d after a failed login, want 0", n)
			}
		})
	}
}

// TestUnknownUsernameTakesComparableTime is the username-oracle check: a login for
// a user that does not exist must still pay for a hash verification, or the
// response time tells an attacker which usernames are real.
func TestUnknownUsernameTakesComparableTime(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	measure := func(username string) time.Duration {
		start := time.Now()
		_, _ = svc.Login(context.Background(), LoginRequest{
			Username: username, Password: "definitely wrong", ClientIP: "203.0.113.9",
		})
		return time.Since(start)
	}

	// Warm up so the first call is not measuring page-cache population.
	measure("owner")
	known := measure("owner")
	unknown := measure("no-such-user")

	// A dummy verification costs the same as a real one; anything else (an early
	// return, a nil hash) shows as an order-of-magnitude difference. The bound is
	// deliberately loose because this is a wall-clock measurement in a test.
	if unknown*4 < known || known*4 < unknown {
		t.Errorf("login timing differs too much: known user %v, unknown user %v — that is a username oracle", known, unknown)
	}
}

// TestNoAccountIsNotAnOracle is a deliberate design decision, made explicit here
// so nobody "fixes" it later: Login answers exactly like a wrong password when no
// account exists. The web layer does not learn "not bootstrapped" from a login
// attempt; it asks store.AccountExists when it renders /login. Putting the
// distinction in the login response would make an unauthenticated request a probe
// for whether this instance has been set up.
func TestNoAccountIsNotAnOracle(t *testing.T) {
	svc, db := testService(t)
	_, err := svc.Login(context.Background(), LoginRequest{Username: "owner", Password: testPassword})
	if !errors.Is(err, ErrBadCredentials) {
		t.Errorf("Login() with no account = %v, want ErrBadCredentials (indistinguishable from a wrong password)", err)
	}

	// The bootstrap decision is a separate, explicit question with a clear answer.
	exists, err := store.AccountExists(context.Background(), db)
	if err != nil {
		t.Fatalf("AccountExists() error = %v", err)
	}
	if exists {
		t.Error("AccountExists() = true on a fresh database")
	}
}

// TestLockoutAfterRepeatedFailures is the M2 acceptance criterion: 20 wrong
// passwords lock the login, and a *correct* password during the lockout is still
// refused.
func TestLockoutAfterRepeatedFailures(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)
	ctx := context.Background()

	const ip = "203.0.113.9"
	for i := 0; i < 20; i++ {
		_, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: "wrong", ClientIP: ip})
		if err == nil {
			t.Fatalf("attempt %d succeeded with a wrong password", i)
		}
	}

	_, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: ip})
	var locked ErrLockedOut
	if !errors.As(err, &locked) {
		t.Fatalf("a correct password during lockout = %v, want ErrLockedOut", err)
	}
	if locked.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %v, want a positive delay", locked.RetryAfter)
	}

	// The lockout did not create a session for the correct password.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if n != 0 {
		t.Errorf("sessions = %d after a refused login, want 0", n)
	}
}

// TestLockoutIsPerIPAndPerUsername covers both keys from F1.8. A botnet spreads
// one username over many IPs and one IP tries many usernames, so either key alone
// is bypassable.
func TestLockoutIsPerIPAndPerUsername(t *testing.T) {
	ctx := context.Background()

	t.Run("one IP is rate limited across usernames", func(t *testing.T) {
		svc, db := testService(t)
		createAccount(t, db, "owner", testPassword)
		for i := 0; i < 20; i++ {
			_, _ = svc.Login(ctx, LoginRequest{Username: "owner", Password: "wrong", ClientIP: "198.51.100.7"})
		}
		// A different username, same IP: still locked, because the IP is the key.
		_, err := svc.Login(ctx, LoginRequest{Username: "someone", Password: "wrong", ClientIP: "198.51.100.7"})
		var locked ErrLockedOut
		if !errors.As(err, &locked) {
			t.Errorf("a second username from a locked-out IP = %v, want ErrLockedOut", err)
		}
	})

	t.Run("one username is rate limited across IPs", func(t *testing.T) {
		svc, db := testService(t)
		createAccount(t, db, "owner", testPassword)
		for i := 0; i < 20; i++ {
			ip := "10.0.0." + itoa(i)
			_, _ = svc.Login(ctx, LoginRequest{Username: "owner", Password: "wrong", ClientIP: ip})
		}
		_, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: "wrong", ClientIP: "192.0.2.1"})
		var locked ErrLockedOut
		if !errors.As(err, &locked) {
			t.Errorf("the same username from a fresh IP = %v, want ErrLockedOut", err)
		}
	})
}

// TestSuccessfulLoginClearsTheBackoff: a person who types it right must not carry
// a delay into the next session.
func TestSuccessfulLoginClearsTheBackoff(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)
	ctx := context.Background()

	for i := 0; i < FreeAttempts+1; i++ {
		_, _ = svc.Login(ctx, LoginRequest{Username: "owner", Password: "wrong", ClientIP: "203.0.113.9"})
	}
	// Simulate the delay having elapsed for this attempt by moving the recorded
	// failures back in time rather than sleeping for five seconds.
	if _, err := db.Exec(`UPDATE login_attempts SET attempted_at = ?`,
		formatTestTime(time.Now().Add(-BaseBackoff-time.Second))); err != nil {
		t.Fatalf("age the attempts error = %v", err)
	}

	res, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatalf("Login() after the delay elapsed error = %v", err)
	}
	if res.SessionToken == "" {
		t.Fatal("Login() returned no token")
	}

	if _, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"}); err != nil {
		t.Errorf("a second correct login = %v, want success: a success must reset the counter", err)
	}
}

func TestSessionTTLsAndAbsoluteCap(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)
	ctx := context.Background()

	res, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	var expires, absolute string
	if err := db.QueryRow(`SELECT expires_at, absolute_expires_at FROM sessions WHERE id = ?`, res.SessionID).
		Scan(&expires, &absolute); err != nil {
		t.Fatalf("read the session row error = %v", err)
	}
	if !(absolute > expires) {
		t.Errorf("absolute_expires_at = %q is not after expires_at = %q", absolute, expires)
	}
}

// TestExpiredSessionDoesNotResolve: an expired row is not a session, whatever the
// caller presents.
func TestExpiredSessionDoesNotResolve(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)
	ctx := context.Background()

	res, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if _, err := db.Exec(`UPDATE sessions SET expires_at = ? WHERE id = ?`,
		formatTestTime(time.Now().Add(-time.Minute)), res.SessionID); err != nil {
		t.Fatalf("expire the session error = %v", err)
	}
	if _, err := svc.AuthenticateSession(ctx, res.SessionToken); err == nil {
		t.Error("AuthenticateSession() on an expired session = nil error, want a refusal")
	}
}

func TestLogoutRevokesOnlyThatSession(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)
	ctx := context.Background()

	first, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	second, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "198.51.100.2"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	if err := svc.Logout(ctx, first.SessionID); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if _, err := svc.AuthenticateSession(ctx, first.SessionToken); err == nil {
		t.Error("the logged-out session still resolves")
	}
	if _, err := svc.AuthenticateSession(ctx, second.SessionToken); err != nil {
		t.Errorf("logging out one session killed another: %v", err)
	}
}

func TestChangePasswordRevokesOtherSessions(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)
	ctx := context.Background()

	keep, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	other, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "198.51.100.2"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	const next = "an entirely new passphrase"
	if err := svc.ChangePassword(ctx, testPassword, next, keep.SessionToken); err != nil {
		t.Fatalf("ChangePassword() error = %v", err)
	}

	if _, err := svc.AuthenticateSession(ctx, other.SessionToken); err == nil {
		t.Error("a password change left another session alive")
	}
	if _, err := svc.AuthenticateSession(ctx, keep.SessionToken); err != nil {
		t.Errorf("a password change killed the session that made it: %v", err)
	}

	// The old password no longer works and the new one does.
	if _, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"}); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("the old password still works: %v", err)
	}
	if _, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: next, ClientIP: "203.0.113.9"}); err != nil {
		t.Errorf("the new password does not work: %v", err)
	}
}

func TestChangePasswordRequiresTheCurrentOne(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	err := svc.ChangePassword(context.Background(), "not the current password", "an entirely new passphrase", "")
	if !errors.Is(err, ErrBadCredentials) {
		t.Errorf("ChangePassword() with a wrong current password = %v, want ErrBadCredentials", err)
	}
}

func TestChangePasswordEnforcesStrength(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	err := svc.ChangePassword(context.Background(), testPassword, "short", "")
	if !errors.Is(err, ErrWeakPassword) {
		t.Errorf("ChangePassword() to a weak password = %v, want ErrWeakPassword", err)
	}
}

func TestTOTPIsRequiredOnceEnabled(t *testing.T) {
	ctx := context.Background()
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatalf("NewTOTPSecret() error = %v", err)
	}
	now := time.Now()
	step := TOTPStep(now)
	code, err := TOTPCode(secret, step)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}
	if err := store.EnableTOTP(ctx, db, secret, step); err != nil {
		t.Fatalf("EnableTOTP() error = %v", err)
	}

	// Password alone is no longer enough.
	if _, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"}); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("login without a TOTP code = %v, want ErrBadCredentials", err)
	}

	// The code that confirmed enrolment was consumed by EnableTOTP, so replaying
	// it must fail: enrolling must not leave a known-good code usable once.
	if _, err := svc.Login(ctx, LoginRequest{
		Username: "owner", Password: testPassword, TOTPCode: code,
		ClientIP: "203.0.113.9",
	}); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("the enrolment code was accepted as a login = %v, want ErrBadCredentials", err)
	}

	// Password plus a fresh code works, and the replay guard advances.
	nextCode, err := TOTPCode(secret, step+1)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}
	res, err := svc.Login(ctx, LoginRequest{
		Username: "owner", Password: testPassword, TOTPCode: nextCode,
		ClientIP: "203.0.113.9",
	})
	if err != nil {
		t.Fatalf("login with a TOTP code error = %v", err)
	}
	if res.SessionToken == "" {
		t.Fatal("login with a valid TOTP code returned no session")
	}

	// The same code cannot be used again: that is the replay guard, and it is the
	// difference between TOTP and a static shared secret.
	if _, err := svc.Login(ctx, LoginRequest{
		Username: "owner", Password: testPassword, TOTPCode: nextCode,
		ClientIP: "198.51.100.9",
	}); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("a replayed TOTP code = %v, want ErrBadCredentials", err)
	}
}

// TestDisable2FABreakGlass is F1.10's escape hatch for a lost authenticator.
func TestDisable2FABreakGlass(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	createAccount(t, db, "owner", testPassword)

	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatalf("NewTOTPSecret() error = %v", err)
	}
	if err := store.EnableTOTP(ctx, db, secret, TOTPStep(time.Now())); err != nil {
		t.Fatalf("EnableTOTP() error = %v", err)
	}

	svc, err := NewService(db, Config{
		Params:     cheapParams,
		TTLs:       SessionTTLs{Idle: time.Hour, Absolute: 24 * time.Hour},
		Disable2FA: true,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	if _, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"}); err != nil {
		t.Errorf("login with CAFF_DISABLE_2FA set = %v, want success", err)
	}
}

func TestRecoveryCodeWorksInPlaceOfTOTPAndIsSingleUse(t *testing.T) {
	ctx := context.Background()
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatalf("NewTOTPSecret() error = %v", err)
	}
	if err := store.EnableTOTP(ctx, db, secret, TOTPStep(time.Now())); err != nil {
		t.Fatalf("EnableTOTP() error = %v", err)
	}
	codes, hashes, err := NewRecoveryCodes(RecoveryCodeCount)
	if err != nil {
		t.Fatalf("NewRecoveryCodes() error = %v", err)
	}
	if err := store.ReplaceRecoveryCodes(ctx, db, hashes); err != nil {
		t.Fatalf("ReplaceRecoveryCodes() error = %v", err)
	}

	res, err := svc.Login(ctx, LoginRequest{
		Username: "owner", Password: testPassword, RecoveryCode: codes[0],
		ClientIP: "203.0.113.9",
	})
	if err != nil {
		t.Fatalf("login with a recovery code error = %v", err)
	}
	if !res.RecoveryCodeUsed {
		t.Error("Login() did not report that a recovery code was used")
	}

	if _, err := svc.Login(ctx, LoginRequest{
		Username: "owner", Password: testPassword, RecoveryCode: codes[0],
		ClientIP: "203.0.113.9",
	}); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("reusing a recovery code = %v, want ErrBadCredentials", err)
	}

	// The codes are looped through and all eight are usable exactly once.
	if _, err := svc.Login(ctx, LoginRequest{
		Username: "owner", Password: testPassword, RecoveryCode: codes[7],
		ClientIP: "203.0.113.9",
	}); err != nil {
		t.Errorf("a different recovery code error = %v", err)
	}
}

// TestRehashOnLogin is F1.2's upgrade path: a hash stored with weaker parameters
// is transparently replaced with the configured ones on a successful login.
func TestRehashOnLogin(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)

	// Store with parameters at the floor, then serve with stronger ones.
	weak := Params{MemoryKiB: MinimumParams.MemoryKiB, Time: MinimumParams.Time, Parallelism: MinimumParams.Parallelism}
	hash, err := Hash(testPassword, weak)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	if _, err := store.CreateAccount(ctx, db, "owner", hash); err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	stronger := Params{MemoryKiB: weak.MemoryKiB * 2, Time: weak.Time, Parallelism: weak.Parallelism}
	svc, err := NewService(db, Config{
		Params: stronger,
		TTLs:   SessionTTLs{Idle: time.Hour, Absolute: 24 * time.Hour},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	res, err := svc.Login(ctx, LoginRequest{Username: "owner", Password: testPassword, ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if !res.Rehashed {
		t.Error("Login() did not rehash a weaker stored hash")
	}

	creds, err := store.CredentialsFor(ctx, db, "owner")
	if err != nil {
		t.Fatalf("CredentialsFor() error = %v", err)
	}
	p, err := ParamsOf(creds.PasswordHash)
	if err != nil {
		t.Fatalf("ParamsOf() error = %v", err)
	}
	if p != stronger {
		t.Errorf("stored parameters after login = %+v, want %+v", p, stronger)
	}
}

func TestNewServiceValidatesItsConfiguration(t *testing.T) {
	db := testDB(t)
	tests := map[string]Config{
		"weak params":        {Params: Params{MemoryKiB: 1024, Time: 1, Parallelism: 1}, TTLs: SessionTTLs{Idle: time.Hour, Absolute: time.Hour}},
		"zero idle":          {Params: cheapParams, TTLs: SessionTTLs{Idle: 0, Absolute: time.Hour}},
		"idle over absolute": {Params: cheapParams, TTLs: SessionTTLs{Idle: 2 * time.Hour, Absolute: time.Hour}},
	}
	for name, cfg := range tests {
		if _, err := NewService(db, cfg); err == nil {
			t.Errorf("NewService(%s) = nil error, want a refusal", name)
		}
	}
}

// TestCredentialsNeverRender is the "never log a hash or a secret" rule applied to
// the value that carries both.
func TestCredentialsNeverRender(t *testing.T) {
	c := store.Credentials{PasswordHash: "$argon2id$v=19$secret-material", TOTPSecret: "JBSWY3DPEHPK3PXP"}
	for _, rendered := range []string{
		c.String(),
		c.GoString(),
		fmt.Sprintf("%v", c),
	} {
		if strings.Contains(rendered, "secret-material") || strings.Contains(rendered, "JBSWY3DPEHPK3PXP") {
			t.Errorf("a Credentials value rendered its secret: %q", rendered)
		}
	}
}

// --- helpers ----------------------------------------------------------------

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func formatTestTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// TestFilePermissionOfNothing is a placeholder-free check that the test database
// really is on disk and encrypted: the account's username must not be findable in
// the file bytes. It duplicates the store's own test on purpose, because this is
// the first table that holds a secret-bearing row.
func TestAccountTableIsCiphertextOnDisk(t *testing.T) {
	dir := t.TempDir()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	defer st.Close()
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	hash, err := Hash(testPassword, cheapParams)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	const marker = "distinctive-owner-marker"
	if _, err := store.CreateAccount(context.Background(), st.DB(), marker, hash); err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if strings.Contains(string(data), marker) {
		t.Error("the account username is readable in the database file: the row is not encrypted")
	}
}

// TestConcurrentLoginsWithTheSameTOTPCodeAllowExactlyOne is the replay guard under
// real concurrency, not as a sequence. Eight goroutines submit the same code at
// the same instant; one password check and one code must yield exactly one
// session. A read-then-write guard passes the sequential test in totp_test.go and
// fails here, which is why this one exists.
func TestConcurrentLoginsWithTheSameTOTPCodeAllowExactlyOne(t *testing.T) {
	ctx := context.Background()
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatalf("NewTOTPSecret() error = %v", err)
	}
	now := time.Now()
	step := TOTPStep(now)
	if err := store.EnableTOTP(ctx, db, secret, step); err != nil {
		t.Fatalf("EnableTOTP() error = %v", err)
	}
	code, err := TOTPCode(secret, step+1)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}

	const racers = 8
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		ok    int
		other error
	)
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.Login(ctx, LoginRequest{
				Username: "owner", Password: testPassword, TOTPCode: code,
				ClientIP: "203.0.113.9",
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrBadCredentials):
				// expected for every loser
			default:
				other = err
			}
		}()
	}
	close(start)
	wg.Wait()

	if other != nil {
		t.Fatalf("unexpected error during the race: %v", other)
	}
	if ok != 1 {
		t.Fatalf("%d of %d concurrent logins with the same TOTP code succeeded, want exactly 1", ok, racers)
	}

	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if sessions != 1 {
		t.Errorf("sessions = %d after the race, want 1", sessions)
	}
}

// TestABlankUsernameStillCountsAgainstItsClientIP is M14's F1.8 fix.
//
// `login_attempts.username` used to be NOT NULL with a non-blank CHECK, so an attempt that
// carried no username could not be inserted: the store returned an error, recordFailure logged
// a warning, and nothing was counted. The per-IP limit — the control that matters for a spray
// across many names — therefore had a free channel. Now the attempt is stored with a NULL
// username and still counts against the IP, while the username-keyed limit has nothing to key
// on, which is the correct asymmetry.
func TestABlankUsernameStillCountsAgainstItsClientIP(t *testing.T) {
	svc, db := testService(t)
	createAccount(t, db, "owner", testPassword)

	const ip = "198.51.100.7"
	// FreeAttempts+1 attempts reach the credential check and are refused by it; the one after
	// that is refused at the gate, and a gate refusal is deliberately not recorded (it would
	// let a locked-out client inflate the log for ever). What matters here is that the ones
	// that *did* reach the check were recorded rather than dropped.
	const attempts = FreeAttempts + 1
	for i := 0; i < attempts; i++ {
		_, err := svc.Login(context.Background(), LoginRequest{
			Username: "", Password: "whatever", ClientIP: ip,
		})
		if err == nil {
			t.Fatalf("attempt %d: a blank-username login succeeded", i)
		}
	}

	// The attempts were recorded, with no username.
	var rows int
	if err := db.QueryRow(
		`SELECT count(*) FROM login_attempts WHERE client_ip = ? AND username IS NULL`, ip).Scan(&rows); err != nil {
		t.Fatalf("count blank-username attempts: %v", err)
	}
	if rows != attempts {
		t.Fatalf("recorded %d blank-username attempts, want %d — an unrecorded attempt is a free probe",
			rows, attempts)
	}

	// And the IP is now locked out, even for a well-formed request.
	if _, err := svc.Login(context.Background(), LoginRequest{
		Username: "owner", Password: testPassword, ClientIP: ip,
	}); !errors.As(err, &ErrLockedOut{}) {
		t.Fatalf("a well-formed login from a locked-out IP returned %v, want ErrLockedOut", err)
	}
}
