package store

// Session and login-attempt storage (ADR-005, F1.3, F1.5, F1.8).
//
// The token and the CSRF secret are stored only as SHA-256 hashes, so a leaked
// database is a list of unusable hashes rather than a set of live cookies. The
// session id is a plain integer row id; it is not the credential and is never
// put in a cookie.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Session is a stored session, minus its hashes.
type Session struct {
	ID                int64
	ClientIP          string
	UserAgent         string
	CreatedAt         time.Time
	LastSeenAt        time.Time
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// NewSession is the shape CreateSession takes.
type NewSession struct {
	TokenHash         string
	CSRFTokenHash     string
	ClientIP          string
	UserAgent         string
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// CreateSession stores a session row and returns its id.
func CreateSession(ctx context.Context, db *sql.DB, s NewSession) (int64, error) {
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, csrf_token_hash, client_ip, user_agent,
		                       created_at, last_seen_at, expires_at, absolute_expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		s.TokenHash, s.CSRFTokenHash, nullString(s.ClientIP), nullString(s.UserAgent),
		now, now, formatTime(s.ExpiresAt), formatTime(s.AbsoluteExpiresAt))
	if err != nil {
		return 0, fmt.Errorf("store: create session: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create session: %w", err)
	}
	return id, nil
}

// SessionByTokenHash finds a live session by the hash of the presented token.
//
// "Live" is decided in the query, not by the caller: revoked, past its sliding
// expiry, or past its absolute expiry all mean no session. A caller that had to
// remember three conditions would eventually forget one.
func SessionByTokenHash(ctx context.Context, db *sql.DB, tokenHash string) (Session, string, error) {
	var (
		s                                Session
		csrfHash                         string
		ip, agent                        sql.NullString
		created, seen, expires, absolute string
	)
	now := formatTime(time.Now())
	err := db.QueryRowContext(ctx,
		`SELECT id, csrf_token_hash, client_ip, user_agent, created_at, last_seen_at,
		        expires_at, absolute_expires_at
		   FROM sessions
		  WHERE token_hash = ? AND revoked_at IS NULL
		    AND expires_at > ? AND absolute_expires_at > ?`,
		tokenHash, now, now).
		Scan(&s.ID, &csrfHash, &ip, &agent, &created, &seen, &expires, &absolute)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, "", sql.ErrNoRows
	}
	if err != nil {
		return Session{}, "", fmt.Errorf("store: read session: %w", err)
	}
	s.ClientIP = ip.String
	s.UserAgent = agent.String
	s.CreatedAt = parseTime(created)
	s.LastSeenAt = parseTime(seen)
	s.ExpiresAt = parseTime(expires)
	s.AbsoluteExpiresAt = parseTime(absolute)
	return s, csrfHash, nil
}

// TouchSession slides the expiry and records activity (F1.5).
//
// absolute_expires_at is deliberately not touched: that is the whole point of
// having two expiries. The UPDATE also refuses to extend a session that has
// already passed its absolute cap, so a sliding session cannot outlive the
// periodic re-authentication the cap exists to force.
func TouchSession(ctx context.Context, db *sql.DB, id int64, expiresAt time.Time) error {
	now := formatTime(time.Now())
	_, err := db.ExecContext(ctx,
		`UPDATE sessions SET last_seen_at = ?, expires_at = ?
		  WHERE id = ? AND revoked_at IS NULL AND absolute_expires_at > ?`,
		now, formatTime(expiresAt), id, now)
	if err != nil {
		return fmt.Errorf("store: touch session: %w", err)
	}
	return nil
}

// RevokeSession marks one session revoked. Rows are kept rather than deleted so
// "this session was revoked at" survives, which is what makes the session list
// useful.
func RevokeSession(ctx context.Context, db *sql.DB, id int64) error {
	_, err := db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: revoke session: %w", err)
	}
	return nil
}

