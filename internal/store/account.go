package store

// Account storage (F1.1, F1.2, F1.10). The table holds exactly one row, enforced
// by the schema rather than by this file; these functions assume it and report a
// missing account as ErrNoAccount so `serve` can send the operator to
// bootstrap-admin instead of showing an empty login form that cannot work.
//
// No function here returns a password hash labelled as anything but a hash, and
// none logs one. The hash is read to verify a password and written on a change;
// nothing else in the app touches it.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNoAccount means the single account has not been created yet (F1.1). It is
// distinct from "wrong password": the first is a setup step, the second is a
// login failure.
var ErrNoAccount = errors.New("store: no account exists yet; run bootstrap-admin")

// Account is the one user. The password hash and TOTP secret are deliberately
// not part of this struct: the login path reads them through dedicated
// functions, so an accidental template or log of an Account cannot leak them.
type Account struct {
	ID           int64
	Username     string
	TOTPEnabled  bool
	LastTOTPStep int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Credentials is what the login path needs and nothing else.
type Credentials struct {
	Account      Account
	PasswordHash string
	// TOTPSecret is empty when two-factor is off.
	TOTPSecret string
}

// Implement redaction so %v on a Credentials value cannot print the hash or the
// secret. This is the same defence config.Secret and store.Store use, applied to
// the one other value in the codebase that carries credentials.
func (c Credentials) String() string   { return "store.Credentials{[redacted]}" }
func (c Credentials) GoString() string { return "store.Credentials{[redacted]}" }

// ErrAccountExists means bootstrap was run twice (F1.1).
var ErrAccountExists = errors.New("store: an account already exists")

// CreateAccount inserts the single account. It fails with ErrAccountExists when
// one is already present, so `bootstrap-admin` cannot silently replace the
// owner's password.
func CreateAccount(ctx context.Context, db *sql.DB, username, passwordHash string) (int64, error) {
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`INSERT INTO account (id, username, password_hash, created_at, updated_at)
		 VALUES (1, ?, ?, ?, ?)`,
		username, passwordHash, now, now)
	if err != nil {
		// The primary key is the guard. Match on the constraint rather than on a
		// string: the message is the driver's, so a text search would be fragile.
		if isUniqueViolation(err) || isCheckViolation(err) {
			return 0, ErrAccountExists
		}
		return 0, fmt.Errorf("store: create account: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create account: %w", err)
	}
	return id, nil
}

// AccountExists reports whether bootstrap has been run. It is what the HTTP
// layer uses to decide between the login form and a setup-required page.
func AccountExists(ctx context.Context, db *sql.DB) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM account`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("store: count accounts: %w", err)
	}
	return n > 0, nil
}

// CredentialsFor loads the login material for username.
//
// The username comparison is exact and case-sensitive: this is a single account
// created by the owner, and a case-insensitive match would silently accept a
// different string than the one stored. A missing account and a wrong username
// both return ErrNoAccount, and the caller must take the same time either way
// (see Service.Authenticate's dummy hash).
func CredentialsFor(ctx context.Context, db *sql.DB, username string) (Credentials, error) {
	var (
		c        Credentials
		totp     sql.NullString
		lastStep sql.NullInt64
		enabled  sql.NullString
		created  string
		updated  string
	)
	err := db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, totp_secret, totp_last_step, totp_enabled_at, created_at, updated_at
		   FROM account WHERE username = ?`, username).
		Scan(&c.Account.ID, &c.Account.Username, &c.PasswordHash, &totp, &lastStep, &enabled, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrNoAccount
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("store: read credentials: %w", err)
	}

	if totp.Valid {
		c.TOTPSecret = totp.String
		c.Account.TOTPEnabled = true
	}
	if lastStep.Valid {
		c.Account.LastTOTPStep = lastStep.Int64
	}
	c.Account.CreatedAt = parseTime(created)
	c.Account.UpdatedAt = parseTime(updated)
	return c, nil
}

// UpdatePasswordHash replaces the hash and records that TOTP's replay guard can
// stay as it is. It is used both by "change password" and by the transparent
// rehash-on-login (F1.2), which is why it takes a hash rather than a password:
// this package must never see a password it did not just verify.
func UpdatePasswordHash(ctx context.Context, db *sql.DB, passwordHash string) error {
	res, err := db.ExecContext(ctx,
		`UPDATE account SET password_hash = ?, updated_at = ? WHERE id = 1`,
		passwordHash, formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("store: update password hash: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update password hash: %w", err)
	}
	if n == 0 {
		return ErrNoAccount
	}
	return nil
}

// TOTPState is the enrolment state the settings screen renders.
type TOTPState struct {
	Enabled   bool
	Secret    string
	EnabledAt time.Time
}

