package invoice

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// fyEndMonth and fyEndDay are 30 June: the last day of the financial year,
// inclusive.
const (
	fyEndMonth = time.June
	fyEndDay   = 30
)

// fyStartYear returns the calendar year in which the financial year containing t
// began, i.e. 2025 for FY2025-26.
//
// The boundary is 1 July 00:00:00 Sydney. t is converted to Sydney first, so an
// instant that is 1 July in Sydney but still 30 June in UTC belongs to the new
// year — the trap a naive t.Month() >= 7 test in UTC falls into.
func fyStartYear(t time.Time) int {
	y, m, _ := t.In(sydney).Date()
	if m >= time.July {
		return y
	}
	return y - 1
}

// FYFor returns the financial-year label containing t: "2026-27" for an instant
// between 1 July 2026 00:00:00 and 30 June 2027 23:59:59.999999999 Sydney.
//
// The label has no FY prefix here; FormatFYLabel adds it. Both exist because the
// selector's value ("2026-27") and what it displays ("FY2026-27") are different
// strings and conflating them is how a query filter silently stops matching.
func FYFor(t time.Time) string {
	start := fyStartYear(t)
	return fmt.Sprintf("%04d-%02d", start, (start+1)%100)
}

// FormatFYLabel returns the display label for a FY value: FormatFYLabel("2026-27")
// is "FY2026-27". It validates the input rather than prefixing anything.
func FormatFYLabel(fy string) (string, error) {
	if _, _, err := FYBounds(fy); err != nil {
		return "", err
	}
	return "FY" + fy, nil
}

// FYBounds returns the inclusive start and end instants of a financial year.
//
//	fy == "2026-27"  →  2026-07-01 00:00:00.000000000 Sydney
//	                 ..  2027-06-30 23:59:59.999999999 Sydney
//
// The end is the last nanosecond of 30 June in Sydney, so a filter written as
// `issued_at >= start AND issued_at <= end` includes an invoice issued at
// 23:59:59 on 30 June and excludes one issued a nanosecond later. Using an
// exclusive 1 July midnight instead is the other defensible choice; this one is
// chosen because every caller's next line is a BETWEEN, and a half-open range
// gets forgotten at exactly one boundary per year.
func FYBounds(fy string) (time.Time, time.Time, error) {
	startYear, err := parseFY(fy)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}

	start := time.Date(startYear, time.July, 1, 0, 0, 0, 0, sydney)
	// The end is the last instant of 30 June in the *following* calendar year,
	// built as the day after, minus one nanosecond: 30 June has no 31st, and
	// time.Date normalises an overflowing day, so this avoids arithmetic on
	// months.
	end := time.Date(startYear+1, fyEndMonth, fyEndDay+1, 0, 0, 0, 0, sydney).Add(-time.Nanosecond)
	return start, end, nil
}

// parseFY validates a "YYYY-YY" label and returns its start year.
//
// Validation is strict on purpose: the label reaches a SQL date range (M11's
// P&L) and a URL query parameter, so "2026-2027", "26-27", "FY2026-27" and
// "2026-28" (a non-consecutive pair) are all errors rather than best-effort
// parses. The two-digit half must be startYear+1 mod 100, which is what makes
// "2099-00" the correct label for the year starting 2099.
func parseFY(fy string) (int, error) {
	if len(fy) != len("2026-27") {
		return 0, fmt.Errorf("invoice: financial year %q is not YYYY-YY", fy)
	}
	if strings.IndexByte(fy, '-') != 4 {
		return 0, fmt.Errorf("invoice: financial year %q is not YYYY-YY", fy)
	}
	startYear, err := parseDigits(fy[:4])
	if err != nil {
		return 0, fmt.Errorf("invoice: financial year %q: %w", fy, err)
	}
	short, err := parseDigits(fy[5:])
	if err != nil {
		return 0, fmt.Errorf("invoice: financial year %q: %w", fy, err)
	}
	if want := (startYear + 1) % 100; short != want {
		return 0, fmt.Errorf("invoice: financial year %q must end in %02d to follow %04d",
			fy, want, startYear)
	}
	return startYear, nil
}

// parseDigits parses a fixed-width run of ASCII digits, rejecting signs,
// spaces and anything else strconv would accept.
func parseDigits(s string) (int, error) {
	if s == "" {
		return 0, errors.New("no digits")
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("unexpected character %q", s[i])
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}

// FYRange returns the n financial-year labels ending with the one containing t,
// newest first, for a selector that must offer history without a database query
// (F8.1). The caller prepends any year it knows about from existing data.
func FYRange(t time.Time, n int) []string {
	if n < 0 {
		n = 0
	}
	years := make([]string, 0, n)
	cur := fyStartYear(t)
	for i := 0; i < n; i++ {
		years = append(years, fmt.Sprintf("%04d-%02d", cur-i, (cur-i+1)%100))
	}
	return years
}
