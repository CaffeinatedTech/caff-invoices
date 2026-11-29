package store

// Migrations: embedded .sql files applied in filename order, forward-only, with
// PRAGMA user_version kept in lockstep inside the same transaction as the DDL.
//
// The whole schema lives in the binary because the deployment artefact is one
// file: a migration directory next to the binary is a migration that is missing
// on the one host that needed it.
//
// Two measured facts this design leans on (see migrate_test.go, which fails if
// either stops being true):
//   - PRAGMA user_version is transactional: a rollback restores the previous
//     value, so a migration that fails half-way leaves no DDL and no version.
//   - PRAGMA foreign_keys cannot be changed inside a transaction, so a migration
//     cannot leave the connection with foreign keys silently off. A migration
//     that genuinely needed them off would have to say so outside the
//     transaction; nothing here does, and the test asserts enforcement is still
//     active afterwards.

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// migrationsFS is the embedded schema. Files are named NNNN_name.sql and are
// applied in ascending version order.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

const migrationsDir = "migrations"

// invoiceSeqPrefix keys the single row of invoice_sequences. ADR-007 wants one
// continuous counter keyed on a constant row: the prefix in the rendered number
// is decoration supplied by CAFF_INVOICE_TEMPLATE, so changing the template must
// not create a second counter. The column is the primary key only so a future
// document type can have its own row without a schema change.
const invoiceSeqPrefix = "invoice"

// settingInvoiceStart records that the counter has been seeded (F4.8). Its
// presence is what makes CAFF_INVOICE_START a one-time value: once this row
// exists, a changed environment variable has no effect, which is the behaviour
// the requirement asks for and a test pins.
const settingInvoiceStart = "invoice_start"

// migration is one embedded schema step.
type migration struct {
	version int
	name    string
	sql     string
}

// Options carries what a static .sql file cannot know: the operator-supplied
// invoice counter seed (F4.8, ADR-007).
type Options struct {
	// InvoiceStart seeds invoice_sequences next_seq on a database that has
	// never been seeded. It is ignored from then on.
	InvoiceStart int64
}

// Result reports what a Migrate call actually did, so the subcommand can print
// one honest line instead of guessing.
type Result struct {
	// FromVersion is PRAGMA user_version before the call.
	FromVersion int
	// ToVersion is PRAGMA user_version after the call. Equal to FromVersion
	// for a no-op.
	ToVersion int
	// Applied names the migrations applied, in order. Empty means the database
	// was already up to date and was not written to at all.
	Applied []string
	// InvoiceStart is the seeded (or previously recorded) counter start.
	InvoiceStart int64
}

// UpToDate reports whether the call changed anything.
func (r Result) UpToDate() bool { return len(r.Applied) == 0 }

// Migrate applies every pending embedded migration to db, then seeds the invoice
// counter if it has never been seeded. Re-running it on an up-to-date database
// opens no transaction and writes nothing.
func Migrate(ctx context.Context, db *sql.DB, opts Options) (Result, error) {
	ms, err := loadMigrations()
	if err != nil {
		return Result{}, err
	}
	return apply(ctx, db, ms, opts)
}

// apply is the mechanics, separated from the embedded set so the failure paths
// (a migration that fails, a database from the future) can be tested with
// fabricated steps instead of by committing broken SQL.
func apply(ctx context.Context, db *sql.DB, ms []migration, opts Options) (Result, error) {
	if len(ms) == 0 {
		return Result{}, errors.New("store: no embedded migrations: the binary is broken")
	}
	latest := ms[len(ms)-1].version

	current, err := schemaVersion(ctx, db)
	if err != nil {
		return Result{}, err
	}
	res := Result{FromVersion: current, ToVersion: current}

	// Forward-only means exactly that: a database written by a newer binary is
	// not "already migrated", it is a shape this code cannot reason about. A
	// silent no-op here would serve corrupt data.
	if current > latest {
		return res, fmt.Errorf("store: database schema version %d is newer than the newest migration in this binary (%d): refusing to run a downgrade", current, latest)
	}
	if current == latest {
		return upToDate(ctx, db, res)
	}

	// The version above was read without a lock, so it is a hint: two processes
	// starting at once both see v0. The transaction re-reads it under the write
	// lock and applies only what is still pending, so the loser of that race is
	// a no-op instead of a `table already exists` failure.
	err = inTx(ctx, db, func(ex execer) error {
		locked, err := schemaVersion(ctx, ex)
		if err != nil {
			return err
		}
		if locked > latest {
			return fmt.Errorf("store: database schema version %d is newer than the newest migration in this binary (%d): refusing to run a downgrade", locked, latest)
		}
		res.FromVersion = locked
		if locked == latest {
			seed, err := storedInvoiceStart(ctx, ex)
			if err != nil {
				return err
			}
			res.InvoiceStart = seed
			return nil
		}

		pending := ms[locked:]
		for _, m := range pending {
			if _, err := ex.ExecContext(ctx, m.sql); err != nil {
				return fmt.Errorf("store: migration %s failed: %w", m.name, err)
			}
			// The version moves inside the same transaction as the DDL, so a
			// failure after this point still rolls the version back.
			//
			// ponytail: this is the one SQL literal in the codebase, because
			// SQLite does not accept a bound parameter in a PRAGMA (measured:
			// `PRAGMA user_version = ?` is a syntax error). The value is an
			// integer parsed from an embedded filename, never user input.
			if _, err := ex.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(m.version)); err != nil {
				return fmt.Errorf("store: set user_version %d after %s: %w", m.version, m.name, err)
			}
			res.Applied = append(res.Applied, m.name)
		}
		seed, err := seedInvoiceStart(ctx, ex, opts.InvoiceStart)
		if err != nil {
			return err
		}
		res.InvoiceStart = seed
		return nil
	})
	if err != nil {
		return res, err
	}

	res.ToVersion = latest
	return res, nil
}

