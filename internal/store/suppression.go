package store

// Suppressions and bounces (F10.8, F10.10).
//
// Two different facts, deliberately stored separately:
//
//   - **A suppression is a request.** F10.10: an explicit "stop emailing me" is
//     honoured immediately and keeps being honoured until it is cleared. It overrides
//     everything, including an automatic send from a recurring template, so the check
//     lives on the send path and not on a screen.
//   - **A bounce is evidence.** F10.8: a DSN from the receiving server is a fact about
//     a delivery attempt. A hard bounce makes an address suspect and the next send
//     must warn; a soft bounce retries. Evidence is not a request: a bounce does not
//     silently suppress an address for ever, because addresses get fixed.
//
// Neither is a boolean column on `customers`. A customer can be un-suppressed and
// re-suppressed, and a bounce history is a list. Both are recoverable from rows, and
// neither can go stale.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrSuppressed means a send was refused because the address asked not to be emailed.
var ErrSuppressed = errors.New("store: that address is on the suppression list (F10.10)")

// Suppress adds an address to the suppression list, normalising it the way customers
// are normalised so a differently-cased address cannot slip past the check.
//
// A second suppression of an already-suppressed address is a no-op rather than an
// error: the partial unique index makes it one row, and the owner's intent is
// already recorded.
func Suppress(ctx context.Context, db *sql.DB, address, reason string) error {
	addr := strings.ToLower(strings.TrimSpace(address))
	if addr == "" {
		return &ValidationError{Field: "address", Message: "An address is required."}
	}
	if !looksLikeEmail(addr) {
		return &ValidationError{Field: "address", Message: "That does not look like an email address."}
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO suppressions (address, reason, created_at) VALUES (?, ?, ?)
		 ON CONFLICT (address) WHERE cleared_at IS NULL DO NOTHING`,
		addr, nullString(strings.TrimSpace(reason)), formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("store: suppress %s: %w", addr, err)
	}
	return nil
}

// Unsuppress clears the active suppression for an address. It is deliberately a
// separate, explicit action: clearing must be a decision, and the row is kept (with
// cleared_at) so "who removed this and when" survives.
func Unsuppress(ctx context.Context, db *sql.DB, address string) error {
	addr := strings.ToLower(strings.TrimSpace(address))
	res, err := db.ExecContext(ctx,
		`UPDATE suppressions SET cleared_at = ? WHERE address = ? AND cleared_at IS NULL`,
		formatTime(time.Now()), addr)
	if err != nil {
		return fmt.Errorf("store: clear the suppression for %s: %w", addr, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// Suppression is one suppression row, active or cleared.
type Suppression struct {
	ID        int64
	Address   string
	Reason    string
	CreatedAt time.Time
	ClearedAt time.Time
}

// Active reports whether the suppression is still in force.
func (s Suppression) Active() bool { return s.ClearedAt.IsZero() }

// IsSuppressed reports whether address is currently suppressed.
//
// It is a single indexed lookup and it is called on every send path, including the
// automatic one, because F10.10 says "immediately" and a cached answer is not
// immediate.
func IsSuppressed(ctx context.Context, db *sql.DB, address string) (bool, error) {
	return IsSuppressedIn(ctx, db, address)
}

// IsSuppressedIn is IsSuppressed on a caller-supplied statement seam, so a check that has
// to run *inside* a generation transaction can use the transaction's connection.
//
// That is not a convenience: the transaction holds the write lock (BEGIN IMMEDIATE), and a
// query on the pool from inside it would wait for a second connection to acquire a lock the
// first one already holds — a self-deadlock that presents as an intermittent hang, not as an
// error. Any check the generation path performs must go through this seam.
func IsSuppressedIn(ctx context.Context, ex execer, address string) (bool, error) {
	addr := strings.ToLower(strings.TrimSpace(address))
	if addr == "" {
		return false, nil
	}
	var n int
	err := ex.QueryRowContext(ctx,
		`SELECT count(*) FROM suppressions WHERE address = ? AND cleared_at IS NULL`, addr).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("store: check the suppression list: %w", err)
	}
	return n > 0, nil
}

// ListSuppressions returns the active suppressions, newest first.
func ListSuppressions(ctx context.Context, db *sql.DB) ([]Suppression, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, address, coalesce(reason, ''), created_at, coalesce(cleared_at, '')
		   FROM suppressions WHERE cleared_at IS NULL ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list suppressions: %w", err)
	}
	defer rows.Close()

	var out []Suppression
	for rows.Next() {
		var (
			s                Suppression
			reason           string
			created, cleared string
		)
		if err := rows.Scan(&s.ID, &s.Address, &reason, &created, &cleared); err != nil {
			return nil, fmt.Errorf("store: scan suppression: %w", err)
		}
		s.Reason, s.CreatedAt, s.ClearedAt = reason, parseTime(created), parseTime(cleared)
		out = append(out, s)
	}
	return out, rows.Err()
}

// Bounce is one delivery-status notification, parsed (F10.8).
type Bounce struct {
	ID             int64
	EmailLogID     int64
	MessageID      string
	Recipient      string
	Classification string // "hard" or "soft"
	StatusCode     string
	Diagnostic     string
	ReceivedAt     time.Time
}

// Bounce classification values. They are the schema's CHECK set.
const (
	BounceHard = "hard"
	BounceSoft = "soft"
)

// RecordBounce stores a parsed DSN and, for a hard bounce, marks the address as
// suspect by recording it here rather than by writing a flag on the customer.
//
// The email_log row is matched by Message-ID when we have one, because that is the
// only identifier a DSN is guaranteed to carry back to us (it quotes the Message-ID we
// generated). A bounce we cannot match is still stored: a DSN that cites an invoice
// number we do not recognise is information, and dropping it would hide a real
// problem.
//
// A duplicate DSN for the same Message-ID and recipient is one bounce, not two. The
// polling loop can see the same message twice (a mailbox fetched again after a crash)
// and a repeated warning to the owner for one bounce is exactly the invented alarm
// this project avoids.
func RecordBounce(ctx context.Context, db *sql.DB, b Bounce) (int64, error) {
	if strings.TrimSpace(b.Recipient) == "" {
		return 0, errors.New("store: a bounce needs a recipient")
	}
	if b.Classification != BounceHard && b.Classification != BounceSoft {
		return 0, fmt.Errorf("store: bounce classification %q is not hard or soft", b.Classification)
	}
	if b.ReceivedAt.IsZero() {
		b.ReceivedAt = time.Now()
	}

	var logID int64
	if b.EmailLogID == 0 && b.MessageID != "" {
		// Match on the Message-ID we stored. It is unique, so this cannot pick the
		// wrong invoice.
		var id int64
		err := db.QueryRowContext(ctx,
			`SELECT id FROM email_log WHERE message_id = ?`, b.MessageID).Scan(&id)
		switch {
		case err == nil:
			logID = id
		case !errors.Is(err, sql.ErrNoRows):
			return 0, fmt.Errorf("store: match the bounce to an email: %w", err)
		}
	} else {
		logID = b.EmailLogID
	}

	// The dedupe: same Message-ID, same recipient, same classification is one event.
	var existing int64
	if b.MessageID != "" {
		err := db.QueryRowContext(ctx,
			`SELECT id FROM email_bounces
			  WHERE message_id = ? AND recipient = ? AND classification = ?`,
			b.MessageID, strings.ToLower(strings.TrimSpace(b.Recipient)), b.Classification).Scan(&existing)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("store: check for an existing bounce: %w", err)
		}
	}

	res, err := db.ExecContext(ctx,
		`INSERT INTO email_bounces (email_log_id, message_id, recipient, classification, status_code, diagnostic, received_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		nullInt(logID), nullString(b.MessageID), strings.ToLower(strings.TrimSpace(b.Recipient)),
		b.Classification, nullString(b.StatusCode), nullString(b.Diagnostic), formatTime(b.ReceivedAt))
	if err != nil {
		return 0, fmt.Errorf("store: record the bounce: %w", err)
	}
	return res.LastInsertId()
}

// MarkEmailBounced applies a hard bounce to the queue row: it will not be retried, and the
// reason is the bounce's diagnostic so the owner sees why.
//
// recipient is REQUIRED and is matched against the queue row. A DSN can quote a Message-ID
// we generated while naming a different envelope recipient — a forwarding MTA produces
// exactly that shape — and the M7 review showed that without this check such a DSN
// terminally fails the real invoice's row, writing off a message the customer did receive.
// A bounce that does not match is still recorded as information (RecordBounce keeps it); it
// just does not get to kill a send it is not about.
//
// This is deliberately NOT a state change on the customer. A hard bounce is recorded
// against the address, and the next send checks for it and warns (F10.8), which
// allows an override. Silently suppressing a customer because a DSN arrived would make
// a forged bounce able to stop their invoices — the failure `brygen-2` recorded.
func MarkEmailBounced(ctx context.Context, db *sql.DB, emailLogID int64, recipient, diagnostic string, now time.Time) error {
	if emailLogID == 0 {
		return nil
	}
	msg := "the receiving server rejected the address (hard bounce)"
	if d := strings.TrimSpace(diagnostic); d != "" {
		if len(d) > 900 {
			d = d[:900]
		}
		msg = "hard bounce: " + d
	}
	res, err := db.ExecContext(ctx,
		`UPDATE email_log
		    SET state = 'failed', retriable = 0, last_error = ?, updated_at = ?
		  WHERE id = ? AND smtp_accepted_at IS NULL
		    AND lower(trim(recipient)) = lower(trim(?))`,
		msg, formatTime(now), emailLogID, recipient)
	if err != nil {
		return fmt.Errorf("store: mark the email hard-bounced: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		// Either already accepted or the recipient did not match. Both mean "this bounce is
		// not about this send", which is information for the log and not a failure.
		return ErrBounceRecipientMismatch
	}
	return nil
}

// ErrBounceRecipientMismatch means the DSN quoted our Message-ID but named a different
// recipient, so it was recorded as a bounce but did not fail the queue row.
var ErrBounceRecipientMismatch = errors.New("store: the bounce names a different recipient; the send was left alone")

// HardBouncesFor returns the hard-bounce rows recorded against an address, newest
// first. The send path uses it to warn before sending again (F10.8).
func HardBouncesFor(ctx context.Context, db *sql.DB, address string) ([]Bounce, error) {
	return HardBouncesIn(ctx, db, address)
}

// HardBouncesIn is HardBouncesFor on a caller-supplied seam.
func HardBouncesIn(ctx context.Context, ex execer, address string) ([]Bounce, error) {
	rows, err := ex.QueryContext(ctx,
		`SELECT id, coalesce(email_log_id, 0), coalesce(message_id, ''), recipient,
		        classification, coalesce(status_code, ''), coalesce(diagnostic, ''), received_at
		   FROM email_bounces WHERE recipient = ? AND classification = 'hard'
		  ORDER BY received_at DESC, id DESC`,
		strings.ToLower(strings.TrimSpace(address)))
	if err != nil {
		return nil, fmt.Errorf("store: list hard bounces: %w", err)
	}
	defer rows.Close()

	var out []Bounce
	for rows.Next() {
		var (
			b          Bounce
			receivedAt string
		)
		if err := rows.Scan(&b.ID, &b.EmailLogID, &b.MessageID, &b.Recipient,
			&b.Classification, &b.StatusCode, &b.Diagnostic, &receivedAt); err != nil {
			return nil, fmt.Errorf("store: scan bounce: %w", err)
		}
		b.ReceivedAt = parseTime(receivedAt)
		out = append(out, b)
	}
	return out, rows.Err()
}

// SendReadiness is what a screen needs to know before offering to send: the reasons a
// send would be refused or would be unwise, each named, plus the warning for a suspect
// address. It exists so the UI and the send path cannot disagree about who may be
// emailed.
type SendReadiness struct {
	// NoAddress means the customer has no billing email.
	NoAddress bool
	// Suppressed means the address asked not to be emailed (F10.10). A hard refusal.
	Suppressed bool
	// HasHardBounce means a previous send to this address hard-bounced (F10.8). A
	// warning with an explicit override, not a refusal.
	HasHardBounce bool
	// LastBounceReason is the most recent hard bounce's diagnostic, for the warning.
	LastBounceReason string
	// SMTPConfigured is false when the process cannot send at all.
	SMTPConfigured bool
	// Missing names the unset SMTP variables.
	Missing []string
}

// CanSendImmediately reports whether a send may proceed without an explicit override.
// A hard bounce requires the override; a suppression does not permit one at all
// (F10.10 is absolute).
func (r SendReadiness) CanSendImmediately() bool {
	return !r.NoAddress && !r.Suppressed && !r.HasHardBounce && r.SMTPConfigured
}

// Blocking returns the reason a send is refused outright, or "".
func (r SendReadiness) Blocking() string {
	switch {
	case r.NoAddress:
		return "This customer has no billing email address, so there is nothing to send to."
	case r.Suppressed:
		return "This address asked not to be emailed. Sending is refused until the suppression is cleared in Settings."
	case !r.SMTPConfigured:
		return "Email is not configured on this server (" + strings.Join(r.Missing, ", ") + "), so nothing can be sent."
	}
	return ""
}

// ReadinessFor builds the send-readiness for one customer from the database and the
// supplied SMTP state. The address is the customer's billing email.
func ReadinessFor(ctx context.Context, db *sql.DB, address string, smtpConfigured bool, missing []string) (SendReadiness, error) {
	return ReadinessIn(ctx, db, address, smtpConfigured, missing)
}

// ReadinessIn is ReadinessFor on a caller-supplied seam, for the generation transaction
// (see IsSuppressedIn on why the pool must not be used from inside it).
func ReadinessIn(ctx context.Context, ex execer, address string, smtpConfigured bool, missing []string) (SendReadiness, error) {
	r := SendReadiness{SMTPConfigured: smtpConfigured, Missing: missing}
	if strings.TrimSpace(address) == "" {
		r.NoAddress = true
		return r, nil
	}
	suppressed, err := IsSuppressedIn(ctx, ex, address)
	if err != nil {
		return r, err
	}
	r.Suppressed = suppressed
	bounces, err := HardBouncesIn(ctx, ex, address)
	if err != nil {
		return r, err
	}
	if len(bounces) > 0 {
		r.HasHardBounce = true
		r.LastBounceReason = bounces[0].Diagnostic
		if r.LastBounceReason == "" {
			r.LastBounceReason = bounces[0].StatusCode
		}
	}
	return r, nil
}
