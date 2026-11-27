package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// backupMode is 0600, not the 0644 that VACUUM INTO writes by default: the
// destination holds the entire financial history.
const backupMode = 0o600

// refuseLiveDatabase rejects a destination that is the database this store has
// open, or one of its sidecars.
//
// Without it, `backup -out /data/app.db` renames a fresh copy over the live inode
// while the connection keeps writing to the unlinked original, leaving app.db-wal
// describing a database that is no longer at that path. The next start then fails
// as "file is not a database", or worse, recovers pages from a mismatched WAL.
// The blast radius is the whole ledger, so it is refused rather than documented.
//
// Both spellings are checked: a cleaned path comparison catches `./x/../app.db`,
// and os.SameFile catches a symlink or hard link once the destination exists.
func (s *Store) refuseLiveDatabase(destPath string) error {
	if s.path == "" {
		return nil
	}
	dest := filepath.Clean(destPath)
	for _, live := range []string{s.path, s.path + "-wal", s.path + "-shm"} {
		if dest == filepath.Clean(live) {
			return fmt.Errorf("store: refusing to overwrite the live database %s with a backup", live)
		}
	}
	if destInfo, err := os.Stat(dest); err == nil {
		if liveInfo, err := os.Stat(s.path); err == nil && os.SameFile(destInfo, liveInfo) {
			return fmt.Errorf("store: refusing to overwrite the live database %s with a backup", s.path)
		}
	}
	return nil
}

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
	if err := s.refuseLiveDatabase(destPath); err != nil {
		return err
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
