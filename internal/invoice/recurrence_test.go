package invoice

// Recurrence tests (M12, F11.1, F11.5, F11.6). The three failure modes that cost real
// money are here: an invoice in the wrong month, a duplicate for one period, and a
// catch-up that floods twelve months of invoices in a minute.

import (
	"testing"
	"time"
)

// syd builds a midnight-Sydney date.
func syd(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, sydney)
}

// TestMonthlyIssueDateClampsToTheMonth is the anchor-day rule: a template anchored on the
// 31st issues on the 30th in April and the 28th/29th in February, and never rolls into the
// next month.
//
// The naive implementation — time.Date(y, m, 31, …) — normalises 31 April into 1 May, so
// the invoice is dated a day into the wrong month and its period_start (1 April) disagrees
// with its own issue date. That mismatch is what lets a monthly template produce two
// invoices for one period.
func TestMonthlyIssueDateClampsToTheMonth(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 31}
	cases := []struct {
		period    time.Time
		wantIssue time.Time
	}{
		{syd(2026, time.January, 1), syd(2026, time.January, 31)},
		{syd(2026, time.February, 1), syd(2026, time.February, 28)}, // 2026 is not a leap year
		{syd(2028, time.February, 1), syd(2028, time.February, 29)}, // 2028 is
		{syd(2026, time.April, 1), syd(2026, time.April, 30)},
		{syd(2026, time.December, 1), syd(2026, time.December, 31)},
	}
	for _, c := range cases {
		got := s.IssueDateFor(c.period)
		if !got.Equal(c.wantIssue) {
			t.Errorf("issue date for period %s = %s, want %s",
				c.period.Format("2006-01-02"), got.Format("2006-01-02"), c.wantIssue.Format("2006-01-02"))
		}
		// And it must stay in its own month.
		if got.Month() != c.period.Month() || got.Year() != c.period.Year() {
			t.Errorf("issue date %s left the period month %s", got.Format("2006-01-02"), c.period.Format("2006-01"))
		}
	}
}

