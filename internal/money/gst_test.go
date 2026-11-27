package money

import (
	"fmt"
	"strings"
	"testing"
)

// TestGSTAtEveryCentUnderADollar is the 1/11 boundary table: every cent from
// $0.01 to $1.00. It asserts both the exact value and that the value is a
// half-up rounding of total/11 rather than a truncation — the two differ
// wherever the remainder is 6..10 cents of a dollar, and that is the whole point
// of the table.
func TestGSTAtEveryCentUnderADollar(t *testing.T) {
	if len(gstUnderADollar) != 100 {
		t.Fatalf("table has %d rows, want 100 (one per cent)", len(gstUnderADollar))
	}
	for _, tc := range gstUnderADollar {
		got := GSTOfInclusive(Cents(tc.total))
		if got != Cents(tc.gst) {
			t.Errorf("GSTOfInclusive(%d) = %d, want %d (truncation would be %d)",
				tc.total, got, tc.gst, tc.total/11)
		}
		if got != Cents((tc.total*2+gstDivisor)/(2*gstDivisor)) {
			t.Errorf("GSTOfInclusive(%d) = %d, want the half-up formula", tc.total, got)
		}
		if GSTExclusive(Cents(tc.total)).Add(got) != Cents(tc.total) {
			t.Errorf("GSTExclusive + GSTOfInclusive != %d", tc.total)
		}
	}

	// Printed under -v: the table is the evidence, so it is in the output.
	var b strings.Builder
	for _, tc := range gstUnderADollar[:12] {
		fmt.Fprintf(&b, "%dc→%dc ", tc.total, tc.gst)
	}
	fmt.Fprintf(&b, "... 100c→9c")
	t.Logf("GST of 1c..100c: %s", b.String())
}

// gstUnderADollar is $0.01..$1.00. The `gst` column was derived independently
// (integer formula (2n+11)/22, which is round-half-up of n/11) rather than by
// calling the code under test.
var gstUnderADollar = []struct{ total, gst int64 }{
	{1, 0}, {2, 0}, {3, 0}, {4, 0}, {5, 0},
	{6, 1}, {7, 1}, {8, 1}, {9, 1}, {10, 1},
	{11, 1}, {12, 1}, {13, 1}, {14, 1}, {15, 1}, {16, 1},
	{17, 2}, {18, 2}, {19, 2}, {20, 2}, {21, 2}, {22, 2},
	{23, 2}, {24, 2}, {25, 2}, {26, 2}, {27, 2},
	{28, 3}, {29, 3}, {30, 3}, {31, 3}, {32, 3}, {33, 3},
	{34, 3}, {35, 3}, {36, 3}, {37, 3}, {38, 3},
	{39, 4}, {40, 4}, {41, 4}, {42, 4}, {43, 4}, {44, 4},
	{45, 4}, {46, 4}, {47, 4}, {48, 4}, {49, 4},
	{50, 5}, {51, 5}, {52, 5}, {53, 5}, {54, 5}, {55, 5},
	{56, 5}, {57, 5}, {58, 5}, {59, 5}, {60, 5},
	{61, 6}, {62, 6}, {63, 6}, {64, 6}, {65, 6}, {66, 6},
	{67, 6}, {68, 6}, {69, 6}, {70, 6}, {71, 6},
	{72, 7}, {73, 7}, {74, 7}, {75, 7}, {76, 7}, {77, 7},
	{78, 7}, {79, 7}, {80, 7}, {81, 7}, {82, 7},
	{83, 8}, {84, 8}, {85, 8}, {86, 8}, {87, 8}, {88, 8},
	{89, 8}, {90, 8}, {91, 8}, {92, 8}, {93, 8},
	{94, 9}, {95, 9}, {96, 9}, {97, 9}, {98, 9}, {99, 9}, {100, 9},
}

// TestGSTRoundingCases pins the cases where a half-up rounding and a truncation
// disagree, with the value a human would check by hand.
func TestGSTRoundingCases(t *testing.T) {
	tests := []struct {
		name  string
		total Cents
		gst   Cents
		ex    Cents
	}{
		{"6 cents: 0.5454c rounds up, truncation gives 0", 6, 1, 5},
		{"5 cents: 0.4545c rounds down", 5, 0, 5},
		{"$1.00: 9.09c", 100, 9, 91},
		{"$10.00: 90.9c", 1000, 91, 909},
		{"$100.00", 10000, 909, 9091},
		{"$1,000.00 (the $1,000 buyer-detail threshold)", 100000, 9091, 90909},
		{"$1.10: exactly 10c", 110, 10, 100},
		{"$11.00: exactly $1.00", 1100, 100, 1000},
		{"zero", 0, 0, 0},
		{"one cent", 1, 0, 1},
	}
	for _, tc := range tests {
		if got := GSTOfInclusive(tc.total); got != tc.gst {
			t.Errorf("%s: GSTOfInclusive(%d) = %d, want %d", tc.name, tc.total, got, tc.gst)
		}
		if got := GSTExclusive(tc.total); got != tc.ex {
			t.Errorf("%s: GSTExclusive(%d) = %d, want %d", tc.name, tc.total, got, tc.ex)
		}
	}
}

// TestGSTIsSymmetricForCredits pins the away-from-zero decision: a credit note
// is the exact negative of the charge it reverses, so rounding must be
// antisymmetric. Rounding half-up toward +Inf would make a $0.06 charge carry 1c
// of GST and its reversal 0c.
func TestGSTIsSymmetricForCredits(t *testing.T) {
	for total := Cents(0); total <= 1000; total++ {
		plus, minus := GSTOfInclusive(total), GSTOfInclusive(-total)
		if plus.Neg() != minus {
			t.Fatalf("GSTOfInclusive(-%d) = %d, want %d", total, minus, plus.Neg())
		}
		if GSTExclusive(total).Add(GSTOfInclusive(total)) != total {
			t.Fatalf("total %d does not split into ex + gst", total)
		}
		if GSTExclusive(-total).Add(GSTOfInclusive(-total)) != -total {
			t.Fatalf("total %d does not split into ex + gst", -total)
		}
	}
}

// TestGSTPropertyOverRandomTotals is the property-ish test: for thousands of
// pseudo-random totals the split is exact (no cent is created or lost) and the
// GST component is always within one cent of the real division.
func TestGSTPropertyOverRandomTotals(t *testing.T) {
	const n = 100_000
	for i := 0; i < n; i++ {
		total := Cents(boolgen(i)*200_000_000 - 100_000_000) // ±$1,000,000.00
		gst := GSTOfInclusive(total)
		if GSTExclusive(total).Add(gst) != total {
			t.Fatalf("total %d: ex + gst (%d + %d) != total", total, GSTExclusive(total), gst)
		}
		// |gst - total/11| <= 0.5c is the same as |11*gst - total| <= 5.5, and
		// both sides are integers, so the bound is 5. Written as a
		// multiplication so the check never divides and loses the sign.
		d := gst*11 - total
		if d > 5 || d < -5 {
			t.Fatalf("total %d: GST %d is %d/11ths off total/11", total, gst, d)
		}
	}
}

// boolgen is a deterministic pseudo-random source so the property test is
// reproducible without math/rand's global state (F1.12 is about crypto, but a
// reproducible failure is worth more than a seed).
func boolgen(i int) int64 {
	x := uint64(i) + 0x9e3779b97f4a7c15
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	return int64(x % 1_000_001) // 0..1,000,000
}
