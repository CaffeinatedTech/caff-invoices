package invoice

import (
	"testing"
	"time"
)

// TestSydneyZoneIsTheRealOne: every boundary in this package depends on
// Australia/Sydney specifically, and a container without /usr/share/zoneinfo
// would silently fall back to a fixed +10:00 that is wrong from October to
// April. This test proves the zone loaded from the database, and pins both sides
// of daylight saving.
func TestSydneyZoneIsTheRealOne(t *testing.T) {
	if got, want := sydney.String(), "Australia/Sydney"; got != want {
		t.Fatalf("sydney zone = %q, want %q (a fixed-offset fallback was used)", got, want)
	}
	for _, tc := range []struct {
		when time.Time
		want int
		name string
	}{
		{time.Date(2026, 1, 15, 12, 0, 0, 0, sydney), 11 * 60 * 60, "January is AEDT (UTC+11)"},
		{time.Date(2026, 7, 15, 12, 0, 0, 0, sydney), 10 * 60 * 60, "July is AEST (UTC+10)"},
	} {
		_, offset := tc.when.Zone()
		if offset != tc.want {
			t.Errorf("%s: offset = %d, want %d", tc.name, offset, tc.want)
		}
	}
}

// TestFYBoundaryAtSydneyMidnight is the milestone's FY acceptance test: 30 June
// 23:59:59 Sydney is in the old year and 1 July 00:00:00 Sydney is in the new
// one, one second apart.
func TestFYBoundaryAtSydneyMidnight(t *testing.T) {
	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{"30 Jun 2026 23:59:59 Sydney", time.Date(2026, 6, 30, 23, 59, 59, 0, sydney), "2025-26"},
		{"1 Jul 2026 00:00:00 Sydney", time.Date(2026, 7, 1, 0, 0, 0, 0, sydney), "2026-27"},
		{"1 Jul 2026 00:00:00 Sydney minus one nanosecond", time.Date(2026, 7, 1, 0, 0, 0, 0, sydney).Add(-time.Nanosecond), "2025-26"},
		{"1 Jan 2027 (inside FY2026-27)", time.Date(2027, 1, 1, 0, 0, 0, 0, sydney), "2026-27"},
		{"30 Jun 2027 23:59:59 Sydney (last instant of FY2026-27)", time.Date(2027, 6, 30, 23, 59, 59, 999999999, sydney), "2026-27"},
		{"1 Jul 2024", time.Date(2024, 7, 1, 0, 0, 0, 0, sydney), "2024-25"},
		{"29 Feb 2028 (leap day inside FY2027-28)", time.Date(2028, 2, 29, 12, 0, 0, 0, sydney), "2027-28"},
		{"29 Feb 2024 (leap day inside FY2023-24)", time.Date(2024, 2, 29, 12, 0, 0, 0, sydney), "2023-24"},
	}
	for _, tc := range tests {
		if got := FYFor(tc.at); got != tc.want {
			t.Errorf("%s: FYFor = %q, want %q", tc.name, got, tc.want)
		}
		t.Logf("%-58s %s → %s", tc.at.In(sydney).Format("2006-01-02 15:04:05.999999999 MST"), tc.name, tc.want)
	}
}

// TestFYForUsesSydneyNotTheCallersZone is the UTC-vs-Sydney trap the milestone
// names: an instant that is 1 July in Sydney but still 30 June in UTC belongs to
// the new financial year.
func TestFYForUsesSydneyNotTheCallersZone(t *testing.T) {
	// 30 Jun 2026 14:30 UTC == 1 Jul 2026 00:30 Sydney (AEST, +10:00).
	justAfterMidnightSydney := time.Date(2026, 6, 30, 14, 30, 0, 0, time.UTC)
	if got, want := justAfterMidnightSydney.UTC().Month(), time.June; got != want {
		t.Fatalf("the fixture is not 30 June in UTC, it is %v", got)
	}
	if got := FYFor(justAfterMidnightSydney); got != "2026-27" {
		t.Errorf("FYFor(2026-06-30 14:30 UTC) = %q, want 2026-27 (it is 1 July in Sydney)", got)
	}

	// 30 Jun 2026 13:59 UTC == 30 Jun 2026 23:59 Sydney: still the old year.
	lastMinuteSydney := time.Date(2026, 6, 30, 13, 59, 0, 0, time.UTC)
	if got := FYFor(lastMinuteSydney); got != "2025-26" {
		t.Errorf("FYFor(2026-06-30 13:59 UTC) = %q, want 2025-26", got)
	}

	t.Logf("%s UTC = %s Sydney = FY%s", justAfterMidnightSydney.Format("2006-01-02 15:04 MST"),
		justAfterMidnightSydney.In(sydney).Format("2006-01-02 15:04 MST"), FYFor(justAfterMidnightSydney))
	t.Logf("%s UTC = %s Sydney = FY%s", lastMinuteSydney.Format("2006-01-02 15:04 MST"),
		lastMinuteSydney.In(sydney).Format("2006-01-02 15:04 MST"), FYFor(lastMinuteSydney))
}

