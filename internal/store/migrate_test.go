package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// migratedStore creates a real database through the encrypted open path and
// migrates it, which is what production does on first run.
func migratedStore(t *testing.T, dir string, key []byte, opts Options) *Store {
	t.Helper()
	st := createStore(t, dir, key)
	if _, err := Migrate(context.Background(), st.DB(), opts); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	return st
}

// latestVersion is the newest embedded migration version, read from the same
// embedded set the binary applies. Tests use it instead of hardcoding a number,
// so adding a migration does not silently leave a stale assertion behind.
func latestVersion(t *testing.T) int {
	t.Helper()
	ms, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	return ms[len(ms)-1].version
}

// version reads PRAGMA user_version the way an operator would check it.
func version(t *testing.T, db *sql.DB) int {
	t.Helper()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatalf("read user_version error = %v", err)
	}
	return v
}

// tableExists reports whether a table is in the schema.
func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	tables, err := schemaTables(context.Background(), db)
	if err != nil {
		t.Fatalf("schemaTables() error = %v", err)
	}
	for _, got := range tables {
		if got == name {
			return true
		}
	}
	return false
}

// TestMigrateFromEmptyReachesLatest is the M1 acceptance criterion (extended by
// each milestone that adds a migration): an empty database reaches the newest
// version, every table named in the schema exists (with `bank_matches` where
// PLAN's older text says `reconciliations`, and without `overdue`).
func TestMigrateFromEmptyReachesLatest(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	if got, want := version(t, st.DB()), latestVersion(t); got != want {
		t.Fatalf("user_version = %d, want %d", got, want)
	}

	want := []string{
		"account",
		"audit_log",
		"bank_accounts",
		"bank_matches",
		"bank_statements",
		"bank_transactions",
		"customers",
		"email_bounces",
		"email_log",
		"expenses",
		"invoice_documents",
		"invoice_lines",
		"invoice_sequences",
		"invoices",
		"items",
		"login_attempts",
		"payments",
		"receipt_blobs",
		"recovery_codes",
		"recurring_invoice_lines",
		"recurring_invoices",
		"sessions",
		"settings",
		"suppressions",
		"vendors",
	}
	got, err := schemaTables(context.Background(), st.DB())
	if err != nil {
		t.Fatalf("schemaTables() error = %v", err)
	}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tables = %v\nwant        %v", got, want)
	}
	// Logged so `go test -v -run TestMigrateFromEmptyReachesLatest` is the
	// sqlite3-free proof of the schema: the sqlite3 CLI cannot open an Adiantum
	// database at all, so this is how the tables and the version are inspected.
	t.Logf("PRAGMA user_version = %d", version(t, st.DB()))
	t.Logf("sqlite_master tables (%d): %s", len(got), strings.Join(got, ", "))
	if tableExists(t, st.DB(), "reconciliations") {
		t.Error("schema has `reconciliations`: ADR-010 renamed it to bank_matches")
	}
}

// TestMigrateResultReportsWhatItDid keeps the subcommand's one-line summary
// honest: a fresh database reports what it applied, and an up-to-date one
// reports that it applied nothing.
func TestMigrateResultReportsWhatItDid(t *testing.T) {
	st := createStore(t, t.TempDir(), testKey(t))
	defer st.Close()

	res, err := Migrate(context.Background(), st.DB(), Options{InvoiceStart: 1})
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if latest := latestVersion(t); res.FromVersion != 0 || res.ToVersion != latest {
		t.Errorf("versions = %d -> %d, want 0 -> %d", res.FromVersion, res.ToVersion, latest)
	}
	if res.UpToDate() {
		t.Error("UpToDate() = true, want false for a fresh database")
	}
	if len(res.Applied) == 0 || res.Applied[0] != "0001_schema_v1.sql" {
		t.Errorf("Applied = %v, want it to start with the first migration", res.Applied)
	}
}

// TestMigrateIsANoOpWhenUpToDate is the other half of the acceptance criterion.
// "No-op" is asserted as behaviour, not as a claim: the summary numbers do not
// move, and a row inserted between the two calls survives, which rules out a
// migration path that recreated or rewrote the database.
func TestMigrateIsANoOpWhenUpToDate(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	st := migratedStore(t, dir, key, Options{InvoiceStart: 1000})
	defer st.Close()

	if _, err := st.DB().Exec("INSERT INTO customers (name, created_at, updated_at) VALUES (?, ?, ?)", "Acme Welding", "2026-11-27T00:00:00Z", "2026-11-27T00:00:00Z"); err != nil {
		t.Fatalf("INSERT customer error = %v", err)
	}

	res, err := Migrate(context.Background(), st.DB(), Options{InvoiceStart: 1})
	if err != nil {
		t.Fatalf("Migrate() again error = %v", err)
	}
	if !res.UpToDate() {
		t.Errorf("Applied = %v, want none on an up-to-date database", res.Applied)
	}
	if latest := latestVersion(t); res.FromVersion != latest || res.ToVersion != latest {
		t.Errorf("versions = %d -> %d, want %d -> %d", res.FromVersion, res.ToVersion, latest, latest)
	}

	var n int
	if err := st.DB().QueryRow("SELECT count(*) FROM customers").Scan(&n); err != nil {
		t.Fatalf("count customers error = %v", err)
	}
	if n != 1 {
		t.Errorf("customers = %d after re-running migrate, want 1", n)
	}
}

