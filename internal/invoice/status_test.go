package invoice

import (
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// sydneyTime builds an instant from a Sydney wall-clock reading, so a test reads
// like the invoice it describes rather than like a UTC offset.
func sydneyTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.ParseInLocation("2006-01-02 15:04", s, sydney)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return ts
}

// issuedOn returns an issued invoice of total due on dueDate.
func issuedOn(t *testing.T, total, paid money.Cents, dueDate string) State {
	return State{
		IssueDate:  sydneyTime(t, "2026-06-01 09:00"),
		DueDate:    sydneyTime(t, dueDate+" 00:00"),
		Total:      total,
		AmountPaid: paid,
	}
}

// TestStatusDerivation is the F4.5 table. The three cases the milestone names
// explicitly are marked; the rest pin the order of precedence.
func TestStatusDerivation(t *testing.T) {
	now := sydneyTime(t, "2026-06-15 12:00")
	dueYesterday := "2026-06-14"
	dueTomorrow := "2026-06-16"

	tests := []struct {
		name     string
		state    State
		want     Status
		overdue  bool
		outstand money.Cents
	}{
		{
			name:     "issued, due yesterday, unpaid → overdue",
			state:    issuedOn(t, 10000, 0, dueYesterday),
			want:     StatusIssued,
			overdue:  true,
			outstand: 10000,
		},
		{
			name:     "paid in full, due date passed → paid, not overdue",
			state:    issuedOn(t, 10000, 10000, dueYesterday),
			want:     StatusPaid,
			overdue:  false,
			outstand: 0,
		},
		{
			name:     "draft → neither",
			state:    State{IsDraft: true, Total: 10000, DueDate: sydneyTime(t, dueYesterday+" 00:00")},
			want:     StatusDraft,
			overdue:  false,
			outstand: 10000,
		},
		{
			name:     "issued, due tomorrow → not overdue",
			state:    issuedOn(t, 10000, 0, dueTomorrow),
			want:     StatusIssued,
			overdue:  false,
			outstand: 10000,
		},
		{
			name:     "due today, still not overdue (the whole day is allowed)",
			state:    issuedOn(t, 10000, 0, "2026-06-15"),
			want:     StatusIssued,
			overdue:  false,
			outstand: 10000,
		},
		{
			name:     "part-paid, due yesterday → part-paid and overdue",
			state:    issuedOn(t, 10000, 4000, dueYesterday),
			want:     StatusPartPaid,
			overdue:  true,
			outstand: 6000,
		},
		{
			name:     "part-paid, one cent short, due date passed → part-paid, overdue",
			state:    issuedOn(t, 10000, 9999, dueYesterday),
			want:     StatusPartPaid,
			overdue:  true,
			outstand: 1,
		},
		{
			name:     "overpaid, due date passed → paid, not overdue (F5.3)",
			state:    issuedOn(t, 10000, 15000, dueYesterday),
			want:     StatusPaid,
			overdue:  false,
			outstand: -5000,
		},
		{
			name: "void, due yesterday, unpaid → void and not overdue",
			state: func() State {
				s := issuedOn(t, 10000, 0, dueYesterday)
				s.IsVoid = true
				return s
			}(),
			want:     StatusVoid,
			overdue:  false,
			outstand: 10000,
		},
	}

	for _, tc := range tests {
		if got := tc.state.Status(now); got != tc.want {
			t.Errorf("%s: Status() = %q, want %q", tc.name, got, tc.want)
		}
		if got := tc.state.Overdue(now); got != tc.overdue {
			t.Errorf("%s: Overdue() = %v, want %v", tc.name, got, tc.overdue)
		}
		if got := tc.state.Outstanding(); got != tc.outstand {
			t.Errorf("%s: Outstanding() = %d, want %d", tc.name, int64(got), int64(tc.outstand))
		}
		t.Logf("%-70s status=%-9s overdue=%-5v outstanding=%s",
			tc.name, tc.state.Status(now), tc.state.Overdue(now), tc.state.Outstanding().Format())
	}
}