// RevokeAllSessions revokes every live session. It is used by a password change,
// which must not leave an attacker's session alive (F1.11's intent).
func RevokeAllSessions(ctx context.Context, db *sql.DB) (int64, error) {
	res, err := db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE revoked_at IS NULL`, formatTime(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("store: revoke all sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: revoke all sessions: %w", err)
	}
	return n, nil
}

// ListSessions returns the live sessions, newest activity first, for the session
// management screen. Hashes are not selected: the screen never needs them.
func ListSessions(ctx context.Context, db *sql.DB) ([]Session, error) {
	now := formatTime(time.Now())
	rows, err := db.QueryContext(ctx,
		`SELECT id, client_ip, user_agent, created_at, last_seen_at, expires_at, absolute_expires_at
		   FROM sessions
		  WHERE revoked_at IS NULL AND expires_at > ? AND absolute_expires_at > ?
		  ORDER BY last_seen_at DESC`, now, now)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer rows.Close()

	var out []Session
	for rows.Next() {
		var (
			s                                Session
			ip, ua                           sql.NullString
			created, seen, expires, absolute string
		)
		if err := rows.Scan(&s.ID, &ip, &ua, &created, &seen, &expires, &absolute); err != nil {
			return nil, fmt.Errorf("store: scan session: %w", err)
		}
		s.ClientIP, s.UserAgent = ip.String, ua.String
		s.CreatedAt, s.LastSeenAt = parseTime(created), parseTime(seen)
		s.ExpiresAt, s.AbsoluteExpiresAt = parseTime(expires), parseTime(absolute)
		out = append(out, s)
	}
	return out, rows.Err()
}

// SweepExpiredSessions deletes sessions that can never be live again.
//
// This runs at startup (ADR-005): expired rows are not useful history, and the
// table otherwise grows for ever on a personal tool nobody prunes. Rows that were
// revoked but not yet expired are kept, because "signed out from here" is worth a
// little history.
func SweepExpiredSessions(ctx context.Context, db *sql.DB) (int64, error) {
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`DELETE FROM sessions WHERE expires_at <= ? OR absolute_expires_at <= ?`, now, now)
	if err != nil {
		return 0, fmt.Errorf("store: sweep sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: sweep sessions: %w", err)
	}
	return n, nil
}

// LoginAttempt is one recorded attempt (F1.8).
type LoginAttempt struct {
	ID        int64
	ClientIP  string
	Username  string
	Succeeded bool
	At        time.Time
}

// RecordLoginAttempt appends an attempt row. Failures and successes are both
// stored: a success is what tells the backoff to start counting from zero.
func RecordLoginAttempt(ctx context.Context, db *sql.DB, clientIP, username string, succeeded bool) error {
	ok := 0
	if succeeded {
		ok = 1
	}
	// A blank username is stored as NULL, not rejected. The attempt still counts against its
	// client IP — which is the control that matters for a spray across many names — and the
	// per-username limit simply has nothing to key on. Before M14 the column was NOT NULL with
	// a non-blank CHECK, so these attempts failed to insert, the failure was logged as a
	// warning and dropped, and a prober who sent no username consumed no IP budget at all.
	_, err := db.ExecContext(ctx,
		`INSERT INTO login_attempts (client_ip, username, succeeded, attempted_at) VALUES (?, ?, ?, ?)`,
		clientIP, orNull(username), ok, formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("store: record login attempt: %w", err)
	}
	return nil
}

// RecentAttempts returns the most recent attempts for one subject, newest first.
//
// The caller passes the key it cares about (an IP or a username), because F1.8
// enforces both and neither is sufficient alone. `since` bounds the query so a
// long-lived database does not scan years of history on every login.
func RecentAttempts(ctx context.Context, db *sql.DB, byIP, byUsername string, since time.Time, limit int) ([]LoginAttempt, error) {
	var (
		query string
		args  []any
	)
	switch {
	case byIP != "":
		query = `SELECT id, client_ip, username, succeeded, attempted_at
		           FROM login_attempts WHERE client_ip = ? AND attempted_at >= ?
		          ORDER BY attempted_at DESC, id DESC LIMIT ?`
		args = []any{byIP, formatTime(since), limit}
	case byUsername != "":
		query = `SELECT id, client_ip, username, succeeded, attempted_at
		           FROM login_attempts WHERE username = ? AND attempted_at >= ?
		          ORDER BY attempted_at DESC, id DESC LIMIT ?`
		args = []any{byUsername, formatTime(since), limit}
	default:
		return nil, nil
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read login attempts: %w", err)
	}
	defer rows.Close()

	var out []LoginAttempt
	for rows.Next() {
		var (
			a       LoginAttempt
			ok      int
			attempt string
		)
		var name sql.NullString
		if err := rows.Scan(&a.ID, &a.ClientIP, &name, &ok, &attempt); err != nil {
			return nil, fmt.Errorf("store: scan login attempt: %w", err)
		}
		a.Username = name.String
		a.Succeeded = ok == 1
		a.At = parseTime(attempt)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SweepOldLoginAttempts deletes attempts older than the backoff window. Without
// it the table is an unbounded log of failed usernames, which is both a size
// problem and a small privacy one.
func SweepOldLoginAttempts(ctx context.Context, db *sql.DB, before time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM login_attempts WHERE attempted_at < ?`, formatTime(before))
	if err != nil {
		return 0, fmt.Errorf("store: sweep login attempts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: sweep login attempts: %w", err)
	}
	return n, nil
}

// Audited records one audit_log row (F5.5 and general traceability).
func Audited(ctx context.Context, db *sql.DB, entity string, entityID int64, action, detail string) error {
	return AuditedIn(ctx, db, entity, entityID, action, detail)
}

// AuditedIn is Audited on a caller-supplied seam, for a write that must land inside an
// existing transaction — the recurring generator records its hold reason and its audit row
// in the same commit as the invoice, so an issued invoice can never exist without the
// reason it was not sent.
func AuditedIn(ctx context.Context, ex execer, entity string, entityID int64, action, detail string) error {
	_, err := ex.ExecContext(ctx,
		`INSERT INTO audit_log (occurred_at, entity, entity_id, action, detail) VALUES (?, ?, ?, ?, ?)`,
		formatTime(time.Now()), entity, entityID, action, nullString(detail))
	if err != nil {
		return fmt.Errorf("store: write audit log: %w", err)
	}
	return nil
}

// nullString maps "" to SQL NULL, so an optional column is absent rather than an
// empty string that sorts and compares differently.
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// RevokeAllSessionsExcept revokes every live session except keepID. A password
// change uses it to keep the session that made the change and kill the rest,
// which is the difference between "I changed my password" and "I locked myself
// out on my phone".
func RevokeAllSessionsExcept(ctx context.Context, db *sql.DB, keepID int64) error {
	_, err := db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE revoked_at IS NULL AND id <> ?`,
		formatTime(time.Now()), keepID)
	if err != nil {
		return fmt.Errorf("store: revoke other sessions: %w", err)
	}
	return nil
}
