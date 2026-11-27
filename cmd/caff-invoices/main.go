// Command caff-invoices is the single binary for the invoicing system.
//
// Subcommands: serve, worker, migrate, bootstrap-admin, healthcheck, version.
// Configuration is environment-only and validated at startup, so a missing or
// malformed variable fails here rather than mid-request (F12.1).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	// Embedded IANA timezone database. The runtime image is distroless/static,
	// which may not ship /usr/share/zoneinfo, and every financial-year boundary
	// and every `overdue` calculation needs Australia/Sydney specifically. A
	// time.LoadLocation failure only in the container is the worst place to find
	// this out. Cost: ~410 KB in a ~12 MB binary. Stdlib, no CGO.
	_ "time/tzdata"
)

// version is overridden at build time with -ldflags "-X main.version=<value>".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// usageError marks a bad invocation, which exits 2 so a shell can tell it from
// a runtime failure.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// errUsageReported means the FlagSet has already written its own message and
// usage text to stderr, so dispatch must not print it a second time.
var errUsageReported = usageError{msg: ""}

// run dispatches a subcommand. It is separate from main so tests can drive the
// dispatch table without replacing os.Args or os.Exit.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText())
		return 2
	}

	name := args[0]
	rest := args[1:]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	commands := map[string]func(context.Context, []string, io.Writer, io.Writer) error{
		"serve":           cmdServe,
		"worker":          cmdWorker,
		"migrate":         cmdMigrate,
		"backup":          cmdBackup,
		"bootstrap-admin": cmdBootstrapAdmin,
		"healthcheck":     cmdHealthcheck,
		"version":         cmdVersion,
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(stderr, "caff-invoices: unknown subcommand %q\n\n%s", name, usageText())
		return 2
	}

	err := cmd(ctx, rest, stdout, stderr)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsageReported):
		return 2
	}

	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(stderr, "caff-invoices %s: %v\n", name, ue.msg)
		return 2
	}

	fmt.Fprintf(stderr, "caff-invoices %s: %v\n", name, err)
	return 1
}

func usageText() string {
	return "usage: caff-invoices <command> [flags]\n\n" +
		"commands:\n" +
		"  serve            run the HTTP server\n" +
		"  worker           run the scheduler (recurring invoices, email queue)\n" +
		"  migrate          apply database migrations and exit\n" +
		"  backup           write a consistent encrypted copy of the database (-out)\n" +
		"  bootstrap-admin  create the single account, then exit\n" +
		"  healthcheck      decrypting database read; exit 0 healthy, 1 unhealthy\n" +
		"  version          print the build version and exit\n"
}

// newFlagSet builds a flag set that reports errors as usage errors and writes
// help to stderr, matching the dispatch above.
func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("caff-invoices "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseFlags parses args, mapping a bad flag to the exit-2 path. The FlagSet
// has already printed the message, so the sentinel suppresses a duplicate.
func parseFlags(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return err
	}
	return errUsageReported
}