// upToDate is the fast path: a database already at the newest version is read
// and reported, never written to and never locked. This is what `migrate` on
// every container start costs.
//
// It does not seed either. Seeding happens in the transaction that reached this
// version, so a database at the newest version already has its seed and its
// counter; an unseeded one is a half-restored backup, which seedInvoiceStart
// refuses rather than quietly repairing.
func upToDate(ctx context.Context, db *sql.DB, res Result) (Result, error) {
	seed, err := storedInvoiceStart(ctx, db)
	if err != nil {
		return res, err
	}
	res.InvoiceStart = seed
	return res, nil
}

// inTx runs fn in one immediate transaction on a connection of its own.
//
// BEGIN IMMEDIATE rather than the driver's deferred BeginTx: the write lock is
// taken before the version is read, so a second process waits (busy_timeout is
// 5s) and then sees the committed version instead of failing half-way through
// its own DDL.
func inTx(ctx context.Context, db *sql.DB, fn func(execer) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: reserve a connection for the migration: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("store: begin migration transaction: %w", err)
	}
	// A panic inside fn must roll back before it propagates. Without this the connection went
	// back to the pool with the transaction still open, and **every later write in the process
	// failed** with "cannot start a transaction within a transaction" — measured, ten out of ten
	// after one panic. The web layer recovers panics, so the process kept running while the
	// database had become readonly for writes: a bug in one handler turned into a total write
	// outage that only a restart fixed (M14).
	//
	// The panic is re-raised rather than swallowed: it is still a bug, and recoverPanic is the
	// layer that knows how to answer the request.
	committed := false
	defer func() {
		if committed {
			return
		}
		if r := recover(); r != nil {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
			panic(r)
		}
	}()
	if err := fn(conn); err != nil {
		// The rollback error is not the interesting one: fn already failed.
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return fmt.Errorf("store: commit migration transaction: %w", err)
	}
	committed = true
	return nil
}

// execer is the statement half shared by *sql.DB and *sql.Conn, so the same
// query helpers run inside and outside a transaction.
//
// QueryContext is part of it because the issue path reads an invoice's lines
// through the same seam it will number: a transaction that can write but not
// read cannot decide anything before it writes.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// schemaVersion reads PRAGMA user_version. An unset version is 0, which is what
// a brand-new database reports.
func schemaVersion(ctx context.Context, db execer) (int, error) {
	var v int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read user_version: %w", err)
	}
	return v, nil
}

// schemaTables lists the tables in sqlite_master. Used by tests and by the
// scratch inspection that replaces a sqlite3 CLI, which cannot open an
// encrypted database at all.
func schemaTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("store: list tables: %w", err)
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("store: scan table name: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// storedInvoiceStart returns the recorded seed, or 0 when the counter has never
// been seeded. A missing row is not an error: a database can be schema v1 and
// unseeded only if the seeding transaction itself never committed, which cannot
// leave a version behind either.
func storedInvoiceStart(ctx context.Context, q execer) (int64, error) {
	var raw string
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", settingInvoiceStart).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("store: read %s setting: %w", settingInvoiceStart, err)
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("store: %s setting %q is not a number: %w", settingInvoiceStart, raw, err)
	}
	return n, nil
}

