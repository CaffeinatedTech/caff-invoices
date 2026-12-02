package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// requiredEnv is the smallest complete environment. Tests use it so a failure
// here is about dispatch, not about configuration.
func requiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CAFF_DATA_DIR", t.TempDir())
	t.Setenv("CAFF_DB_KEY", strings.Repeat("ab", 32))
	t.Setenv("CAFF_BASE_URL", "https://invoices.example.com")
	t.Setenv("CAFF_BUSINESS_NAME", "Acme Welding")
	t.Setenv("CAFF_BUSINESS_ABN", "12 345 678 901")
	t.Setenv("CAFF_BUSINESS_ADDRESS", "1 Example St, Exampletown NSW 2000")
	t.Setenv("CAFF_BUSINESS_EMAIL", "invoices@example.com")
	t.Setenv("CAFF_BUSINESS_PHONE", "0400 000 000")
	t.Setenv("CAFF_BSB", "000-000")
	t.Setenv("CAFF_ACCOUNT_NO", "000000")
	t.Setenv("CAFF_ACCOUNT_NAME", "Acme Welding")
}

func TestRunUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"nonsense"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "nonsense") {
		t.Errorf("stderr = %q, want it to name the bad subcommand", stderr.String())
	}
	if !strings.Contains(stderr.String(), "serve") {
		t.Errorf("stderr = %q, want the usage list", stderr.String())
	}
}

func TestRunNoSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(nil, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "usage:") {
		t.Errorf("stderr = %q, want usage", stderr.String())
	}
}

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"version"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got == "" {
		t.Error("version printed nothing")
	}
}

func TestRunHelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"serve", "-h"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit = %d, want 0 for -h", code)
	}
}

// TestRunBadFlagExitsTwo separates a bad invocation (2) from a runtime failure
// (1), which is what a shell or a supervisor uses to decide whether retrying
// is pointless.
func TestRunBadFlagExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"serve", "-nonsense"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit = %d, want 2 for an unknown flag", code)
	}
	if !strings.Contains(stderr.String(), "nonsense") {
		t.Errorf("stderr = %q, want it to name the bad flag", stderr.String())
	}
}

// TestRunHealthcheckFailsWithoutDatabase is the M0 contract from the M0 contract: no
// database means a non-zero exit, with the reason stated.
func TestRunHealthcheckFailsWithoutDatabase(t *testing.T) {
	requiredEnv(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"healthcheck"}, &stdout, &stderr)

	if code == 0 {
		t.Fatalf("exit = 0, want non-zero: no database exists before M1 (stdout %q)", stdout.String())
	}
	if !strings.Contains(stderr.String(), "no database") {
		t.Errorf("stderr = %q, want it to say there is no database", stderr.String())
	}
}

func TestRunServeFailsWithoutDBKey(t *testing.T) {
	requiredEnv(t)
	t.Setenv("CAFF_DB_KEY", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"serve"}, &stdout, &stderr)

	if code == 0 {
		t.Fatal("exit = 0, want failure without CAFF_DB_KEY")
	}
	if !strings.Contains(stderr.String(), "CAFF_DB_KEY") {
		t.Errorf("stderr = %q, want it to name CAFF_DB_KEY", stderr.String())
	}
}

// TestWorkerRefusesAMissingDatabase covers the dispatch target M7 filled in.
// `worker` now opens the encrypted store, so without a database it must fail
// naming the database rather than succeeding into a loop that can do nothing.
// The previous version of this test asserted "not implemented", which was true
// until the worker existed and would now be asserting a lie.
func TestWorkerRefusesAMissingDatabase(t *testing.T) {
	requiredEnv(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"worker"}, &stdout, &stderr)

	if code == 0 {
		t.Fatal("exit = 0, want non-zero without a database")
	}
	if !strings.Contains(stderr.String(), "no database") {
		t.Errorf("stderr = %q, want it to say there is no database", stderr.String())
	}
}