// TestFYBounds pins the inclusive range: the start is 1 July 00:00:00 Sydney and
// the end is the last nanosecond of 30 June, so a BETWEEN filter is exact for an
// invoice issued at either boundary.
func TestFYBounds(t *testing.T) {
	start, end, err := FYBounds("2026-27")
	if err != nil {
		t.Fatalf("FYBounds error = %v", err)
	}
	wantStart := time.Date(2026, 7, 1, 0, 0, 0, 0, sydney)
	wantEnd := time.Date(2027, 6, 30, 23, 59, 59, 999999999, sydney)
	if !start.Equal(wantStart) {
		t.Errorf("start = %v, want %v", start, wantStart)
	}
	if !end.Equal(wantEnd) {
		t.Errorf("end = %v, want %v", end, wantEnd)
	}
	// The end is the instant before the next year starts: one nanosecond later
	// is the first instant of FY2027-28.
	if got := FYFor(end); got != "2026-27" {
		t.Errorf("FYFor(end) = %q, want 2026-27", got)
	}
	if got := FYFor(end.Add(time.Nanosecond)); got != "2027-28" {
		t.Errorf("FYFor(end + 1ns) = %q, want 2027-28", got)
	}
	if got := FYFor(start.Add(-time.Nanosecond)); got != "2025-26" {
		t.Errorf("FYFor(start - 1ns) = %q, want 2025-26", got)
	}
	if start.After(end) {
		t.Error("start is after end")
	}
}

// TestFYBoundsRoundTrip is the property that FYFor and FYBounds agree: any
// instant in the range reports that range's label, and an instant outside it
// does not.
func TestFYBoundsRoundTrip(t *testing.T) {
	for _, fy := range []string{"2023-24", "2024-25", "2025-26", "2026-27", "2027-28", "2099-00"} {
		start, end, err := FYBounds(fy)
		if err != nil {
			t.Fatalf("FYBounds(%q) error = %v", fy, err)
		}
		if got := FYFor(start); got != fy {
			t.Errorf("FYFor(start of %s) = %q", fy, got)
		}
		if got := FYFor(end); got != fy {
			t.Errorf("FYFor(end of %s) = %q", fy, got)
		}

		// Sample every day of the year: a mid-year instant and both boundaries.
		for d := start; !d.After(end); d = d.Add(24 * time.Hour) {
			if got := FYFor(d); got != fy {
				t.Fatalf("FYFor(%v) = %q, want %q inside %s", d, got, fy, fy)
			}
		}
		if got := FYFor(end.Add(time.Second)); got == fy {
			t.Errorf("FYFor(end + 1s) = %q, still %s", got, fy)
		}
		if got := FYFor(start.Add(-time.Second)); got == fy {
			t.Errorf("FYFor(start - 1s) = %q, still %s", got, fy)
		}
	}
}

// TestFYBoundsLeapDayInsideTheYear: a leap day must not shift either boundary,
// and the 29 February inside the year belongs to that year.
func TestFYBoundsLeapDay(t *testing.T) {
	start, end, err := FYBounds("2027-28")
	if err != nil {
		t.Fatal(err)
	}
	leap := time.Date(2028, 2, 29, 12, 0, 0, 0, sydney)
	if leap.Before(start) || leap.After(end) {
		t.Fatalf("29 Feb 2028 is outside FY2027-28 (%v .. %v)", start, end)
	}
	if got := FYFor(leap); got != "2027-28" {
		t.Errorf("FYFor(29 Feb 2028) = %q", got)
	}
	// The following 1 July is a leap-year July: the boundary is unchanged.
	if got, want := FYFor(end.Add(time.Nanosecond)), "2028-29"; got != want {
		t.Errorf("FYFor(1 Jul 2028) = %q, want %q", got, want)
	}
}

// TestFYLabelFormat pins the exact label format required by the UI rules:
// FY2026-27, never 2026-27, never FY2026-2027.
func TestFYLabelFormat(t *testing.T) {
	tests := []struct {
		fy    string
		want  string
		error bool
	}{
		{"2026-27", "FY2026-27", false},
		{"2025-26", "FY2025-26", false},
		{"2023-24", "FY2023-24", false},
		{"2099-00", "FY2099-00", false},
		{"2026-2027", "", true},
		{"26-27", "", true},
		{"FY2026-27", "", true},
		{"2026-28", "", true},
		{"2026-27-01", "", true},
		{"2026_27", "", true},
		{"", "", true},
		{"abcd-ef", "", true},
		{"2026-2a", "", true},
		{" 2026-27", "", true},
	}
	for _, tc := range tests {
		got, err := FormatFYLabel(tc.fy)
		if tc.error {
			if err == nil {
				t.Errorf("FormatFYLabel(%q) = %q, want an error", tc.fy, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("FormatFYLabel(%q) error = %v", tc.fy, err)
			continue
		}
		if got != tc.want {
			t.Errorf("FormatFYLabel(%q) = %q, want %q", tc.fy, got, tc.want)
		}
	}
}

// TestFYBoundsRejectsBadLabels: the label reaches a SQL date range and a query
// parameter, so it is validated rather than best-effort parsed.
func TestFYBoundsRejectsBadLabels(t *testing.T) {
	for _, fy := range []string{"", "2026", "2026-2027", "26-27", "FY2026-27", "2026-28", "2026-27x", "x026-27"} {
		if _, _, err := FYBounds(fy); err == nil {
			t.Errorf("FYBounds(%q) = nil error, want an error", fy)
		}
	}
}

// TestFYRange pins the selector's options: newest first, consecutive, and
// wrapping the century correctly.
func TestFYRange(t *testing.T) {
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, sydney)
	got := FYRange(now, 3)
	want := []string{"2026-27", "2025-26", "2024-25"}
	if len(got) != len(want) {
		t.Fatalf("FYRange = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("FYRange = %v, want %v", got, want)
		}
	}
	if got := FYRange(time.Date(2100, 9, 1, 0, 0, 0, 0, sydney), 1); got[0] != "2100-01" {
		t.Errorf("FYRange(2100) = %v, want 2100-01", got)
	}
	if got := FYRange(time.Date(2101, 8, 1, 0, 0, 0, 0, sydney), 2); got[1] != "2100-01" {
		t.Errorf("FYRange(2101) = %v, want a 2100-01 entry", got)
	}
	if got := FYRange(now, 0); len(got) != 0 {
		t.Errorf("FYRange(now, 0) = %v, want empty", got)
	}
}
