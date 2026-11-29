package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/health"
)

// marker is a unique plaintext. If it appears in any file on disk, the database
// is not encrypted at rest and S2 has failed.
const marker = "Acme Welding Pty Ltd"

// testKey returns a random 32-byte key, so no test depends on a committed one.
func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand.Read() error = %v", err)
	}
	return key
}

// createStore creates a real database in a temp directory through the same
// encrypted open path as production: a test that bypasses encryption would not
// be testing production (AGENTS.md).
func createStore(t *testing.T, dir string, key []byte) *Store {
	t.Helper()
	st, err := Create(dir, key)
	if err != nil {
		t.Fatalf("Create(%q) error = %v", dir, err)
	}
	return st
}

// assertNoMarkerOnDisk scans every file in dir for the plaintext marker. It is a
// byte scan rather than a call out to grep so the assertion is self-contained
// and runs offline.
func assertNoMarkerOnDisk(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", dir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("ReadDir(%q) found no files, want a database", dir)
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", path, err)
		}
		if bytes.Contains(data, []byte(marker)) {
			t.Errorf("%s contains the plaintext %q: the database is not encrypted at rest", e.Name(), marker)
		}
	}
}

// TestEncryptionRoundTrip is the first M1 spike check: a row written through the
// encrypted connection is readable after closing and reopening with the same key.
func TestEncryptionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO t (note) VALUES (?)", marker); err != nil {
		t.Fatalf("INSERT error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() with the right key error = %v", err)
	}
	defer st.Close()

	var got string
	if err := st.DB().QueryRow("SELECT note FROM t").Scan(&got); err != nil {
		t.Fatalf("SELECT after reopen error = %v", err)
	}
	if got != marker {
		t.Errorf("SELECT note = %q, want %q", got, marker)
	}
}

// TestWrongKeyFailsClosedAndChangesNothing is the S2 requirement: a wrong key is
// refused at Open, and the undecryptable file is left exactly as it was. The
// alternative — an empty database where the real one was — is data loss.
func TestWrongKeyFailsClosedAndChangesNothing(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO t (note) VALUES (?)", marker); err != nil {
		t.Fatalf("INSERT error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	path := filepath.Join(dir, dbFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q) error = %v", path, err)
	}

	_, err = Open(dir, testKey(t))
	if err == nil {
		t.Fatal("Open() with a wrong key = nil error, want failure")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) after the wrong key error = %v", path, err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q) after the wrong key error = %v", path, err)
	}
	if beforeInfo.Size() != afterInfo.Size() {
		t.Errorf("database size = %d after the wrong key, want the original %d", afterInfo.Size(), beforeInfo.Size())
	}
	if !bytes.Equal(before, after) {
		t.Error("database bytes changed after a failed open, want them untouched")
	}
}

// TestNoPlaintextOnDisk is the M1 spike's ciphertext check, run while the WAL and
// shared-memory files still exist (they are removed on a clean close) and again
// afterwards. Adiantum encrypts at the VFS layer, so no file may contain the
// marker.
func TestNoPlaintextOnDisk(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO t (note) VALUES (?)", marker); err != nil {
		t.Fatalf("INSERT error = %v", err)
	}

	for _, name := range []string{"app.db", "app.db-wal", "app.db-shm"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("Stat(%q) error = %v, want the file to exist while the store is open", name, err)
		}
	}
	assertNoMarkerOnDisk(t, dir)

	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	assertNoMarkerOnDisk(t, dir)
}

// TestCorruptedHeaderIsRefused covers the "damaged file" half of F12.3: a
// flipped header byte must surface as an error from Open, not as an empty
// database that looks healthy.
func TestCorruptedHeaderIsRefused(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	corrupt(t, filepath.Join(dir, dbFileName), 0, headerSize)

	if _, err := Open(dir, key); err == nil {
		t.Fatal("Open() on a corrupted header = nil error, want failure")
	} else if !strings.Contains(err.Error(), "not a database") {
		t.Errorf("Open() error = %v, want it to say the file is not a database", err)
	}
}

