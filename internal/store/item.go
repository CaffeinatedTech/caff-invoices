package store

// Item storage (F3a, M15): the catalogue of things the business sells.
//
// This is deliberately the smallest CRUD in the app, because a catalogue that is a
// nuisance to maintain stops being used and every invoice goes back to a retyped
// description. Three rules shape it:
//
//  1. **A code is a label, not an identity.** Uniqueness is case-insensitive so
//     "BLT-01" and "blt-01" cannot both exist, but renaming a code is allowed and
//     rewrites the lines that already carry it — in the same transaction, so there is
//     no window where half the history says one thing. The alternative (an integer FK
//     from every line) would let a catalogue edit silently change an issued invoice,
//     which F4.7 forbids; see ADR-018.
//
//  2. **Archiving is the ordinary path; deletion is refused while a code is used.**
//     Archiving hides an item from the picker and touches no document. Deleting is
//     only allowed when no invoice line or recurring template carries the code,
//     enforced by the `items_in_use` view rather than by a second hand-written query
//     that could forget the templates.
//
//  3. **The price is a default, never a constraint.** Nothing in the totals path reads
//     this table. A line stores its own unit price (F4.4), so a price change here
//     affects the next line, not the last invoice.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// Item is one row of the catalogue.
type Item struct {
	ID          int64
	Code        string
	Description string
	// UnitPrice is the default offered when the item is picked. It never overrides a
	// line's own price (F4.4).
	UnitPrice  money.Cents
	ArchivedAt time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// InUse is set by ListItems and GetItem for the screens that offer Delete, so a
	// screen can refuse in the same round trip rather than after a failed POST. It is
	// derived (items_in_use), never stored.
	InUse bool
}

// Archived reports whether the item has been archived.
func (i Item) Archived() bool { return !i.ArchivedAt.IsZero() }

// ItemInput is the writable shape. It mirrors Item without the id and the timestamps,
// so a form cannot post a value that is then trusted.
type ItemInput struct {
	Code        string
	Description string
	// UnitPrice is parsed by the handler (money.Parse), because a form value is a string
	// and this package must not guess at one. An empty price is legal: the item exists,
	// its price is decided per job.
	UnitPrice money.Cents
}

// Item validation limits. The schema enforces the same bounds; these exist so a form
// gets a sentence naming the field rather than a constraint string.
const (
	maxItemCodeLen = 60
)

// ErrItemInUse means a delete was refused because an invoice line or a recurring
// template still carries the code. Archiving is the answer, and the handler says so.
var ErrItemInUse = errors.New("store: item code is used by an invoice or a recurring template")

// ErrItemExists means the code is already taken. Uniqueness is case-insensitive, so
// "BLT-01" collides with "blt-01".
var ErrItemExists = errors.New("store: an item with that code already exists")

// validateItem reports the first problem, naming the field the form uses (Q5).
func validateItem(in ItemInput) error {
	code := strings.TrimSpace(in.Code)
	switch {
	case code == "":
		return &ValidationError{Field: "code", Message: "An item code is required."}
	case len(code) > maxItemCodeLen:
		return &ValidationError{Field: "code", Message: fmt.Sprintf("An item code must be %d characters or fewer.", maxItemCodeLen)}
	case strings.ContainsAny(code, "\r\n\t"):
		// A code is printed in a table cell and on a PDF row; a newline in one is never a
		// typo the owner meant, and it breaks both layouts.
		return &ValidationError{Field: "code", Message: "An item code cannot contain line breaks or tabs."}
	}
	desc := strings.TrimSpace(in.Description)
	switch {
	case desc == "":
		return &ValidationError{Field: "description", Message: "A description is required."}
	case len(desc) > maxLineDescriptionLen:
		return &ValidationError{Field: "description", Message: fmt.Sprintf("A description must be %d characters or fewer.", maxLineDescriptionLen)}
	}
	if in.UnitPrice < 0 {
		return &ValidationError{Field: "unit_price", Message: "Unit price cannot be negative."}
	}
	if err := in.UnitPrice.CheckLineTotal(); err != nil {
		return &ValidationError{Field: "unit_price", Message: "That price is over the limit for one line."}
	}
	return nil
}

