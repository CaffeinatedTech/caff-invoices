package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// backupMode is 0600, not the 0644 that VACUUM INTO writes by default: the
// destination holds the entire financial history.
const backupMode = 0o600

// backupUmask is the umask that makes a *newly created* file 0600.
//
// The kernel creates a file with mode &^ umask, and SQLite creates its VACUUM INTO
// destination 0666, so the identity this constant has to satisfy is
//
//	0666 &^ 0o077 == 0o600
//
// Stated as 0o777 &^ backupMode it reads as "withhold every permission bit that
// 0600 does not grant", and it stays correct if backupMode ever changes. It is not
// a restatement of "the permissions to keep": 0o600 &^ 0o777 is 0, and an umask of
// 0 *clears* the process umask, which makes the file 0666 instead of 0600.
const backupUmask = 0o777 &^ backupMode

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
//  3. VACUUM INTO creates the file 0666 under the process umask (0644 by default),
//     and it holds the whole ledger while it is being written. It is written to a
//     temporary name beside the destination, private from creation, then renamed,
//     so a partial copy never sits where a good backup is expected.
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
	// Narrow the process umask for the duration, so the file VACUUM INTO creates is 0600
	// from the moment it exists rather than from the moment the chmod below runs. That
	// window is not hypothetical: the vacuum writes the whole ledger into it, so without
	// this a complete copy of every invoice, customer and bank detail sits world-writable
	// (measured: 0666 with umask 0, 0644 with the default 022). The previous umask is
	// restored on the way out whatever happens.
	//
	// ponytail: syscall.Umask is process-global, so this also applies to any file created
	// by another goroutine for the duration of the vacuum. Acceptable today because the
	// only caller is the single-threaded `backup` subcommand, and it fails closed for the
	// database. If Backup ever runs beside other work, do not reach for a wider lock:
	// create the temp file here with os.OpenFile(tmp, O_CREATE|O_EXCL, 0600) and have
	// SQLite write elsewhere, then move it into place — that removes the shared umask
	// entirely instead of serialising around it.
	oldMask := syscall.Umask(backupUmask)
	defer syscall.Umask(oldMask)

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