// EnableTOTP turns two-factor on with a secret and the step of the confirming
// code. Both are written together, which is what the schema's CHECK requires.
func EnableTOTP(ctx context.Context, db *sql.DB, secret string, step int64) error {
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`UPDATE account SET totp_secret = ?, totp_last_step = ?, totp_enabled_at = ?, updated_at = ? WHERE id = 1`,
		secret, step, now, now)
	if err != nil {
		return fmt.Errorf("store: enable TOTP: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: enable TOTP: %w", err)
	}
	if n == 0 {
		return ErrNoAccount
	}
	return nil
}

// DisableTOTP clears the secret, the replay guard and the enable time in one
// statement, because the schema refuses any half-cleared combination.
func DisableTOTP(ctx context.Context, db *sql.DB) error {
	res, err := db.ExecContext(ctx,
		`UPDATE account SET totp_secret = NULL, totp_last_step = NULL, totp_enabled_at = NULL, updated_at = ? WHERE id = 1`,
		formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("store: disable TOTP: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: disable TOTP: %w", err)
	}
	if n == 0 {
		return ErrNoAccount
	}
	return nil
}

// RecordTOTPStep advances the replay guard after a code at step was accepted.
//
// The WHERE clause is the interesting part: it only moves the guard forward. Two
// requests carrying the same code race here, and the loser's UPDATE matches no
// rows — which the caller must treat as "this code was already used", not as a
// storage failure.
func RecordTOTPStep(ctx context.Context, db *sql.DB, step int64) (bool, error) {
	res, err := db.ExecContext(ctx,
		`UPDATE account SET totp_last_step = ?, updated_at = ?
		  WHERE id = 1 AND (totp_last_step IS NULL OR totp_last_step < ?)`,
		step, formatTime(time.Now()), step)
	if err != nil {
		return false, fmt.Errorf("store: record TOTP step: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: record TOTP step: %w", err)
	}
	return n == 1, nil
}

// RecoveryCodeRows reports how many unused recovery codes remain, so the settings
// page can warn before the last one is used.
func RecoveryCodeRows(ctx context.Context, db *sql.DB) (total, unused int, err error) {
	err = db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(sum(CASE WHEN used_at IS NULL THEN 1 ELSE 0 END), 0) FROM recovery_codes`).
		Scan(&total, &unused)
	if err != nil {
		return 0, 0, fmt.Errorf("store: count recovery codes: %w", err)
	}
	return total, unused, nil
}

// ReplaceRecoveryCodes deletes every existing code and inserts hashes in one
// transaction. Re-enrolling TOTP must invalidate the old codes: leaving them
// valid would mean a leaked sheet of codes survives a reset.
func ReplaceRecoveryCodes(ctx context.Context, db *sql.DB, hashes []string) error {
	return inTx(ctx, db, func(ex execer) error {
		if _, err := ex.ExecContext(ctx, `DELETE FROM recovery_codes`); err != nil {
			return fmt.Errorf("store: clear recovery codes: %w", err)
		}
		now := formatTime(time.Now())
		for _, h := range hashes {
			if _, err := ex.ExecContext(ctx,
				`INSERT INTO recovery_codes (code_hash, created_at) VALUES (?, ?)`, h, now); err != nil {
				return fmt.Errorf("store: insert recovery code: %w", err)
			}
		}
		return nil
	})
}

// ConsumeRecoveryCode marks the code hash used and reports whether it was unused.
//
// The UPDATE is the authorisation: it matches only an unused row, so two
// simultaneous submissions of the same code cannot both succeed. Checking then
// updating would leave exactly that race open.
func ConsumeRecoveryCode(ctx context.Context, db *sql.DB, codeHash string) (bool, error) {
	res, err := db.ExecContext(ctx,
		`UPDATE recovery_codes SET used_at = ? WHERE code_hash = ? AND used_at IS NULL`,
		formatTime(time.Now()), codeHash)
	if err != nil {
		return false, fmt.Errorf("store: consume recovery code: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: consume recovery code: %w", err)
	}
	return n == 1, nil
}

// isUniqueViolation and isCheckViolation recognise the two SQLite constraint
// errors the account path depends on. They match on SQLite's stable message
// text rather than on a driver error type, because the driver's only documented
// contract is that the message is SQLite's.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isCheckViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "CHECK constraint failed")
}

// CredentialsForUsernameFirst loads the single account's credentials.
//
// It exists for the paths that are not a login form — change password, TOTP
// enable/disable — where the username is not supplied and must not be: there is
// exactly one account (F1.1), so asking which one would be inventing a choice.
func CredentialsForUsernameFirst(ctx context.Context, db *sql.DB) (Credentials, error) {
	var username string
	err := db.QueryRowContext(ctx, `SELECT username FROM account WHERE id = 1`).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrNoAccount
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("store: read account: %w", err)
	}
	return CredentialsFor(ctx, db, username)
}
