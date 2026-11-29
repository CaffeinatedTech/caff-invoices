package store

// Vendor storage (F3). Vendors are the expense-side counterparty: same archival
// rule as customers (F3.2), no invoices, and no address or payment terms because
// nothing is ever sent to them.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Vendor is a row from the `vendors` table.
type Vendor struct {
	ID           int64
	Name         string
	Email        string
	EmailDisplay string
	Phone        string
	ABN          string
	Notes        string
	ArchivedAt   time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Archived reports whether the vendor has been archived.
func (v Vendor) Archived() bool { return !v.ArchivedAt.IsZero() }

// VendorInput is the writable shape.
type VendorInput struct {
	Name  string
	Email string
	Phone string
	ABN   string
	Notes string
}

func validateVendor(in VendorInput) error {
	switch {
	case strings.TrimSpace(in.Name) == "":
		return &ValidationError{Field: "name", Message: "A name is required."}
	case len(in.Name) > maxNameLen:
		return &ValidationError{Field: "name", Message: fmt.Sprintf("Name must be %d characters or fewer.", maxNameLen)}
	}
	if len(in.Notes) > maxNotesLen {
		return &ValidationError{Field: "notes", Message: fmt.Sprintf("Notes must be %d characters or fewer.", maxNotesLen)}
	}
	if in.Email != "" && !looksLikeEmail(in.Email) {
		return &ValidationError{Field: "email", Message: "That does not look like an email address."}
	}
	return nil
}

// CreateVendor inserts a vendor and returns its id.
func CreateVendor(ctx context.Context, db *sql.DB, in VendorInput) (int64, error) {
	if err := validateVendor(in); err != nil {
		return 0, err
	}
	email, display := NormaliseEmail(in.Email)
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`INSERT INTO vendors (name, email, email_display, phone, abn, notes, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Name), nullString(email), nullString(display),
		orNull(in.Phone), orNull(in.ABN), orNull(in.Notes), now, now)
	if err != nil {
		return 0, fmt.Errorf("store: create vendor: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create vendor: %w", err)
	}
	return id, nil
}

// UpdateVendor writes an existing, non-archived vendor.
func UpdateVendor(ctx context.Context, db *sql.DB, id int64, in VendorInput) error {
	if err := validateVendor(in); err != nil {
		return err
	}
	email, display := NormaliseEmail(in.Email)
	res, err := db.ExecContext(ctx,
		`UPDATE vendors
		    SET name = ?, email = ?, email_display = ?, phone = ?, abn = ?, notes = ?, updated_at = ?
		  WHERE id = ? AND archived_at IS NULL`,
		strings.TrimSpace(in.Name), nullString(email), nullString(display),
		orNull(in.Phone), orNull(in.ABN), orNull(in.Notes), formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: update vendor: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update vendor: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetVendor reads one vendor.
func GetVendor(ctx context.Context, db *sql.DB, id int64) (Vendor, error) {
	row := db.QueryRowContext(ctx, vendorColumns+` WHERE id = ?`, id)
	v, err := scanVendor(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Vendor{}, ErrNotFound
	}
	return v, err
}

const vendorColumns = `SELECT id, name, email, email_display, phone, abn, notes, archived_at, created_at, updated_at
  FROM vendors`

func scanVendor(row rowScanner) (Vendor, error) {
	var (
		v                                 Vendor
		email, display, phone, abn, notes sql.NullString
		created, updated                  string
		archivedNull                      sql.NullString
	)
	if err := row.Scan(&v.ID, &v.Name, &email, &display, &phone, &abn, &notes, &archivedNull, &created, &updated); err != nil {
		return Vendor{}, err
	}
	v.Email, v.EmailDisplay, v.Phone, v.ABN, v.Notes = email.String, display.String, phone.String, abn.String, notes.String
	v.ArchivedAt, v.CreatedAt, v.UpdatedAt = parseTime(archivedNull.String), parseTime(created), parseTime(updated)
	return v, nil
}

// ListVendorsOptions is a vendor list query.
type ListVendorsOptions struct {
	Search          string
	IncludeArchived bool
	Limit           int
	Offset          int
}

// ListVendors returns vendors matching opts, sorted by name.
func ListVendors(ctx context.Context, db *sql.DB, opts ListVendorsOptions) ([]Vendor, error) {
	query := vendorColumns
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
		return nil, fmt.Errorf("store: list vendors: %w", err)
	}
	defer rows.Close()

	var out []Vendor
	for rows.Next() {
		v, err := scanVendor(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan vendor: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ArchiveVendor hides a vendor from pickers while keeping expense history (F3.2).
func ArchiveVendor(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx,
		`UPDATE vendors SET archived_at = ?, updated_at = ? WHERE id = ? AND archived_at IS NULL`,
		formatTime(time.Now()), formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: archive vendor: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: archive vendor: %w", err)
	}
	if n == 0 {
		var exists int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM vendors WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("store: check vendor: %w", err)
		}
		if exists == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// UnarchiveVendor restores an archived vendor.
func UnarchiveVendor(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx,
		`UPDATE vendors SET archived_at = NULL, updated_at = ? WHERE id = ? AND archived_at IS NOT NULL`,
		formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: unarchive vendor: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: unarchive vendor: %w", err)
	}
	if n == 0 {
		var exists int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM vendors WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("store: check vendor: %w", err)
		}
		if exists == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// ErrVendorReferenced means a hard delete was refused because an expense points at
// the vendor.
var ErrVendorReferenced = errors.New("store: vendor is referenced by an expense")

// DeleteVendor hard-deletes a vendor only when no expense references them, letting
// the schema's ON DELETE RESTRICT be the authority.
func DeleteVendor(ctx context.Context, db *sql.DB, id int64) error {
	_, err := db.ExecContext(ctx, `DELETE FROM vendors WHERE id = ?`, id)
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
			return fmt.Errorf("%w: this vendor has expenses and cannot be deleted; archive it instead", ErrVendorReferenced)
		}
		return fmt.Errorf("store: delete vendor: %w", err)
	}
	return nil
}
