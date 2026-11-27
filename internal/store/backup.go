package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// backupMode is 0600, not the 0644 that VACUUM INTO writes by default: the
// destination holds the entire financial history.
const backupMode = 0o600

// Backup writes a consistent, encrypted copy of the live database to destPath
// (F12.5, ADR-002). It is the in-process half of `scripts/backup.sh`: copying
// the file with cp would capture a torn WAL, and the sqlite3 CLI cannot read an
// Adiantum database at all.
//
// Three measured constraints shape it:
//
//  1. VACUUM INTO creates a *new* database, so it must be given the key, and the
//     only way to give a new database a key is a URI parameter. A VFS wrapper
//     cannot substitute it here: upstream only consults its HBSH factory when a
//     key was supplied by URI or PRAGMA.
//  2. SQLite then echoes that URI verbatim in its error text — key included, for
//     example when the destination directory does not exist — so every error
//     leaving here is scrubbed (S3).
//  3. VACUUM INTO creates the file 0644. It is written to a temporary name beside
//     the destination, tightened to 0600, then renamed, so a partial copy never
//     sits where a good backup is expected.
func (s *Store) Backup(ctx context.Context, destPath string) error {
	if destPath == "" {
		return errors.New("store: backup destination is empty")
	}

	// VACUUM INTO refuses an existing file, so a temporary left behind by a
	// crashed run is cleared first. One backup runs at a time, so the name does
	// not need to be unique.
	tmp := destPath + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s.guard.scrub(fmt.Errorf("store: clear a stale backup temp file: %w", err))
	}

	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", dsn(tmp, "vfs="+vfsName, "hexkey="+s.hexKey)); err != nil {
		os.Remove(tmp)
		return s.guard.scrub(fmt.Errorf("store: vacuum into %s: %w", destPath, err))
	}
	if err := os.Chmod(tmp, backupMode); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("store: chmod the backup 0600: %w", err)
	}
	if err := os.Rename(tmp, destPath); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("store: move the backup into place: %w", err)
	}
	return nil
}
