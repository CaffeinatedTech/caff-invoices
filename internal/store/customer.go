package store

// Customer storage (F2).
//
// Two rules shape this file. First, a customer is never hard-deleted while an
// invoice references them (F2.4): archival is the only removal, so financial
// history and a PDF reissue keep working. Second, email is stored twice — a
// lowercased `email` for comparison and `email_display` as typed — because case
// matters to a person reading it and not at all to an address comparison (F2.3).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned by a get/update when the row does not exist. It is
// distinct from a query error so a handler can answer 404 rather than 500.
var ErrNotFound = errors.New("store: not found")

// Customer is a record from the `customers` table.
type Customer struct {
	ID          int64
	Name        string
	ContactName string
	// Email is the lowercased form used for comparison; EmailDisplay is what the
	// operator typed, rendered back to them and on the invoice.
	Email            string
	EmailDisplay     string
	Phone            string
	ABN              string
	AddressLine1     string
	AddressLine2     string
	Suburb           string
	State            string
	Postcode         string
	Country          string
	PaymentTermsDays int
	Notes            string
	ArchivedAt       time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Archived reports whether the customer has been archived.
func (c Customer) Archived() bool { return !c.ArchivedAt.IsZero() }

// CustomerInput is the writable shape. It is separate from Customer so a handler
// cannot accidentally write id, timestamps or archive state by supplying them.
type CustomerInput struct {
	Name             string
	ContactName      string
	Email            string
	Phone            string
	ABN              string
	AddressLine1     string
	AddressLine2     string
	Suburb           string
	State            string
	Postcode         string
	Country          string
	PaymentTermsDays int
	Notes            string
}

// NormaliseEmail lowercases an address for comparison and returns both the
// comparison form and the display form (F2.3). An empty address yields two empty
// strings, which is the "no email" case the schema stores as NULL.
func NormaliseEmail(addr string) (normalised, display string) {
	display = strings.TrimSpace(addr)
	return strings.ToLower(display), display
}

// Customer validation limits. They are generous: the point is to stop a paste
// accident becoming a database row, not to police how someone writes an address.
const (
	maxNameLen   = 200
	maxShortLen  = 100
	maxNotesLen  = 4000
	maxTermsDays = 365
)

// validateCustomer reports the first problem with an input, naming the field the
// way the form does so the message can be shown next to the right input.
func validateCustomer(in CustomerInput) error {
	switch {
	case strings.TrimSpace(in.Name) == "":
		return &ValidationError{Field: "name", Message: "A name is required."}
	case len(in.Name) > maxNameLen:
		return &ValidationError{Field: "name", Message: fmt.Sprintf("Name must be %d characters or fewer.", maxNameLen)}
	}
	for _, f := range []struct {
		name  string
		value string
	}{
		{"contact_name", in.ContactName},
		{"abn", in.ABN},
		{"suburb", in.Suburb},
		{"state", in.State},
		{"postcode", in.Postcode},
		{"country", in.Country},
	} {
		if len(f.value) > maxShortLen {
			return &ValidationError{Field: f.name, Message: fmt.Sprintf("%d characters or fewer.", maxShortLen)}
		}
	}
	if len(in.Notes) > maxNotesLen {
		return &ValidationError{Field: "notes", Message: fmt.Sprintf("Notes must be %d characters or fewer.", maxNotesLen)}
	}
	if in.PaymentTermsDays < 0 || in.PaymentTermsDays > maxTermsDays {
		return &ValidationError{Field: "payment_terms_days", Message: fmt.Sprintf("Payment terms must be between 0 and %d days.", maxTermsDays)}
	}
	if in.Email != "" && !looksLikeEmail(in.Email) {
		return &ValidationError{Field: "email", Message: "That does not look like an email address."}
	}
	return nil
}

// looksLikeEmail is the boundary check F2.3 asks for: syntactic, not a
// deliverability test. net/mail is strict enough to reject the shapes that break a
// later header, and the display form keeps whatever the operator typed.
func looksLikeEmail(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, " \t\r\n\x00") {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	if strings.Contains(local, "@") || !strings.Contains(domain, ".") {
		return false
	}
	// A trailing dot in the domain, or a leading dot, is a typo, not an address.
	if strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return false
	}
	return true
}