// CreateItem inserts a catalogue entry. A duplicate code (case-insensitive) is
// ErrItemExists, mapped from the UNIQUE index so two requests cannot both insert.
func CreateItem(ctx context.Context, db *sql.DB, in ItemInput) (int64, error) {
	if err := validateItem(in); err != nil {
		return 0, err
	}
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`INSERT INTO items (code, description, unit_price_cents, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Code), strings.TrimSpace(in.Description), int64(in.UnitPrice), now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return 0, ErrItemExists
		}
		return 0, fmt.Errorf("store: create item: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create item: %w", err)
	}
	return id, nil
}

// UpdateItem writes a catalogue entry and, when the code changed, rewrites the code on
// every line that carried the old one — invoices and templates alike, in one
// transaction.
//
// Propagation is the reason this function is not a one-line UPDATE. A code is a label
// (ADR-018), so leaving history on an old spelling is the wrong kind of immutability: the
// document would name a product that the catalogue no longer has, and the owner would
// have no way to find it. Amounts are untouched; only the label travels.
func UpdateItem(ctx context.Context, db *sql.DB, id int64, in ItemInput) error {
	if err := validateItem(in); err != nil {
		return err
	}
	code := strings.TrimSpace(in.Code)

	return inTx(ctx, db, func(ex execer) error {
		var oldCode string
		err := ex.QueryRowContext(ctx, `SELECT code FROM items WHERE id = ?`, id).Scan(&oldCode)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: read item for update: %w", err)
		}

		if _, err := ex.ExecContext(ctx,
			`UPDATE items SET code = ?, description = ?, unit_price_cents = ?, updated_at = ?
			  WHERE id = ?`,
			code, strings.TrimSpace(in.Description), int64(in.UnitPrice), formatTime(time.Now()), id); err != nil {
			if isUniqueViolation(err) {
				return ErrItemExists
			}
			return fmt.Errorf("store: update item: %w", err)
		}

		if oldCode == code {
			return nil
		}
		// `IS ?` rather than `= ?` is not needed here (the column is NULL-or-text and the
		// new code is non-empty), but the comparison is case-insensitive to match the
		// index: a line written as "blt-01" belongs to the item "BLT-01".
		for _, q := range []string{
			`UPDATE invoice_lines SET item_code = ? WHERE item_code = ? COLLATE NOCASE`,
			`UPDATE recurring_invoice_lines SET item_code = ? WHERE item_code = ? COLLATE NOCASE`,
		} {
			if _, err := ex.ExecContext(ctx, q, code, oldCode); err != nil {
				return fmt.Errorf("store: propagate the item code: %w", err)
			}
		}
		return nil
	})
}

// GetItem reads one item.
func GetItem(ctx context.Context, db *sql.DB, id int64) (Item, error) {
	row := db.QueryRowContext(ctx, itemColumns+` WHERE i.id = ?`, id)
	it, err := scanItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, err
	}
	if it.InUse, err = ItemInUse(ctx, db, it.Code); err != nil {
		return Item{}, err
	}
	return it, nil
}

// FindItem looks a code up case-insensitively, including archived rows.
//
// Archived rows are included on purpose: an item that was archived after it was used
// still has to answer "what description and price does this code have", or editing an
// old draft would blank it.
func FindItem(ctx context.Context, db *sql.DB, code string) (Item, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return Item{}, ErrNotFound
	}
	row := db.QueryRowContext(ctx, itemColumns+` WHERE i.code = ? COLLATE NOCASE`, code)
	it, err := scanItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, err
	}
	return it, nil
}

// itemColumns selects a row with its derived in-use flag, so no caller has to remember
// to ask ItemInUse separately.
const itemColumns = `SELECT i.id, i.code, i.description, i.unit_price_cents, i.archived_at,
       i.created_at, i.updated_at,
       EXISTS (SELECT 1 FROM items_in_use u WHERE u.code = i.code COLLATE NOCASE) AS in_use
  FROM items i`

func scanItem(row rowScanner) (Item, error) {
	var (
		it               Item
		price            int64
		archived         sql.NullString
		created, updated string
		inUse            int
	)
	if err := row.Scan(&it.ID, &it.Code, &it.Description, &price, &archived, &created, &updated, &inUse); err != nil {
		return Item{}, err
	}
	it.UnitPrice = money.Cents(price)
	it.ArchivedAt, it.CreatedAt, it.UpdatedAt = parseTime(archived.String), parseTime(created), parseTime(updated)
	it.InUse = inUse == 1
	return it, nil
}

// ListItemsOptions is an item list query.
type ListItemsOptions struct {
	Search          string
	IncludeArchived bool
	Limit           int
	Offset          int
}

// ListItems returns items matching opts, sorted by code.
//
// The search is a bounded LIKE over code and description, parameterised (S9), with the
// user's % and _ escaped — a code containing "%" is not a wildcard.
func ListItems(ctx context.Context, db *sql.DB, opts ListItemsOptions) ([]Item, error) {
	query := itemColumns
	var (
		clauses []string
		args    []any
	)
	if !opts.IncludeArchived {
		clauses = append(clauses, "i.archived_at IS NULL")
	}
	if s := strings.TrimSpace(opts.Search); s != "" {
		if err := CheckSearchLen(s, MaxSearchLen); err != nil {
			return nil, err
		}
		pattern := "%" + escapeLike(s) + "%"
		clauses = append(clauses, `(i.code LIKE ? ESCAPE '\' OR i.description LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY i.code COLLATE NOCASE"
	if opts.Limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, opts.Limit, opts.Offset)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list items: %w", err)
	}
	defer rows.Close()

	var out []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan item: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ItemInUse reports whether any invoice line or recurring template carries the code.
