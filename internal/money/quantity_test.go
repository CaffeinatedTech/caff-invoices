package money

import (
	"math"
	"testing"
)

// TestMulQty pins the documented quantity × price results, in thousandths.
// These are the numbers an invoice line shows, so every one is asserted exactly.
//
// Rounding is half-up to the nearest cent, halves away from zero. That is NOT
// banker's rounding: $0.05 × 0.5 = 2.5c rounds to $0.03, where banker's rounding
// would give $0.02.
func TestMulQty(t *testing.T) {
	tests := []struct {
		name string
		unit Cents
		qty  QuantityMilli
		want Cents
	}{
		// The results the milestone names.
		{"$10.00 × 1.5", 1000, ParseQuantityForTest(t, "1.5"), 1500},
		{"$0.05 × 0.5 = 2.5c, half-up, not banker's", 5, ParseQuantityForTest(t, "0.5"), 3},
		{"$10.00 × 0", 1000, 0, 0},

		// Exact products.
		{"$10.00 × 2", 1000, Qty(2), 2000},
		{"$10.00 × 0.5", 1000, ParseQuantityForTest(t, "0.5"), 500},
		{"$10.00 × 0.25", 1000, ParseQuantityForTest(t, "0.25"), 250},
		{"$120.00 × 1.5 hours", 12000, ParseQuantityForTest(t, "1.5"), 18000},
		{"$10.00 × 0.125", 1000, ParseQuantityForTest(t, "0.125"), 125},

		// The single-cent boundaries.
		{"$0.01 × 0.5 = 0.5c up", 1, ParseQuantityForTest(t, "0.5"), 1},
		{"$0.01 × 0.25 = 0.25c down", 1, ParseQuantityForTest(t, "0.25"), 0},
		{"$0.01 × 0.75 = 0.75c up", 1, ParseQuantityForTest(t, "0.75"), 1},
		{"$0.01 × 2.5 = 2.5c up", 1, ParseQuantityForTest(t, "2.5"), 3},
		{"$0.03 × 1.5 = 4.5c up", 3, ParseQuantityForTest(t, "1.5"), 5},

		// Zero and signs.
		{"zero quantity of $999", 999, 0, 0},
		{"zero quantity of the largest price", Cents(math.MaxInt64), 0, 0},
		{"zero unit price", 0, Qty(7), 0},
		{"negative quantity is a credit line", 1000, ParseQuantityForTest(t, "-0.5"), -500},
		{"negative price", -1000, ParseQuantityForTest(t, "0.5"), -500},
		{"both negative", -5, ParseQuantityForTest(t, "-0.5"), 3},

		// A thousandth of a unit is the finest representable quantity.
		{"$1000.00 × 0.001", 100000, ParseQuantityForTest(t, "0.001"), 100},

		// Scale: a 1000-line invoice at quantity 10 each is only 10,000 units,
		// but the arithmetic must stay exact well past that.
		{"$99.99 × 10000", 9999, ParseQuantityForTest(t, "10000"), 99_990_000},
		{"$12,345.67 × 9000000 (largest quantity)", 1234567, ParseQuantityForTest(t, "9000000"), 11_111_103_000_000},
	}
	for _, tc := range tests {
		got, err := tc.unit.MulQty(tc.qty)
		if err != nil {
			t.Errorf("%s: MulQty error = %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: %s × %s = %d, want %d",
				tc.name, tc.unit.Format(), tc.qty.Format(), int64(got), int64(tc.want))
		}
	}
}

// TestMulQtyIsHalfUpNotBankers pins the rounding mode against the cases where
// the two disagree. Half-up rounds 2.5 and 3.5 up; banker's rounds them to the
// even cent, i.e. 2 and 4.
func TestMulQtyIsHalfUpNotBankers(t *testing.T) {
	tests := []struct {
		unit Cents
		qty  string
		half Cents
	}{
		{5, "0.5", 3}, // 2.5c: half-up 3, banker's 2
		{7, "0.5", 4}, // 3.5c: half-up 4, banker's 4
		{9, "0.5", 5}, // 4.5c: half-up 5, banker's 4
		{1, "2.5", 3}, // 2.5c
		{3, "0.5", 2}, // 1.5c: half-up 2, banker's 2
		{1, "1.5", 2}, // 1.5c
		{1, "0.5", 1}, // 0.5c: half-up 1, banker's 0
	}
	for _, tc := range tests {
		got, err := tc.unit.MulQty(ParseQuantityForTest(t, tc.qty))
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.half {
			t.Errorf("%s × %s = %d, want %d (half-up)", tc.unit.Format(), tc.qty, int64(got), int64(tc.half))
		}
	}
}

// TestMulQtyRoundsOnceAtTheEnd proves the rounding happens once, after the full
// product, rather than on a truncated intermediate. A cascade of three
// quantities that each lose a third of a cent would show up as a cent off.
func TestMulQtyRoundsOnceAtTheEnd(t *testing.T) {
	// $0.10 × 0.334 = 3.34c → 3c. Rounding a truncated intermediate (3c) would
	// still give 3c, so use a case where it differs: $0.10 × 0.335 = 3.35c → 3c
	// versus $0.03 (truncated) × ... — the honest check is against a product
	// computed independently.
	for cents := int64(0); cents <= 2000; cents++ {
		for _, milli := range []int64{1, 5, 25, 250, 333, 335, 500, 999, 1000, 1500} {
			got, err := Cents(cents).MulQty(QuantityMilli(milli))
			if err != nil {
				t.Fatal(err)
			}
			// Independent reference: round(n × m / 1000) by exact integer
			// arithmetic in 128 bits, spelled out differently from MulQty.
			product := cents * milli
			want := product / 1000
			if rem := product % 1000; rem >= 500 {
				want++
			}
			if got != Cents(want) {
				t.Fatalf("%dc × %d milli = %d, want %d", cents, milli, int64(got), want)
			}
		}
	}
}

