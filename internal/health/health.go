// Package health reports whether this process can serve traffic.
//
// F12.3 requires the container healthcheck to be a decrypting read of the
// database, not a TCP probe: a process whose key is wrong or whose file is
// damaged must report unhealthy. internal/store implements Checker; this package
// only holds the seam and the one honest answer for a process with no database
// at all.
package health

import (
	"context"
	"errors"
)

// Checker is the seam the HTTP server and the healthcheck subcommand use.
// internal/store implements it with a decrypting read.
type Checker interface {
	Check(ctx context.Context) error
}

var (
	// ErrNoDatabase is returned when there is no database file to open. It is
	// distinct from a bad key: both must be unhealthy, but only one of them means
	// the operator has pointed the process at the wrong volume.
	ErrNoDatabase = errors.New("no database configured")
)

// NotConfigured reports ErrNoDatabase. It is used by tests and by any caller
// that genuinely has no store to hand, so /healthz and `healthcheck` report
// unhealthy rather than claiming a store-less process is ready.
type NotConfigured struct{}

// Check implements Checker.
func (NotConfigured) Check(context.Context) error { return ErrNoDatabase }