// TestUpToDateMigrateTakesNoWriteLock is "no-op" as a behaviour rather than a
// claim: a second connection holds the write lock, and an up-to-date Migrate
// still returns immediately because it never opens a transaction. A migration
// path that began a transaction would block for the full busy_timeout here.
func TestUpToDateMigrateTakesNoWriteLock(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	st := migratedStore(t, dir, key, Options{InvoiceStart: 1})
	defer st.Close()

	other, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer other.Close()

	ctx := context.Background()
	conn, err := other.DB().Conn(ctx)
	if err != nil {
		t.Fatalf("Conn() error = %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("BEGIN IMMEDIATE error = %v", err)
	}
	defer conn.ExecContext(ctx, "ROLLBACK")

	locked, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := Migrate(locked, st.DB(), Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() while another connection holds the write lock: %v (the no-op path must take no transaction)", err)
	}
}

// TestConcurrentMigrateAppliesOnce is the reason the transaction re-reads the
// version under BEGIN IMMEDIATE instead of trusting the unlocked read: two
// processes started at once (a deploy that restarts both `serve` and `worker`'s
// container) must not both create the schema. One applies, the other is a
// no-op, and neither reports a `table already exists` failure.
func TestConcurrentMigrateAppliesOnce(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	first := createStore(t, dir, key)
	defer first.Close()

	const racers = 4
	// Counted as "racers that applied something", not "migrations applied": with
	// more than one embedded migration, the winner legitimately applies several,
	// and summing those would make this test fail for the wrong reason.
	applied := make([]bool, racers)
	errs := make([]error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		// A separate Store each: separate pool, the way two processes would.
		st := createStore(t, dir, key)
		defer st.Close()
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := Migrate(context.Background(), st.DB(), Options{InvoiceStart: 1000})
			errs[i] = err
			applied[i] = !res.UpToDate()
		}(i)
	}
	close(start)
	wg.Wait()

	winners := 0
	for i, err := range errs {
		if err != nil {
			t.Errorf("racer %d: Migrate() error = %v", i, err)
		}
		if applied[i] {
			winners++
		}
	}
	if winners != 1 {
		t.Errorf("%d of %d racers applied a migration, want exactly 1", winners, racers)
	}
	if got := counter(t, first.DB()); got != 1000 {
		t.Errorf("next_seq = %d, want one seed at 1000", got)
	}
}

// TestFailedMigrationRollsBackEverything is the criterion that makes forward-only
// safe: a migration that fails half-way leaves neither its DDL nor its version
// behind. The second fabricated migration creates a table and then fails, so the
// failure happens after real work has been done inside the transaction.
func TestFailedMigrationRollsBackEverything(t *testing.T) {
	st := createStore(t, t.TempDir(), testKey(t))
	defer st.Close()

	ms := []migration{
		{version: 1, name: "0001_ok.sql", sql: "CREATE TABLE ok (id INTEGER PRIMARY KEY) STRICT"},
		{version: 2, name: "0002_broken.sql", sql: "CREATE TABLE half (id INTEGER PRIMARY KEY) STRICT;\nINSERT INTO nope (id) VALUES (1);"},
	}
	if _, err := apply(context.Background(), st.DB(), ms, Options{InvoiceStart: 1}); err == nil {
		t.Fatal("apply() error = nil, want the broken migration to fail")
	}

	if got := version(t, st.DB()); got != 0 {
		t.Errorf("user_version = %d after a failed migration, want 0", got)
	}
	if tableExists(t, st.DB(), "ok") {
		t.Error("table `ok` survived a rolled-back migration")
	}
	if tableExists(t, st.DB(), "half") {
		t.Error("table `half` survived a rolled-back migration")
	}
}

// TestMigrationErrorNamesTheMigration keeps a failed deploy diagnosable: the
// message must say which file failed, and must not leak the key (S3).
func TestMigrationErrorNamesTheMigration(t *testing.T) {
	st := createStore(t, t.TempDir(), testKey(t))
	defer st.Close()

	ms := []migration{{version: 1, name: "0001_broken.sql", sql: "NOT SQL AT ALL"}}
	_, err := apply(context.Background(), st.DB(), ms, Options{InvoiceStart: 1})
	if err == nil {
		t.Fatal("apply() error = nil, want a syntax error")
	}
	if !strings.Contains(err.Error(), "0001_broken.sql") {
		t.Errorf("error = %q, want it to name the failed migration", err)
	}
}

// TestNewerDatabaseVersionIsRefused is the downgrade guard. A database written
// by a newer binary is not "up to date", it is a schema this code cannot reason
// about, and silently reporting success is how a deploy half-works.
func TestNewerDatabaseVersionIsRefused(t *testing.T) {
	st := createStore(t, t.TempDir(), testKey(t))
	defer st.Close()

	if _, err := st.DB().Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatalf("set user_version error = %v", err)
	}
	_, err := Migrate(context.Background(), st.DB(), Options{InvoiceStart: 1})
	if err == nil {
		t.Fatal("Migrate() error = nil, want a refusal for a newer schema")
	}
	if !strings.Contains(err.Error(), "99") {
		t.Errorf("error = %q, want it to name the version found", err)
	}
	if got := version(t, st.DB()); got != 99 {
		t.Errorf("user_version = %d, want 99 left untouched", got)
	}
	if tableExists(t, st.DB(), "invoices") {
		t.Error("a refused run created tables")
	}
}