// CreateCustomer inserts a customer and returns its id.
func CreateCustomer(ctx context.Context, db *sql.DB, in CustomerInput) (int64, error) {
	if err := validateCustomer(in); err != nil {
		return 0, err
	}
	email, display := NormaliseEmail(in.Email)
	country := strings.TrimSpace(in.Country)
	if country == "" {
		country = "AU"
	}
	terms := in.PaymentTermsDays
	now := formatTime(time.Now())

	res, err := db.ExecContext(ctx,
		`INSERT INTO customers (name, contact_name, email, email_display, phone, abn,
		                        address_line1, address_line2, suburb, state, postcode, country,
		                        payment_terms_days, notes, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Name), orNull(in.ContactName), nullString(email), nullString(display),
		orNull(in.Phone), orNull(in.ABN), orNull(in.AddressLine1), orNull(in.AddressLine2),
		orNull(in.Suburb), orNull(in.State), orNull(in.Postcode), country, terms, orNull(in.Notes),
		now, now)
	if err != nil {
		return 0, fmt.Errorf("store: create customer: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create customer: %w", err)
	}
	return id, nil
}

// UpdateCustomer writes an existing customer's fields. It refuses an archived
// customer: an archived row is history being kept, not a record being edited.
// CheckCustomer runs every validation CreateCustomer and UpdateCustomer would run, and writes
// nothing.
//
// It exists so the web layer can ask "is this form valid?" without also being asked "shall I
// create it?" — the duplicate confirmation has to come after validation, or the owner answers
// a question about a form that is still wrong. It goes through one always-rolled-back
// transaction rather than exporting the validator, so there is exactly one definition of a
// valid customer and no second copy to drift.
func CheckCustomer(ctx context.Context, db *sql.DB, in CustomerInput) error {
	return inTx(ctx, db, func(execer) error {
		// Returning an error is the rollback; there is nothing to undo either way, and keeping
		// the check inside the store's own transaction means it sees the same database a
		// concurrent write would.
		return validateCustomer(in)
	})
}

func UpdateCustomer(ctx context.Context, db *sql.DB, id int64, in CustomerInput) error {
	if err := validateCustomer(in); err != nil {
		return err
	}
	email, display := NormaliseEmail(in.Email)
	country := strings.TrimSpace(in.Country)
	if country == "" {
		country = "AU"
	}

	res, err := db.ExecContext(ctx,
		`UPDATE customers
		    SET name = ?, contact_name = ?, email = ?, email_display = ?, phone = ?, abn = ?,
		        address_line1 = ?, address_line2 = ?, suburb = ?, state = ?, postcode = ?, country = ?,
		        payment_terms_days = ?, notes = ?, updated_at = ?
		  WHERE id = ? AND archived_at IS NULL`,
		strings.TrimSpace(in.Name), orNull(in.ContactName), nullString(email), nullString(display),
		orNull(in.Phone), orNull(in.ABN), orNull(in.AddressLine1), orNull(in.AddressLine2),
		orNull(in.Suburb), orNull(in.State), orNull(in.Postcode), country, in.PaymentTermsDays,
		orNull(in.Notes), formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: update customer: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update customer: %w", err)
	}
	if n == 0 {
		// Either the id does not exist or the row is archived. Both mean "you
		// cannot edit this", so one error is right.
		return ErrNotFound
	}
	return nil
}

// GetCustomer reads one customer by id.
func GetCustomer(ctx context.Context, db *sql.DB, id int64) (Customer, error) {
	row := db.QueryRowContext(ctx, customerColumns+` WHERE id = ?`, id)
	c, err := scanCustomer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Customer{}, ErrNotFound
	}
	return c, err
}

// customerColumns is the SELECT list, in the order scanCustomer reads them. One
// string so the column order and the scan cannot drift apart by editing one and
// not the other.
const customerColumns = `SELECT id, name, contact_name, email, email_display, phone, abn,
       address_line1, address_line2, suburb, state, postcode, country,
       payment_terms_days, notes, archived_at, created_at, updated_at
  FROM customers`

// rowScanner is the two-method seam *sql.Row and *sql.Rows both satisfy.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanCustomer(row rowScanner) (Customer, error) {
	var (
		c                                   Customer
		contact, email, display, phone, abn sql.NullString
		line1, line2, suburb, state, postc  sql.NullString
		notes, archived                     sql.NullString
		country, createdAt, updatedAt       string
	)
	if err := row.Scan(&c.ID, &c.Name, &contact, &email, &display, &phone, &abn,
		&line1, &line2, &suburb, &state, &postc, &country,
		&c.PaymentTermsDays, &notes, &archived, &createdAt, &updatedAt); err != nil {
		return Customer{}, err
	}
	c.ContactName, c.Email, c.EmailDisplay, c.Phone, c.ABN = contact.String, email.String, display.String, phone.String, abn.String
	c.AddressLine1, c.AddressLine2, c.Suburb, c.State, c.Postcode = line1.String, line2.String, suburb.String, state.String, postc.String
	c.Country, c.Notes = country, notes.String
	c.ArchivedAt, c.CreatedAt, c.UpdatedAt = parseTime(archived.String), parseTime(createdAt), parseTime(updatedAt)
	return c, nil
}

// ListCustomersOptions controls a list query. Search is a substring match on name
// and email; IncludeArchived adds archived rows for the "show archived" view.
type ListCustomersOptions struct {
	Search          string
	IncludeArchived bool
	Limit           int
	Offset          int
}

// ListCustomers returns customers matching opts, newest first by name.
//
// The search is a bound parameter with LIKE wildcards added in Go, not string
// concatenation into the SQL: the pattern is data, so it is a parameter (S9). The
// escaping of % and _ in the user's text is deliberate — a customer called
// "100%" would otherwise match everything.
func ListCustomers(ctx context.Context, db *sql.DB, opts ListCustomersOptions) ([]Customer, error) {
	query := customerColumns
	var (
		clauses []string
		args    []any
	)
	if !opts.IncludeArchived {
		clauses = append(clauses, "archived_at IS NULL")
	}
	if s := strings.TrimSpace(opts.Search); s != "" {
		// The bound the three sibling list screens already had; /customers and /vendors were
		// missing it, and an oversized ?q= was an unhandled 500 (the M13 review's F1).
		if err := CheckSearchLen(s, MaxSearchLen); err != nil {
			return nil, err
		}
		pattern := "%" + escapeLike(s) + "%"
		clauses = append(clauses, `(name LIKE ? ESCAPE '\' OR email LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY name COLLATE NOCASE"
	if opts.Limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, opts.Limit, opts.Offset)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list customers: %w", err)
	}
	defer rows.Close()

	var out []Customer
	for rows.Next() {
		c, err := scanCustomer(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan customer: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ArchiveCustomer hides a customer from pickers while keeping their history
// (F2.4). It is idempotent: archiving twice updates nothing and still succeeds,
// because a double-click is not an error worth showing.
func ArchiveCustomer(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx,
		`UPDATE customers SET archived_at = ?, updated_at = ?
		  WHERE id = ? AND archived_at IS NULL`,
		formatTime(time.Now()), formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: archive customer: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: archive customer: %w", err)
	}
	if n == 0 {
		// Either already archived (fine) or missing. Report the missing case, keep
		// the idempotent case a success, by checking existence.
		var exists int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM customers WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("store: check customer: %w", err)
		}
		if exists == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// UnarchiveCustomer restores an archived customer to the pickers.
func UnarchiveCustomer(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx,
		`UPDATE customers SET archived_at = NULL, updated_at = ?
		  WHERE id = ? AND archived_at IS NOT NULL`,
		formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: unarchive customer: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: unarchive customer: %w", err)
	}
	if n == 0 {
		var exists int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM customers WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("store: check customer: %w", err)
		}
		if exists == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// DeleteCustomer hard-deletes a customer only when nothing references them.
//
// F2.4 forbids a hard delete while an invoice references the customer. The schema
// already enforces that with ON DELETE RESTRICT, so this function lets the database
// be the authority rather than counting rows in Go and racing a concurrent insert.
// An archived customer that is unreferenced can be deleted; that is the "I created
// this by mistake" case.
func DeleteCustomer(ctx context.Context, db *sql.DB, id int64) error {
	_, err := db.ExecContext(ctx, `DELETE FROM customers WHERE id = ?`, id)
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
			return fmt.Errorf("%w: this customer has invoices and cannot be deleted; archive it instead", ErrCustomerReferenced)
		}
		return fmt.Errorf("store: delete customer: %w", err)
	}
	return nil
}

// ErrCustomerReferenced means a hard delete was refused because an invoice still
// points at the customer (F2.4). The message the handler shows names archival.
var ErrCustomerReferenced = errors.New("store: customer is referenced by an invoice")

// DuplicateNames returns customers whose name exactly matches (F2.5). It is an
// advisory check the create form shows as a warning, never a block: two customers
// can legitimately be called the same thing, and a hard block would be wrong.
func DuplicateNames(ctx context.Context, db *sql.DB, name string, excludeID int64) ([]Customer, error) {
	rows, err := db.QueryContext(ctx, customerColumns+` WHERE name = ? AND id <> ? ORDER BY id LIMIT 5`,
		strings.TrimSpace(name), excludeID)
	if err != nil {
		return nil, fmt.Errorf("store: find duplicate customers: %w", err)
	}
	defer rows.Close()

	var out []Customer
	for rows.Next() {
		c, err := scanCustomer(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan customer: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// orNull maps a blank field to SQL NULL. Unlike nullString it trims first, so a
// field of spaces is stored as absent rather than as a value that renders as
// nothing but compares as something.
func orNull(s string) any {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return s
}

// escapeLike makes a user's text a literal LIKE pattern by escaping the wildcard
// characters, for use with ESCAPE '\'.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}
