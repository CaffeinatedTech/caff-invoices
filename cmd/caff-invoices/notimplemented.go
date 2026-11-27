package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/CaffeinatedTech/caff-invoices/internal/config"
)

// errNotImplemented marks a subcommand whose milestone has not landed. It is a
// distinct sentinel so the exit code is 1 (a runtime refusal), never 0.
var errNotImplemented = errors.New("not implemented")

// The three subcommands below exist as dispatch targets in M0 so the command
// surface is complete and the Dockerfile, Makefile and runbooks can name them.
// Each refuses with a clear message instead of pretending to work: a `migrate`
// that silently does nothing is how an operator ends up serving a database that
// was never migrated.
//
//   migrate          -> M1 (internal/store migrations)
//   bootstrap-admin  -> M2 (auth, Argon2id)
//   worker           -> M4 (scheduler: recurring invoices, email queue)

// cmdMigrate applies migrations and exits. Not implemented before M1.
func cmdMigrate(_ context.Context, args []string, _ io.Writer, stderr io.Writer) error {
	fs := newFlagSet("migrate", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if _, err := config.Load(); err != nil {
		return err
	}
	return fmt.Errorf("migrate: %w (no schema exists before M1)", errNotImplemented)
}

// cmdBootstrapAdmin creates the single account. Not implemented before M2.
func cmdBootstrapAdmin(_ context.Context, args []string, _ io.Writer, stderr io.Writer) error {
	fs := newFlagSet("bootstrap-admin", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if _, err := config.Load(); err != nil {
		return err
	}
	return fmt.Errorf("bootstrap-admin: %w (authentication lands in M2)", errNotImplemented)
}

// cmdWorker runs the scheduler. Not implemented before M4.
//
// ponytail: the real worker is a long-lived loop with graceful shutdown. Until
// the scheduler exists there is nothing to loop over, so this exits rather than
// idling a process a supervisor would keep restarting. Upgrade path: the M4
// scheduler replaces the body and keeps the same signal context.
func cmdWorker(_ context.Context, args []string, _ io.Writer, stderr io.Writer) error {
	fs := newFlagSet("worker", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if _, err := config.Load(); err != nil {
		return err
	}
	return fmt.Errorf("worker: %w (scheduler lands in M4)", errNotImplemented)
}