// TestMigrateSeedsTheInvoiceCounterOnce covers F4.8/ADR-007's seed-once rule.
func TestMigrateSeedsTheInvoiceCounterOnce(t *testing.T) {
	dir := t.TempDir()
	st := migratedStore(t, dir, testKey(t), Options{InvoiceStart: 1000})
	defer st.Close()

	if got := counter(t, st.DB()); got != 1000 {
		t.Errorf("next_seq = %d, want the seeded 1000", got)
	}
	if got := setting(t, st.DB(), settingInvoiceStart); got != "1000" {
		t.Errorf("settings.invoice_start = %q, want %q", got, "1000")
	}
}

// TestChangedInvoiceStartHasNoEffect is the requirement's sharp edge: the seed is
// applied once and never re-read, so an operator who changes CAFF_INVOICE_START
// afterwards must not be able to rewind or jump the counter. Both paths are
// tested: a migrate run that is otherwise a no-op, and one that applies a later
// migration.
func TestChangedInvoiceStartHasNoEffect(t *testing.T) {
	dir := t.TempDir()
	st := migratedStore(t, dir, testKey(t), Options{InvoiceStart: 1000})
	defer st.Close()

	// Path 1: up-to-date database, a new value in the environment.
	if res, err := Migrate(context.Background(), st.DB(), Options{InvoiceStart: 5}); err != nil {
		t.Fatalf("Migrate() with start=5 error = %v", err)
	} else if res.InvoiceStart != 1000 {
		t.Errorf("Result.InvoiceStart = %d, want the recorded 1000", res.InvoiceStart)
	}
	if got := counter(t, st.DB()); got != 1000 {
		t.Errorf("next_seq = %d after a changed CAFF_INVOICE_START, want 1000", got)
	}

	// Path 2: a later migration is applied with a new value in the environment.
	// The seed belongs to the first migration, not to every migration. The probe
	// is numbered after the newest embedded migration so this test does not have
	// to be renumbered every time a real migration is added.
	probe := latestVersion(t) + 1
	ms := append(mustLoad(t), migration{version: probe, name: fmt.Sprintf("%04d_probe.sql", probe), sql: "CREATE TABLE probe (id INTEGER PRIMARY KEY) STRICT"})
	if _, err := apply(context.Background(), st.DB(), ms, Options{InvoiceStart: 5}); err != nil {
		t.Fatalf("apply(probe v%d) error = %v", probe, err)
	}
	if got := counter(t, st.DB()); got != 1000 {
		t.Errorf("next_seq = %d after applying a later migration, want 1000", got)
	}
	if got := setting(t, st.DB(), settingInvoiceStart); got != "1000" {
		t.Errorf("settings.invoice_start = %q after re-migrating, want %q", got, "1000")
	}
}

// TestSeedingIsRefusedWhenAnInvoiceExists covers the other half of F4.8: a
// database that has issued invoices cannot be given a start number, because
// doing so can only duplicate a number or rewind the audit trail.
func TestSeedingIsRefusedWhenAnInvoiceExists(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	st := migratedStore(t, dir, key, Options{InvoiceStart: 1000})
	defer st.Close()

	// Simulate an invoice issued by a previous system: drop the recorded seed and
	// the counter, as a hand-restored database might.
	for _, q := range []string{"DELETE FROM settings WHERE key = 'invoice_start'", "DELETE FROM invoice_sequences"} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("reset the counter error = %v", err)
		}
	}
	if _, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, number, issued_at, created_at, updated_at) VALUES (NULL, '2026-07-01', '2026-07-15', 'INV-2026-0400', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')"); err == nil {
		t.Fatal("INSERT invoice with no customer succeeded, want the FK to refuse it")
	}
	customerID := insertCustomer(t, st.DB())
	if _, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, number, issued_at, created_at, updated_at) VALUES (?, '2026-07-01', '2026-07-15', 'INV-2026-0400', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')", customerID); err != nil {
		t.Fatalf("INSERT invoice error = %v", err)
	}

	_, err := seedInTx(t, st.DB(), 5)
	if err == nil {
		t.Fatal("seeding error = nil, want a refusal while an invoice exists")
	}
	if !strings.Contains(err.Error(), "already exist") {
		t.Errorf("error = %q, want it to say invoices already exist", err)
	}
	if counterExists(t, st.DB()) {
		t.Error("a refused seed wrote a counter row")
	}
}

// TestSeedingIsRefusedWhenTheCounterExistsWithoutTheRecord covers the shape a
// half-restored backup leaves behind: a counter but no record of what seeded it.
// Re-seeding would move a live counter, so it is refused rather than repaired
// silently.
func TestSeedingIsRefusedWhenTheCounterExistsWithoutTheRecord(t *testing.T) {
	dir := t.TempDir()
	st := migratedStore(t, dir, testKey(t), Options{InvoiceStart: 1000})
	defer st.Close()

	if _, err := st.DB().Exec("DELETE FROM settings WHERE key = 'invoice_start'"); err != nil {
		t.Fatalf("delete the setting error = %v", err)
	}
	_, err := seedInTx(t, st.DB(), 5)
	if err == nil {
		t.Fatal("seeding error = nil, want a refusal for an unrecorded counter")
	}
	if !strings.Contains(err.Error(), "re-seed") {
		t.Errorf("error = %q, want it to refuse to re-seed", err)
	}
	if got := counter(t, st.DB()); got != 1000 {
		t.Errorf("next_seq = %d, want the live counter left alone", got)
	}
}

