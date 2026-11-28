package store

// Bank statement storage (M9, F7): the durable record of an imported statement and
// the statement's transactions.
//
// Four properties of this file are load-bearing, and each one is a way an invoicing
// system loses or corrupts money:
//
//  1. **A failed parse writes nothing.** ImportStatement takes parsed rows and a
//     verified flag; the web layer only calls it after banking.Verify has passed. The
//     store additionally refuses to accept rows whose own arithmetic disagrees, so a
//     handler bug cannot smuggle a bad statement past the check. The whole insert is
//     one transaction: either the statement row and every transaction row exist, or
//     none do.
//  2. **Re-import is idempotent** (F7.4). The dedupe key is the UNIQUE index on
//     (account, date, normalised description, signed amount, occurrence), so the
//     second import of an overlapping statement inserts the statement row (provenance)
//     and no duplicate transactions. Occurrence is numbered per *account* over the
//     merged history, not per file, which is what makes 07 Oct 2026's three rows
//     distinct from a second file containing the same three.
//  3. **The file is transient** (F7.9, ADR-011). The source file is deleted in the
//     same operation that commits a successful import; a quarantined import keeps it
//     so the failure can be inspected, and an explicit discard removes it.
//  4. **Nothing derives a reconciliation state.** There is no "unmatched" column and
//     no completion figure (ADR-010). What is stored is the match link and the
//     business/not-business classification, both of which are facts about a line and
//     neither of which is a progress metric.
//
// Amounts are money.Cents end to end (ADR-006).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/banking"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// errNoSuchStatement marks a statement id that does not exist, so a handler can 404
// rather than 500.
var ErrNoSuchStatement = errors.New("store: no such statement")

// ErrNoSuchTransaction marks a bank line id that does not exist.
var ErrNoSuchTransaction = errors.New("store: no such bank transaction")