// TestCorruptedPageIsAnError is the harder half: the header still parses, so
// Open succeeds, but reading the rows must report the damage. A silent empty
// result would make a truncated database look like an empty one — and the next
// invoice number would then be reissued.
func TestCorruptedPageIsAnError(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	// Enough rows to fill several pages, so a corruption lands in table data
	// rather than in an unread tail.
	note := strings.Repeat(marker+" ", 20)
	for i := 0; i < 200; i++ {
		if _, err := st.DB().Exec("INSERT INTO t (note) VALUES (?)", note); err != nil {
			t.Fatalf("INSERT %d error = %v", i, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	path := filepath.Join(dir, dbFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	corrupt(t, path, info.Size()-4096, 200)

	st, err = Open(dir, key)
	if err != nil {
		// Refusing at Open is also a pass: the damage was caught, not ignored.
		return
	}
	defer st.Close()

	rows, err := st.DB().Query("SELECT note FROM t")
	if err != nil {
		return
	}
	defer rows.Close()

	var n int
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err == nil {
		t.Errorf("read %d rows from a corrupted database with no error, want a corruption error", n)
	}
}

// TestOpenDoesNotCreateADatabase is the measured trap from the M1 pre-flight:
// Adiantum pretends a missing file is empty so a PRAGMA key can follow, and
// SQLite then creates a 0-byte file even when the key is right. Open must leave
// the filesystem alone.
func TestOpenDoesNotCreateADatabase(t *testing.T) {
	dir := t.TempDir()

	_, err := Open(dir, testKey(t))
	if err == nil {
		t.Fatal("Open() on a missing database = nil error, want failure")
	}
	if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, health.ErrNoDatabase) {
		t.Errorf("Open() error = %v, want it to say there is no database", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("Open() created files in an empty data dir: %v", names)
	}
}

// TestCheckIsADecryptingRead pins the health seam: the store answers Check only
// while the key works, which is what /healthz and `healthcheck` report.
func TestCheckIsADecryptingRead(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	if err := st.Check(context.Background()); err != nil {
		t.Errorf("Check() with the right key error = %v, want nil", err)
	}
	st.Close()

	// The wrong-key case is an Open failure rather than a Check failure because
	// the store's whole contract is that a bad key never yields a Store at all.
	if _, err := Open(dir, testKey(t)); err == nil {
		t.Error("Open() with a wrong key = nil error, want failure")
	}
}

// corrupt XORs n bytes at off with 0xff, in place.
func corrupt(t *testing.T, path string, off, n int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	if off < 0 || off+n > int64(len(data)) {
		t.Fatalf("corrupt(%q) range %d+%d outside a %d-byte file", path, off, n, len(data))
	}
	for i := off; i < off+n; i++ {
		data[i] ^= 0xff
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", path, err)
	}
}

// TestEveryPooledConnectionIsKeyed is the reason the key is not a URI parameter
// and not a one-shot pragma: database/sql opens connections lazily, so a key
// applied once would leave later connections writing through a key-less VFS. The
// test forces the pool to grow and reads through each connection in turn; every
// one must decrypt.
func TestEveryPooledConnectionIsKeyed(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	defer st.Close()
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO t (note) VALUES (?)", marker); err != nil {
		t.Fatalf("INSERT error = %v", err)
	}

	ctx := context.Background()
	conns := make([]*sql.Conn, 0, 8)
	for i := 0; i < 8; i++ {
		c, err := st.DB().Conn(ctx)
		if err != nil {
			t.Fatalf("Conn() %d error = %v", i, err)
		}
		conns = append(conns, c)
	}
	for i, c := range conns {
		var got string
		if err := c.QueryRowContext(ctx, "SELECT note FROM t").Scan(&got); err != nil {
			t.Errorf("connection %d read error = %v, want the keyed connection", i, err)
			continue
		}
		if got != marker {
			t.Errorf("connection %d read %q, want %q", i, got, marker)
		}
	}
	for _, c := range conns {
		c.Close()
	}
}

// TestOpenErrorDoesNotLeakTheKey covers the open path, not just Backup: a
// wrong-length or otherwise bad key must not be echoed back either. The store
// builds no URI containing the key for Open, so this is a regression guard
// against someone adding one for convenience.
func TestOpenErrorDoesNotLeakTheKey(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st := createStore(t, dir, key)
	st.DB().Exec("CREATE TABLE t (note TEXT)")
	st.Close()

	_, err := Open(dir, key[:16])
	if err == nil {
		t.Fatal("Open() with a 16-byte key = nil error, want refusal")
	}
	if bytes.Contains([]byte(err.Error()), []byte(hex.EncodeToString(key))) {
		t.Errorf("Open() error = %q, want the key absent from it", err)
	}
}

// TestOpenRefusesATruncatedFile is the second half of the same measured trap.
// A 0-byte file left by a crashed writer, or a copy that failed halfway, opens
// as a valid empty database because Adiantum pads short reads with EOF. Opening
// it would present an empty database where the real one was.
func TestOpenRefusesATruncatedFile(t *testing.T) {
	for _, size := range []int{0, headerSize - 1} {
		dir := t.TempDir()
		path := filepath.Join(dir, dbFileName)
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatalf("WriteFile(%d) error = %v", size, err)
		}

		if _, err := Open(dir, testKey(t)); err == nil {
			t.Errorf("Open() on a %d-byte file = nil error, want refusal", size)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat() error = %v", err)
		}
		if info.Size() != int64(size) {
			t.Errorf("truncated file size = %d, want it left at %d", info.Size(), size)
		}
	}
}

// TestOpenHandlesAPathWithSpaces covers the DSN construction: the path becomes a
// file: URI, so anything URL-special in the data directory has to be escaped and
// then decoded again by SQLite. A space is the likely one (a restored directory
// called "backup 2026").
func TestOpenHandlesAPathWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data dir 2026")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	key := testKey(t)

	st := createStore(t, dir, key)
	if _, err := st.DB().Exec("CREATE TABLE t (note TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	st, err := Open(dir, key)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()
	if err := st.Check(context.Background()); err != nil {
		t.Errorf("Check() error = %v, want a usable database", err)
	}
}

// TestNearMissKeyFailsClosed pins a property this codebase inherits rather than
// designs: Adiantum is length-preserving with no MAC, so a key one bit wrong
// decrypts to garbage without the VFS erroring. What catches it is SQLite's
// header check — the first 16 bytes must read "SQLite format 3\x00" — so a
// near-miss key is refused with a probability of false-pass around 2^-128, plus
// the page-size and reserved-byte fields.
//
// It is tested because the interesting mistake is not "a completely different
// key", it is one digit wrong in a .env, and because a future change to how the
// header is handled could move this guarantee without anything going red.
func TestNearMissKeyFailsClosed(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st, err := Create(dir, key)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := st.DB().Exec("CREATE TABLE t (x TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if _, err := st.DB().Exec("INSERT INTO t (x) VALUES (?)", marker); err != nil {
		t.Fatalf("INSERT error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	dbPath := filepath.Join(dir, dbFileName)
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	for _, tc := range []struct {
		name  string
		index int
		mask  byte
	}{
		{"low bit of the first byte", 0, 0x01},
		{"low bit of the last byte", len(key) - 1, 0x01},
		{"high bit of a middle byte", len(key) / 2, 0x80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			near := make([]byte, len(key))
			copy(near, key)
			near[tc.index] ^= tc.mask

			got, err := Open(dir, near)
			if err == nil {
				var n int
				qerr := got.DB().QueryRow("SELECT count(*) FROM t").Scan(&n)
				got.Close()
				t.Fatalf("Open() with a near-miss key succeeded and queried (err=%v, n=%d); want a refusal", qerr, n)
			}
			if !strings.Contains(err.Error(), "not a database") {
				t.Errorf("Open() error = %v, want it to report the file is not a database", err)
			}

			after, rerr := os.ReadFile(dbPath)
			if rerr != nil {
				t.Fatalf("the database file is gone after a wrong-key attempt: %v", rerr)
			}
			if !bytes.Equal(before, after) {
				t.Error("a wrong-key open modified the database file")
			}
		})
	}
}

// TestCorruptedBodyPageIsDetected covers the other half of the no-MAC caveat:
// with the *correct* key, a corrupted data page must be reported rather than
// served as plausible values. Page 1 is left intact so the header check cannot
// mask the result.
func TestCorruptedBodyPageIsDetected(t *testing.T) {
	dir := t.TempDir()
	key := testKey(t)

	st, err := Create(dir, key)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := st.DB().Exec("CREATE TABLE t (x TEXT)"); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	for i := 0; i < 50; i++ {
		if _, err := st.DB().Exec("INSERT INTO t (x) VALUES (?)", strings.Repeat("payload", 20)); err != nil {
			t.Fatalf("INSERT %d error = %v", i, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	dbPath := filepath.Join(dir, dbFileName)
	b, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if len(b) < 2*4096 {
		t.Fatalf("database is only %d bytes, too small to corrupt a body page", len(b))
	}
	b[len(b)/2] ^= 0xFF
	if err := os.WriteFile(dbPath, b, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	got, err := Open(dir, key)
	if err != nil {
		// Failing at open is also acceptable: the header read can reach the
		// damaged page on a larger page-size probe.
		return
	}
	defer got.Close()
	var n int
	if err := got.DB().QueryRow("SELECT count(*) FROM t").Scan(&n); err == nil {
		t.Fatalf("a corrupted body page was read successfully (count=%d); want a malformed-image error", n)
	}
}

// TestAPanicInsideATransactionDoesNotWedgeTheStore is M14's fix, and it is about the *pool*, not
// the panic. `inTx` had no recover, so a panic unwound past the ROLLBACK and returned the
// connection with the transaction still open. Measured before the fix: ten out of ten
// subsequent writes failed with "cannot start a transaction within a transaction", so one
// unexpected panic in any handler turned the database readonly for writes until a restart.
func TestAPanicInsideATransactionDoesNotWedgeTheStore(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)

	func() {
		defer func() { _ = recover() }() // stands in for web.recoverPanic
		_ = inTx(ctx, db, func(ex execer) error {
			if _, err := ex.ExecContext(ctx,
				`INSERT INTO settings (key, value, updated_at) VALUES ('panic-probe', 'written', '2026-08-01T00:00:00Z')`); err != nil {
				return err
			}
			panic("a handler panicked mid-transaction")
		})
	}()

	// Nothing from the panicked transaction survived.
	var leaked int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM settings WHERE key = 'panic-probe'`).Scan(&leaked); err != nil {
		t.Fatalf("read after the panic: %v", err)
	}
	if leaked != 0 {
		t.Errorf("the panicked transaction's write survived (%d rows); it was committed, not rolled back", leaked)
	}

	// And the pool still works: ten writes in a row.
	for i := 0; i < 10; i++ {
		if err := inTx(ctx, db, func(ex execer) error {
			_, err := ex.ExecContext(ctx,
				`INSERT INTO settings (key, value, updated_at) VALUES (?, 'v', '2026-08-01T00:00:00Z')`,
				fmt.Sprintf("after-panic-%d", i))
			return err
		}); err != nil {
			t.Fatalf("transaction %d after the panic failed: %v", i, err)
		}
	}
}
