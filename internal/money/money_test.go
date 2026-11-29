package money

import (
	"math"
	"strings"
	"testing"
)

// TestParse is the boundary table for user-entered amounts. Every accepted form
// must round-trip to exact cents; every rejected form must be rejected rather
// than guessed at, because a silently misread amount is a wrong invoice.
func TestParse(t *testing.T) {
	tests := []struct {
		in   string
		want Cents
		err  bool
	}{
		// Accepted forms.
		{"0", 0, false},
		{"0.00", 0, false},
		{"1", 100, false},
		{"1.5", 150, false},
		{"1.50", 150, false},
		{"$1.50", 150, false},
		{"$1", 100, false},
		{"  $1.50  ", 150, false},
		{"1,234.56", 123456, false},
		{"$1,234,567.89", 123456789, false},
		{".5", 50, false},
		{"-1.50", -150, false},
		{"-$1.50", -150, false},
		{"+1.50", 150, false},
		{"-0.01", -1, false},
		{"92233720368547758.07", Cents(math.MaxInt64), false},

		// Rejected: too much precision, not rounded silently.
		{"10.005", 0, true},
		{"0.001", 0, true},
		// Rejected: malformed.
		{"", 0, true},
		{"   ", 0, true},
		{"abc", 0, true},
		{"1.2.3", 0, true},
		{"1,23.00", 0, true},
		{"1,,234.00", 0, true},
		{"1234,", 0, true},
		{",1234", 0, true},
		{"1 234.00", 0, true},
		{"--1.00", 0, true},
		{"$", 0, true},
		{"$.", 0, true},
		{".", 0, true},
		{"1e3", 0, true},
		{"NaN", 0, true},
		{"Inf", 0, true},
		{"92233720368547758.08", 0, true}, // one cent over int64
		{"92233720368547758080", 0, true},
	}
	for _, tc := range tests {
		got, err := Parse(tc.in)
		if tc.err {
			if err == nil {
				t.Errorf("Parse(%q) = %d, want an error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("Parse(%q) error = %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Parse(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// TestFormat is the display table. Cents are always shown, and the sign sits
// before the dollar sign where a reader expects it.
func TestFormat(t *testing.T) {
	tests := []struct {
		in     Cents
		plain  string
		signed string
	}{
		{0, "$0.00", "+$0.00"},
		{1, "$0.01", "+$0.01"},
		{-1, "-$0.01", "-$0.01"},
		{5, "$0.05", "+$0.05"},
		{99, "$0.99", "+$0.99"},
		{100, "$1.00", "+$1.00"},
		{123456, "$1,234.56", "+$1,234.56"},
		{-123456, "-$1,234.56", "-$1,234.56"},
		{100000, "$1,000.00", "+$1,000.00"},
		{1000000, "$10,000.00", "+$10,000.00"},
		{100000000, "$1,000,000.00", "+$1,000,000.00"},
		{Cents(math.MaxInt64), "$92,233,720,368,547,758.07", "+$92,233,720,368,547,758.07"},
		{Cents(math.MinInt64), "-$92,233,720,368,547,758.08", "-$92,233,720,368,547,758.08"},
	}
	for _, tc := range tests {
		if got := tc.in.Format(); got != tc.plain {
			t.Errorf("Cents(%d).Format() = %q, want %q", int64(tc.in), got, tc.plain)
		}
		if got := tc.in.FormatSigned(); got != tc.signed {
			t.Errorf("Cents(%d).FormatSigned() = %q, want %q", int64(tc.in), got, tc.signed)
		}
	}
}

// TestFormatParseRoundTrip is the property that what the app shows it can read
// back. FormatSigned's "+" is accepted by Parse, so the P&L's own output is a
// valid input.
func TestFormatParseRoundTrip(t *testing.T) {
	for _, n := range []Cents{0, 1, -1, 99, 100, 123456, -123456, 999999999} {
		for _, s := range []string{n.Format(), n.FormatSigned()} {
			back, err := Parse(s)
			if err != nil {
				t.Fatalf("Parse(%q) from Cents(%d) error = %v", s, int64(n), err)
			}
			if back != n {
				t.Errorf("Parse(%q) = %d, want %d", s, int64(back), int64(n))
			}
		}
	}
}

// TestArithmetic pins the tiny surface other packages build on.
func TestArithmetic(t *testing.T) {
	a, b := Cents(1234), Cents(2345)
	if got := a.Add(b); got != 3579 {
		t.Errorf("Add = %d, want 3579", got)
	}
	if got := b.Sub(a); got != 1111 {
		t.Errorf("Sub = %d, want 1111", got)
	}
	if got := a.Neg(); got != -1234 {
		t.Errorf("Neg = %d, want -1234", got)
	}
	if !Cents(0).IsZero() || Cents(1).IsZero() {
		t.Error("IsZero is wrong")
	}
	if !Cents(-1).IsNegative() || Cents(0).IsNegative() {
		t.Error("IsNegative is wrong")
	}
	if a.Compare(b) >= 0 || b.Compare(a) <= 0 || a.Compare(a) != 0 {
		t.Error("Compare is wrong")
	}
	if got := FromDollars(14); got != 1400 {
		t.Errorf("FromDollars(14) = %d, want 1400", got)
	}
}

// TestFromDollarsPanicsOnOverflow pins that a large literal cannot silently wrap
// into a small or negative amount. FromDollars is a programmer-facing
// constructor, not a parser, so a wrap here is a bug in this program rather than
// an attacker's input.
func TestFromDollarsPanicsOnOverflow(t *testing.T) {
	if got := FromDollars(14); got != 1400 {
		t.Errorf("FromDollars(14) = %d, want 1400", got)
	}
	for _, n := range []int64{math.MaxInt64, math.MaxInt64/99 + 1, math.MinInt64} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("FromDollars(%d) did not panic; it wrapped instead", n)
				}
			}()
			_ = FromDollars(n)
		}()
	}
}

// TestFormatInputRoundTripsThroughParse pins the form-value format to the form parser, so a
// price rendered into an <input> is always one Parse accepts and returns unchanged. The
// interesting cases are the ones with grouping and a minus sign, where Format and FormatInput
// deliberately differ.
func TestFormatInputRoundTripsThroughParse(t *testing.T) {
	cases := []struct {
		cents Cents
		want  string
	}{
		{0, "0.00"},
		{1, "0.01"},
		{99, "0.99"},
		{100, "1.00"},
		{11000, "110.00"},
		{123456, "1234.56"},
		{MaxLineTotalCents, "10000000000.00"},
		{-123456, "-1234.56"},
	}
	for _, tc := range cases {
		got := tc.cents.FormatInput()
		if got != tc.want {
			t.Errorf("FormatInput(%d) = %q, want %q", int64(tc.cents), got, tc.want)
		}
		if strings.ContainsAny(got, "$,") {
			t.Errorf("FormatInput(%d) = %q: a form value must carry no currency symbol or grouping", int64(tc.cents), got)
		}
		back, err := Parse(got)
		if err != nil {
			t.Errorf("Parse(FormatInput(%d)) = Parse(%q) error = %v", int64(tc.cents), got, err)
			continue
		}
		if back != tc.cents {
			t.Errorf("round trip %d -> %q -> %d", int64(tc.cents), got, int64(back))
		}
	}
}