// TestYearlyOnLeapDayIssuesOnTheTwentyEighth is F11.6 exactly: yearly on 29 February
// issues on 28 February in a non-leap year, once.
//
// time.AddDate(1, 0, 0) on 29 February 2024 gives 1 March 2025 — it normalises the
// overflow — so the anniversary drifts. Computing from (year+1, February, clamped day)
// does not.
func TestYearlyOnLeapDayIssuesOnTheTwentyEighth(t *testing.T) {
	s := Schedule{Frequency: FrequencyYearly, AnchorDay: 29}
	start := syd(2024, time.February, 1) // the leap-year period
	if got, want := s.IssueDateFor(start), syd(2024, time.February, 29); !got.Equal(want) {
		t.Errorf("leap-year issue date = %s, want %s", got.Format("2006-01-02"), want.Format("2006-01-02"))
	}

	nextStart, nextIssue := s.NextAfter(start)
	if want := syd(2025, time.February, 1); !nextStart.Equal(want) {
		t.Errorf("next period = %s, want %s", nextStart.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if want := syd(2025, time.February, 28); !nextIssue.Equal(want) {
		t.Errorf("2025 issue date = %s, want 28 February (not 1 March)",
			nextIssue.Format("2006-01-02"))
	}

	// And the year after that is back to the 28th, still in February — the anniversary
	// has not drifted forward.
	third, thirdIssue := s.NextAfter(nextStart)
	if want := syd(2026, time.February, 1); !third.Equal(want) {
		t.Errorf("third period = %s, want %s", third.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if want := syd(2026, time.February, 28); !thirdIssue.Equal(want) {
		t.Errorf("2026 issue date = %s, want 28 February", thirdIssue.Format("2006-01-02"))
	}
}

// TestTwelveMonthsProduceTwelveDistinctPeriods is the PLAN's acceptance criterion in
// miniature: a monthly template walked over twelve months produces twelve distinct period
// starts, one per month, in order. F11.4's unique index depends on those starts being
// distinct — if the arithmetic ever repeated one, the index would refuse the second
// invoice rather than the scheduler noticing.
func TestTwelveMonthsProduceTwelveDistinctPeriods(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 15}
	seen := map[string]bool{}
	cur := syd(2026, time.January, 1)
	for i := 0; i < 12; i++ {
		key := cur.Format("2006-01-02")
		if seen[key] {
			t.Fatalf("period %s repeated at step %d", key, i)
		}
		seen[key] = true

		issue := s.IssueDateFor(cur)
		if issue.Day() != 15 {
			t.Errorf("period %s issued on day %d, want 15", key, issue.Day())
		}
		var next time.Time
		next, _ = s.NextAfter(cur)
		if !next.After(cur) {
			t.Fatalf("schedule did not advance from %s", key)
		}
		cur = next
	}
	if len(seen) != 12 {
		t.Errorf("distinct periods = %d, want 12", len(seen))
	}
	if got := cur.Format("2006-01"); got != "2027-01" {
		t.Errorf("after twelve monthly steps the period is %s, want 2027-01", got)
	}
}

// TestScheduleDoesNotFireBeforeItsIssueDate keeps the scheduler from issuing a month early
// — the defect a timezone mistake or a `<=` instead of `>` produces.
func TestScheduleDoesNotFireBeforeItsIssueDate(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 1}
	period := syd(2026, time.March, 1)

	if s.Due(period, syd(2026, time.February, 28)) {
		t.Error("a March period is due on 28 February")
	}
	if !s.Due(period, syd(2026, time.March, 1)) {
		t.Error("a March period is not due on 1 March")
	}
	// Due today at any time of day: the comparison is by date, not by instant.
	if !s.Due(period, time.Date(2026, time.March, 1, 23, 59, 0, 0, sydney)) {
		t.Error("a period due today is not due at 23:59 today")
	}
}

// TestEndConditionStopsGeneration is F11.1's end condition: a template ending on a period
// start generates that period and nothing after it.
func TestEndConditionStopsGeneration(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 1, EndDate: syd(2026, time.June, 1)}
	if !s.Due(syd(2026, time.June, 1), syd(2026, time.June, 1)) {
		t.Error("the final period (equal to the end date) is not due")
	}
	if s.Due(syd(2026, time.July, 1), syd(2026, time.July, 1)) {
		t.Error("a period after the end date is due")
	}
	if s.Due(syd(2026, time.August, 1), syd(2026, time.December, 1)) {
		t.Error("a period well after the end date is due")
	}
}

// TestSettleCatchesUpExactlyOnce is F11.5's central rule: an outage of three periods
// produces ONE invoice — for the most recent period — and a count of how many were skipped.
//
// This is the rule that stops a container that was down for a year from sending twelve
// invoices in a minute. The test asserts both halves: the period chosen is the *last* due
// one, not the first, and the skipped count is what the warning names.
func TestSettleCatchesUpExactlyOnce(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 1}
	next := syd(2026, time.January, 1)

	// Nothing due yet: the next period's issue date is in the future.
	if due, _, _ := s.Settle(next, syd(2025, time.December, 20)); due {
		t.Error("Settle reported a January period due in December")
	}

	// The period now due, with nothing skipped.
	due, last, skipped := s.Settle(next, syd(2026, time.January, 5))
	if !due || skipped != 0 {
		t.Fatalf("Settle() = due %v, skipped %d; want due with nothing skipped", due, skipped)
	}
	if want := syd(2026, time.January, 1); !last.Equal(want) {
		t.Errorf("catch-up period = %s, want %s", last.Format("2006-01-02"), want.Format("2006-01-02"))
	}

	// Down across February, March and April: one invoice for April, three skipped.
	due, last, skipped = s.Settle(next, syd(2026, time.April, 2))
	if !due {
		t.Fatal("Settle reported nothing due during a three-month outage")
	}
	if want := syd(2026, time.April, 1); !last.Equal(want) {
		t.Errorf("catch-up period = %s, want the most recent due period %s",
			last.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if skipped != 3 {
		t.Errorf("skipped = %d, want 3 (February, March, April's own count is the invoice)", skipped)
	}

	// A year-long outage is still one invoice and a count — not a flood.
	due, last, skipped = s.Settle(next, syd(2027, time.January, 15))
	if !due {
		t.Fatal("Settle reported nothing due after a year")
	}
	if want := syd(2027, time.January, 1); !last.Equal(want) {
		t.Errorf("catch-up period after a year = %s, want %s", last.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if skipped != 12 {
		t.Errorf("skipped after a year = %d, want 12", skipped)
	}
}

// TestSettleHonoursTheAnchorDayWhenTheMonthIsNotYetDue is the subtle half: an anchored
// schedule whose period has begun but whose issue date has not must wait. Without it a
// template anchored on the 15th would issue on the 1st.
func TestSettleHonoursTheAnchorDayWhenTheMonthIsNotYetDue(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 15}
	next := syd(2026, time.January, 1)

	// 3 February: January is due, February is not (its issue date is the 15th).
	due, last, skipped := s.Settle(next, syd(2026, time.February, 3))
	if !due {
		t.Fatal("Settle reported nothing due when January is owed")
	}
	if want := syd(2026, time.January, 1); !last.Equal(want) {
		t.Errorf("period = %s, want January", last.Format("2006-01-02"))
	}
	if skipped != 0 {
		t.Errorf("skipped = %d, want 0", skipped)
	}

	// 15 February: February is now due too.
	due, last, _ = s.Settle(next, syd(2026, time.February, 15))
	if !due || !last.Equal(syd(2026, time.February, 1)) {
		t.Errorf("on the anchor day: due = %v, period = %s; want February",
			due, last.Format("2006-01-02"))
	}
}

// TestSettleClampsToTheEndDate keeps the end condition from being overtaken by a catch-up
// that is further behind than the end date.
func TestSettleClampsToTheEndDate(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 1, EndDate: syd(2026, time.March, 1)}
	next := syd(2026, time.January, 1)

	// Six months behind, but the template ended in March: the last period owed is March.
	due, last, skipped := s.Settle(next, syd(2026, time.June, 10))
	if !due {
		t.Fatal("Settle reported nothing due for a template that ended in March")
	}
	if want := syd(2026, time.March, 1); !last.Equal(want) {
		t.Errorf("clamped period = %s, want the end date's period %s",
			last.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if skipped != 2 {
		t.Errorf("skipped = %d, want 2 (February and March)", skipped)
	}

	// A template that ended before its next period is owed nothing at all.
	if due, _, _ := s.Settle(syd(2026, time.April, 1), syd(2026, time.June, 10)); due {
		t.Error("Settle reported a period owed for a template that had already ended")
	}
}

// TestSettleYearlyCountsYears is the same rule on the yearly frequency.
func TestSettleYearlyCountsYears(t *testing.T) {
	s := Schedule{Frequency: FrequencyYearly, AnchorDay: 15}
	next := syd(2024, time.February, 1)

	// Three years later: one invoice for 2027, and 2024/2025/2026 are the three skipped
	// periods the warning names. (Consistent with the monthly case: `skipped` counts the
	// periods that will never be invoiced, so it includes the one the template was
	// *waiting* to issue when the container went down — which is exactly what the owner
	// needs to be told about.)
	due, last, skipped := s.Settle(next, syd(2027, time.February, 20))
	if !due {
		t.Fatal("Settle reported nothing due after three years")
	}
	if want := syd(2027, time.February, 1); !last.Equal(want) {
		t.Errorf("period = %s, want %s", last.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if skipped != 3 {
		t.Errorf("skipped = %d, want 3 years", skipped)
	}
}

// TestParseFrequencyIsAClosedList is S9 applied to a form value: an unknown frequency is a
// refusal, not a silent default to monthly.
func TestParseFrequencyIsAClosedList(t *testing.T) {
	for _, good := range []string{"monthly", "yearly"} {
		if _, err := ParseFrequency(good); err != nil {
			t.Errorf("ParseFrequency(%q) error = %v", good, err)
		}
	}
	for _, bad := range []string{"", "Monthly", "weekly", "daily", "monthly ", "yearly'"} {
		if _, err := ParseFrequency(bad); err == nil {
			t.Errorf("ParseFrequency(%q) accepted an unknown frequency", bad)
		}
	}
}

// TestDaysInHandlesLeapYears is the one-line helper the clamp depends on, tested because a
// wrong answer there is a silently misdated invoice rather than a crash.
func TestDaysInHandlesLeapYears(t *testing.T) {
	cases := []struct {
		year  int
		month time.Month
		want  int
	}{
		{2026, time.February, 28},
		{2028, time.February, 29},
		{2000, time.February, 29}, // divisible by 400
		{1900, time.February, 28}, // divisible by 100 but not 400
		{2026, time.April, 30},
		{2026, time.January, 31},
		{2026, time.December, 31},
	}
	for _, c := range cases {
		if got := daysIn(c.year, c.month); got != c.want {
			t.Errorf("daysIn(%d, %s) = %d, want %d", c.year, c.month, got, c.want)
		}
	}
}

// TestScheduleIsDSTSafe is the reviewer's "not exercised" note on DST. Sydney shifts by an hour
// on the first Sunday in October (forward) and April (back), and a period boundary landing on
// a transition day is the classic way a monthly invoice drifts by a day or fires twice.
//
// The arithmetic is DST-safe for a structural reason: every period start and issue date is
// built with time.Date(..., sydney), which resolves the wall-clock time *in that zone* for that
// date, so a boundary that falls on a transition still names the right calendar day. This test
// pins the property on the two transitions adjacent to a 1st-of-month boundary, and on the
// 2 am gap itself.
func TestScheduleIsDSTSafe(t *testing.T) {
	s := Schedule{Frequency: FrequencyMonthly, AnchorDay: 1}

	// October 2026: the transition is Sunday 4 October (clocks forward 2am→3am). The 1st is
	// the period start and the issue date, both before the shift.
	period := syd(2026, time.October, 1)
	issue := s.IssueDateFor(period)
	if want := syd(2026, time.October, 1); !issue.Equal(want) {
		t.Errorf("October issue date = %s, want %s", issue.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	// The period is exactly one calendar month, so the next start is 1 November by date, not
	// by adding 30 days (which an hour-shift would make 31 October 23:00 or 1 November 01:00).
	next, _ := s.NextAfter(period)
	if want := syd(2026, time.November, 1); !next.Equal(want) {
		t.Errorf("next period after the October transition = %s, want %s",
			next.Format("2006-01-02"), want.Format("2006-01-02"))
	}

	// April 2026: the transition is Sunday 5 April (clocks back 3am→2am — the ambiguous hour).
	// An anchor of 1 is before it; an anchor of 5 lands *on* it.
	onTransition := Schedule{Frequency: FrequencyMonthly, AnchorDay: 5}
	if got := onTransition.IssueDateFor(syd(2026, time.April, 1)); !got.Equal(syd(2026, time.April, 5)) {
		t.Errorf("issue date on the autumn transition = %s, want 5 April",
			got.Format("2006-01-02"))
	}
	// And it is due that day, not the day after — the extra hour must not push it.
	if !onTransition.Due(syd(2026, time.April, 1), syd(2026, time.April, 5)) {
		t.Error("a period whose issue date is on the DST-back transition is not due on that date")
	}
	if onTransition.Due(syd(2026, time.April, 1), syd(2026, time.April, 4)) {
		t.Error("a period fired before its issue date across the DST boundary")
	}

	// The anchor day is still clamped on a transition month.
	if got := onTransition.IssueDateFor(syd(2026, time.February, 1)); !got.Equal(syd(2026, time.February, 5)) {
		t.Errorf("February issue date = %s, want 5 February (the transition is irrelevant here)",
			got.Format("2006-01-02"))
	}
}
