package store

// Expense storage (F6): business spending, its GST component, and the receipt.
//
// Five rules shape this file, and each one is a requirement rather than a
// preference:
//
//  1. **GST is an amount in cents, never a rate** (F6.2). The default is one
//     eleventh of the GST-inclusive total, rounded half-up, and it is **zero when the
//     business is not registered for GST** — recording a credit an unregistered
//     business cannot claim would make the P&L lie. The default is computed by
//     money.GSTOfInclusive so there is exactly one rounding rule in the application;
//     a second implementation here would be a cent-level disagreement with the
//     invoice side. The stored value is always editable per expense.
//  2. **The schema refuses what the code refuses.** gst_cents has a CHECK that it is
//     between zero and the total, and amount_cents that it is non-negative. A caller
//     cannot record GST larger than the amount it is a component of, even if a future
//     handler forgets to ask.
//  3. **A receipt is an opaque key, never a filename** (F6.4). The uploaded name is
//     attacker-controlled and is kept only as a display label; the bytes live under a
//     generated key. The blob store enforces that, and this file never joins a
//     user-supplied string into a path.
//  4. **Receipts are never deleted by the app** (F12.8, ADR-011). They are business
//     records the ATO requires for five years, so there is no sweep, no expiry, and
//     no delete-an-expense-deletes-its-receipt. This is the opposite of statement
//     files (internal/banking), and the distinction is deliberate.
//  5. **An expense created from a bank debit is linked, not duplicated** (F6.3,
//     ADR-010). The link lives in `bank_matches`; there is no `bank_transaction_id`
//     column here. Importing the same statement twice cannot therefore create a
//     second expense for one debit.
//
// Amounts are money.Cents end to end (ADR-006). No float appears in this file, and
// internal/money's float test scans the package for one.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// Expense categories (F6.1).
//
// F6.1 asks for "a small fixed list plus free-text": the list is what makes a
// category filter and a P&L breakdown possible without asking the owner to
// remember their own spelling, and free text is what stops a new kind of spending
// requiring a migration. So the list is a suggestion set, and `category` is a
// plain TEXT column — but the suggestions are declared here, once, so the form's
// dropdown and the report's grouping cannot disagree.
var expenseCategories = []string{
	"Advertising",
	"Bank fees",
	"Contractors",
	"Equipment",
	"Insurance",
	"Materials",
	"Motor vehicle",
	"Office",
	"Professional fees",
	"Rent",
	"Subscriptions",
	"Travel",
	"Utilities",
	"Other",
}

// ExpenseCategories returns the suggested categories, for a form's datalist.
func ExpenseCategories() []string {
	out := make([]string, len(expenseCategories))
	copy(out, expenseCategories)
	return out
}

const (
	maxCategoryLen = 80
	maxDescLen     = 500
	maxRefLen      = 120
)

