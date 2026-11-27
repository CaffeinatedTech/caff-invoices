// Package health reports whether this process can serve traffic.
//
// F12.3 requires the container healthcheck to be a decrypting read of the
// database, not a TCP probe: a process whose key is wrong or whose file is
// damaged must report unhealthy. The database arrives in M1, so this package
// currently has one honest implementation that says so.
package health

import (
	"context"
	"errors"
)

// Checker is the seam the HTTP server and the healthcheck subcommand use.
// The store in M1 implements it with a decrypting ping.
type Checker interface {
	Check(ctx context.Context) error
}

var (
	// ErrNoDatabase is returned when no database has been configured at all,
	// which is the state of the world before M1.
	ErrNoDatabase = errors.New("no database configured: the encrypted store arrives in M1")
)

// NotConfigured reports ErrNoDatabase. It is the only checker in M0, so
// /healthz and `healthcheck` both return unhealthy rather than pretending a
// featureless process is ready.
type NotConfigured struct{}

// Check implements Checker.
func (NotConfigured) Check(context.Context) error { return ErrNoDatabase }