// TestWorkerOnceDrainsARealQueue is the worker's acceptance in the form the runbook
// uses: a real encrypted database with a real queued row, one pass, and an honest
// line printed. It deliberately does not send: SMTP is unconfigured here, and the
// output has to say the queue was inspected rather than claiming a send.
func TestWorkerOnceReportsTheQueue(t *testing.T) {
	dir := t.TempDir()
	key, err := hex.DecodeString(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	if _, err := store.Migrate(context.Background(), st.DB(), store.Options{InvoiceStart: 1}); err != nil {
		t.Fatalf("store.Migrate() error = %v", err)
	}
	if _, err := store.EnqueueEmail(context.Background(), st.DB(), store.EmailLog{
		MessageID: "probe.INV-1@example.com",
		Recipient: "sam@example.com",
		Variant:   "initial",
	}, time.Now()); err != nil {
		t.Fatalf("EnqueueEmail() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)
	t.Setenv("CAFF_DB_KEY", strings.Repeat("ab", 32))
	t.Setenv("CAFF_SMTP_HOST", "")
	t.Setenv("CAFF_SMTP_PORT", "")
	t.Setenv("CAFF_SMTP_USER", "")
	t.Setenv("CAFF_SMTP_PASS", "")
	t.Setenv("CAFF_SMTP_FROM", "")
	t.Setenv("CAFF_BOUNCE_IMAP_HOST", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"worker", "--once"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "queue rows before this pass: 1") {
		t.Errorf("stdout = %q, want the queue count", out)
	}
	if !strings.Contains(out, "sent=0") {
		t.Errorf("stdout = %q, want an honest zero sent with SMTP unconfigured", out)
	}
	// The warnings are structured log lines on stdout (newLogger writes there), and the
	// claim that matters is that they are said at all, at startup, not per send.
	if !strings.Contains(out, "SMTP is not configured") {
		t.Errorf("stdout = %q, want the SMTP preflight warning", out)
	}
}

// TestRunHealthcheckSucceedsWithDatabase is the M1 flip of the M0 contract: with
// a real encrypted database, one key and no HTTP server, `healthcheck` must exit
// 0. The database is created through the store's own open path, because a
// healthcheck that passes against a test-only database would prove nothing.
func TestRunHealthcheckSucceedsWithDatabase(t *testing.T) {
	dir := t.TempDir()
	key, err := hex.DecodeString(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	st, err := store.Create(dir, key)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"healthcheck"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "ok" {
		t.Errorf("stdout = %q, want %q", got, "ok")
	}
}

// TestRunHealthcheckFailsWithWrongKey is the other half: the key must be proven,
// not assumed. A healthcheck that exits 0 whatever CAFF_DB_KEY says is worse
// than none, because Coolify would deploy on it.
func TestRunHealthcheckFailsWithWrongKey(t *testing.T) {
	dir := t.TempDir()
	right, err := hex.DecodeString(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	st, err := store.Create(dir, right)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)
	t.Setenv("CAFF_DB_KEY", strings.Repeat("cd", 32))

	var stdout, stderr bytes.Buffer
	code := run([]string{"healthcheck"}, &stdout, &stderr)

	if code == 0 {
		t.Fatal("exit = 0 with the wrong key, want non-zero")
	}
	if !strings.Contains(stderr.String(), "unhealthy:") {
		t.Errorf("stderr = %q, want it to say unhealthy", stderr.String())
	}
}

// TestRunServeFailsWithAWrongKey pins that a bad key at boot is a startup error,
// not a server that comes up and answers 503 forever. It needs no port: the
// failure happens before the listener is created.
func TestRunServeFailsWithAWrongKey(t *testing.T) {
	dir := t.TempDir()
	right, err := hex.DecodeString(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("DecodeString() error = %v", err)
	}
	st, err := store.Create(dir, right)
	if err != nil {
		t.Fatalf("store.Create() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)
	t.Setenv("CAFF_DB_KEY", strings.Repeat("cd", 32))

	var stdout, stderr bytes.Buffer
	code := run([]string{"serve"}, &stdout, &stderr)

	if code == 0 {
		t.Fatal("exit = 0 with the wrong key, want a startup failure")
	}
	if !strings.Contains(stderr.String(), "open database") {
		t.Errorf("stderr = %q, want it to name the startup failure", stderr.String())
	}
}

// TestRunMigrateCreatesAndIsThenANoOp is the subcommand's contract: first run
// creates the encrypted database and reaches schema v1, and the second run
// applies nothing. It also runs the two commands that must *not* migrate: the
// database must be exactly as the first migrate left it.
func TestRunMigrateCreatesAndIsThenANoOp(t *testing.T) {
	dir := t.TempDir()
	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)
	t.Setenv("CAFF_INVOICE_START", "1000")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("first migrate exit = %d, want 0 (stderr %q)", code, stderr.String())
	}
	first := strings.TrimSpace(stdout.String())
	if !strings.Contains(first, "v0 -> v") || !strings.Contains(first, "1000") {
		t.Errorf("first migrate stdout = %q, want the version transition and the seed", first)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("second migrate exit = %d, want 0 (stderr %q)", code, stderr.String())
	}
	second := strings.TrimSpace(stdout.String())
	if !strings.Contains(second, "up to date") {
		t.Errorf("second migrate stdout = %q, want a no-op", second)
	}
	if first == second {
		t.Errorf("both runs printed %q, want the second to report nothing applied", first)
	}

	// serve and healthcheck must not migrate: point them at an empty data dir
	// and confirm each fails rather than creating a schema.
	empty := t.TempDir()
	t.Setenv("CAFF_DATA_DIR", empty)
	for _, name := range []string{"healthcheck", "serve"} {
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{name}, &stdout, &stderr); code == 0 {
			t.Errorf("%s exit = 0 against an unmigrated data dir, want a failure", name)
		}
		if _, err := os.Stat(filepath.Join(empty, "app.db")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s created a database file; only migrate may create one", name)
		}
	}
}

// TestRunMigrateFailsWithTheWrongKey pins that the create path is not a way
// round S2: migrating an existing database with the wrong key must fail, not
// replace it.
func TestRunMigrateFailsWithTheWrongKey(t *testing.T) {
	dir := t.TempDir()
	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("migrate exit = %d, want 0 (stderr %q)", code, stderr.String())
	}

	t.Setenv("CAFF_DB_KEY", strings.Repeat("cd", 32))
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"migrate"}, &stdout, &stderr); code == 0 {
		t.Fatal("migrate exit = 0 with the wrong key, want a failure")
	}
	if strings.Contains(stderr.String(), strings.Repeat("cd", 32)) {
		t.Errorf("stderr = %q, want the key redacted", stderr.String())
	}
}

