package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// cmdBackup writes a consistent copy of the encrypted database to a path
// (ADR-002, ADR-009, F12.5).
//
// It exists because the stock `sqlite3` CLI cannot read this database: the file
// is Adiantum-encrypted at the VFS layer, so `.backup` from a shell fails the
// same way any other unkeyed reader does. The consistent copy has to be taken
// over the live, keyed connection, which means it has to be taken here.
//
// It never deletes anything. Retention is the owner's decision and the script
// never prunes (ADR-009); this command has no idea what a retention policy is,
// which is why it cannot get one wrong.
func cmdBackup(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("backup", stderr)
	out := fs.String("out", "", "destination file for the database copy (required)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return usageError{msg: "backup: -out is required (the destination file for the copy)"}
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}

	// Open, never Create: a backup of a database that does not exist is a
	// backup of nothing, and creating one here would be the unencrypted-empty-DB
	// failure S2 forbids, with extra steps.
	st, err := store.Open(cfg.DataDir, key)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	// The destination is made absolute only for the error message; the store
	// takes the path as given.
	dest, err := filepath.Abs(*out)
	if err != nil {
		dest = *out
	}
	if err := st.Backup(ctx, dest); err != nil {
		return err
	}

	fi, err := os.Stat(dest)
	if err != nil {
		return fmt.Errorf("backup: stat the copy: %w", err)
	}
	// Size and mode are printed because they are the two cheap sanity checks a
	// human runs anyway: a zero-byte backup and a world-readable one are both
	// silent until you need them.
	fmt.Fprintf(stdout, "backup: %s (%d bytes, mode %04o)\n", dest, fi.Size(), fi.Mode().Perm())
	return nil
}
