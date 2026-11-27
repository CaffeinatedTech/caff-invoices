package main

import (
	"bytes"
	"strings"
	"testing"
)

// requiredEnv is the smallest complete environment. Tests use it so a failure
// here is about dispatch, not about configuration.
func requiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CAFF_DATA_DIR", t.TempDir())
	t.Setenv("CAFF_DB_KEY", strings.Repeat("ab", 32))
	t.Setenv("CAFF_BASE_URL", "https://invoices.example.com")
	t.Setenv("CAFF_BUSINESS_NAME", "Acme Welding")
	t.Setenv("CAFF_BUSINESS_ABN", "12 345 678 901")
	t.Setenv("CAFF_BUSINESS_ADDRESS", "1 Example St, Exampletown NSW 2000")
	t.Setenv("CAFF_BUSINESS_EMAIL", "invoices@example.com")
	t.Setenv("CAFF_BUSINESS_PHONE", "0400 000 000")
	t.Setenv("CAFF_BSB", "000-000")
	t.Setenv("CAFF_ACCOUNT_NO", "000000")
	t.Setenv("CAFF_ACCOUNT_NAME", "Acme Welding")
}

func TestRunUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"nonsense"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "nonsense") {
		t.Errorf("stderr = %q, want it to name the bad subcommand", stderr.String())
	}
	if !strings.Contains(stderr.String(), "serve") {
		t.Errorf("stderr = %q, want the usage list", stderr.String())
	}
}

func TestRunNoSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(nil, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "usage:") {
		t.Errorf("stderr = %q, want usage", stderr.String())
	}
}

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"version"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got == "" {
		t.Error("version printed nothing")
	}
}

func TestRunHelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"serve", "-h"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit = %d, want 0 for -h", code)
	}
}

// TestRunBadFlagExitsTwo separates a bad invocation (2) from a runtime failure
// (1), which is what a shell or a supervisor uses to decide whether retrying
// is pointless.
func TestRunBadFlagExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"serve", "-nonsense"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit = %d, want 2 for an unknown flag", code)
	}
	if !strings.Contains(stderr.String(), "nonsense") {
		t.Errorf("stderr = %q, want it to name the bad flag", stderr.String())
	}
}

// TestRunHealthcheckFailsWithoutDatabase is the M0 contract from PLAN.md: no
// database means a non-zero exit, with the reason stated.
func TestRunHealthcheckFailsWithoutDatabase(t *testing.T) {
	requiredEnv(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"healthcheck"}, &stdout, &stderr)

	if code == 0 {
		t.Fatalf("exit = 0, want non-zero: no database exists before M1 (stdout %q)", stdout.String())
	}
	if !strings.Contains(stderr.String(), "no database") {
		t.Errorf("stderr = %q, want it to say there is no database", stderr.String())
	}
}

func TestRunServeFailsWithoutDBKey(t *testing.T) {
	requiredEnv(t)
	t.Setenv("CAFF_DB_KEY", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"serve"}, &stdout, &stderr)

	if code == 0 {
		t.Fatal("exit = 0, want failure without CAFF_DB_KEY")
	}
	if !strings.Contains(stderr.String(), "CAFF_DB_KEY") {
		t.Errorf("stderr = %q, want it to name CAFF_DB_KEY", stderr.String())
	}
}

// TestUnimplementedSubcommandsFailLoudly covers the M0 dispatch targets that
// belong to later milestones. They must exit non-zero and name what is missing:
// a silent success is how an operator serves an unmigrated database.
func TestUnimplementedSubcommandsFailLoudly(t *testing.T) {
	for _, name := range []string{"migrate", "bootstrap-admin", "worker"} {
		t.Run(name, func(t *testing.T) {
			requiredEnv(t)

			var stdout, stderr bytes.Buffer
			code := run([]string{name}, &stdout, &stderr)

			if code == 0 {
				t.Fatalf("exit = 0, want non-zero for %s at M0", name)
			}
			if !strings.Contains(stderr.String(), "not implemented") {
				t.Errorf("stderr = %q, want it to say not implemented", stderr.String())
			}
			if !strings.Contains(stderr.String(), "M") {
				t.Errorf("stderr = %q, want it to name the milestone that implements it", stderr.String())
			}
		})
	}
}