// TestMigrateRejectsANonPositiveStart is the same boundary config.Load enforces,
// repeated because Migrate is also reachable from tests and future callers.
func TestMigrateRejectsANonPositiveStart(t *testing.T) {
	for _, start := range []int64{0, -1} {
		st := createStore(t, t.TempDir(), testKey(t))
		defer st.Close()
		_, err := Migrate(context.Background(), st.DB(), Options{InvoiceStart: start})
		if err == nil {
			t.Fatalf("start = %d: Migrate() error = nil, want a refusal", start)
		}
		// The seed runs in the same transaction as the DDL, so a refused seed
		// takes the schema with it. This is the atomicity assertion.
		if got := version(t, st.DB()); got != 0 {
			t.Errorf("start = %d: user_version = %d after a refused migration, want 0", start, got)
		}
	}
}

// TestForeignKeyEnforcementIsStillOnAfterMigrating covers the trap the task
// names: PRAGMA foreign_keys cannot be turned off inside a transaction, so a
// migration must not be able to leave the connection with it off — and it must
// not leave it on only for itself. `payments.invoice_id` is the constraint that
// matters: a payment is evidence money arrived.
func TestForeignKeyEnforcementIsStillOnAfterMigrating(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	var fk int
	if err := st.DB().QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatalf("read foreign_keys error = %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d after migrating, want 1", fk)
	}

	_, err := st.DB().Exec("INSERT INTO payments (invoice_id, paid_on, amount_cents, method, created_at, updated_at) VALUES (999, '2026-11-27', 1000, 'cash', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')")
	if err == nil {
		t.Fatal("payment against a non-existent invoice was accepted, want the FK to refuse it")
	}
}

// TestMigrationCannotLeaveForeignKeysOff covers the trap this slice was warned
// about. PRAGMA foreign_keys cannot be changed inside a transaction (measured:
// it is silently ignored), so a migration that asks for it off gets nothing, and
// the connection is still enforcing constraints afterwards. If SQLite ever
// changed that, this test fails rather than the constraint quietly disappearing.
func TestMigrationCannotLeaveForeignKeysOff(t *testing.T) {
	st := createStore(t, t.TempDir(), testKey(t))
	defer st.Close()

	probe := latestVersion(t) + 1
	ms := append(mustLoad(t), migration{
		version: probe,
		name:    fmt.Sprintf("%04d_toggle_fk.sql", probe),
		sql:     "PRAGMA foreign_keys = OFF;\nCREATE TABLE t (id INTEGER PRIMARY KEY) STRICT;",
	})
	if _, err := apply(context.Background(), st.DB(), ms, Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("apply() error = %v", err)
	}

	var fk int
	if err := st.DB().QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatalf("read foreign_keys error = %v", err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d after a migration asked for OFF, want 1", fk)
	}

	// And an ordinary constraint still bites on the same handle: the migration
	// could not leave the connection enforcing nothing.
	if _, err := st.DB().Exec("INSERT INTO payments (invoice_id, paid_on, amount_cents, method, created_at, updated_at) VALUES (999, '2026-11-27', 1000, 'cash', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')"); err == nil {
		t.Error("a payment against a missing invoice was accepted after the migration")
	}
	if !tableExists(t, st.DB(), "t") {
		t.Error("the fabricated migration did not apply")
	}
}

// TestPaymentsBlockDeletingTheirInvoice is the day-one constraint: ON DELETE
// RESTRICT on payments.invoice_id.
func TestPaymentsBlockDeletingTheirInvoice(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	customerID := insertCustomer(t, st.DB())
	res, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, number, issued_at, created_at, updated_at) VALUES (?, '2026-07-01', '2026-07-15', 'INV-2026-0001', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')", customerID)
	if err != nil {
		t.Fatalf("INSERT invoice error = %v", err)
	}
	invoiceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId() error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO payments (invoice_id, paid_on, amount_cents, method, created_at, updated_at) VALUES (?, '2026-07-02', 500, 'cash', '2026-07-02T00:00:00Z', '2026-07-02T00:00:00Z')", invoiceID); err != nil {
		t.Fatalf("INSERT payment error = %v", err)
	}
	if _, err := st.DB().Exec("DELETE FROM invoices WHERE id = ?", invoiceID); err == nil {
		t.Fatal("DELETE of a paid invoice succeeded, want ON DELETE RESTRICT to refuse it")
	}
}

// TestInvoiceNumberIsUniqueAndNullable covers invoices.number: drafts carry no
// number (several may exist), and two invoices cannot carry the same one.
func TestInvoiceNumberIsUniqueAndNullable(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	customerID := insertCustomer(t, st.DB())
	for i := 0; i < 2; i++ {
		if _, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, created_at, updated_at) VALUES (?, '2026-07-01', '2026-07-15', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')", customerID); err != nil {
			t.Fatalf("INSERT draft %d error = %v", i, err)
		}
	}
	insertIssued := func(number string) error {
		_, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, number, issued_at, created_at, updated_at) VALUES (?, '2026-07-01', '2026-07-15', ?, '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')", customerID, number)
		return err
	}
	if err := insertIssued("INV-2026-0001"); err != nil {
		t.Fatalf("first issued invoice error = %v", err)
	}
	if err := insertIssued("INV-2026-0001"); err == nil {
		t.Fatal("a duplicate invoice number was accepted, want the UNIQUE constraint to refuse it")
	}

	// An issued invoice without a number, and a draft with one, are both shapes
	// the CHECK refuses: the two facts must agree.
	if err := insertIssued(""); err == nil {
		t.Error("an issued invoice with an empty number was accepted")
	}
	if _, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, number, created_at, updated_at) VALUES (?, '2026-07-01', '2026-07-15', 'INV-2026-0002', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')", customerID); err == nil {
		t.Error("a draft with an allocated number was accepted")
	}
}