// seedInvoiceStart seeds invoice_sequences once, inside the migration
// transaction (F4.8, ADR-007):
//
//   - already recorded → the environment is ignored, forever;
//   - an invoice already exists → refuse, because picking a start number for a
//     database that has issued invoices can only produce a duplicate or a
//     regression of the audit trail;
//   - a counter row without the record → refuse, same reason (a lost setting
//     row is not permission to rewind the counter).
func seedInvoiceStart(ctx context.Context, tx execer, start int64) (int64, error) {
	if start < 1 {
		return 0, fmt.Errorf("store: invoice start must be 1 or greater, got %d", start)
	}

	recorded, err := storedInvoiceStart(ctx, tx)
	if err != nil {
		return 0, err
	}
	if recorded != 0 {
		return recorded, nil
	}

	var invoices int64
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM invoices").Scan(&invoices); err != nil {
		return 0, fmt.Errorf("store: count invoices before seeding the counter: %w", err)
	}
	if invoices > 0 {
		return 0, fmt.Errorf("store: refusing to seed the invoice counter at %d: %d invoice(s) already exist", start, invoices)
	}

	var counter int64
	err = tx.QueryRowContext(ctx, "SELECT next_seq FROM invoice_sequences WHERE prefix = ?", invoiceSeqPrefix).Scan(&counter)
	if err == nil {
		return 0, fmt.Errorf("store: refusing to re-seed the invoice counter: it is already at %d but the %q setting is missing", counter, settingInvoiceStart)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: read the invoice counter: %w", err)
	}

	// One timestamp format everywhere: ISO-8601 UTC to the second. It sorts as
	// text, needs no driver-specific scanning, and means the same thing in a
	// backup read on another host.
	at := time.Now().UTC().Format(iso8601)
	if _, err := tx.ExecContext(ctx, "INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)", settingInvoiceStart, strconv.FormatInt(start, 10), at); err != nil {
		return 0, fmt.Errorf("store: record %s: %w", settingInvoiceStart, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO invoice_sequences (prefix, next_seq, updated_at) VALUES (?, ?, ?)", invoiceSeqPrefix, start, at); err != nil {
		return 0, fmt.Errorf("store: seed the invoice counter: %w", err)
	}
	return start, nil
}

// iso8601 is the single timestamp layout for every TEXT timestamp column. The
// schema's header comment names it; this is where writes get it.
const iso8601 = "2006-01-02T15:04:05Z"

// formatTime renders a timestamp column value. Only UTC to the second: a column
// that holds a zone or a fractional second sorts differently from the rest, and
// nothing in this app needs either.
func formatTime(t time.Time) string { return t.UTC().Format(iso8601) }

// parseTime reads a timestamp column value back. A value that does not parse is
// returned as the zero time rather than as an error: callers render these, and a
// single malformed row must not make a whole list unreadable. The data is
// written by formatTime, so this is a corruption-shaped case, not an input one.
func parseTime(s string) time.Time {
	t, err := time.Parse(iso8601, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// loadMigrations reads the embedded set and checks it: versions are 1..N with no
// gaps and no duplicates, in the order SQLite will apply them. A numbering slip
// is a schema that silently never runs, so it is a startup error.
func loadMigrations() ([]migration, error) {
	names, err := fs.Glob(migrationsFS, migrationsDir+"/*.sql")
	if err != nil {
		return nil, fmt.Errorf("store: glob embedded migrations: %w", err)
	}
	sort.Strings(names)

	ms := make([]migration, 0, len(names))
	for _, name := range names {
		base := path.Base(name)
		version, label, err := parseMigrationName(base)
		if err != nil {
			return nil, err
		}
		if want := len(ms) + 1; version != want {
			return nil, fmt.Errorf("store: migration %s is version %d, want %d (versions must be 1..N with no gaps)", base, version, want)
		}
		sqlBytes, err := migrationsFS.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("store: read embedded migration %s: %w", base, err)
		}
		if strings.TrimSpace(string(sqlBytes)) == "" {
			return nil, fmt.Errorf("store: migration %s is empty", base)
		}
		ms = append(ms, migration{version: version, name: label, sql: string(sqlBytes)})
	}
	if len(ms) == 0 {
		return nil, errors.New("store: no embedded migrations found")
	}
	return ms, nil
}

// parseMigrationName splits NNNN_name.sql into 1 and "0001_name.sql".
func parseMigrationName(base string) (int, string, error) {
	stem := strings.TrimSuffix(base, ".sql")
	digits, rest, ok := strings.Cut(stem, "_")
	if !ok || digits == "" || rest == "" {
		return 0, "", fmt.Errorf("store: migration %q is not named NNNN_name.sql", base)
	}
	if len(digits) != 4 {
		return 0, "", fmt.Errorf("store: migration %q is not named NNNN_name.sql", base)
	}
	version, err := strconv.Atoi(digits)
	if err != nil || version < 1 {
		return 0, "", fmt.Errorf("store: migration %q does not start with a version number", base)
	}
	return version, base, nil
}
