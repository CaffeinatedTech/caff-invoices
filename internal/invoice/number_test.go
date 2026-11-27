package invoice

import (
	"testing"
)

// TestFormatNumber is the ADR-007 table: minimum-width padding that widens,
// the calendar year of issue, and the three documented templates.
func TestFormatNumber(t *testing.T) {
	tests := []struct {
		template string
		year     int
		seq      int64
		want     string
	}{
		{NumberLayout, 2026, 1, "INV-2026-0001"},
		{NumberLayout, 2026, 42, "INV-2026-0042"},
		{NumberLayout, 2026, 9999, "INV-2026-9999"},
		// Padding is a minimum, not a cap: it widens and never truncates.
		{NumberLayout, 2026, 10000, "INV-2026-10000"},
		{NumberLayout, 2026, 123456789, "INV-2026-123456789"},
		// The year segment is decoration: the sequence alone is unique, so a
		// sequence can appear under more than one year.
		{NumberLayout, 2027, 42, "INV-2027-0042"},
		{"{year}-{seq}", 2026, 42, "2026-0042"},
		{"INV-{seq}", 2026, 42, "INV-0042"},
		{"{seq}", 2026, 42, "0042"},
		{"{seq}/{year}", 2026, 42, "0042/2026"},
	}
	for _, tc := range tests {
		got, err := FormatNumber(tc.template, tc.year, tc.seq)
		if err != nil {
			t.Errorf("FormatNumber(%q, %d, %d) error = %v", tc.template, tc.year, tc.seq, err)
			continue
		}
		if got != tc.want {
			t.Errorf("FormatNumber(%q, %d, %d) = %q, want %q", tc.template, tc.year, tc.seq, got, tc.want)
		}
	}
}

// TestFormatNumberRejectsBadInput pins that an invalid template or an impossible
// year/sequence is an error rather than a literal number on a legal document.
func TestFormatNumberRejectsBadInput(t *testing.T) {
	tests := []struct {
		name     string
		template string
		year     int
		seq      int64
	}{
		{"empty template", "", 2026, 1},
		{"no {seq}", "INV-{year}", 2026, 1},
		{"unknown placeholder", "INV-{year}-{seq}-{customer}", 2026, 1},
		{"unbalanced brace", "INV-{year}-{seq}-{", 2026, 1},
		{"year zero", NumberLayout, 0, 1},
		{"year five digits", NumberLayout, 10000, 1},
		{"sequence zero", NumberLayout, 2026, 0},
		{"negative sequence", NumberLayout, 2026, -1},
	}
	for _, tc := range tests {
		if got, err := FormatNumber(tc.template, tc.year, tc.seq); err == nil {
			t.Errorf("%s: FormatNumber = %q, want an error", tc.name, got)
		}
	}
}

// TestSequenceWidensWithoutTruncating is the specific regression this format
// exists to avoid: a truncated sequence would print a number that already
// belongs to another invoice.
func TestSequenceWidensWithoutTruncating(t *testing.T) {
	small, err := FormatNumber(NumberLayout, 2026, 9999)
	if err != nil {
		t.Fatal(err)
	}
	wide, err := FormatNumber(NumberLayout, 2026, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if small == wide {
		t.Fatalf("sequence 9999 and 10000 both render %q", small)
	}
	if got, want := len(wide), len("INV-2026-")+5; got != want {
		t.Errorf("width of %q = %d, want %d (one digit wider)", wide, got, want)
	}
}