// TestBankTransactionDedupeKeyIsEnforced covers F7.4: the dedupe key is a
// constraint, so a re-import cannot create a duplicate even if the importer's
// own check is wrong. Both the statement sequence and the dedupe key are
// asserted, because the same row must be refused by either.
func TestBankTransactionDedupeKeyIsEnforced(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	accountID := insertBankAccount(t, st.DB())
	statementID := insertStatement(t, st.DB(), accountID)
	insert := func(seq int, occurredOn, norm string, amount int64, occurrence int) error {
		_, err := st.DB().Exec(`INSERT INTO bank_transactions
			(statement_id, bank_account_id, seq, occurred_on, description, description_norm, amount_cents, balance_cents, occurrence)
			VALUES (?, ?, ?, ?, 'Acme Welding', ?, ?, 0, ?)`,
			statementID, accountID, seq, occurredOn, norm, amount, occurrence)
		return err
	}

	if err := insert(1, "2026-10-01", "acme welding", 12345, 1); err != nil {
		t.Fatalf("INSERT first transaction error = %v", err)
	}
	if err := insert(2, "2026-10-01", "acme welding", 12345, 1); err == nil {
		t.Fatal("a second row with the same dedupe key was accepted")
	}
	// A genuine same-day repeat: same key, next occurrence, accepted.
	if err := insert(3, "2026-10-01", "acme welding", 12345, 2); err != nil {
		t.Fatalf("INSERT occurrence 2 error = %v", err)
	}
	if err := insert(1, "2026-10-02", "different", 1, 1); err == nil {
		t.Fatal("a duplicate (statement_id, seq) was accepted")
	}
}

// TestRecurringPeriodUniqueness covers F11.4 as corrected: one period per
// template, generated once, for ever — including after the invoice is voided, so
// the next scheduler run cannot silently regenerate a period the owner cancelled.
func TestRecurringPeriodUniqueness(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	customerID := insertCustomer(t, st.DB())
	templateID := insertRecurringTemplate(t, st.DB(), customerID)
	// Every insert carries a distinct number, so the only constraint that can
	// refuse a duplicate is the one under test: sharing a number would let
	// invoices.number satisfy the assertion and hide a missing period index
	// (caught by mutation: dropping the index left this test passing).
	insert := func(periodStart, number string) error {
		_, err := st.DB().Exec(`INSERT INTO invoices
			(customer_id, recurring_template_id, period_start, issue_date, due_date, number, issued_at, created_at, updated_at)
			VALUES (?, ?, ?, '2026-11-01', '2026-11-15', ?, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z')`,
			customerID, templateID, periodStart, number)
		return err
	}

	if err := insert("2026-11-01", "RINV-2026-0001"); err != nil {
		t.Fatalf("INSERT first generation error = %v", err)
	}
	if err := insert("2026-11-01", "RINV-2026-0002"); err == nil {
		t.Fatal("the same (template_id, period_start) was generated twice")
	}
	if err := insert("2026-12-01", "RINV-2026-0003"); err != nil {
		t.Fatalf("INSERT next period error = %v", err)
	}

	// Voiding does not free the period.
	if _, err := st.DB().Exec("UPDATE invoices SET voided_at = '2026-11-02T00:00:00Z', void_reason = 'issued in error' WHERE recurring_template_id = ? AND period_start = '2026-11-01'", templateID); err != nil {
		t.Fatalf("void the invoice error = %v", err)
	}
	if err := insert("2026-11-01", "RINV-2026-0004"); err == nil {
		t.Fatal("a voided period was regenerated, want the period burned for ever")
	}

	// A manual invoice has no template and no period, and there may be many.
	for i := 0; i < 2; i++ {
		if _, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, created_at, updated_at) VALUES (?, '2026-11-01', '2026-11-15', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z')", customerID); err != nil {
			t.Fatalf("INSERT manual draft %d error = %v", i, err)
		}
	}
}

// TestInvoiceSequencesRefusesANonPositiveCounter covers the CHECK the task asks
// for by name: a counter at zero would render a number that sorts before all
// history.
func TestInvoiceSequencesRefusesANonPositiveCounter(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	for _, n := range []int64{0, -1} {
		_, err := st.DB().Exec("UPDATE invoice_sequences SET next_seq = ? WHERE prefix = ?", n, invoiceSeqPrefix)
		if err == nil {
			t.Errorf("next_seq = %d was accepted, want the CHECK to refuse it", n)
		}
	}
}

// TestSchemaHasNoFloatColumns is the money rule as a test over the source: a
// REAL/FLOAT/DOUBLE anywhere in a schema is how a cent gets lost, and STRICT
// tables only protect the columns that were declared INTEGER.
func TestSchemaHasNoFloatColumns(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("migrations", "*.sql"))
	if err != nil {
		t.Fatalf("Glob() error = %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no embedded migration files found")
	}
	float := regexp.MustCompile(`(?i)\b(real|float|double)\b`)
	for _, name := range files {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", name, err)
		}
		// Comments are stripped first: the schema explains the ban in prose, and
		// a test that fails on its own documentation is a test nobody keeps.
		if m := float.FindAllString(stripSQLComments(string(src)), -1); m != nil {
			t.Errorf("%s declares a floating-point column: %v (money is INTEGER cents, ADR-006)", name, m)
		}
	}
}

