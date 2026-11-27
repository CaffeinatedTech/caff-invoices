package main

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	return nil
}
