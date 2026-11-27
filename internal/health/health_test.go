package health

import (
	"context"
	"errors"
	"testing"
)

// TestNotConfiguredIsUnhealthy pins the M0 contract: /healthz and the
// healthcheck subcommand must not claim health before the store exists.
func TestNotConfiguredIsUnhealthy(t *testing.T) {
	var c Checker = NotConfigured{}

	err := c.Check(context.Background())
	if err == nil {
		t.Fatal("Check() = nil, want an error before M1")
	}
	if !errors.Is(err, ErrNoDatabase) {
		t.Errorf("Check() error = %v, want ErrNoDatabase", err)
	}
}