// stripSQLComments removes `--` line comments so a source grep sees only SQL.
// Every migration uses line comments only, so this is enough to keep the ban's
// own documentation from tripping it.
func stripSQLComments(src string) string {
	var b strings.Builder
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// TestEveryColumnIsIntegerOrText is the money rule checked against the schema
// SQLite actually built, not against the source text: every declared column type
// is INTEGER, TEXT or BLOB, so there is nowhere for a REAL to live even in a
// table added later without STRICT.
//
// BLOB is allowed only for bytes that are not money and not a timestamp. Today
// that is exactly one column: invoice_documents.pdf, which holds the rendered
// document (M6). It is called out by name rather than allowed by type, so a
// future BLOB in a money-bearing table is still a failure here.
func TestEveryColumnIsIntegerOrText(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	// allowedBlobs is the closed list of (table, column) pairs permitted to be a
	// BLOB, with the reason. Adding to it is a deliberate review decision.
	allowedBlobs := map[string]bool{
		// The rendered invoice PDF (F9.1). Bytes, never money.
		"invoice_documents.pdf": true,
	}

	rows, err := st.DB().Query(`SELECT m.name, i.name, i.type FROM sqlite_master m
		JOIN pragma_table_info(m.name) i
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("read declared column types error = %v", err)
	}
	defer rows.Close()

	seen := map[string]int64{}
	for rows.Next() {
		var table, column, typ string
		if err := rows.Scan(&table, &column, &typ); err != nil {
			t.Fatalf("scan declared column type error = %v", err)
		}
		seen[typ]++
		switch typ {
		case "INTEGER", "TEXT":
		case "BLOB":
			if !allowedBlobs[table+"."+column] {
				t.Errorf("%s.%s is a BLOB; only the rendered document may be bytes (money is INTEGER cents, ADR-006)", table, column)
			}
		default:
			t.Errorf("%s.%s is declared %q; money is INTEGER cents and timestamps are TEXT (ADR-006)", table, column, typ)
		}
	}
	if rows.Err() != nil {
		t.Fatalf("iterate declared column types error = %v", rows.Err())
	}
	if seen["INTEGER"] == 0 || seen["TEXT"] == 0 {
		t.Errorf("declared types = %v, want both INTEGER and TEXT columns", seen)
	}
}

// TestStrictTablesRefuseARealAmount proves STRICT is doing the work rather than
// being decorative: SQLite's dynamic typing would otherwise store 12.50 in an
// INTEGER column.
func TestStrictTablesRefuseARealAmount(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	customerID := insertCustomer(t, st.DB())
	if _, err := st.DB().Exec("INSERT INTO invoices (customer_id, issue_date, due_date, created_at, updated_at) VALUES (?, '2026-07-01', '2026-07-15', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')", customerID); err != nil {
		t.Fatalf("INSERT invoice error = %v", err)
	}
	_, err := st.DB().Exec("INSERT INTO invoice_lines (invoice_id, line_no, description, quantity_milli, unit_price_cents, gst_treatment) VALUES (1, 1, 'Welding', 1000, 12.50, 'gst')")
	if err == nil {
		t.Fatal("a REAL unit price was accepted into an INTEGER column")
	}
	_, err = st.DB().Exec("INSERT INTO invoice_lines (invoice_id, line_no, description, quantity_milli, unit_price_cents, gst_treatment) VALUES (1, 2, 'Welding', 1.5, 1250, 'gst')")
	if err == nil {
		t.Fatal("a REAL quantity was accepted, want quantity_milli to be an integer")
	}
	if _, err := st.DB().Exec("INSERT INTO invoice_lines (invoice_id, line_no, description, quantity_milli, unit_price_cents, gst_treatment) VALUES (1, 3, 'Welding', 1500, 1250, 'gst')"); err != nil {
		t.Fatalf("INSERT 1.5 hours as 1500 milli error = %v", err)
	}
}

// TestTimestampsAreIS08601UTC pins the one timestamp representation the schema
// documents, so a later store method cannot quietly introduce a second one.
func TestTimestampsAreISO8601UTC(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	var at string
	if err := st.DB().QueryRow("SELECT updated_at FROM invoice_sequences WHERE prefix = ?", invoiceSeqPrefix).Scan(&at); err != nil {
		t.Fatalf("read updated_at error = %v", err)
	}
	layout := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)
	if !layout.MatchString(at) {
		t.Errorf("updated_at = %q, want ISO-8601 UTC like 2026-11-27T12:38:19Z", at)
	}
}

// TestEmbeddedMigrationsAreWellFormed covers the loader's own checks, because a
// numbering slip is a schema that silently never runs.
func TestEmbeddedMigrationsAreWellFormed(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	if len(ms) == 0 {
		t.Fatal("no migrations embedded")
	}
	for i, m := range ms {
		if want := i + 1; m.version != want {
			t.Errorf("migration %d is version %d, want %d", i, m.version, want)
		}
		if !strings.HasSuffix(m.name, ".sql") {
			t.Errorf("migration %d name = %q, want a .sql file", i, m.name)
		}
	}
}

// TestParseMigrationNameRejectsBadNames keeps a misnamed file a startup error
// instead of a migration that sorts oddly and never applies.
func TestParseMigrationNameRejectsBadNames(t *testing.T) {
	for _, base := range []string{"1_short.sql", "schema.sql", "abcd_name.sql", "0000_zero.sql", "0001_.sql"} {
		if _, _, err := parseMigrationName(base); err == nil {
			t.Errorf("parseMigrationName(%q) error = nil, want a rejection", base)
		}
	}
	version, name, err := parseMigrationName("0007_add_index.sql")
	if err != nil {
		t.Fatalf("parseMigrationName() error = %v", err)
	}
	if version != 7 || name != "0007_add_index.sql" {
		t.Errorf("got %d, %q; want 7, 0007_add_index.sql", version, name)
	}
}

// --- helpers ---------------------------------------------------------------

// counter reads invoice_sequences.next_seq.
func counter(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow("SELECT next_seq FROM invoice_sequences WHERE prefix = ?", invoiceSeqPrefix).Scan(&n); err != nil {
		t.Fatalf("read next_seq error = %v", err)
	}
	return n
}

// counterExists reports whether the counter row is present.
func counterExists(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var n int64
	if err := db.QueryRow("SELECT count(*) FROM invoice_sequences").Scan(&n); err != nil {
		t.Fatalf("count invoice_sequences error = %v", err)
	}
	return n > 0
}

// setting reads one settings value.
func setting(t *testing.T, db *sql.DB, key string) string {
	t.Helper()
	var v string
	if err := db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v); err != nil {
		t.Fatalf("read setting %q error = %v", key, err)
	}
	return v
}

// mustLoad loads the embedded migrations, failing the test if they are broken.
func mustLoad(t *testing.T) []migration {
	t.Helper()
	ms, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	return ms
}

// seedInTx runs only the seeding step, in its own transaction, so the refusal
// paths can be tested without fabricating broken SQL.
func seedInTx(t *testing.T, db *sql.DB, start int64) (int64, error) {
	t.Helper()
	var seeded int64
	err := inTx(context.Background(), db, func(tx execer) error {
		var err error
		seeded, err = seedInvoiceStart(context.Background(), tx, start)
		return err
	})
	return seeded, err
}

// insertCustomer creates the minimum viable customer (F2.1).
func insertCustomer(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	res, err := db.Exec("INSERT INTO customers (name, created_at, updated_at) VALUES ('Acme Welding', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')")
	if err != nil {
		t.Fatalf("INSERT customer error = %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId() error = %v", err)
	}
	return id
}

// insertBankAccount creates a synthetic account (never a real BSB or number).
func insertBankAccount(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	res, err := db.Exec("INSERT INTO bank_accounts (institution, name, bsb, account_number, created_at, updated_at) VALUES ('ubank', 'Acme Spends', '000-000', '000000', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')")
	if err != nil {
		t.Fatalf("INSERT bank account error = %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId() error = %v", err)
	}
	return id
}

// insertStatement creates an imported statement for accountID.
func insertStatement(t *testing.T, db *sql.DB, accountID int64) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO bank_statements
		(bank_account_id, source_format, balances_source, period_start, period_end,
		 opening_balance_cents, closing_balance_cents, row_count, imported_at, created_at)
		VALUES (?, 'csv', 'user-confirmed', '2026-10-01', '2026-10-31', 0, 0, 2, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z')`, accountID)
	if err != nil {
		t.Fatalf("INSERT statement error = %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId() error = %v", err)
	}
	return id
}

// insertRecurringTemplate creates a monthly template for customerID (F11.1).
func insertRecurringTemplate(t *testing.T, db *sql.DB, customerID int64) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO recurring_invoices
		(customer_id, reference, frequency, anchor_day, next_issue_date, created_at, updated_at)
		VALUES (?, 'Monthly retainer', 'monthly', 1, '2026-11-01', '2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z')`, customerID)
	if err != nil {
		t.Fatalf("INSERT recurring template error = %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId() error = %v", err)
	}
	return id
}

// TestSingleAccountIsEnforcedByTheDatabase is F1.1 as a constraint rather than a
// convention: exactly one account can exist. A CHECK on the primary key is what
// makes "one" true even if a future handler forgets to look first.
func TestSingleAccountIsEnforcedByTheDatabase(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	const insert = `INSERT INTO account (id, username, password_hash, created_at, updated_at)
	                VALUES (?, 'owner', '$argon2id$v=19$m=65536,t=3,p=2$c2FsdHNhbHQ$hash', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')`
	if _, err := st.DB().Exec(insert, 1); err != nil {
		t.Fatalf("inserting the first account error = %v", err)
	}
	if _, err := st.DB().Exec(insert, 2); err == nil {
		t.Fatal("a second account was accepted, want id = 1 CHECK to refuse it")
	}
	if _, err := st.DB().Exec(insert, 1); err == nil {
		t.Fatal("a duplicate id = 1 account was accepted, want the primary key to refuse it")
	}
}

// TestHalfEnrolledTOTPIsRefused is F1.10's boundary: a secret without an enable
// time (or the reverse) is a half-finished enrolment that would leave the login
// page demanding a code that cannot be produced.
func TestHalfEnrolledTOTPIsRefused(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	if _, err := st.DB().Exec(`INSERT INTO account (id, username, password_hash, totp_secret, created_at, updated_at)
	                            VALUES (1, 'owner', 'x', 'JBSWY3DPEHPK3PXP', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')`); err == nil {
		t.Error("a TOTP secret without an enable time was accepted, want the CHECK to refuse it")
	}
	if _, err := st.DB().Exec(`INSERT INTO account (id, username, password_hash, totp_enabled_at, created_at, updated_at)
	                            VALUES (1, 'owner', 'x', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z', '2026-11-27T00:00:00Z')`); err == nil {
		t.Error("a TOTP enable time without a secret was accepted, want the CHECK to refuse it")
	}
}

// TestRecoveryCodesAreHashedAndSingleUse is F1.10's storage rule: the column
// holds a hash (64 hex characters), and a code can be consumed only once.
func TestRecoveryCodesAreHashedAndSingleUse(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if _, err := st.DB().Exec("INSERT INTO recovery_codes (code_hash, created_at) VALUES (?, '2026-11-27T00:00:00Z')", hash); err != nil {
		t.Fatalf("insert a recovery code error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO recovery_codes (code_hash, created_at) VALUES (?, '2026-11-27T00:00:00Z')", hash); err == nil {
		t.Error("the same recovery code hash was stored twice, want UNIQUE to refuse it")
	}
	if _, err := st.DB().Exec("INSERT INTO recovery_codes (code_hash, created_at) VALUES ('short', '2026-11-27T00:00:00Z')"); err == nil {
		t.Error("a code hash that is not 64 characters was accepted, want the CHECK to refuse it")
	}
}

// TestTheLoginAttemptsRebuildPreservesRows is the risk specific to schema v6 (M14): SQLite cannot
// drop a NOT NULL constraint in place, so the migration rebuilds the table — create, copy, drop,
// rename, recreate indexes. A rebuild is the one migration shape that can silently lose data, so
// the upgrade is tested from v5 with rows already in the table rather than only from empty.
func TestTheLoginAttemptsRebuildPreservesRows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := testKey(t)
	st := createStore(t, dir, key)
	defer st.Close()

	// Apply only up to v5, which is the shape before the rebuild.
	all, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	var upToV5 []migration
	for _, m := range all {
		if m.version <= 5 {
			upToV5 = append(upToV5, m)
		}
	}
	if len(upToV5) != 5 {
		t.Fatalf("expected 5 migrations below v6, got %d", len(upToV5))
	}
	if _, err := apply(ctx, st.DB(), upToV5, Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("apply up to v5: %v", err)
	}

	// Rows that must survive: two with a username, one an IP-only attempt (which v5 could not
	// even store, so the pre-rebuild table holds only the former).
	for i, user := range []string{"owner", "someone"} {
		if _, err := st.DB().ExecContext(ctx,
			`INSERT INTO login_attempts (client_ip, username, succeeded, attempted_at) VALUES (?, ?, 0, ?)`,
			fmt.Sprintf("203.0.113.%d", i), user, "2026-08-01T00:00:00Z"); err != nil {
			t.Fatalf("seed attempt %d: %v", i, err)
		}
	}

	// Now the real upgrade.
	if _, err := Migrate(ctx, st.DB(), Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("Migrate() to latest: %v", err)
	}

	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM login_attempts`).Scan(&n); err != nil {
		t.Fatalf("count after the rebuild: %v", err)
	}
	if n != 2 {
		t.Fatalf("login_attempts holds %d rows after the v6 rebuild, want the 2 that were there", n)
	}

	// The new capability: a NULL username is now storable.
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO login_attempts (client_ip, username, succeeded, attempted_at) VALUES ('203.0.113.9', NULL, 0, '2026-08-01T00:00:00Z')`); err != nil {
		t.Fatalf("a NULL username was refused after the v6 rebuild: %v", err)
	}

	// And the blank CHECK still holds: an empty string is not a username.
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO login_attempts (client_ip, username, succeeded, attempted_at) VALUES ('203.0.113.9', '  ', 0, '2026-08-01T00:00:00Z')`); err == nil {
		t.Error("a whitespace-only username was accepted; the CHECK was lost in the rebuild")
	}

	// The indexes exist, or a per-IP limit silently scans the table.
	var idx int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name IN ('login_attempts_ip', 'login_attempts_username')`).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 2 {
		t.Errorf("found %d of the 2 login_attempts indexes after the rebuild", idx)
	}
}

