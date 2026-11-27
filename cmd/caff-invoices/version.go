package main

import (
	"context"
	"fmt"
	"io"
)

// cmdVersion prints the build version. It is the one subcommand that must work
// with no configuration at all, because it is how an operator identifies an
// image that will not start.
func cmdVersion(_ context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("version", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	fmt.Fprintln(stdout, version)
	return nil
}