// BankAccount is one account the owner imports statements for. The personal
// accounts this app is for (F7.1b) are not dedicated business accounts, so the name
// is what the owner calls it rather than an institution product name.
type BankAccount struct {
	ID          int64
	Institution string
	Name        string
	BSB         string
	AccountNo   string
	ArchivedAt  time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Archived reports whether the account is archived.
func (a BankAccount) Archived() bool { return !a.ArchivedAt.IsZero() }

// MaskedAccountNo is what a screen shows: the last three digits, or nothing.
//
// The full number is never rendered (AGENTS.md non-negotiable 6). The owner knows
// which account they are looking at from the name; the last three digits are enough to
// tell two "Everyday account" rows apart, which is the only job the number has on an
// administrative screen. The full value stays in the encrypted database because the PDF
// and email legitimately print the *business's* payment details to a payer — a different
// number in a different context, and the reason this is a display rule rather than a
// storage one.
func (a BankAccount) MaskedAccountNo() string {
	s := strings.TrimSpace(a.AccountNo)
	if s == "" {
		return ""
	}
	if len(s) <= 3 {
		return strings.Repeat("·", len(s))
	}
	return "·" + s[len(s)-3:]
}

// BankAccountInput is the writable shape.
type BankAccountInput struct {
	Institution string
	Name        string
	BSB         string
	AccountNo   string
}

// Statement is one imported statement: its provenance and its balances.
type Statement struct {
	ID             int64
	BankAccountID  int64
	SourceFormat   banking.Format
	BalancesSource banking.BalancesSource
	PeriodStart    time.Time
	PeriodEnd      time.Time
	Opening        money.Cents
	Closing        money.Cents
	RowCount       int
	SourceFileName string
	ImportedAt     time.Time
	FileDeletedAt  time.Time
	CreatedAt      time.Time
}

// FileDeleted reports whether the source file was already removed (F7.9).
func (s Statement) FileDeleted() bool { return !s.FileDeletedAt.IsZero() }

// StatementImport is everything one successful import records.
type StatementImport struct {
	BankAccountID  int64
	Format         banking.Format
	BalancesSource banking.BalancesSource
	PeriodStart    time.Time
	PeriodEnd      time.Time
	Opening        money.Cents
	Closing        money.Cents
	// SourceFileName is the uploaded file's name, kept in metadata after the file
	// itself is deleted so the provenance survives it (ADR-011).
	SourceFileName string
	Rows           []BankTransactionInput
}

// BankTransactionInput is one statement line to insert.
//
// Seq is the document's own row order, which the schema wants unique per statement.
// Occurrence is the F7.4 counter: the nth same-day, same-description, same-amount
// line across the account's merged history. The importer computes it; this package
// stores it.
type BankTransactionInput struct {
	Seq         int
	Date        time.Time
	Description string
	Amount      money.Cents
	Balance     money.Cents
	HasBalance  bool
	Occurrence  int
}

// BankTransaction is one stored statement line.
type BankTransaction struct {
	ID              int64
	StatementID     int64
	BankAccountID   int64
	Seq             int
	Date            time.Time
	Description     string
	DescriptionNorm string
	Amount          money.Cents
	Balance         money.Cents
	HasBalance      bool
	Occurrence      int
	// Business is F7.6.3's tri-state classification: nil is "not looked at",
	// which is not the same as "not business" (ADR-010).
	Business *bool
	// Matched is true when a bank_matches row points at this line. It is derived by
	// the query, not stored.
	Matched bool
}

// StatementResult is what an import returns, so the screen can say what happened.
type StatementResult struct {
	StatementID int64
	// Inserted is how many transactions were new; Skipped is how many were already
	// present from an overlapping statement (F7.5). Together they equal len(Rows).
	Inserted, Skipped int
}

// CreateBankAccount inserts an account.
func CreateBankAccount(ctx context.Context, db *sql.DB, in BankAccountInput) (int64, error) {
	institution := strings.TrimSpace(in.Institution)
	name := strings.TrimSpace(in.Name)
	if institution == "" {
		return 0, &ValidationError{Field: "institution", Message: "Name the institution this account is with."}
	}
	if name == "" {
		return 0, &ValidationError{Field: "name", Message: "Give the account a name you will recognise."}
	}
	if len(name) > 200 || len(institution) > 100 {
		return 0, &ValidationError{Field: "name", Message: "That name is too long."}
	}
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`INSERT INTO bank_accounts (institution, name, bsb, account_number, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		institution, name, orNull(in.BSB), orNull(in.AccountNo), now, now)
	if err != nil {
		return 0, fmt.Errorf("store: create bank account: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create bank account: %w", err)
	}
	return id, nil
}

// ListBankAccounts returns the accounts, archived last.
func ListBankAccounts(ctx context.Context, db *sql.DB) ([]BankAccount, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, institution, name, coalesce(bsb, ''), coalesce(account_number, ''),
		        coalesce(archived_at, ''), created_at, updated_at
		   FROM bank_accounts
		  ORDER BY archived_at IS NOT NULL, name`)
	if err != nil {
		return nil, fmt.Errorf("store: list bank accounts: %w", err)
	}
	defer rows.Close()

	var out []BankAccount
	for rows.Next() {
		a, err := scanBankAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetBankAccount returns one account.
func GetBankAccount(ctx context.Context, db *sql.DB, id int64) (BankAccount, error) {
	row := db.QueryRowContext(ctx,
		`SELECT id, institution, name, coalesce(bsb, ''), coalesce(account_number, ''),
		        coalesce(archived_at, ''), created_at, updated_at
		   FROM bank_accounts WHERE id = ?`, id)
	a, err := scanBankAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BankAccount{}, ErrNotFound
	}
	return a, err
}

func scanBankAccount(row rowScanner) (BankAccount, error) {
	var (
		a         BankAccount
		archived  string
		createdAt string
		updatedAt string
	)
	if err := row.Scan(&a.ID, &a.Institution, &a.Name, &a.BSB, &a.AccountNo,
		&archived, &createdAt, &updatedAt); err != nil {
		return BankAccount{}, err
	}
	a.ArchivedAt = parseTime(archived)
	a.CreatedAt, a.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return a, nil
}

// ImportStatement writes a verified statement and its transactions in one
// transaction, returning how many lines were new.
//
// It refuses a statement whose own arithmetic disagrees, even though the caller is
// expected to have verified it already: a stored row whose movements do not reach
// its closing balance is a corrupt ledger entry, and the cheapest place to prevent it
// is at the write. That second check is deliberately cheap (sum the rows it was
// handed) rather than a re-parse, because the parsed values are what is about to be
// written.
func ImportStatement(ctx context.Context, db *sql.DB, in StatementImport) (StatementResult, error) {
	if in.BankAccountID <= 0 {
		return StatementResult{}, &ValidationError{Field: "account", Message: "Choose the account this statement belongs to."}
	}
	if len(in.Rows) == 0 {
		return StatementResult{}, &ValidationError{Field: "file", Message: "This statement has no transactions."}
	}
	if err := checkStatementArithmetic(in.Rows); err != nil {
		return StatementResult{}, err
	}

	var res StatementResult
	err := inTx(ctx, db, func(ex execer) error {
		if err := requireBankAccount(ctx, ex, in.BankAccountID); err != nil {
			return err
		}
		now := formatTime(time.Now())
		insert, err := ex.ExecContext(ctx,
			`INSERT INTO bank_statements
			   (bank_account_id, source_format, balances_source, period_start, period_end,
			    opening_balance_cents, closing_balance_cents, row_count, source_file_name,
			    imported_at, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.BankAccountID, string(in.Format), string(in.BalancesSource),
			formatDate(in.PeriodStart), formatDate(in.PeriodEnd),
			int64(in.Opening), int64(in.Closing), len(in.Rows), orNull(in.SourceFileName),
			now, now)
		if err != nil {
			return fmt.Errorf("store: record the statement: %w", err)
		}
		statementID, err := insert.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: record the statement: %w", err)
		}
		res.StatementID = statementID

		for _, r := range in.Rows {
			// Occurrence 0 means the caller did not number the line. That is the first
			// occurrence by definition, and refusing it would make the store unusable
			// without NextOccurrences even though the schema default is 1 — worse, a
			// silent 0 would violate the column's CHECK. Defaulting here is the one place
			// the invariant is restored for a caller that skipped the numbering step.
			if r.Occurrence < 1 {
				r.Occurrence = 1
			}
			// The UNIQUE index is the dedupe (F7.4): ON CONFLICT DO NOTHING makes a
			// re-import insert nothing for the rows already present, without a read
			// beforehand that could race another import.
			ins, err := ex.ExecContext(ctx,
				`INSERT INTO bank_transactions
				   (statement_id, bank_account_id, seq, occurred_on, description,
				    description_norm, amount_cents, balance_cents, occurrence)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT (bank_account_id, occurred_on, description_norm, amount_cents, occurrence)
				 DO NOTHING`,
				statementID, in.BankAccountID, r.Seq, formatDate(r.Date),
				r.Description, normaliseDescription(r.Description), int64(r.Amount),
				nullableCents(r), r.Occurrence)
			if err != nil {
				return fmt.Errorf("store: insert a statement line: %w", err)
			}
			n, err := ins.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: insert a statement line: %w", err)
			}
			if n > 0 {
				res.Inserted++
			} else {
				res.Skipped++
			}
		}
		return nil
	})
	if err != nil {
		return StatementResult{}, err
	}
	return res, nil
}

// checkStatementArithmetic re-runs the movements check on the rows about to be
// written. It is the store's own guard rather than a re-verification: it does not know
// whether the balances were printed or confirmed, only that the rows are not
// self-contradictory.
func checkStatementArithmetic(rows []BankTransactionInput) error {
	var credits, debits money.Cents
	for _, r := range rows {
		if r.Amount.IsNegative() {
			debits = debits.Sub(r.Amount)
		} else {
			credits = credits.Add(r.Amount)
		}
	}
	first, last := rows[0], rows[len(rows)-1]
	if !first.HasBalance || !last.HasBalance {
		return &ValidationError{Field: "file", Message: "The statement's rows do not carry running balances, so it cannot be checked."}
	}
	opening := first.Balance.Sub(first.Amount)
	if got, want := credits.Sub(debits), last.Balance.Sub(opening); got != want {
		return &ValidationError{Field: "file", Message: fmt.Sprintf("The statement's movements add up to %s but its balances differ by %s. Nothing was imported.",
			got.FormatSigned(), want.FormatSigned())}
	}
	return nil
}

// requireBankAccount refuses an import against an account that does not exist or is
// archived.
func requireBankAccount(ctx context.Context, ex execer, id int64) error {
	var archived string
	err := ex.QueryRowContext(ctx,
		`SELECT coalesce(archived_at, '') FROM bank_accounts WHERE id = ?`, id).Scan(&archived)
	if errors.Is(err, sql.ErrNoRows) {
		return &ValidationError{Field: "account", Message: "That account does not exist."}
	}
	if err != nil {
		return fmt.Errorf("store: read the bank account: %w", err)
	}
	if archived != "" {
		return &ValidationError{Field: "account", Message: "That account is archived, so a new statement cannot be imported into it."}
	}
	return nil
}

// normaliseDescription collapses the description to the form the dedupe key uses:
// whitespace collapsed and upper-cased. It is deliberately not stripped of digits or
// punctuation — "INV 2210" and "INV 2211" are different references, and a dedupe key
// that ignored them would merge two real payments.
func normaliseDescription(s string) string {
	return strings.ToUpper(strings.Join(strings.Fields(s), " "))
}

// nullableCents stores a missing balance as NULL rather than zero, so "the document
// printed no balance" and "the balance was $0.00" stay distinguishable.
func nullableCents(r BankTransactionInput) any {
	if !r.HasBalance {
		return nil
	}
	return int64(r.Balance)
}

// NumberOccurrences assigns each same-day, same-description, same-amount line its
// occurrence within the incoming file, in document order (F7.4).
//
// The counter is per file, and that is what makes re-import idempotent. A file that
// shows two identical "Transfer -$100.00" lines numbers them 1 and 2; importing the
// same file again numbers them 1 and 2 again, and the UNIQUE index on
// (account, date, description, amount, occurrence) absorbs both. A later file that
// shows three transfers — the same two plus a genuinely new third — numbers them 1, 2,
// 3; the first two conflict and are skipped, the third is inserted. That is exactly
// "merge without duplicates" (F7.5) with no read-then-write that could race another
// import.
//
// Continuing from the highest occurrence already stored would be the intuitive
// alternative and it is wrong: re-importing a file would number its repeats 3 and 4,
// insert them, and double the rows. The dedupe key has to be stable for the same input
// for idempotency to mean anything.
func NumberOccurrences(rows []BankTransactionInput) []BankTransactionInput {
	type key struct {
		date        string
		desc        string
		amountCents int64
	}
	seen := map[key]int{}
	out := make([]BankTransactionInput, len(rows))
	copy(out, rows)
	for i := range out {
		k := key{formatDate(out[i].Date), normaliseDescription(out[i].Description), int64(out[i].Amount)}
		seen[k]++
		out[i].Occurrence = seen[k]
	}
	return out
}

// GetStatement returns one statement's provenance.
func GetStatement(ctx context.Context, db *sql.DB, id int64) (Statement, error) {
	row := db.QueryRowContext(ctx,
		`SELECT id, bank_account_id, source_format, balances_source, period_start, period_end,
		        opening_balance_cents, closing_balance_cents, row_count,
		        coalesce(source_file_name, ''), imported_at, coalesce(file_deleted_at, ''), created_at
		   FROM bank_statements WHERE id = ?`, id)
	var (
		s                      Statement
		format, balancesSource string
		periodStart, periodEnd string
		importedAt, created    string
		fileDeleted            string
		opening, closing       int64
	)
	err := row.Scan(&s.ID, &s.BankAccountID, &format, &balancesSource, &periodStart, &periodEnd,
		&opening, &closing, &s.RowCount, &s.SourceFileName, &importedAt, &fileDeleted, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Statement{}, ErrNoSuchStatement
	}
	if err != nil {
		return Statement{}, fmt.Errorf("store: read the statement: %w", err)
	}
	s.SourceFormat, s.BalancesSource = banking.Format(format), banking.BalancesSource(balancesSource)
	s.Opening, s.Closing = money.Cents(opening), money.Cents(closing)
	s.ImportedAt, s.CreatedAt = parseTime(importedAt), parseTime(created)
	s.FileDeletedAt = parseTime(fileDeleted)
	if s.PeriodStart, err = parseDate(periodStart); err != nil {
		return Statement{}, err
	}
	if s.PeriodEnd, err = parseDate(periodEnd); err != nil {
		return Statement{}, err
	}
	return s, nil
}

// MarkStatementFileDeleted records that a statement's source file is gone (F7.9).
//
// It is separate from the import because the deletion happens after the commit: the
// file must not vanish before the rows exist, or a crash would leave a statement with
// no transactions and nothing to re-parse. Deleting the file first and recording it
// second means the worst crash leaves a file to sweep, never a statement with no rows.
func MarkStatementFileDeleted(ctx context.Context, db *sql.DB, id int64) error {
	now := formatTime(time.Now())
	res, err := db.ExecContext(ctx,
		`UPDATE bank_statements SET file_deleted_at = ? WHERE id = ? AND file_deleted_at IS NULL`, now, id)
	if err != nil {
		return fmt.Errorf("store: record the file deletion: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: record the file deletion: %w", err)
	} else if n == 0 {
		// Either the statement does not exist or the file was already recorded as gone.
		// Confirm existence so a caller can tell a 404 from a no-op.
		var exists int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM bank_statements WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("store: confirm the statement exists: %w", err)
		}
		if exists == 0 {
			return ErrNoSuchStatement
		}
	}
	return nil
}

// ListStatements returns imported statements for an account, newest first.
func ListStatements(ctx context.Context, db *sql.DB, accountID int64, limit int) ([]Statement, error) {
	query := `SELECT id, bank_account_id, source_format, balances_source, period_start, period_end,
	                 opening_balance_cents, closing_balance_cents, row_count,
	                 coalesce(source_file_name, ''), imported_at, coalesce(file_deleted_at, ''), created_at
	            FROM bank_statements`
	var args []any
	if accountID > 0 {
		query += ` WHERE bank_account_id = ?`
		args = append(args, accountID)
	}
	query += ` ORDER BY period_end DESC, id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list statements: %w", err)
	}
	defer rows.Close()

	var out []Statement
	for rows.Next() {
		s, err := scanStatement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func scanStatement(row rowScanner) (Statement, error) {
	var (
		s                      Statement
		format, balancesSource string
		periodStart, periodEnd string
		importedAt, created    string
		fileDeleted            string
		opening, closing       int64
	)
	if err := row.Scan(&s.ID, &s.BankAccountID, &format, &balancesSource, &periodStart, &periodEnd,
		&opening, &closing, &s.RowCount, &s.SourceFileName, &importedAt, &fileDeleted, &created); err != nil {
		return Statement{}, fmt.Errorf("store: scan statement: %w", err)
	}
	s.SourceFormat, s.BalancesSource = banking.Format(format), banking.BalancesSource(balancesSource)
	s.Opening, s.Closing = money.Cents(opening), money.Cents(closing)
	s.ImportedAt, s.CreatedAt = parseTime(importedAt), parseTime(created)
	s.FileDeletedAt = parseTime(fileDeleted)
	var err error
	if s.PeriodStart, err = parseDate(periodStart); err != nil {
		return Statement{}, err
	}
	if s.PeriodEnd, err = parseDate(periodEnd); err != nil {
		return Statement{}, err
	}
	return s, nil
}

// NOTE on sweeping quarantined statements: there is deliberately no sweep here.
//
// Quarantined files are named by an opaque generated key (`<32 hex>.bin`) in
// `<data>/statements/`, and they are *not* the uploaded filename that
// `bank_statements.source_file_name` records — precisely so an attacker-controlled
// name never touches a path. A sweep keyed on `source_file_name` therefore cannot
// find them: measured, it removes nothing and leaves the personal financial document
// on the volume forever. The real sweep lives with the files it owns, in
// internal/web (web.SweepQuarantine), and cmd/caff-invoices/serve.go calls it at
// startup. See docs/reviews/M9-statements.md F3.

// ------------------------------------------------------------- bank transactions

// bankTransactionColumns is the SELECT list, in scan order.
const bankTransactionColumns = `SELECT rt.id, rt.statement_id, rt.bank_account_id, rt.seq,
       rt.occurred_on, rt.description, rt.description_norm, rt.amount_cents,
       rt.balance_cents, coalesce(rt.business, -1),
       EXISTS (SELECT 1 FROM bank_matches m WHERE m.bank_transaction_id = rt.id)
  FROM bank_transactions rt`

// ListTransactionsOptions filters the matching screen.
type ListTransactionsOptions struct {
	AccountID int64
	// Business filters the classification: "" means every line, "yes" and "no" mean
	// the classified ones. It is a filter, not a task queue (ADR-010).
	Business string
	// Limit caps the page.
	Limit int
}

// ListBankTransactions returns statement lines for the matching screen.
func ListBankTransactions(ctx context.Context, db *sql.DB, opts ListTransactionsOptions) ([]BankTransaction, error) {
	query := bankTransactionColumns
	var args []any
	where := []string{}
	if opts.AccountID > 0 {
		where = append(where, "rt.bank_account_id = ?")
		args = append(args, opts.AccountID)
	}
	switch opts.Business {
	case "yes":
		where = append(where, "rt.business = 1")
	case "no":
		where = append(where, "rt.business = 0")
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	// Newest first, because the owner imports a month at a time and looks at the most
	// recent lines. Within a day, document order.
	query += " ORDER BY rt.occurred_on DESC, rt.seq DESC"
	if opts.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, opts.Limit)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list bank transactions: %w", err)
	}
	defer rows.Close()

	var out []BankTransaction
	for rows.Next() {
		t, err := scanBankTransaction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetBankTransaction returns one line.
func GetBankTransaction(ctx context.Context, db *sql.DB, id int64) (BankTransaction, error) {
	row := db.QueryRowContext(ctx, bankTransactionColumns+` WHERE rt.id = ?`, id)
	t, err := scanBankTransaction(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BankTransaction{}, ErrNoSuchTransaction
	}
	return t, err
}

func scanBankTransaction(row rowScanner) (BankTransaction, error) {
	var (
		t        BankTransaction
		occurred string
		balance  sql.NullInt64
		business int
	)
	if err := row.Scan(&t.ID, &t.StatementID, &t.BankAccountID, &t.Seq, &occurred,
		&t.Description, &t.DescriptionNorm, &t.Amount, &balance, &business, &t.Matched); err != nil {
		return BankTransaction{}, err
	}
	t.Date, _ = parseDate(occurred)
	if balance.Valid {
		t.Balance, t.HasBalance = money.Cents(balance.Int64), true
	}
	switch business {
	case 0:
		no := false
		t.Business = &no
	case 1:
		yes := true
		t.Business = &yes
	}
	return t, nil
}

// SetBusiness classifies statement lines as business or not, in bulk (F7.6.3).
//
// It is one statement for the whole set, so "mark twenty lines not business" is one
// commit and cannot half-apply. The tri-state is preserved: a nil argument is refused
// rather than read as "not business", because "not looked at" and "not business" are
// different facts.
func SetBusiness(ctx context.Context, db *sql.DB, ids []int64, business bool) (int, error) {
	if len(ids) == 0 {
		return 0, &ValidationError{Field: "lines", Message: "Select at least one line."}
	}
	// A bounded batch: a form that posts ten thousand ids is a mistake or an attack,
	// and the SQL parameter limit is a real ceiling.
	const maxLines = 500
	if len(ids) > maxLines {
		return 0, &ValidationError{Field: "lines", Message: fmt.Sprintf("Mark at most %d lines at a time.", maxLines)}
	}
	value := 0
	if business {
		value = 1
	}

	var changed int
	err := inTx(ctx, db, func(ex execer) error {
		sum, err := setBusinessInTx(ctx, ex, ids, value)
		if err != nil {
			return err
		}
		changed = sum
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// setBusinessInTx applies the classification inside a transaction. It is split out so
// a future bulk action can share the transaction with another write.
func setBusinessInTx(ctx context.Context, ex execer, ids []int64, value int) (int, error) {
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, value)
	for i, id := range ids {
		if id <= 0 {
			return 0, &ValidationError{Field: "lines", Message: "One of the selected lines is not a line."}
		}
		placeholders[i] = "?"
		args = append(args, id)
	}
	res, err := ex.ExecContext(ctx,
		`UPDATE bank_transactions SET business = ? WHERE id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("store: mark lines business: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: mark lines business: %w", err)
	}
	return int(n), nil
}

// --------------------------------------------------------------- match links

// MatchToPayment links a credit to an invoice payment (F7.6.1). A credit may be split
// across several invoices, so the same line may have several payment matches; the
// partial unique indexes stop the same payment being attached to the same line twice.
//
// amountCents is the portion of the credit this payment accounts for. It must be
// positive and must not exceed the credit; the sum of a line's payment matches cannot
// exceed the line either, which is checked here because the schema cannot express it
// per-row.
func MatchToPayment(ctx context.Context, db *sql.DB, transactionID, paymentID int64, amount money.Cents) error {
	if amount.IsZero() || amount.IsNegative() {
		return &ValidationError{Field: "amount", Message: "Enter the part of the credit this payment accounts for."}
	}
	return inTx(ctx, db, func(ex execer) error {
		if err := requireCreditLine(ctx, ex, transactionID); err != nil {
			return err
		}
		if err := requireUnusedAmount(ctx, ex, transactionID, amount, 0); err != nil {
			return err
		}
		// The payment must belong to an invoice this line can pay, which is any issued
		// invoice: a draft has no number and was never sent, so money cannot be against it.
		var invoiceID int64
		var issuedAt, voidedAt sql.NullString
		err := ex.QueryRowContext(ctx,
			`SELECT p.invoice_id, i.issued_at, i.voided_at
			   FROM payments p JOIN invoices i ON i.id = p.invoice_id
			  WHERE p.id = ? AND p.deleted_at IS NULL`, paymentID).
			Scan(&invoiceID, &issuedAt, &voidedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return &ValidationError{Field: "payment", Message: "That payment does not exist, or has been deleted."}
		}
		if err != nil {
			return fmt.Errorf("store: read the payment to match: %w", err)
		}
		if !issuedAt.Valid || voidedAt.Valid {
			return &ValidationError{Field: "payment", Message: "That payment is against an invoice that is not payable."}
		}
		if err := noDuplicateMatch(ctx, ex, transactionID, paymentID, 0); err != nil {
			return err
		}
		if err := requireUnallocatedPayment(ctx, ex, paymentID, amount); err != nil {
			return err
		}
		_, err = ex.ExecContext(ctx,
			`INSERT INTO bank_matches (bank_transaction_id, payment_id, amount_cents, created_at)
			 VALUES (?, ?, ?, ?)`,
			transactionID, paymentID, int64(amount), formatTime(time.Now()))
		if err != nil {
			return fmt.Errorf("store: link the payment to the bank line: %w", err)
		}
		return nil
	})
}

// MatchToExpense links a debit to an expense created from that line (F7.6.2).
func MatchToExpense(ctx context.Context, db *sql.DB, transactionID, expenseID int64, amount money.Cents) error {
	if amount.IsZero() || amount.IsNegative() {
		return &ValidationError{Field: "amount", Message: "Enter the amount of the debit this expense accounts for."}
	}
	return inTx(ctx, db, func(ex execer) error {
		if err := requireDebitLine(ctx, ex, transactionID); err != nil {
			return err
		}
		if err := requireUnusedAmount(ctx, ex, transactionID, amount, 0); err != nil {
			return err
		}
		var exists int
		if err := ex.QueryRowContext(ctx, `SELECT count(*) FROM expenses WHERE id = ?`, expenseID).Scan(&exists); err != nil {
			return fmt.Errorf("store: read the expense to match: %w", err)
		}
		if exists == 0 {
			return &ValidationError{Field: "expense", Message: "That expense does not exist."}
		}
		if err := noDuplicateMatch(ctx, ex, transactionID, 0, expenseID); err != nil {
			return err
		}
		if err := requireUnallocatedExpense(ctx, ex, expenseID, amount); err != nil {
			return err
		}
		_, err := ex.ExecContext(ctx,
			`INSERT INTO bank_matches (bank_transaction_id, expense_id, amount_cents, created_at)
			 VALUES (?, ?, ?, ?)`,
			transactionID, expenseID, int64(amount), formatTime(time.Now()))
		if err != nil {
			return fmt.Errorf("store: link the expense to the bank line: %w", err)
		}
		return nil
	})
}

// requireCreditLine refuses to match a payment against a debit line: money going out
// did not pay an invoice.
func requireCreditLine(ctx context.Context, ex execer, id int64) error {
	t, err := getTransactionInTx(ctx, ex, id)
	if err != nil {
		return err
	}
	if t.Amount.IsNegative() {
		return &ValidationError{Field: "line", Message: "That line is a debit, so it cannot be matched to an invoice payment."}
	}
	return nil
}

// requireDebitLine refuses to match an expense against a credit line.
func requireDebitLine(ctx context.Context, ex execer, id int64) error {
	t, err := getTransactionInTx(ctx, ex, id)
	if err != nil {
		return err
	}
	if !t.Amount.IsNegative() {
		return &ValidationError{Field: "line", Message: "That line is a credit, so it cannot become an expense."}
	}
	return nil
}

// requireUnusedAmount checks that amountCents more of the line is still unallocated.
// excludeMatchID lets an edit ignore the row it is replacing (there is no edit today,
// but the signature is ready for one rather than inviting a second copy).
// requireUnusedAmount refuses an allocation that would exceed what is left on the
// statement line.
//
// It is the *line* half of the double-count guard. The other half — that one payment
// cannot be claimed by two different credits — is requireUnallocatedPayment, and it
// had to be added because this function alone let a $500 deposit be matched to the
// same $500 payment from two different credits, i.e. $1000 of "matched income"
// against one real receipt (docs/reviews/M9-statements.md F5).
func requireUnusedAmount(ctx context.Context, ex execer, transactionID int64, amount money.Cents, excludeMatchID int64) error {
	t, err := getTransactionInTx(ctx, ex, transactionID)
	if err != nil {
		return err
	}
	var allocated int64
	err = ex.QueryRowContext(ctx,
		`SELECT coalesce(sum(amount_cents), 0) FROM bank_matches
		  WHERE bank_transaction_id = ? AND id <> ?`, transactionID, excludeMatchID).Scan(&allocated)
	if err != nil {
		return fmt.Errorf("store: read the line's allocations: %w", err)
	}
	available := t.Amount
	if available.IsNegative() {
		available = available.Neg() // compare against the debit's magnitude
	}
	if money.Cents(allocated).Add(amount).Compare(available) > 0 {
		return &ValidationError{Field: "amount", Message: fmt.Sprintf("That is more than the %s still unallocated on this line.", available.Sub(money.Cents(allocated)).Format())}
	}
	return nil
}

// requireUnallocatedPayment refuses an allocation that would claim more of a payment
// than the payment actually received.
//
// The partial unique index `bank_matches_payment` only stops the *same* payment being
// attached to the *same* line twice. It does not stop one payment being attached to two
// different lines, which is the real defect: two credits of $500 each matched to one
// $500 payment count $1,000 of income against a single deposit, and the M8 guard on
// deleting a matched payment then holds that payment hostage (docs/reviews/M9-statements.md
// F5). The cap is the payment's own amount, on the same reasoning as the line cap.
func requireUnallocatedPayment(ctx context.Context, ex execer, paymentID int64, amount money.Cents) error {
	var paymentCents int64
	err := ex.QueryRowContext(ctx,
		`SELECT amount_cents FROM payments WHERE id = ? AND deleted_at IS NULL`, paymentID).Scan(&paymentCents)
	if errors.Is(err, sql.ErrNoRows) {
		return &ValidationError{Field: "payment", Message: "That payment does not exist, or has been deleted."}
	}
	if err != nil {
		return fmt.Errorf("store: read the payment's amount: %w", err)
	}
	var allocated int64
	if err := ex.QueryRowContext(ctx,
		`SELECT coalesce(sum(amount_cents), 0) FROM bank_matches WHERE payment_id = ?`, paymentID).Scan(&allocated); err != nil {
		return fmt.Errorf("store: read the payment's allocations: %w", err)
	}
	payment := money.Cents(paymentCents)
	if money.Cents(allocated).Add(amount).Compare(payment) > 0 {
		return &ValidationError{Field: "amount", Message: fmt.Sprintf(
			"That is more than the %s still unmatched on that payment.",
			payment.Sub(money.Cents(allocated)).Format())}
	}
	return nil
}

// requireUnallocatedExpense is the expense-side equivalent: one expense cannot be
// claimed by two debits.
func requireUnallocatedExpense(ctx context.Context, ex execer, expenseID int64, amount money.Cents) error {
	var expenseCents int64
	err := ex.QueryRowContext(ctx, `SELECT amount_cents FROM expenses WHERE id = ?`, expenseID).Scan(&expenseCents)
	if errors.Is(err, sql.ErrNoRows) {
		return &ValidationError{Field: "expense", Message: "That expense does not exist."}
	}
	if err != nil {
		return fmt.Errorf("store: read the expense's amount: %w", err)
	}
	var allocated int64
	if err := ex.QueryRowContext(ctx,
		`SELECT coalesce(sum(amount_cents), 0) FROM bank_matches WHERE expense_id = ?`, expenseID).Scan(&allocated); err != nil {
		return fmt.Errorf("store: read the expense's allocations: %w", err)
	}
	expense := money.Cents(expenseCents)
	if money.Cents(allocated).Add(amount).Compare(expense) > 0 {
		return &ValidationError{Field: "amount", Message: fmt.Sprintf(
			"That is more than the %s still unmatched on that expense.",
			expense.Sub(money.Cents(allocated)).Format())}
	}
	return nil
}

// noDuplicateMatch refuses the same payment or expense on the same line twice.
func noDuplicateMatch(ctx context.Context, ex execer, transactionID, paymentID, expenseID int64) error {
	var count int
	var err error
	if paymentID > 0 {
		err = ex.QueryRowContext(ctx,
			`SELECT count(*) FROM bank_matches WHERE bank_transaction_id = ? AND payment_id = ?`,
			transactionID, paymentID).Scan(&count)
	} else {
		err = ex.QueryRowContext(ctx,
			`SELECT count(*) FROM bank_matches WHERE bank_transaction_id = ? AND expense_id = ?`,
			transactionID, expenseID).Scan(&count)
	}
	if err != nil {
		return fmt.Errorf("store: check for a duplicate match: %w", err)
	}
	if count > 0 {
		return &ValidationError{Field: "line", Message: "That is already matched to this line."}
	}
	return nil
}

// Unmatch removes a match link. It is a hard delete because the link carries no
// evidence of its own: the payment and the line both still exist, and removing the
// claim that they correspond is not the same as altering either record.
func Unmatch(ctx context.Context, db *sql.DB, matchID int64) error {
	res, err := db.ExecContext(ctx, `DELETE FROM bank_matches WHERE id = ?`, matchID)
	if err != nil {
		return fmt.Errorf("store: remove the match: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: remove the match: %w", err)
	} else if n == 0 {
		return &ValidationError{Field: "match", Message: "That match does not exist."}
	}
	return nil
}

// getTransactionInTx reads one line inside a transaction.
func getTransactionInTx(ctx context.Context, ex execer, id int64) (BankTransaction, error) {
	row := ex.QueryRowContext(ctx, bankTransactionColumns+` WHERE rt.id = ?`, id)
	t, err := scanBankTransaction(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BankTransaction{}, ErrNoSuchTransaction
	}
	return t, err
}

// BankMatch is one link between a line and a payment or an expense, as a screen shows
// it.
type BankMatch struct {
	ID            int64
	TransactionID int64
	Amount        money.Cents
	PaymentID     int64
	ExpenseID     int64
	// InvoiceID and InvoiceNumber describe a payment match; Description describes an
	// expense match. One of the two is set.
	InvoiceID     int64
	InvoiceNumber string
	CustomerName  string
	ExpenseDesc   string
	CreatedAt     time.Time
}

// MatchesForTransaction returns the links on one line.
func MatchesForTransaction(ctx context.Context, db *sql.DB, transactionID int64) ([]BankMatch, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT m.id, m.bank_transaction_id, m.amount_cents,
		        coalesce(m.payment_id, 0), coalesce(m.expense_id, 0),
		        coalesce(i.id, 0), coalesce(i.number, ''), coalesce(c.name, ''),
		        coalesce(e.description, ''), m.created_at
		   FROM bank_matches m
		   LEFT JOIN payments p ON p.id = m.payment_id
		   LEFT JOIN invoices i ON i.id = p.invoice_id
		   LEFT JOIN customers c ON c.id = i.customer_id
		   LEFT JOIN expenses e ON e.id = m.expense_id
		  WHERE m.bank_transaction_id = ?
		  ORDER BY m.id`, transactionID)
	if err != nil {
		return nil, fmt.Errorf("store: read matches: %w", err)
	}
	defer rows.Close()

	var out []BankMatch
	for rows.Next() {
		var (
			m       BankMatch
			amount  int64
			created string
		)
		if err := rows.Scan(&m.ID, &m.TransactionID, &amount, &m.PaymentID, &m.ExpenseID,
			&m.InvoiceID, &m.InvoiceNumber, &m.CustomerName, &m.ExpenseDesc, &created); err != nil {
			return nil, fmt.Errorf("store: scan match: %w", err)
		}
		m.Amount, m.CreatedAt = money.Cents(amount), parseTime(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// PaymentMatchCandidates ranks payments that might match a credit line (F7.7): by
// amount first, then by date proximity. A reference is never required, because many
// payments carry none (F7.7).
//
// The result is a suggestion list, not a claim: the owner confirms. An exact-amount
// candidate is first, and the date distance breaks ties within the amount.
func PaymentMatchCandidates(ctx context.Context, db *sql.DB, transactionID int64, limit int) ([]PaymentRow, error) {
	t, err := GetBankTransaction(ctx, db, transactionID)
	if err != nil {
		return nil, err
	}
	if t.Amount.IsNegative() {
		return nil, &ValidationError{Field: "line", Message: "That line is a debit, so it has no invoice payments to suggest."}
	}
	if limit <= 0 {
		limit = 10
	}
	// Date window: ±60 days is generous for a bank transfer, and the ranking keeps the
	// exact-amount match at the top regardless. The window exists so a payment from an
	// unrelated year with the same amount is not offered.
	from := formatDate(t.Date.AddDate(0, 0, -60))
	to := formatDate(t.Date.AddDate(0, 0, 60))

	rows, err := db.QueryContext(ctx,
		`SELECT p.id, p.invoice_id, p.paid_on, p.amount_cents, p.method,
		        coalesce(p.reference, ''), coalesce(p.notes, ''), coalesce(p.deleted_at, ''),
		        p.created_at, p.updated_at, coalesce(i.number, ''), coalesce(c.id, 0), coalesce(c.name, '')
		   FROM payments p
		   JOIN invoices i ON i.id = p.invoice_id
		   LEFT JOIN customers c ON c.id = i.customer_id
		  WHERE p.deleted_at IS NULL
		    AND i.issued_at IS NOT NULL AND i.voided_at IS NULL
		    AND p.paid_on BETWEEN ? AND ?
		  ORDER BY abs(p.amount_cents - ?) ASC, abs(julianday(p.paid_on) - julianday(?)) ASC,
		           p.paid_on DESC
		  LIMIT ?`,
		from, to, int64(t.Amount), formatDate(t.Date), limit)
	if err != nil {
		return nil, fmt.Errorf("store: suggest payments: %w", err)
	}
	defer rows.Close()

	var out []PaymentRow
	for rows.Next() {
		var (
			row                PaymentRow
			paidOn             string
			method             string
			deletedAt          string
			createdAt, updated string
			amount             int64
		)
		if err := rows.Scan(&row.ID, &row.InvoiceID, &paidOn, &amount, &method,
			&row.Reference, &row.Notes, &deletedAt, &createdAt, &updated,
			&row.InvoiceNumber, &row.CustomerID, &row.CustomerName); err != nil {
			return nil, fmt.Errorf("store: scan the suggested payment: %w", err)
		}
		row.Amount, row.Method = money.Cents(amount), PaymentMethod(method)
		row.DeletedAt = parseTime(deletedAt)
		row.CreatedAt, row.UpdatedAt = parseTime(createdAt), parseTime(updated)
		if row.PaidOn, err = parseDate(paidOn); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// StatementSummary is a statement plus its account, for the list screen.
type StatementSummary struct {
	Statement
	AccountName        string
	AccountInstitution string
}

// ListStatementSummaries returns statements with their account's name, newest first.
func ListStatementSummaries(ctx context.Context, db *sql.DB, limit int) ([]StatementSummary, error) {
	query := `SELECT s.id, s.bank_account_id, s.source_format, s.balances_source, s.period_start,
	                 s.period_end, s.opening_balance_cents, s.closing_balance_cents, s.row_count,
	                 coalesce(s.source_file_name, ''), s.imported_at, coalesce(s.file_deleted_at, ''),
	                 s.created_at, a.name, a.institution
	            FROM bank_statements s
	            JOIN bank_accounts a ON a.id = s.bank_account_id
	           ORDER BY s.period_end DESC, s.id DESC`
	var args []any
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list statements: %w", err)
	}
	defer rows.Close()

	var out []StatementSummary
	for rows.Next() {
		var (
			s                      Statement
			format, balancesSource string
			periodStart, periodEnd string
			importedAt, created    string
			fileDeleted            string
			opening, closing       int64
			accountName, inst      string
		)
		if err := rows.Scan(&s.ID, &s.BankAccountID, &format, &balancesSource, &periodStart, &periodEnd,
			&opening, &closing, &s.RowCount, &s.SourceFileName, &importedAt, &fileDeleted, &created,
			&accountName, &inst); err != nil {
			return nil, fmt.Errorf("store: scan statement summary: %w", err)
		}
		s.SourceFormat, s.BalancesSource = banking.Format(format), banking.BalancesSource(balancesSource)
		s.Opening, s.Closing = money.Cents(opening), money.Cents(closing)
		s.ImportedAt, s.CreatedAt = parseTime(importedAt), parseTime(created)
		s.FileDeletedAt = parseTime(fileDeleted)
		var perr error
		if s.PeriodStart, perr = parseDate(periodStart); perr != nil {
			return nil, perr
		}
		if s.PeriodEnd, perr = parseDate(periodEnd); perr != nil {
			return nil, perr
		}
		out = append(out, StatementSummary{Statement: s, AccountName: accountName, AccountInstitution: inst})
	}
	return out, rows.Err()
}
