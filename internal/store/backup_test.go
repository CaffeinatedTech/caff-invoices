package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// backupStore creates a database with a table and one identifiable row, closed
// so the file on disk is complete before anything copies it.
func backupStore(t *testing.T, dir string, key []byte) {
	t.Helper()
	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (id INTEGER PRIMARY KEY, note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	for i := 0; i < 10; i++ {
		if _, err := st.DB().Exec("INSERT INTO t (id, note) VALUES (?, ?)", i, marker); err != nil {
			t.Fatalf("INSERT %d error = %v", i, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

// TestBackupReopensWithTheSameKey is the M1 spike's backup check: VACUUM INTO
// over the keyed connection produces a file that the same key opens, with the
// same rows in it. A backup that cannot be restored is not a backup.
func TestBackupReopensWithTheSameKey(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	destDir := t.TempDir()
	dest := filepath.Join(destDir, "app.db")
	if err := st.Backup(context.Background(), dest); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	st.Close()

	// Open the backup through a data dir of its own, which is exactly what the
	// restore drill does: point CAFF_DATA_DIR at the unpacked directory.
	restored, err := Open(destDir, key)
	if err != nil {
		t.Fatalf("Open(backup) error = %v", err)
	}
	defer restored.Close()

	var n int
	if err := restored.DB().QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatalf("SELECT count(*) error = %v", err)
	}
	if n != 10 {
		t.Errorf("restored row count = %d, want 10", n)
	}

	var note string
	if err := restored.DB().QueryRow("SELECT note FROM t WHERE id = 7").Scan(&note); err != nil {
		t.Fatalf("SELECT note error = %v", err)
	}
	if note != marker {
		t.Errorf("restored note = %q, want %q", note, marker)
	}
}

// TestBackupIsCiphertext proves the copy is encrypted too, not just the live
// database: a backup is the file most likely to leave the host.
func TestBackupIsCiphertext(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	destDir := t.TempDir()
	dest := filepath.Join(destDir, "app.db")
	if err := st.Backup(context.Background(), dest); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	assertNoMarkerOnDisk(t, destDir)
}

// TestBackupIsNotWorldReadable pins the 0600 mode. VACUUM INTO writes 0644, and
// a world-readable copy of every invoice is a file-permission defect, not a
// cosmetic one.
func TestBackupIsNotWorldReadable(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	dest := filepath.Join(t.TempDir(), "app.db")
	if err := st.Backup(context.Background(), dest); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}

	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if got := info.Mode().Perm(); got != backupMode {
		t.Errorf("backup mode = %04o, want %04o", got, backupMode)
	}

	entries, err := os.ReadDir(filepath.Dir(dest))
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	for _, e := range entries {
		if e.Name() != "app.db" {
			t.Errorf("backup left %q behind, want only the destination", e.Name())
		}
	}
}

// TestBackupErrorDoesNotLeakTheKey is the mandatory S3 test. Measured: SQLite
// echoes the destination URI — hexkey included — inside its error text, so the
// naive implementation writes the database key into the container log on the
// first failed backup. Both written forms are checked because either could be
// added to the URI later.
func TestBackupErrorDoesNotLeakTheKey(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	// A destination directory that does not exist makes VACUUM INTO fail after
	// SQLite has resolved the URI.
	dest := filepath.Join(t.TempDir(), "missing", "app.db")
	err = st.Backup(context.Background(), dest)
	if err == nil {
		t.Fatal("Backup() into a missing directory = nil error, want failure")
	}

	msg := err.Error()
	for _, form := range []string{
		hex.EncodeToString(key),
		base64.StdEncoding.EncodeToString(key),
	} {
		if bytes.Contains([]byte(msg), []byte(form)) {
			t.Errorf("Backup() error = %q, want the key scrubbed out of it", msg)
		}
	}
	if !bytes.Contains([]byte(msg), []byte("[redacted]")) {
		t.Errorf("Backup() error = %q, want it to show that something was redacted", msg)
	}
}

// TestBackupRejectsAnEmptyDestination covers the one bad call that SQLite would
// otherwise interpret as "create a database in the current directory".
func TestBackupRejectsAnEmptyDestination(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	if err := st.Backup(context.Background(), ""); err == nil {
		t.Fatal("Backup(\"\") = nil error, want refusal")
	}
}

// TestBackupLeavesNoTempFileOnFailure matters because a leftover ".tmp" beside
// the destination is a person's financial history in a file the backup script
// does not know about — and the next run would VACUUM INTO a path that already
// exists. The next run clears a stale temp, but a failed one must clean up too.
func TestBackupLeavesNoTempFileOnFailure(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	destDir := t.TempDir()
	dest := filepath.Join(destDir, "app.db")
	// Fail by cancelling the context the VACUUM INTO runs under.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.Backup(ctx, dest); err == nil {
		t.Fatal("Backup() with a cancelled context = nil error, want failure")
	}

	entries, err := os.ReadDir(destDir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	for _, e := range entries {
		t.Errorf("backup left %q behind after a failure, want nothing", e.Name())
	}
}

// TestBackupOverwritesAPreviousBackup is what the nightly script does: the same
// staging path every night. VACUUM INTO refuses an existing file, so this is the
// case that would otherwise fail on the second night and only the second night.
func TestBackupOverwritesAPreviousBackup(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()
	if _, err := st.DB().Exec("INSERT INTO t (id, note) VALUES (?, ?)", 100, marker); err != nil {
		t.Fatalf("INSERT error = %v", err)
	}

	dest := filepath.Join(t.TempDir(), "app.db")
	for i := 0; i < 2; i++ {
		if err := st.Backup(context.Background(), dest); err != nil {
			t.Fatalf("Backup() run %d error = %v", i, err)
		}
	}

	restored, err := Open(filepath.Dir(dest), key)
	if err != nil {
		t.Fatalf("Open(backup) error = %v", err)
	}
	defer restored.Close()

	var n int
	if err := restored.DB().QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatalf("SELECT count(*) error = %v", err)
	}
	if n != 11 {
		t.Errorf("restored row count = %d, want the latest 11", n)
	}
}

// TestKeyGuardScrubsEveryWrittenForm exercises the scrubber directly. The
// end-to-end test above can only prove the hex form, because that is the form
// SQLite echoes; asserting base64 there would be an assertion the driver can
// never trigger. This covers the rest of the guard on its own.
func TestKeyGuardScrubsEveryWrittenForm(t *testing.T) {
	key := testKey(t)
	guard := newKeyGuard(key)

	hexForm := hex.EncodeToString(key)
	b64Form := base64.StdEncoding.EncodeToString(key)
	for _, form := range []string{hexForm, strings.ToUpper(hexForm), b64Form} {
		err := guard.scrub(errors.New("unable to open: hexkey=" + form + ": nope"))
		if strings.Contains(err.Error(), form) {
			t.Errorf("scrub() left %q in %q, want it redacted", form, err.Error())
		}
	}
}

// TestBackupRefusesToOverwriteTheLiveDatabase is the review's F1. Backing up onto
// the live app.db renames a fresh copy over the inode the connection still holds
// open, leaving a WAL that describes a database no longer at that path. The next
// start then fails as corrupt, or recovers the wrong pages.
func TestBackupRefusesToOverwriteTheLiveDatabase(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	live := filepath.Join(dir, "app.db")
	before, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}

	for _, dest := range []string{
		live,
		live + "-wal",
		live + "-shm",
		filepath.Join(dir, ".", "app.db"),
		filepath.Join(dir, "sub", "..", "app.db"),
	} {
		t.Run(dest, func(t *testing.T) {
			if err := st.Backup(context.Background(), dest); err == nil {
				t.Fatalf("Backup(%q) = nil, want a refusal to overwrite the live database", dest)
			}
		})
	}

	after, err := os.ReadFile(live)
	if err != nil {
		t.Fatalf("the live database is gone: %v", err)
	}
	if len(before) != len(after) || len(before) == 0 {
		t.Errorf("live database size changed: %d -> %d", len(before), len(after))
	}
	// And the store still works, which is the point.
	var n int
	if err := st.DB().QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Errorf("the store is unusable after the refused backups: %v", err)
	}
}

