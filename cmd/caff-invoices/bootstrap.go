package main

// bootstrap-admin creates the single account (F1.1).
//
// The password never comes from argv. A password on a command line is in the
// shell history, in `ps` output for every user on the box, and in whatever audit
// log the host keeps — and this is the one credential that unlocks a customer's
// invoices. It is read from CAFF_BOOTSTRAP_PASSWORD or from stdin, and stdin is the
// documented path because an env var is also visible to `ps e`.
//
// The command refuses if an account exists. Changing a password is a Settings
// screen; a CLI that can silently replace the owner's password is a second front
// door with no CSRF, no rate limit and no audit.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"

	"golang.org/x/term" // stdlib has no terminal echo control; a password must not echo.
)

const envBootstrapPassword = "CAFF_BOOTSTRAP_PASSWORD"

// cmdBootstrapAdmin creates the account and exits.
func cmdBootstrapAdmin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("bootstrap-admin", stderr)
	username := fs.String("username", "owner", "the username to create")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}

	// Create, not Open: bootstrap runs against a first-run database. An existing
	// file still has to decrypt, so a wrong key is refused here too.
	st, err := store.Create(cfg.DataDir, key)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	// The database must be migrated first. Migrating here rather than requiring a
	// separate `migrate` run makes the documented first-run sequence two commands
	// instead of three, and the migration is idempotent.
	if _, err := store.Migrate(ctx, st.DB(), store.Options{InvoiceStart: cfg.InvoiceStart}); err != nil {
		return err
	}

	exists, err := store.AccountExists(ctx, st.DB())
	if err != nil {
		return err
	}
	if exists {
		return errors.New("an account already exists; change the password from Settings, not from this command")
	}

	name := strings.TrimSpace(*username)
	if name == "" {
		return usageError{msg: "-username must not be empty"}
	}

	password, err := readBootstrapPassword(stdout, stderr)
	if err != nil {
		return err
	}
	if err := auth.ValidatePasswordStrength(password); err != nil {
		// The message never echoes the password.
		return err
	}

	hash, err := auth.Hash(password, auth.Params{
		MemoryKiB:   cfg.Argon2.MemoryKiB,
		Time:        cfg.Argon2.Time,
		Parallelism: cfg.Argon2.Parallelism,
	})
	if err != nil {
		return err
	}
	if _, err := store.CreateAccount(ctx, st.DB(), name, hash); err != nil {
		if errors.Is(err, store.ErrAccountExists) {
			return errors.New("an account already exists")
		}
		return err
	}
	if err := store.Audited(ctx, st.DB(), "account", 1, "bootstrapped", ""); err != nil {
		// The account exists now, which is what matters; the audit failure is worth
		// a warning but not a failure exit that would suggest bootstrap did not work.
		fmt.Fprintf(stderr, "warning: could not write the audit row: %v\n", err)
	}

	// Deliberately terse and never echoing the username with the password: only
	// what was created, and the one thing to do next.
	fmt.Fprintf(stdout, "account %q created; sign in at %s/login\n", name, cfg.BaseURL)
	return nil
}

// readBootstrapPassword reads the password without ever putting it on a command
// line.
//
// Order: the environment variable (for a scripted deploy), then a terminal with
// echo off (the interactive path), then a plain line on stdin (a pipe). A terminal
// is tested explicitly, because reading a password from a terminal via a plain
// buffered reader is the mistake that prints it to the screen.
func readBootstrapPassword(stdout, stderr io.Writer) (string, error) {
	if v, ok := os.LookupEnv(envBootstrapPassword); ok && strings.TrimSpace(v) != "" {
		return v, nil
	}

	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(stderr, "Password: ")
		first, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		fmt.Fprint(stderr, "Confirm password: ")
		second, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read password confirmation: %w", err)
		}
		if string(first) != string(second) {
			return "", errors.New("the passwords did not match")
		}
		return string(first), nil
	}

	// Not a terminal: read one line from the pipe. `bootstrap-admin < file` and
	// `printf ... | bootstrap-admin` both work, and neither echoes.
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", fmt.Errorf("no password supplied: set %s, pipe one on stdin, or run on a terminal", envBootstrapPassword)
	}
	return password, nil
}