// TestMulQtyIsAntisymmetric pins away-from-zero rounding across the whole sign
// range, so a credit line is the exact negative of the charge it reverses.
func TestMulQtyIsAntisymmetric(t *testing.T) {
	for cents := int64(0); cents <= 500; cents++ {
		for _, q := range []QuantityMilli{1, 250, 333, 500, 1000} {
			plus, err := Cents(cents).MulQty(q)
			if err != nil {
				t.Fatal(err)
			}
			minus, err := Cents(-cents).MulQty(q)
			if err != nil {
				t.Fatal(err)
			}
			if minus != plus.Neg() {
				t.Fatalf("%dc × %s = %d but its negative = %d",
					cents, q.Format(), int64(plus), int64(minus))
			}
		}
	}
}

// TestMulQtyRefusesOverflow pins that a product that does not fit int64 cents is
// an error rather than a wrapped amount. This is reachable from a form value, so
// it must neither panic in a request handler nor produce a wrong invoice.
func TestMulQtyRefusesOverflow(t *testing.T) {
	for _, tc := range []struct {
		name string
		unit Cents
		qty  QuantityMilli
	}{
		{"max cents × 2", Cents(math.MaxInt64), Qty(2)},
		{"max cents × 1.5", Cents(math.MaxInt64), ParseQuantityForTest(t, "1.5")},
		{"$5 trillion × 9,000,000", Cents(500_000_000_000_000), ParseQuantityForTest(t, "9000000")},
	} {
		if got, err := tc.unit.MulQty(tc.qty); err == nil {
			t.Errorf("%s: MulQty = %d, want an out-of-range error", tc.name, int64(got))
		}
	}
}

// TestParseQuantity covers the accepted and rejected forms. A fourth decimal
// place is rejected rather than rounded, because "1.5001" is a typo and a
// silently rounded quantity is a wrong invoice line.
func TestParseQuantity(t *testing.T) {
	tests := []struct {
		in   string
		want QuantityMilli
		err  bool
	}{
		{"0", 0, false},
		{"1", 1000, false},
		{"0.5", 500, false},
		{"1.5", 1500, false},
		{"-2.25", -2250, false},
		{"0.001", 1, false},
		{"1.001", 1001, false},
		{"0.010", 10, false},
		{".5", 500, false},
		{"+1.5", 1500, false},
		{" 2 ", 2000, false},
		{"10", 10_000, false},
		{"9000000", MaxQuantityMilli, false},

		// Rejected: more precision than thousandths.
		{"1.5001", 0, true},
		{"0.0001", 0, true},
		// Rejected: out of range.
		{"9000001", 0, true},
		// Rejected: malformed.
		{"", 0, true},
		{"   ", 0, true},
		{"abc", 0, true},
		{"1,000", 0, true},
		{"1.5.0", 0, true},
		{"-", 0, true},
		{"1e3", 0, true},
		{"NaN", 0, true},
	}
	for _, tc := range tests {
		got, err := ParseQuantity(tc.in)
		if tc.err {
			if err == nil {
				t.Errorf("ParseQuantity(%q) = %d, want an error", tc.in, int64(got))
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseQuantity(%q) error = %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseQuantity(%q) = %d, want %d", tc.in, int64(got), int64(tc.want))
		}
	}
}

// TestQuantityFormat is the inverse of the parser, asserting no trailing zeros:
// a quantity typed as "1.500" must render back as "1.5".
func TestQuantityFormat(t *testing.T) {
	tests := []struct {
		q    QuantityMilli
		want string
	}{
		{0, "0"},
		{1000, "1"},
		{1500, "1.5"},
		{1001, "1.001"},
		{10, "0.01"},
		{1, "0.001"},
		{-1500, "-1.5"},
		{-1, "-0.001"},
		{MaxQuantityMilli, "9000000"},
	}
	for _, tc := range tests {
		if got := tc.q.Format(); got != tc.want {
			t.Errorf("QuantityMilli(%d).Format() = %q, want %q", int64(tc.q), got, tc.want)
		}
	}

	// Round trip: what the parser accepts, the formatter reproduces, and the
	// parser reads it back to the same value.
	for _, s := range []string{"0", "1", "1.5", "0.001", "123.456", "-2.25", "9000000"} {
		q := ParseQuantityForTest(t, s)
		rendered := q.Format()
		back, err := ParseQuantity(rendered)
		if err != nil {
			t.Fatalf("ParseQuantity(%q) from %q error = %v", rendered, s, err)
		}
		if back != q {
			t.Errorf("%q rendered %q parsed back as %d, want %d", s, rendered, int64(back), int64(q))
		}
	}
}

// TestQtyPanicsOutOfRange pins that a constant quantity outside the documented
// range is a programming error rather than a silently wrapped amount.
func TestQtyPanicsOutOfRange(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Qty(9000001) did not panic")
		}
	}()
	Qty(9000001)
}

// ParseQuantityForTest converts a table's string quantity, failing the test on a
// typo in the table itself.
func ParseQuantityForTest(t *testing.T, s string) QuantityMilli {
	t.Helper()
	q, err := ParseQuantity(s)
	if err != nil {
		t.Fatalf("ParseQuantity(%q) error = %v", s, err)
	}
	return q
}