// TestBackupRequiresADestination pins the one thing that would otherwise fail
// silently: a backup with no -out must be a usage error, not a copy written
// somewhere the operator cannot find it.
func TestBackupRequiresADestination(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if got := run([]string{"backup"}, &stdout, &stderr); got != 2 {
		t.Fatalf("exit = %d, want 2 (usage) for a missing -out", got)
	}
	if !strings.Contains(stderr.String(), "-out") {
		t.Errorf("stderr = %q, want it to name -out", stderr.String())
	}
}

// TestBackupRefusesAMissingDatabase is the S2 rule applied to backups: a backup
// of a database that does not exist must fail, never create an empty one that a
// later restore would treat as a real (empty) ledger.
func TestBackupRefusesAMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(t.TempDir(), "copy.db")

	requiredEnv(t)
	t.Setenv("CAFF_DATA_DIR", dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"backup", "-out", dest}, &stdout, &stderr)

	if code == 0 {
		t.Fatalf("exit = 0 for a backup of a nonexistent database (stderr %q)", stderr.String())
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("a failed backup still wrote a destination file")
	}
}

// TestStatementsDirMatchesTheQuarantineDirectory closes the seam the F3 finding came
// through: the startup sweep was pointed at a directory derived here, while the files
// are written by internal/web using its own rule. Two rules for one path is how a
// "sweep" ends up pointing somewhere nothing is ever written.
func TestStatementsDirMatchesTheQuarantineDirectory(t *testing.T) {
	root := t.TempDir()
	got, err := statementsDir(root)
	if err != nil {
		t.Fatalf("statementsDir() error = %v", err)
	}
	if want := filepath.Join(root, "statements"); got != want {
		t.Errorf("statementsDir(%q) = %q, want %q", root, got, want)
	}
	if _, err := statementsDir(""); err == nil {
		t.Error("statementsDir(\"\") returned no error; an empty data dir has no statements directory")
	}
}
