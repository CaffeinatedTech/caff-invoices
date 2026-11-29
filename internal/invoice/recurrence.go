package invoice

// Recurring-invoice schedules (M12, F11): which periods a template owes, and which
// period a given invoice covers.
//
// This file is pure arithmetic on dates, so it is proven without a database, a clock or
// a worker. The three rules that are easy to get wrong and expensive to get wrong:
//
//  1. **A period is a calendar month or a calendar year, in Sydney** (F11.1). Adding a
//     month to 31 January is 28/29 February, not 3 March, and adding a year to 29
//     February is 28 February (F11.6). `time.AddDate` does the first correctly and the
//     second wrongly, so neither is used naively here.
//  2. **Catch-up is one period plus a warning, never a flood** (F11.5). The scheduler
//     asks for the periods it owes; the caller decides to generate one and report the
//     rest. Computing "how many were missed" here and generating them all elsewhere is
//     how a container that was down for a year sends twelve invoices in a minute.
//  3. **The anchor day is a preference, not a promise** (F11.1). A template anchored on
//     the 31st issues on the 30th in a 30-day month and on the 28th/29th in February.
//     The period start is the first of the month, which is what makes F11.4's unique key
//     one row per period regardless of the day it fired on.

import (
	"fmt"
	"time"
)

// Frequency is how often a template recurs (F11.1). The schema has the same closed
// list in a CHECK.
type Frequency string

const (
	FrequencyMonthly Frequency = "monthly"
	FrequencyYearly  Frequency = "yearly"
)

// ParseFrequency validates a form value against the closed list.
func ParseFrequency(s string) (Frequency, error) {
	switch Frequency(s) {
	case FrequencyMonthly, FrequencyYearly:
		return Frequency(s), nil
	}
	return "", fmt.Errorf("invoice: %q is not a recurrence frequency", s)
}

// Schedule is the recurrence half of a template, as the period arithmetic needs it.
type Schedule struct {
	Frequency Frequency
	// AnchorDay is the day of the month the owner chose (1-31). Zero means "the day the
	// template was created", which the store resolves before building a Schedule.
	AnchorDay int
	// EndDate is the last period start that may be generated; the zero time means the
	// template never ends.
	EndDate time.Time
}

// PeriodStart is the first day of the period containing t. Monthly: the first of t's
// month. Yearly: the first of the month of the template's anniversary — which is why
// yearly periods are anchored on a month as well as a day.
//
// Monthly templates need no extra field; the year is taken from t.
func (s Schedule) periodStartFor(t time.Time) time.Time {
	local := t.In(sydney)
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, sydney)
}

// NextAfter returns the issue date of the period following the one starting on
// periodStart, and the start of that next period.
//
// The issue date honours the anchor day as far as the month allows: anchored on the 31st,
// February's issue date is the 28th or 29th. It never rolls into the next month, because
// an invoice that moves its own anniversary forward a day each month drifts the whole
// schedule.
func (s Schedule) NextAfter(periodStart time.Time) (nextPeriodStart, issueDate time.Time) {
	local := periodStart.In(sydney)
	switch s.Frequency {
	case FrequencyYearly:
		y, m, _ := local.Date()
		nextPeriodStart = time.Date(y+1, m, 1, 0, 0, 0, 0, sydney)
	default: // monthly
		y, m, _ := local.Date()
		// time.Date normalises month 13 into the next year, so December rolls correctly.
		nextPeriodStart = time.Date(y, m+1, 1, 0, 0, 0, 0, sydney)
	}
	return nextPeriodStart, s.IssueDateFor(nextPeriodStart)
}

// issueDateIn returns the issue date for the period beginning on periodStart: the anchor
// day, clamped to the month's length.
//
// The clamp is the whole point. time.Date normalises an overflowing day (31 February
// becomes 2 or 3 March), which would silently move an invoice into the wrong month and,
// for a monthly template, produce two invoices for one period with different
// period_starts — the exact duplicate F11.4 exists to prevent.
func (s Schedule) IssueDateFor(periodStart time.Time) time.Time {
	local := periodStart.In(sydney)
	day := s.AnchorDay
	if day <= 0 {
		day = 1
	}
	if day > daysIn(local.Year(), local.Month()) {
		day = daysIn(local.Year(), local.Month())
	}
	return time.Date(local.Year(), local.Month(), day, 0, 0, 0, 0, sydney)
}