func ItemInUse(ctx context.Context, db *sql.DB, code string) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM items_in_use WHERE code = ? COLLATE NOCASE)`, strings.TrimSpace(code)).Scan(&n); err != nil {
		return false, fmt.Errorf("store: check whether an item is in use: %w", err)
	}
	return n == 1, nil
}

// ArchiveItem hides an item from pickers and leaves every existing line alone.
func ArchiveItem(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx,
		`UPDATE items SET archived_at = ?, updated_at = ? WHERE id = ? AND archived_at IS NULL`,
		formatTime(time.Now()), formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: archive item: %w", err)
	}
	return itemTouchedOrMissing(ctx, db, res, id)
}

// UnarchiveItem restores an archived item.
func UnarchiveItem(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx,
		`UPDATE items SET archived_at = NULL, updated_at = ? WHERE id = ? AND archived_at IS NOT NULL`,
		formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: unarchive item: %w", err)
	}
	return itemTouchedOrMissing(ctx, db, res, id)
}

// itemTouchedOrMissing turns a zero-row archive/unarchive into ErrNotFound only when the
// row genuinely does not exist: already-archived (or already-live) is a no-op, not an
// error, which is the same rule the vendor archive follows.
func itemTouchedOrMissing(ctx context.Context, db *sql.DB, res sql.Result, id int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: item update: %w", err)
	}
	if n > 0 {
		return nil
	}
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM items WHERE id = ?`, id).Scan(&exists); err != nil {
		return fmt.Errorf("store: check item: %w", err)
	}
	if exists == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteItem hard-deletes an item only when no line carries its code. The `items_in_use`
// view is the authority; the check here is only so the caller gets ErrItemInUse rather
// than a bare refusal.
//
// It is not a transaction: between the check and the delete another request could add a
// line carrying the code, and this is a single-user app where the worst case is a code on
// a line with no catalogue row — which every migrated invoice already has. ponytail: if
// that ever matters, make it one DELETE ... WHERE NOT EXISTS.
func DeleteItem(ctx context.Context, db *sql.DB, id int64) error {
	it, err := GetItem(ctx, db, id)
	if err != nil {
		return err
	}
	if it.InUse {
		return ErrItemInUse
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id); err != nil {
		return fmt.Errorf("store: delete item: %w", err)
	}
	return nil
}