// Expense is a row from the `expenses` table.
type Expense struct {
	ID          int64
	VendorID    int64
	VendorName  string
	SpentOn     time.Time
	Amount      money.Cents
	GST         money.Cents
	Category    string
	Description string
	Reference   string
	ReceiptKey  string
	Notes       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// HasReceipt reports whether the expense carries an attachment.
func (e Expense) HasReceipt() bool { return e.ReceiptKey != "" }

// ExpenseInput is the writable shape. GST is a pointer because F6.2's default and
// an explicit zero are different facts: an owner typing 0 for a GST-free purchase
// must not be given the computed 1/11 back.
type ExpenseInput struct {
	VendorID    int64
	SpentOn     string
	Amount      money.Cents
	GST         *money.Cents
	Category    string
	Description string
	Reference   string
	Notes       string
	// Receipt is the attachment to store, if one was uploaded.
	Receipt *ReceiptUpload
	// MatchTransactionID links the new expense to a bank debit in the same action
	// (F7.6.2). Zero means "not created from a statement line".
	MatchTransactionID int64
	// KeepReceiptKey retains an existing attachment on an edit. A nil Receipt with a
	// non-empty KeepReceiptKey keeps the current one; a nil Receipt with an empty
	// key on an existing expense removes it only if RemoveReceipt is set, which is a
	// deliberate action rather than an accidental omission.
	KeepReceiptKey string
	RemoveReceipt  bool
}

// ReceiptUpload is one uploaded attachment, already validated by magic bytes.
//
// Validating before it reaches the store is deliberate: the store owns the key and
// the bytes, the handler owns "is this a PDF or an image", and a value that failed
// that check never becomes a file on the volume.
type ReceiptUpload struct {
	// OriginalName is the display label only. It is never a path segment (F6.4).
	OriginalName string
	// ContentType is the sniffed type, e.g. "application/pdf".
	ContentType string
	Bytes       []byte
}

// ExpenseFilters narrows an expense list.
type ExpenseFilters struct {
	// FY is an Australian financial-year label ("2026-27") over the spend date.
	FY string
	// Category is an exact match. VendorID is exact too; 0 means any.
	Category string
	VendorID int64
	// Search matches the description, reference and vendor name.
	Search string
	Limit  int
	Offset int
}

// ListExpenses returns expenses matching the filters, newest first.
func ListExpenses(ctx context.Context, db *sql.DB, f ExpenseFilters) ([]Expense, error) {
	query := expenseColumns
	var (
		clauses []string
		args    []any
	)
	if f.FY != "" {
		start, end, err := invoice.FYBounds(f.FY)
		if err != nil {
			return nil, &ValidationError{Field: "fy", Message: "That is not a financial year."}
		}
		// spent_on is an ISO date string, so a same-day BETWEEN is the whole day and
		// the FY boundary needs no time-of-day handling: 30 June is in the old FY and
		// 1 July in the new one, which is the boundary test M11 asserts.
		clauses = append(clauses, "e.spent_on BETWEEN ? AND ?")
		args = append(args, formatDate(start), formatDate(end))
	}
	if c := strings.TrimSpace(f.Category); c != "" {
		// "Uncategorised" is the P&L's *label* for a row with no category (F8.3), not a stored
		// value, so filtering on it literally matched nothing: the figure on the report linked
		// to an empty list (F8.8). The sentinel is recognised here and translated into the NULL
		// test the label actually means.
		if c == UncategorisedLabel {
			clauses = append(clauses, `(e.category IS NULL OR trim(e.category) = '')`)
		} else {
			clauses = append(clauses, "e.category = ?")
			args = append(args, c)
		}
	}
	if f.VendorID > 0 {
		clauses = append(clauses, "e.vendor_id = ?")
		args = append(args, f.VendorID)
	}
	if s := strings.TrimSpace(f.Search); s != "" {
		if err := CheckSearchLen(s, MaxSearchLen); err != nil {
			return nil, err
		}
		pattern := "%" + escapeLike(s) + "%"
		clauses = append(clauses,
			`(e.description LIKE ? ESCAPE '\' OR e.reference LIKE ? ESCAPE '\'
			  OR e.vendor_id IN (SELECT id FROM vendors WHERE name LIKE ? ESCAPE '\'))`)
		args = append(args, pattern, pattern, pattern)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	// Newest first, and id as the tiebreak so two expenses on one day have a stable
	// order rather than whatever the index happens to return.
	query += " ORDER BY e.spent_on DESC, e.id DESC"
	if f.Limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, f.Limit, f.Offset)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list expenses: %w", err)
	}
	defer rows.Close()

	var out []Expense
	for rows.Next() {
		e, err := scanExpense(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan expense: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// expenseColumns is the SELECT list, in scan order.
const expenseColumns = `SELECT e.id, coalesce(e.vendor_id, 0), coalesce(v.name, ''),
       e.spent_on, e.amount_cents, e.gst_cents, coalesce(e.category, ''),
       e.description, coalesce(e.reference, ''), coalesce(e.receipt_key, ''),
       coalesce(e.notes, ''), e.created_at, e.updated_at
  FROM expenses e
  LEFT JOIN vendors v ON v.id = e.vendor_id`

// GetExpense reads one expense.
func GetExpense(ctx context.Context, db *sql.DB, id int64) (Expense, error) {
	row := db.QueryRowContext(ctx, expenseColumns+" WHERE e.id = ?", id)
	e, err := scanExpense(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Expense{}, ErrNotFound
	}
	if err != nil {
		return Expense{}, fmt.Errorf("store: read expense: %w", err)
	}
	return e, nil
}

// ExpenseTotals is the filtered set's arithmetic, for the list header. It is a
// query rather than a stored column for the same reason invoice outstanding is:
// a stored total goes stale the moment a row is edited (F4.4).
type ExpenseTotals struct {
	Count  int
	Amount money.Cents
	GST    money.Cents
}

// SumExpenses totals the same filter the list used, so the header cannot disagree
// with the rows under it.
//
// It is the query form, for a caller that has not read the rows yet. A screen that
// already holds them should call TotalsForRows instead (see the M10 review's N-11:
// the expenses list ran this filter three times per request).
func SumExpenses(ctx context.Context, db *sql.DB, f ExpenseFilters) (ExpenseTotals, error) {
	// Reuse the list's clause builder by running it without a limit and summing in
	// Go: the filters are few, the dataset is one business's spending, and a second
	// hand-written WHERE would be the copy that drifts.
	f.Limit, f.Offset = 0, 0
	list, err := ListExpenses(ctx, db, f)
	if err != nil {
		return ExpenseTotals{}, err
	}
	totals, _ := TotalsForRows(list)
	return totals, nil
}

// TotalsForRows computes the list header and the category breakdown from rows a
// caller already has, in one pass. It is the same arithmetic SumExpenses performs, so
// a screen that uses it cannot disagree with one that queries — and it removes the
// duplicate scans the M10 review flagged as debt (N-11: `/expenses` ran the filter
// three times, once per figure).
func TotalsForRows(expenses []Expense) (ExpenseTotals, []CategoryTotal) {
	var t ExpenseTotals
	byCategory := make(map[string]*CategoryTotal, 8)
	var order []string
	for _, e := range expenses {
		t.Count++
		t.Amount = t.Amount.Add(e.Amount)
		t.GST = t.GST.Add(e.GST)

		name := strings.TrimSpace(e.Category)
		if name == "" {
			name = UncategorisedLabel
		}
		ct, ok := byCategory[name]
		if !ok {
			ct = &CategoryTotal{Category: name}
			byCategory[name] = ct
			order = append(order, name)
		}
		ct.Amount = ct.Amount.Add(e.Amount)
		ct.Count++
	}
	out := make([]CategoryTotal, 0, len(order))
	for _, name := range order {
		out = append(out, *byCategory[name])
	}
	sortCategoryTotals(out)
	return t, out
}

// UncategorisedLabel is how a row with no category is reported and linked (F8.3/F8.8). It is
// exported because the report's drill-through has to send the same string back, and two
// spellings of it is exactly how the link stopped matching its total.
const UncategorisedLabel = "Uncategorised"

// CategoryTotal is one line of an expense breakdown by category.
type CategoryTotal struct {
	Category string
	Amount   money.Cents
	Count    int
}

// ExpenseTotalsByCategory groups the filtered expenses by category, largest first.
// Uncategorised rows are reported under "Uncategorised" rather than dropped: a total
// that does not include them would disagree with SumExpenses.
func ExpenseTotalsByCategory(ctx context.Context, db *sql.DB, f ExpenseFilters) ([]CategoryTotal, error) {
	f.Limit, f.Offset = 0, 0
	list, err := ListExpenses(ctx, db, f)
	if err != nil {
		return nil, err
	}
	_, byCategory := TotalsForRows(list)
	return byCategory, nil
}

// sortCategoryTotals orders by amount descending, then name ascending. It is a
// hand-written insertion sort rather than a sort.Slice closure because the slices are
// a handful of rows and a stable order matters more than the asymptotics.
func sortCategoryTotals(totals []CategoryTotal) {
	for i := 1; i < len(totals); i++ {
		for j := i; j > 0; j-- {
			if totals[j].Amount.Compare(totals[j-1].Amount) < 0 ||
				(totals[j].Amount == totals[j-1].Amount && totals[j].Category >= totals[j-1].Category) {
				break
			}
			totals[j], totals[j-1] = totals[j-1], totals[j]
		}
	}
}

// CreateExpense validates an expense, computes its GST default and stores the
// receipt, in that order, inside one transaction so a receipt that cannot be written
// does not leave a row pointing at nothing.
//
// gstRegistered decides the default only (F6.2); an explicit value always wins.
func CreateExpense(ctx context.Context, db *sql.DB, blobs *BlobStore, gstRegistered bool, in ExpenseInput) (int64, error) {
	if err := validateExpense(in, gstRegistered); err != nil {
		return 0, err
	}
	spentOn, err := parseDateOrError(in.SpentOn, "spent_on", "Enter the date of the expense.")
	if err != nil {
		return 0, err
	}
	gst := resolveGST(in, gstRegistered)

	var id int64
	err = inTx(ctx, db, func(ex execer) error {
		if in.VendorID > 0 {
			if err := requireVendor(ctx, ex, in.VendorID); err != nil {
				return err
			}
		}
		var (
			key    string
			stored StoredBlob
		)
		if in.Receipt != nil {
			var err error
			stored, err = blobs.Put(in.Receipt.Bytes, in.Receipt.ContentType, in.Receipt.OriginalName)
			if err != nil {
				return err
			}
			// A blob written inside a transaction that then rolls back is orphaned on
			// the volume, so every failure below removes it.
			key = stored.Key
		}
		now := formatTime(time.Now())
		res, err := ex.ExecContext(ctx,
			`INSERT INTO expenses (vendor_id, spent_on, amount_cents, gst_cents, category,
			                       description, reference, receipt_key, notes, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			orNullID(in.VendorID), formatDate(spentOn), int64(in.Amount), int64(gst),
			orNull(strings.TrimSpace(in.Category)), strings.TrimSpace(in.Description),
			orNull(strings.TrimSpace(in.Reference)), orNull(key), orNull(strings.TrimSpace(in.Notes)),
			now, now)
		if err != nil {
			blobs.Discard(key)
			return fmt.Errorf("store: create expense: %w", err)
		}
		id, err = res.LastInsertId()
		if err != nil {
			blobs.Discard(key)
			return fmt.Errorf("store: create expense: %w", err)
		}
		if key != "" {
			if err := recordBlobMeta(ctx, ex, stored); err != nil {
				blobs.Discard(key)
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// UpdateExpense writes an existing expense.
//
// The receipt rules are explicit because "no upload" and "remove the attachment" are
// different intentions on an edit form, and inferring one from the absence of the
// other is how an edit silently destroys a five-year business record (F12.8).
func UpdateExpense(ctx context.Context, db *sql.DB, blobs *BlobStore, gstRegistered bool, id int64, in ExpenseInput) error {
	if err := validateExpense(in, gstRegistered); err != nil {
		return err
	}
	spentOn, err := parseDateOrError(in.SpentOn, "spent_on", "Enter the date of the expense.")
	if err != nil {
		return err
	}

	return inTx(ctx, db, func(ex execer) error {
		current, err := getExpenseInTx(ctx, ex, id)
		if err != nil {
			return err
		}
		// An edit that does not mention GST keeps the stored figure. This is not the create
		// rule ("blank means the default") and must not be: the form hides the GST field while
		// the business is unregistered, so an edit of an unrelated field posted no `gst` at
		// all, resolveGST read that as a deliberate zero, and a five-year business record's
		// recorded GST was destroyed in passing. F5a.5 says such figures can legitimately be
		// non-zero on a database whose flag is off.
		gst := current.GST
		switch {
		case in.GST != nil:
			// An explicit value always wins (F6.2).
			gst = *in.GST
		case current.GST.IsZero() && gstRegistered:
			// Registered, and nothing was recorded: the amount changed, so re-derive the
			// default rather than leaving an old zero against a new total.
			gst = money.GSTOfInclusive(in.Amount)
		}
		if in.VendorID > 0 {
			if err := requireVendor(ctx, ex, in.VendorID); err != nil {
				return err
			}
		}

		key := current.ReceiptKey
		// A new upload replaces; otherwise keep, unless removal was asked for.
		if in.Receipt != nil {
			stored, err := blobs.Put(in.Receipt.Bytes, in.Receipt.ContentType, in.Receipt.OriginalName)
			if err != nil {
				return err
			}
			old := key
			key = stored.Key
			if err := recordBlobMeta(ctx, ex, stored); err != nil {
				blobs.Discard(key)
				return err
			}
			// The superseded blob is removed only after the row points at the new one,
			// in the same transaction, so a crash cannot leave the row pointing at a
			// deleted file. A receipt that a replaced expense no longer references is
			// not a business record of anything.
			if old != "" {
				blobs.Discard(old)
			}
		} else if in.RemoveReceipt && key != "" {
			// Removal is deliberate, so the blob goes with it. This is the one path
			// that deletes a receipt on purpose; the app never expires one.
			old := key
			key = ""
			blobs.Discard(old)
		} else if in.KeepReceiptKey != "" && current.ReceiptKey == "" {
			// A key was carried through the form for an expense that has none. Fail
			// rather than write a dangling reference.
			return &ValidationError{Field: "receipt", Message: "That expense has no receipt to keep."}
		}

		res, err := ex.ExecContext(ctx,
			`UPDATE expenses
			    SET vendor_id = ?, spent_on = ?, amount_cents = ?, gst_cents = ?,
			        category = ?, description = ?, reference = ?, receipt_key = ?,
			        notes = ?, updated_at = ?
			  WHERE id = ?`,
			orNullID(in.VendorID), formatDate(spentOn), int64(in.Amount), int64(gst),
			orNull(strings.TrimSpace(in.Category)), strings.TrimSpace(in.Description),
			orNull(strings.TrimSpace(in.Reference)), orNull(key),
			orNull(strings.TrimSpace(in.Notes)), formatTime(time.Now()), id)
		if err != nil {
			return fmt.Errorf("store: update expense: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: update expense: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DeleteExpense removes an expense row.
//
// The receipt is deleted with it **only when nothing else references it**, and this is
// the app's one deliberate receipt deletion (as opposed to expiry, which does not
// exist). Unlinking an expense from a bank line first is required: a matched expense is
// evidence about a statement line, so removing it would leave the line matched to
// nothing (the same rule as payments, M8).
func DeleteExpense(ctx context.Context, db *sql.DB, blobs *BlobStore, id int64) error {
	return inTx(ctx, db, func(ex execer) error {
		var matches int
		if err := ex.QueryRowContext(ctx,
			`SELECT count(*) FROM bank_matches WHERE expense_id = ?`, id).Scan(&matches); err != nil {
			return fmt.Errorf("store: count matches for the expense: %w", err)
		}
		if matches > 0 {
			return &ValidationError{Field: "expense", Message: "That expense is matched to a bank transaction. Un-match it first."}
		}

		current, err := getExpenseInTx(ctx, ex, id)
		if err != nil {
			return err
		}
		res, err := ex.ExecContext(ctx, `DELETE FROM expenses WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("store: delete expense: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: delete expense: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		// An audit row in the same transaction (M13, closing the M10 review's N-4). Until now a
		// delete left a row in `audit_log` only because a handler chose to write one — the store
		// itself was silent, so a caller that forgot produced a five-year business record
		// vanishing with no trace. Expenses remain a hard delete by decision (F12.8 forbids
		// *automatic* deletion, and a soft delete would need a filter in every read); what was
		// missing is the record that it happened, with what it was.
		if err := AuditedIn(ctx, ex, "expense", id, "deleted",
			fmt.Sprintf("%s on %s, %s, GST %s%s", current.Description,
				current.SpentOn.Format("2006-01-02"), current.Amount.Format(), current.GST.Format(),
				receiptNote(current.ReceiptKey))); err != nil {
			return err
		}
		if current.ReceiptKey != "" {
			blobs.Discard(current.ReceiptKey)
		}
		return nil
	})
}

// receiptNote says whether a receipt went with the deleted expense, so the audit row records
// that the attachment is gone too — which is the part a future reader is most likely to need.
func receiptNote(key string) string {
	if key == "" {
		return ""
	}
	return " (receipt discarded)"
}

// ---------------------------------------------------------------- helpers

// getExpenseInTx reads one expense inside a transaction, with the facts a delete needs to
// record: what it was, when, how much, and whether a receipt is about to go with it.
func getExpenseInTx(ctx context.Context, ex execer, id int64) (Expense, error) {
	row := ex.QueryRowContext(ctx,
		`SELECT coalesce(receipt_key, ''), coalesce(notes, ''), spent_on,
		        amount_cents, gst_cents, description
		   FROM expenses WHERE id = ?`, id)
	var (
		key, notes, spentOn, description string
		amount, gst                      int64
	)
	if err := row.Scan(&key, &notes, &spentOn, &amount, &gst, &description); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Expense{}, ErrNotFound
		}
		return Expense{}, fmt.Errorf("store: read expense: %w", err)
	}
	spent, err := parseDate(spentOn)
	if err != nil {
		return Expense{}, err
	}
	return Expense{
		ID: id, ReceiptKey: key, Notes: notes, SpentOn: spent,
		Amount: money.Cents(amount), GST: money.Cents(gst), Description: description,
	}, nil
}

// requireVendor refuses a vendor id that does not exist, so a forged or stale form
// value cannot create an expense pointing at nothing.
func requireVendor(ctx context.Context, ex execer, id int64) error {
	var n int
	if err := ex.QueryRowContext(ctx, `SELECT count(*) FROM vendors WHERE id = ?`, id).Scan(&n); err != nil {
		return fmt.Errorf("store: read the vendor: %w", err)
	}
	if n == 0 {
		return &ValidationError{Field: "vendor", Message: "That vendor does not exist."}
	}
	return nil
}

// resolveGST applies F6.2: an explicit value wins; otherwise the default is one
// eleventh when registered and zero when not.
func resolveGST(in ExpenseInput, registered bool) money.Cents {
	if in.GST != nil {
		return *in.GST
	}
	if !registered {
		return 0
	}
	return money.GSTOfInclusive(in.Amount)
}

// validateExpense is the boundary check. Every rule here is also protected by the
// schema where possible (non-negative amount, GST ≤ amount, non-blank description),
// but the store validates first so the form gets a field-level message rather than a
// constraint violation.
func validateExpense(in ExpenseInput, registered bool) error {
	if strings.TrimSpace(in.Description) == "" {
		return &ValidationError{Field: "description", Message: "Describe what was bought."}
	}
	if len(in.Description) > maxDescLen {
		return &ValidationError{Field: "description", Message: fmt.Sprintf("The description must be %d characters or fewer.", maxDescLen)}
	}
	if in.Amount.IsZero() || in.Amount.IsNegative() {
		return &ValidationError{Field: "amount", Message: "Enter an amount greater than zero."}
	}
	if in.GST != nil {
		if in.GST.IsNegative() {
			return &ValidationError{Field: "gst", Message: "GST cannot be negative."}
		}
		if in.GST.Compare(in.Amount) > 0 {
			return &ValidationError{Field: "gst", Message: "GST cannot be more than the total amount."}
		}
	}
	if len(in.Category) > maxCategoryLen {
		return &ValidationError{Field: "category", Message: fmt.Sprintf("The category must be %d characters or fewer.", maxCategoryLen)}
	}
	if len(in.Reference) > maxRefLen {
		return &ValidationError{Field: "reference", Message: fmt.Sprintf("The reference must be %d characters or fewer.", maxRefLen)}
	}
	if len(in.Notes) > maxNotesLen {
		return &ValidationError{Field: "notes", Message: fmt.Sprintf("Notes must be %d characters or fewer.", maxNotesLen)}
	}
	if in.Receipt != nil {
		if len(in.Receipt.Bytes) == 0 {
			return &ValidationError{Field: "receipt", Message: "That file is empty."}
		}
	}
	return nil
}

// scanExpense reads one row in expenseColumns order.
func scanExpense(row rowScanner) (Expense, error) {
	var (
		e         Expense
		spentOn   string
		amount    int64
		gst       int64
		createdAt string
		updatedAt string
	)
	if err := row.Scan(&e.ID, &e.VendorID, &e.VendorName, &spentOn, &amount, &gst,
		&e.Category, &e.Description, &e.Reference, &e.ReceiptKey, &e.Notes,
		&createdAt, &updatedAt); err != nil {
		return Expense{}, err
	}
	d, err := parseDate(spentOn)
	if err != nil {
		return Expense{}, err
	}
	e.SpentOn = d
	e.Amount, e.GST = money.Cents(amount), money.Cents(gst)
	e.CreatedAt, e.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return e, nil
}

// parseDateOrError turns a form's date field into a date, naming the field on failure.
func parseDateOrError(s, field, message string) (time.Time, error) {
	d, err := parseDate(strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, &ValidationError{Field: field, Message: message}
	}
	return d, nil
}

// orNullID returns nil for the zero id, so an absent vendor is NULL rather than a
// reference to a row that does not exist.
func orNullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}