// Due reports whether a period starting on periodStart is owed as of now, and whether the
// template's end date excludes it.
//
// A period is owed once its issue date has arrived. `now` is a parameter, not the wall
// clock, so a test can run twelve months in a millisecond (F11.5's fake clock).
func (s Schedule) Due(periodStart, now time.Time) bool {
	if s.Ended(periodStart) {
		return false
	}
	// Compared as calendar dates: an invoice due today is owed today, at any time of day.
	return !s.IssueDateFor(periodStart).After(startOfDayIn(now))
}

// Ended reports whether the template's end condition excludes the period starting on
// periodStart (F11.1). The end date is the last period start that may be generated, so a
// template ending on 2026-12-01 generates December and nothing after it.
func (s Schedule) Ended(periodStart time.Time) bool {
	if s.EndDate.IsZero() {
		return false
	}
	return periodStart.In(sydney).After(startOfDayIn(s.EndDate))
}

// Settle answers F11.5's question: given a template whose next period is nextPeriodStart,
// which single period should be generated now, and how many earlier ones were skipped?
//
//   - due is false when nothing has come due yet (or the template has ended).
//   - last is the *most recent* due period. The caller generates exactly this one, which is
//     what "catches up exactly once" means: an invoice for the current month, not twelve
//     invoices for the year the container was down.
//   - skipped is how many due periods came before it, which is what the warning names.
//
// The answer is computed arithmetically rather than by walking. A walk is the obvious
// implementation and it has two defects this shape avoids: it is unbounded (a template
// whose next date is stuck in 2019 loops hundreds of thousands of times inside one
// scheduler tick), and its result depends on how far behind the database is, so the
// warning's count and the invoice generated could disagree. The arithmetic makes both a
// subtraction on month or year indices.
func (s Schedule) Settle(nextPeriodStart, now time.Time) (due bool, last time.Time, skipped int) {
	first := startOfPeriod(nextPeriodStart.In(sydney))
	if s.Ended(first) {
		return false, time.Time{}, 0
	}

	steps := s.stepsFrom(first, startOfDayIn(now))
	if steps < 0 {
		return false, time.Time{}, 0
	}
	if last = s.advance(first, steps); !s.Due(last, now) {
		// The period containing `now` has not reached its issue date yet: this month's
		// invoice is due on the 15th and it is the 3rd.
		if steps--; steps < 0 {
			return false, time.Time{}, 0
		}
		last = s.advance(first, steps)
	}
	// Clamp to the end date, which may fall before the period now due.
	if !s.EndDate.IsZero() {
		if limit := s.stepsFrom(first, startOfDayIn(s.EndDate)); steps > limit {
			if limit < 0 {
				return false, time.Time{}, 0
			}
			steps, last = limit, s.advance(first, limit)
		}
	}
	return true, last, steps
}

// stepsFrom is how many periods lie between two dates: months for a monthly schedule,
// years for a yearly one. A negative result means to is before from.
//
// Because a period start is always the first of its month, "the period containing t" needs
// no day arithmetic — only the month and year, which is exactly what this returns.
func (s Schedule) stepsFrom(from, to time.Time) int {
	f, t := from.In(sydney), to.In(sydney)
	if s.Frequency == FrequencyYearly {
		return t.Year() - f.Year()
	}
	return (t.Year()-f.Year())*12 + int(t.Month()-f.Month())
}

// advance returns the period start n periods after from. It never touches the day of the
// month, so the overflow trap in time.Date (31 April → 1 May) cannot arise here; the clamp
// lives in issueDateIn, which is the only place a day is chosen.
func (s Schedule) advance(from time.Time, n int) time.Time {
	f := from.In(sydney)
	if s.Frequency == FrequencyYearly {
		return time.Date(f.Year()+n, f.Month(), 1, 0, 0, 0, 0, sydney)
	}
	return time.Date(f.Year(), f.Month()+time.Month(n), 1, 0, 0, 0, 0, sydney)
}

// startOfPeriod normalises any date to the first of its month, in Sydney.
func startOfPeriod(t time.Time) time.Time {
	local := t.In(sydney)
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, sydney)
}

// startOfDayIn is midnight Sydney on t's calendar date.
func startOfDayIn(t time.Time) time.Time {
	local := t.In(sydney)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, sydney)
}

// daysIn returns the number of days in a month. It exists rather than importing a calendar
// helper because the answer is one line and the trap it prevents (time.Date normalising an
// overflowing day into the next month) deserves to be visible at the call site.
func daysIn(year int, month time.Month) int {
	// Day 0 of the following month is the last day of this one; time.Date handles
	// December→January and leap years itself.
	return time.Date(year, month+1, 0, 0, 0, 0, 0, sydney).Day()
}
