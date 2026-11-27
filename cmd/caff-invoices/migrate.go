package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// cmdMigrate applies the embedded migrations and exits (F12.4, PLAN M1).
//
// It is the one explicit create path in the binary: a first run has no database
// for `serve` to open, and inventing one anywhere else would be an unencrypted
// or unkeyed file by another name (S2). Every other subcommand uses store.Open,
// which never creates.
//
// It does not run implicitly from `serve` or `healthcheck`: a server that
// migrates on boot is a server that silently changes its own schema on a
// rollback, and a healthcheck that migrates can turn a probe into a write.
func cmdMigrate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("migrate", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// The command name is prefixed by dispatch, so these are plain sentences.
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}

	// Create on a missing file, exactly like Open on an existing one: a wrong
	// key against an existing database still fails closed here.
	st, err := store.Create(cfg.DataDir, key)
	if err != nil {
		// Wrapped, not swallowed: a bad key on an existing database must read as
		// a key or corruption failure, never as "created a fresh one" (S2).
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	res, err := store.Migrate(ctx, st.DB(), store.Options{InvoiceStart: cfg.InvoiceStart})
	if err != nil {
		return err
	}

	// The counter is reported because F4.8 makes it the one number to check
	// before the first issue. Zero means the seed row is missing, which is a
	// half-restored backup, so it is named rather than printed as "0".
	counter := fmt.Sprintf("invoice counter at %d", res.InvoiceStart)
	if res.InvoiceStart == 0 {
		counter = "invoice counter NOT SEEDED (half-restored database?)"
	}
	switch {
	case res.UpToDate():
		fmt.Fprintf(stdout, "schema v%d: up to date, nothing applied (%s)\n", res.ToVersion, counter)
	default:
		fmt.Fprintf(stdout, "schema v%d -> v%d: applied %d migration(s), %s\n",
			res.FromVersion, res.ToVersion, len(res.Applied), counter)
	}
	return nil
}