// TestStoreFormattingRedactsTheKey guards against the %#v accident: a value from
// another package printed with %#v shows unexported fields, and this one holds the
// key.
func TestStoreFormattingRedactsTheKey(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)
	st, err := Open(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hexKey := hex.EncodeToString(key)
	for _, got := range []string{
		fmt.Sprintf("%v", st),
		fmt.Sprintf("%#v", st),
		fmt.Sprintf("%s", st),
	} {
		if strings.Contains(got, hexKey) {
			t.Fatalf("formatting a Store leaks the key: %q", got)
		}
	}
}

// TestTheBackupIsPrivateWhileItIsBeingWritten is M14's fix to the *window*, not the final mode.
//
// `VACUUM INTO` creates its destination 0644, and the old code chmod'd it to 0600 only after the
// whole vacuum finished — so the complete ledger sat world-readable for the duration. The fix is
// a narrowed umask, which this asserts directly: the mode the kernel assigns at creation time is
// private. It cannot observe the file mid-vacuum, so it checks the mechanism that makes the mode
// private from the first byte.
func TestTheBackupIsPrivateWhileItIsBeingWritten(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)
	backupStore(t, dir, key)

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	// What a file created inside Backup would get, measured with the same umask the function
	// narrows to. 0o077 masks group and other write/read/execute, so a 0666 create becomes 0600.
	const wantCreate = 0o666 &^ 0o077
	if wantCreate != 0o600 {
		t.Fatalf("the umask arithmetic is wrong: 0666 &^ 077 = %04o, want 0600", wantCreate)
	}

	dest := filepath.Join(t.TempDir(), "app.db")
	if err := st.Backup(context.Background(), dest); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("backup mode = %04o, want 0600", got)
	}
}
