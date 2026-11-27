// Package store is the encrypted database: it is the only place that opens the
// SQLite file, so there is exactly one code path to the key.
//
// Encryption is at the VFS page layer (ADR-002): adiantum, pure Go, no CGO. The
// key is applied by a per-connection initialiser and never appears in a DSN,
// because a URI is readable by any code that can ask for
// vfs.Filename.URIParameters — and, measured, SQLite echoes a URI back verbatim
// inside its error messages.
package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ncruces/go-sqlite3"                // stdlib has no SQLite driver or encrypting VFS.
	"github.com/ncruces/go-sqlite3/driver"         // the database/sql driver; S9/handwritten SQL, no ORM.
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum" // registers the encrypting VFS by side effect.

	"github.com/CaffeinatedTech/caff-invoices/internal/health"
)

const (
	// dbFileName is the database inside the data directory. The runbook names
	// /data/app.db, so backups and restore drills refer to one name.
	dbFileName = "app.db"

	// keySize is ADR-002's key: 32 bytes. Adiantum has no other length, and a
	// wrong one must be refused here rather than silently producing a key-less
	// file (the VFS treats a missing cipher as an empty database).
	keySize = 32

	vfsName = "adiantum"
)

// Store is an open encrypted database.
type Store struct {
	db *sql.DB
	// hexKey is the key in the one written form SQLite accepts in a URI. It is
	// needed for VACUUM INTO, which creates a new encrypted file and therefore
	// has to be told the key (see Backup). Nothing logs it.
	hexKey string
	guard  keyGuard
}

// Open opens the encrypted database in dataDir.
//
// It never creates a database. A missing file is either a first run (go through
// Create) or a lost volume; inventing an empty database in place of an
// undecryptable one is precisely the failure S2 forbids. Measured: Adiantum
// pretends a missing file is empty so a later PRAGMA key can follow, and SQLite
// then creates a 0-byte file even when the key is wrong.
//
// A wrong key fails here, not at the first unrelated query: the driver is lazy,
// so the decrypting ping below is what makes "fails closed at open" a fact
// rather than a claim about timing.
func Open(dataDir string, key []byte) (*Store, error) { return open(dataDir, key, false) }

// Create is the first-run route: it creates the database file if dataDir has
// none, and otherwise behaves exactly like Open.
//
// It is deliberately not reachable from a normal open and there is no flag or
// environment variable that chooses it. The migration step is its production
// caller; until that lands it exists for first-run and for the encryption tests,
// which must create real databases to test anything at all.
func Create(dataDir string, key []byte) (*Store, error) { return open(dataDir, key, true) }

func open(dataDir string, key []byte, create bool) (*Store, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("store: key must be %d bytes, got %d", keySize, len(key))
	}

	path := filepath.Join(dataDir, dbFileName)
	mode := "rw"
	if create {
		mode = "rwc"
	} else {
		_, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("store: %s: %w", path, health.ErrNoDatabase)
		case err != nil:
			return nil, fmt.Errorf("store: stat %s: %w", path, err)
		}
	}

	s := &Store{hexKey: hex.EncodeToString(key), guard: newKeyGuard(key)}
	db, err := driver.Open(dsn(path, mode), initConn(key))
	if err != nil {
		return nil, s.guard.scrub(err)
	}
	s.db = db

	// Ping opens a connection, which runs the initialiser and so proves the key
	// is applied; the count proves the pages decrypt and the schema is readable.
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, s.guard.scrub(err)
	}
	if err := s.Check(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the pooled connections. Callers that care about a clean WAL
// checkpoint call it on graceful shutdown (F12.7).
func (s *Store) Close() error { return s.guard.scrub(s.db.Close()) }

// DB is the handle for running SQL. It is the raw *sql.DB on purpose: one store
// package, handwritten parameterised SQL, no ORM (S9).
func (s *Store) DB() *sql.DB { return s.db }

// Check implements health.Checker as the decrypting read F12.3 requires: a
// wrong key or a damaged file must report unhealthy, not "ready".
func (s *Store) Check(ctx context.Context) error {
	var n int64
	return s.guard.scrub(s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&n))
}

// dsn builds a connection string from a path and URI parameters. There is no
// variant that takes the key: see initConn.
func dsn(path string, params ...string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: strings.Join(params, "&")}).String()
}

// initConn returns the per-connection initialiser: key first, then the pragmas.
//
// This is the reason the key is not a URI parameter. database/sql opens
// connections lazily and each one needs its own key, so a single
// db.Exec("PRAGMA hexkey") after sql.Open would key exactly one connection and
// leave the rest writing through a key-less VFS.
func initConn(key []byte) func(*sqlite3.Conn) error {
	pragmas := []string{
		// The key, as 64 hex digits. First: everything after it reads pages.
		"PRAGMA hexkey='" + hex.EncodeToString(key) + "'",
		// Before anything can spill to a temp file, so no database page is
		// written to disk unencrypted. Adiantum encrypts temp files with random
		// keys, which is safe but slow.
		"PRAGMA temp_store=memory",
		"PRAGMA foreign_keys=ON",
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
	}
	return func(c *sqlite3.Conn) error {
		for _, p := range pragmas {
			if err := c.Exec(p); err != nil {
				return err
			}
		}
		return nil
	}
}

// keyGuard holds the written forms of the key so any error leaving this package
// can be scrubbed. SQLite puts a URI into its error text verbatim (measured with
// VACUUM INTO), so an unscrubbed error is a key in a log line, which S3 forbids.
type keyGuard struct {
	forms []string
}

func newKeyGuard(key []byte) keyGuard {
	h := hex.EncodeToString(key)
	b := base64.StdEncoding.EncodeToString(key)
	return keyGuard{forms: []string{h, strings.ToUpper(h), b, url.QueryEscape(b)}}
}

// scrub replaces every written form of the key and returns an error with no
// unwrap chain. That is deliberate: the wrapped error is exactly where the key
// would survive a well-meaning errors.Unwrap.
func (g keyGuard) scrub(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, form := range g.forms {
		if form != "" {
			msg = strings.ReplaceAll(msg, form, "[redacted]")
		}
	}
	return errors.New(msg)
}