// TestOverdueTurnsOverAtSydneyMidnight pins the exact turn of the day: an
// invoice due on 30 June is not overdue at 23:59:59 Sydney, and is overdue at
// 00:00:00 on 1 July. Comparing instants against midnight instead would call it
// overdue for its whole due date.
func TestOverdueTurnsOverAtSydneyMidnight(t *testing.T) {
	s := State{Total: 10000, DueDate: sydneyTime(t, "2026-06-30 00:00")}
	cases := []struct {
		now      time.Time
		overdue  bool
		describe string
	}{
		{sydneyTime(t, "2026-06-30 00:00"), false, "start of the due date"},
		{sydneyTime(t, "2026-06-30 09:00"), false, "morning of the due date"},
		{sydneyTime(t, "2026-06-30 23:59"), false, "last minute of the due date"},
		{sydneyTime(t, "2026-07-01 00:00"), true, "first instant of the next day"},
	}
	for _, c := range cases {
		if got := s.Overdue(c.now); got != c.overdue {
			t.Errorf("%s: Overdue = %v, want %v", c.describe, got, c.overdue)
		}
	}
}

// TestOverdueUsesSydneyDaysNotTheCallersZone is the UTC trap: 30 June 23:00 UTC
// is already 1 July in Sydney, so an invoice due 30 June is overdue then — even
// though a naive comparison in the server's UTC zone would say the 30th has not
// finished.
func TestOverdueUsesSydneyDaysNotTheCallersZone(t *testing.T) {
	s := State{Total: 10000, DueDate: sydneyTime(t, "2026-06-30 00:00")}
	// 30 Jun 2026 23:00 UTC == 1 Jul 2026 09:00 Sydney (AEST, +10:00).
	utcLate := time.Date(2026, 6, 30, 23, 0, 0, 0, time.UTC)
	if !s.Overdue(utcLate) {
		t.Errorf("Overdue(2026-06-30 23:00 UTC) = false; that is already July in Sydney")
	}
	// 30 Jun 2026 13:00 UTC == 30 Jun 2026 23:00 Sydney, still the due date.
	utcMid := time.Date(2026, 6, 30, 13, 0, 0, 0, time.UTC)
	if s.Overdue(utcMid) {
		t.Errorf("Overdue(2026-06-30 13:00 UTC) = true; that is still 30 June in Sydney")
	}
}

// TestZeroTotalInvoiceIsPaid pins the derivation for the degenerate case: an
// invoice totalling nothing has nothing outstanding, so it is paid rather than
// forever "issued". Worth pinning because the derivation is a <= comparison, not
// a field lookup.
func TestZeroTotalInvoiceIsPaid(t *testing.T) {
	now := sydneyTime(t, "2026-06-15 12:00")
	s := State{Total: 0, DueDate: sydneyTime(t, "2026-06-14 00:00")}
	if got := s.Status(now); got != StatusPaid {
		t.Errorf("Status() = %q, want paid", got)
	}
	if s.Overdue(now) {
		t.Error("a zero-total invoice is not overdue: nothing is owed")
	}
}

// TestOverdueRequiresADueDate is the review's F5. A zero DueDate means "not set",
// and a time.Time zero value is year 1, so without a guard every issued invoice
// with no due date reads as overdue the moment it exists — invented urgency on
// the first screen the owner sees.
func TestOverdueRequiresADueDate(t *testing.T) {
	now := sydneyTime(t, "2026-11-27 09:00")
	issued := State{Total: 10000, IsDraft: false, DueDate: time.Time{}}

	if issued.Overdue(now) {
		t.Error("Overdue() = true for an invoice with no due date")
	}
	if got := issued.Status(now); got != StatusIssued {
		t.Errorf("Status() = %q for an invoice with no due date, want %q", got, StatusIssued)
	}

	// And a real due date still works.
	past := State{Total: 10000, DueDate: now.AddDate(0, 0, -1)}
	if !past.Overdue(now) {
		t.Error("Overdue() = false for an invoice due yesterday")
	}
}
