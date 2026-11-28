package web

// The startup sweep must actually remove a kept statement file (F7.9, F12.8,
// ADR-011; S11 calls this the mitigation for statements being plaintext).
//
// This file exists because the sweep that shipped could not remove anything. It was
// keyed on `bank_statements.source_file_name` — the *uploaded* filename — while a kept
// file is named by a generated opaque key in `<data>/statements/`, deliberately, so an
// attacker-controlled name never forms a path. The mismatch meant `os.Remove` was always
// an ErrNotExist, which was swallowed, so a refused import's personal financial document
// sat on the volume indefinitely. See docs/reviews/M9-statements.md F3.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeKeptStatement creates a quarantine file the way writeQuarantine does.
func writeKeptStatement(t *testing.T, dir, key string, modTime time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	path := filepath.Join(dir, key+".bin")
	if err := os.WriteFile(path, []byte("%PDF-1.4 synthetic"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, key+".json"), []byte(`{"key":"`+key+`"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	when := modTime
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("Chtimes() error = %v", err)
	}
	if err := os.Chtimes(filepath.Join(dir, key+".json"), when, when); err != nil {
		t.Fatalf("Chtimes() error = %v", err)
	}
	return path
}

// TestTheStartupSweepRemovesAStaleKeptStatement is the regression test for F3: an old
// kept file is gone after the sweep, and its sidecar with it.
func TestTheStartupSweepRemovesAStaleKeptStatement(t *testing.T) {
	dir := t.TempDir()
	key := "0123456789abcdef0123456789abcdef"
	path := writeKeptStatement(t, dir, key, time.Now().Add(-30*24*time.Hour))

	removed, err := SweepQuarantine(dir, 7*24*time.Hour, time.Now())
	if err != nil {
		t.Fatalf("SweepQuarantine() error = %v", err)
	}
	// removed lists the directory entries that triggered a discard, one per kept file.
	if len(removed) == 0 {
		t.Error("SweepQuarantine() removed nothing, want the kept file")
	}
	for _, p := range []string{path, filepath.Join(dir, key+".json")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists after the sweep", p)
		}
	}
}

// TestTheSweepHonoursTheGracePeriod keeps the retry window ADR-011 promises: a file a
// refused import left minutes ago is still there to be inspected and retried.
func TestTheSweepHonoursTheGracePeriod(t *testing.T) {
	dir := t.TempDir()
	key := "fedcba9876543210fedcba9876543210"
	path := writeKeptStatement(t, dir, key, time.Now().Add(-time.Hour))

	removed, err := SweepQuarantine(dir, 7*24*time.Hour, time.Now())
	if err != nil {
		t.Fatalf("SweepQuarantine() error = %v", err)
	}
	if len(removed) != 0 {
		t.Errorf("SweepQuarantine() removed %v, want nothing inside the grace period", removed)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("a fresh kept file was removed: %v", err)
	}
}

// TestTheSweepWillNotRemoveANonKeyPath checks the sweep cannot be used as a general
// file deleter: a name that is not a quarantine key is left alone, even if it is old.
func TestTheSweepWillNotRemoveANonKeyPath(t *testing.T) {
	dir := t.TempDir()
	stranger := filepath.Join(dir, "not-a-key.bin")
	if err := os.WriteFile(stranger, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(stranger, old, old); err != nil {
		t.Fatal(err)
	}

	if _, err := SweepQuarantine(dir, time.Nanosecond, time.Now()); err != nil {
		t.Fatalf("SweepQuarantine() error = %v", err)
	}
	if _, err := os.Stat(stranger); err != nil {
		t.Errorf("the sweep removed a path that is not a quarantine key: %v", err)
	}
}

// TestTheSweepToleratesAMissingDirectory is the first-run case: no refused import has
// ever happened, so there is no directory, and startup must not warn about it.
func TestTheSweepToleratesAMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "never-created")
	removed, err := SweepQuarantine(dir, 7*24*time.Hour, time.Now())
	if err != nil {
		t.Fatalf("SweepQuarantine() error = %v, want nil for a missing directory", err)
	}
	if len(removed) != 0 {
		t.Errorf("SweepQuarantine() removed %v from a directory that does not exist", removed)
	}
}