// TestPurchaseOrderColumnIsNullableAndBounded covers the schema half of F4.1b. The Check
// constraint is the second guard behind validateInvoiceInput: an empty string must be
// refused rather than stored as a second spelling of "no PO", and a reference longer than
// MaxPurchaseOrderLen must be refused by the database too, so a second write path cannot
// smuggle one past the form.
//
// The bound is asserted against the constant rather than against 60 so the two cannot drift:
// the CHECK has to contain a literal, so this is the test that keeps the literal honest.
func TestPurchaseOrderColumnIsNullableAndBounded(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	customerID := insertCustomer(t, st.DB())
	insert := func(po any) error {
		_, err := st.DB().Exec(`INSERT INTO invoices
			(customer_id, issue_date, due_date, purchase_order, created_at, updated_at)
			VALUES (?, '2026-07-01', '2026-07-15', ?, '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')`,
			customerID, po)
		return err
	}

	if err := insert(nil); err != nil {
		t.Fatalf("a NULL purchase order was refused: %v", err)
	}
	if err := insert(""); err == nil {
		t.Error("an empty-string purchase order was accepted; NULL must be the only spelling of \"no PO\"")
	}
	if err := insert("   "); err == nil {
		t.Error("a whitespace-only purchase order was accepted")
	}
	if err := insert(strings.Repeat("A", MaxPurchaseOrderLen)); err != nil {
		t.Errorf("a PO of exactly %d characters was refused: %v", MaxPurchaseOrderLen, err)
	}
	if err := insert(strings.Repeat("A", MaxPurchaseOrderLen+1)); err == nil {
		t.Errorf("a PO longer than %d characters was accepted", MaxPurchaseOrderLen)
	}

	// The same shape on the recurring template, because a generated invoice's PO comes from
	// there and a template is written by a different function.
	if _, err := st.DB().Exec(`INSERT INTO recurring_invoices
		(customer_id, reference, frequency, next_issue_date, purchase_order, created_at, updated_at)
		VALUES (?, 'Retainer', 'monthly', '2026-07-01', '', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')`,
		customerID); err == nil {
		t.Error("a template with an empty-string purchase order was accepted")
	}
}
