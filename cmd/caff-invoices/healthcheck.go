package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/health"
)

// healthcheckTimeout bounds the whole subcommand. Docker's HEALTHCHECK default
// timeout is 30s; this fails well inside that so a wedged database is reported
// as unhealthy rather than as a healthcheck timeout.
const healthcheckTimeout = 5 * time.Second

// cmdHealthcheck performs the decrypting read that F12.3 requires and exits 0
// only if it succeeds. It is what the container HEALTHCHECK and Coolify's
// zero-downtime deploy call, so it must not depend on the HTTP server being up.
//
// No database exists before M1, so today it reports that plainly and exits 1.
// It loads config first so a wrong or missing CAFF_DB_KEY is also reported
// here, which is the failure the healthcheck most needs to catch.
func cmdHealthcheck(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("healthcheck", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	if _, err := config.Load(); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()

	// The checker is the seam M1 replaces with the encrypted store's decrypting
	// ping; today it reports that no database exists, which is true.
	checker := health.Checker(health.NotConfigured{})
	if err := checker.Check(ctx); err != nil {
		fmt.Fprintf(stderr, "unhealthy: %v\n", err)
		return errors.New("healthcheck failed")
	}
	fmt.Fprintln(stdout, "ok")
	return nil
}
