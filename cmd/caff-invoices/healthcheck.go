package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// healthcheckTimeout bounds the whole subcommand. Docker's HEALTHCHECK default
// timeout is 30s; this fails well inside that so a wedged database is reported
// as unhealthy rather than as a healthcheck timeout.
const healthcheckTimeout = 5 * time.Second

// cmdHealthcheck performs the decrypting read that F12.3 requires and exits 0
// only if it succeeds. It is what the container HEALTHCHECK and Coolify's
// zero-downtime deploy call, so it must not depend on the HTTP server being up.
//
// Opening the store *is* the decrypting read: store.Open applies the key on
// every connection and then counts sqlite_master, so a wrong key, a missing file
// and a damaged file all fail here. Config is loaded first, because a missing or
// malformed CAFF_DB_KEY is the failure the healthcheck most needs to catch.
func cmdHealthcheck(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("healthcheck", stderr)
	verbose := fs.Bool("v", false, "also print the schema version and per-table row counts")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()

	unhealthy := func(err error) error {
		fmt.Fprintf(stderr, "unhealthy: %v\n", err)
		return errors.New("healthcheck failed")
	}

	key, err := cfg.KeyBytes()
	if err != nil {
		return unhealthy(err)
	}
	st, err := store.Open(cfg.DataDir, key)
	if err != nil {
		return unhealthy(err)
	}
	defer st.Close()

	if err := st.Check(ctx); err != nil {
		return unhealthy(err)
	}
	fmt.Fprintln(stdout, "ok")
	if *verbose {
		if err := printRowCounts(ctx, st.DB(), stdout); err != nil {
			return unhealthy(err)
		}
	}
	return nil
}

// printRowCounts is -v: the sqlite3-free way to compare a restored database's
// contents with the row counts written down before a restore drill. The runbook
// promised this, so it exists rather than the drill being rewritten around it.
//
// Table names come from sqlite_master, never from user input, and are quoted with
// %q rather than interpolated raw — a name is an identifier and cannot be a bound
// parameter, so quoting is the parameterisation available here (S9).
func printRowCounts(ctx context.Context, db *sql.DB, w io.Writer) error {
	rows, err := db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("scan table name: %w", err)
		}
		names = append(names, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list tables: %w", err)
	}

	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	fmt.Fprintf(w, "schema_version = %d\n", version)

	for _, name := range names {
		var n int64
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+quoteIdent(name)).Scan(&n); err != nil {
			return fmt.Errorf("count %s: %w", name, err)
		}
		fmt.Fprintf(w, "%s = %d\n", name, n)
	}
	return nil
}

// quoteIdent quotes a SQLite identifier by doubling embedded double quotes.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
