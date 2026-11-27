package invoice

import (
	"math"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// gstify builds a line from a quantity string, a GST-inclusive unit price and a
// treatment, failing loudly on a typo in a table.
func gstify(qty string, price money.Cents, treatment Treatment) Line {
	q, err := money.ParseQuantity(qty)
	if err != nil {
		panic(err)
	}
	return Line{Description: "Acme Welding: welding", Quantity: q, UnitPrice: price, Treatment: treatment}
}

// TestLineTotal pins the quantity × price rounding per line at the values a
// human would check by hand. Zero and fractional quantities are here because
// "0.5 of $10.00" and "0.5 of $0.01" are the cases that expose a truncation.
func TestLineTotal(t *testing.T) {
	tests := []struct {
		name  string
		line  Line
		total money.Cents
	}{
		{"one unit", gstify("1", 1000, TreatmentGST), 1000},
		{"two units", gstify("2", 1000, TreatmentGST), 2000},
		{"half a unit of $10.00", gstify("0.5", 1000, TreatmentGST), 500},
		{"zero quantity", gstify("0", 1000000, TreatmentGST), 0},
		{"zero quantity of a GST-free line", gstify("0", 1000, TreatmentGSTFree), 0},
		{"half of 1c rounds up", gstify("0.5", 1, TreatmentGST), 1},
		{"quarter of 1c rounds down", gstify("0.25", 1, TreatmentGST), 0},
		{"1.5 hours at $120", gstify("1.5", 12000, TreatmentGST), 18000},
		{"0.335 units of $10.00", gstify("0.335", 1000, TreatmentGST), 335},
		{"1.5 units of $0.03 rounds 4.5c up", gstify("1.5", 3, TreatmentGST), 5},
		{"0.001 units of $10.00 is exactly 1c (the finest representable quantity)", gstify("0.001", 1000, TreatmentGST), 1},
	}
	for _, tc := range tests {
		got, err := tc.line.Total()
		if err != nil {
			t.Errorf("%s: Total() error = %v", tc.name, err)
			continue
		}
		if got != tc.total {
			t.Errorf("%s: Total() = %d, want %d", tc.name, int64(got), int64(tc.total))
		}
	}
}

// TestMixedTreatmentTotals is the mixed-treatment invoice: gst + gst-free +
// input-taxed lines in one document, in both registration modes.
//
// Registered: only the gst lines carry GST. Unregistered: GST is exactly zero on
// every line (F5a.2) and the subtotal equals the total.
func TestMixedTreatmentTotals(t *testing.T) {
	lines := []Line{
		gstify("2", 50000, TreatmentGST),         // $1,000.00 inc GST
		gstify("1", 250050, TreatmentGSTFree),    // $2,500.50 GST-free
		gstify("0.5", 8000, TreatmentInputTaxed), // $40.00 input-taxed
		gstify("3", 3333, TreatmentGST),          // $99.99 inc GST
	}

	registered, err := ComputeTotals(lines, true)
	if err != nil {
		t.Fatalf("ComputeTotals(true) error = %v", err)
	}
	// GST is per line: 1/11 of $1,000.00 = $90.91, 1/11 of $99.99 = $9.09.
	if registered.GST != money.Cents(9091+909) {
		t.Errorf("registered GST = %d, want %d", int64(registered.GST), int64(9091+909))
	}
	// Total is the sum of every line total whatever its treatment.
	wantTotal := money.Cents(100000 + 250050 + 4000 + 9999)
	if registered.Total != wantTotal {
		t.Errorf("registered Total = %d, want %d", int64(registered.Total), int64(wantTotal))
	}
	if registered.Subtotal != wantTotal.Sub(registered.GST) {
		t.Errorf("registered Subtotal = %d, want total - gst", int64(registered.Subtotal))
	}
	if err := registered.Check(); err != nil {
		t.Error(err)
	}

	unregistered, err := ComputeTotals(lines, false)
	if err != nil {
		t.Fatalf("ComputeTotals(false) error = %v", err)
	}
	if unregistered.GST != 0 {
		t.Errorf("unregistered GST = %d, want exactly 0 (F5a.2)", int64(unregistered.GST))
	}
	if unregistered.Subtotal != wantTotal || unregistered.Total != wantTotal {
		t.Errorf("unregistered subtotal %d / total %d, want both %d",
			int64(unregistered.Subtotal), int64(unregistered.Total), int64(wantTotal))
	}
	if err := unregistered.Check(); err != nil {
		t.Error(err)
	}
}

// TestGSTFreeLineCarriesNoGST is the single-treatment case that a "1/11 of the
// document total" implementation gets wrong: a GST-free line must contribute no
// GST even when it dominates the invoice.
func TestGSTFreeLineCarriesNoGST(t *testing.T) {
	for _, treatment := range []Treatment{TreatmentGSTFree, TreatmentInputTaxed} {
		lines := []Line{gstify("1", 1234567, treatment)}
		got, err := ComputeTotals(lines, true)
		if err != nil {
			t.Fatalf("%v: ComputeTotals error = %v", treatment, err)
		}
		if got.GST != 0 {
			t.Errorf("%s line: GST = %d, want 0", treatment, int64(got.GST))
		}
		if got.Subtotal != 1234567 || got.Total != 1234567 {
			t.Errorf("%s line: subtotal %d / total %d, want the line total",
				treatment, int64(got.Subtotal), int64(got.Total))
		}
	}
}

// TestThousandLineInvoice is the scale case: 1000 lines of mixed treatments must
// sum exactly, with no drift and no float. It also proves the per-line rounding
// is what the document reports — a single document-level rounding of a thousand
// lines would differ by cents from the sum of the printed lines.
func TestThousandLineInvoice(t *testing.T) {
	treatments := []Treatment{TreatmentGST, TreatmentGSTFree, TreatmentInputTaxed}
	lines := make([]Line, 0, 1000)
	var want of2
	for i := 0; i < 1000; i++ {
		qty := []string{"1", "2", "0.5", "1.25", "3"}[i%5]
		price := money.Cents(1 + (i*7919)%500000) // 1c .. $5,000.00
		treatment := treatments[i%3]
		lines = append(lines, gstify(qty, price, treatment))

		lineTotal, err := lines[len(lines)-1].Total()
		if err != nil {
			t.Fatalf("line %d Total() error = %v", i, err)
		}
		want.total += lineTotal
		if treatment == TreatmentGST {
			want.gst += money.GSTOfInclusive(lineTotal)
		}
	}

	for _, registered := range []bool{true, false} {
		got, err := ComputeTotals(lines, registered)
		if err != nil {
			t.Fatalf("registered=%v ComputeTotals error = %v", registered, err)
		}
		if registered {
			if got.GST != want.gst {
				t.Errorf("registered GST = %d, want %d (sum of per-line GST)", int64(got.GST), int64(want.gst))
			}
		} else if got.GST != 0 {
			t.Errorf("unregistered GST = %d, want 0", int64(got.GST))
		}
		if got.Total != want.total {
			t.Errorf("registered=%v Total = %d, want %d", registered, int64(got.Total), int64(want.total))
		}
		if got.Subtotal.Add(got.GST) != got.Total {
			t.Errorf("registered=%v subtotal + gst != total", registered)
		}
		if err := got.Check(); err != nil {
			t.Error(err)
		}
	}
}

// TestThousandLineInvoiceAtQuantityTen is the overflow-sanity case the quantity
// representation is chosen for: 1000 lines at quantity 10 each is 10,000 units,
// and the arithmetic must stay exact in int64 cents. A float quantity here would
// be a blocking finding; a fixed-scale integer is exact by construction.
func TestThousandLineInvoiceAtQuantityTen(t *testing.T) {
	lines := make([]Line, 0, 1000)
	wantTotal := money.Cents(0)
	wantGST := money.Cents(0)
	for i := 0; i < 1000; i++ {
		price := money.Cents(1 + (i*104729)%1_000_000) // 1c .. $10,000.00
		line := gstify("10", price, TreatmentGST)
		lines = append(lines, line)
		total, err := line.Total()
		if err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		wantTotal = wantTotal.Add(total)
		wantGST = wantGST.Add(money.GSTOfInclusive(total))
	}

	got, err := ComputeTotals(lines, true)
	if err != nil {
		t.Fatalf("ComputeTotals error = %v", err)
	}
	if got.Total != wantTotal {
		t.Errorf("Total = %d, want %d", int64(got.Total), int64(wantTotal))
	}
	if got.GST != wantGST {
		t.Errorf("GST = %d, want %d (sum of per-line 1/11)", int64(got.GST), int64(wantGST))
	}
	if got.Subtotal.Add(got.GST) != got.Total {
		t.Errorf("subtotal %d + gst %d != total %d",
			int64(got.Subtotal), int64(got.GST), int64(got.Total))
	}
}

// of2 is the expected pair, kept out of Totals so a broken Totals cannot make
// the test pass by agreeing with itself.
type of2 struct{ gst, total money.Cents }

// TestTotalsCheckCatchesAnImpossibleInvoice proves Check is not decorative: a
// hand-built Totals that does not add up is rejected, which is what stops a
// document with an unaddable page from being issued.
func TestTotalsCheckCatchesAnImpossibleInvoice(t *testing.T) {
	bad := Totals{Subtotal: 100, GST: 10, Total: 111}
	if err := bad.Check(); err == nil {
		t.Fatal("Check() = nil for subtotal+gst != total")
	}
}

// TestDocumentHeadings pins F4.10/F5a.3: unregistered means "Invoice", and the
// $1,000 buyer-detail rule does not apply.
func TestDocumentHeadings(t *testing.T) {
	if got := Heading(false); got != "Invoice" {
		t.Errorf("Heading(false) = %q, want Invoice", got)
	}
	if got := Heading(true); got != "Tax invoice" {
		t.Errorf("Heading(true) = %q, want Tax invoice", got)
	}
	if got := GSTLabel(false); got != GSTNotCollected {
		t.Errorf("GSTLabel(false) = %q, want %q", got, GSTNotCollected)
	}
	if got := GSTLabel(true); got != "GST (10%)" {
		t.Errorf("GSTLabel(true) = %q", got)
	}

	justUnder := Totals{Subtotal: 90909, GST: 9090, Total: 99999}
	atThreshold := Totals{Subtotal: 90909, GST: 9091, Total: 100000}
	if BuyerDetailsRequired(justUnder, true) {
		t.Error("$999.99 registered: buyer details must not be required")
	}
	if !BuyerDetailsRequired(atThreshold, true) {
		t.Error("$1,000.00 registered: buyer details are required (F4.10)")
	}
	if BuyerDetailsRequired(atThreshold, false) {
		t.Error("unregistered: the buyer-detail rule does not apply")
	}
}

// TestParseTreatment rejects an unknown treatment instead of defaulting to
// "gst", which would silently add 1/11 to a GST-free line.
func TestParseTreatment(t *testing.T) {
	for _, s := range []string{"gst", "gst-free", "input-taxed"} {
		if _, err := ParseTreatment(s); err != nil {
			t.Errorf("ParseTreatment(%q) error = %v", s, err)
		}
	}
	for _, s := range []string{"", "GST", "gstfree", "tax-free", "exempt"} {
		if got, err := ParseTreatment(s); err == nil {
			t.Errorf("ParseTreatment(%q) = %q, want an error", s, got)
		}
	}
}

// TestTotalsPropertyOverRandomInvoices is the property-ish test across the
// document rather than a single amount: thousands of pseudo-random invoices of
// mixed treatments, in both registration modes, must satisfy
// subtotal + GST == total and report a GST within one cent of total/11 times the
// GST-bearing share.
func TestTotalsPropertyOverRandomInvoices(t *testing.T) {
	treatments := []Treatment{TreatmentGST, TreatmentGSTFree, TreatmentInputTaxed}
	qtyStrings := []string{"1", "2", "0.5", "0.25", "1.5", "3", "0.125", "7"}

	for i := 0; i < 2000; i++ {
		nLines := int(xorshift(uint64(i))%20) + 1
		lines := make([]Line, 0, nLines)
		gstBearing := money.Cents(0)
		gstLines := 0
		for j := 0; j < nLines; j++ {
			price := money.Cents(1 + int64(xorshift(uint64(i*31+j))%5_000_000))
			treatment := treatments[int(xorshift(uint64(i*7+j))%3)]
			line := gstify(qtyStrings[int(xorshift(uint64(i*13+j))%uint64(len(qtyStrings)))], price, treatment)
			lines = append(lines, line)
			if treatment == TreatmentGST {
				total, err := line.Total()
				if err != nil {
					t.Fatalf("line %d: %v", j, err)
				}
				gstBearing = gstBearing.Add(total)
				gstLines++
			}
		}

		registered, err := ComputeTotals(lines, true)
		if err != nil {
			t.Fatalf("invoice %d: %v", i, err)
		}
		if registered.Subtotal.Add(registered.GST) != registered.Total {
			t.Fatalf("invoice %d: subtotal %d + gst %d != total %d",
				i, int64(registered.Subtotal), int64(registered.GST), int64(registered.Total))
		}
		// The document GST must be the sum of the *per-line* GSTs of the
		// GST-bearing lines, never 1/11 of the whole invoice when some lines are
		// GST-free. Each line rounds by at most 5/11 of a cent, so the summed
		// drift from a single division of the GST-bearing total is at most 5 per
		// GST-bearing line; a document-level division would be orders of
		// magnitude further off on any mixed invoice.
		d := registered.GST*11 - gstBearing
		if limit := money.Cents(5 * gstLines); d > limit || d < -limit {
			t.Fatalf("invoice %d (%d GST lines): gst %d is %d/11ths off 1/11 of the GST-bearing total %d (limit %d)",
				i, gstLines, int64(registered.GST), d, int64(gstBearing), limit)
		}

		unregistered, err := ComputeTotals(lines, false)
		if err != nil {
			t.Fatalf("invoice %d (unregistered): %v", i, err)
		}
		if !unregistered.GST.IsZero() {
			t.Fatalf("invoice %d: unregistered GST = %d, want exactly 0", i, int64(unregistered.GST))
		}
		if unregistered.Subtotal != unregistered.Total {
			t.Fatalf("invoice %d: unregistered subtotal %d != total %d",
				i, int64(unregistered.Subtotal), int64(unregistered.Total))
		}
	}
}

// TestSingleLineInvoiceGSTIsWithinOneCentOfOneEleventh is the "GST is within one
// cent of total/11" property in the only case where it is literally true: one
// GST-bearing line, because per-line rounding is the documented rule and a
// summary of many rounded lines legitimately drifts by up to half a cent per
// line. The multi-line behaviour is pinned by the bounded-drift check above
// rather than pretended away.
func TestSingleLineInvoiceGSTIsWithinOneCentOfOneEleventh(t *testing.T) {
	for i := 0; i < 5000; i++ {
		price := money.Cents(1 + int64(xorshift(uint64(i))%100_000_000))
		line := gstify("1", price, TreatmentGST)
		totals, err := ComputeTotals([]Line{line}, true)
		if err != nil {
			t.Fatal(err)
		}
		if totals.Subtotal.Add(totals.GST) != totals.Total {
			t.Fatalf("price %d: subtotal + gst != total", int64(price))
		}
		if d := totals.GST*11 - totals.Total; d > 5 || d < -5 {
			t.Fatalf("price %d: GST %d is %d/11ths off total/11", int64(price), int64(totals.GST), d)
		}
	}
}

// xorshift is a deterministic pseudo-random source, so a property failure is
// reproducible without a seed and without math/rand's global state.
func xorshift(seed uint64) uint64 {
	x := seed + 0x9e3779b97f4a7c15
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	return x
}

// TestOverflowIsAnErrorNotAWrap is the review's F1, and it records why the
// resolution is a cap rather than checked addition.
//
// The reviewer's construction needs two lines of Cents(math.MaxInt64) each, so
// two legal lines wrapped to a negative total and still passed Check — all
// three fields wrapped by the same amount, so the identity held on the garbage.
// Checked accumulation alone fixes the wrap but leaves a $92 quadrillion invoice
// legal. money.MaxLineTotalCents is where the ceiling actually lives, so the
// second half of this test asserts that the absurd price is refused *at the
// line* and the first half asserts the ceiling does not reject real money.
func TestOverflowIsAnErrorNotAWrap(t *testing.T) {
	// Real money is nowhere near the cap.
	big := Line{Description: "big but real", UnitPrice: money.FromDollars(9_999_999_999), Quantity: 1000, Treatment: TreatmentGST}
	if _, err := ComputeTotals([]Line{big}, true); err != nil {
		t.Fatalf("a $10 billion line errored: %v", err)
	}

	// One cent over the cap is refused, and it names the line rather than
	// reporting an overflow at whichever sum happened to fail.
	over := Line{Description: "over the cap", UnitPrice: money.MaxLineTotalCents + 1, Quantity: 1000, Treatment: TreatmentGST}
	if _, err := ComputeTotals([]Line{over}, true); err == nil {
		t.Fatal("ComputeTotals() accepted a line above money.MaxLineTotalCents")
	}

	// The reviewer's wrap: two lines that cannot both be legal any more, so the
	// failure is now the cap and arrives before any addition happens.
	huge := Line{Description: "huge", UnitPrice: money.Cents(math.MaxInt64), Quantity: 1000, Treatment: TreatmentGST}
	got, err := ComputeTotals([]Line{huge, huge}, true)
	if err == nil {
		t.Fatalf("ComputeTotals(two huge lines) = %+v, nil; want an error", got)
	}
	if got != (Totals{}) {
		t.Errorf("totals = %+v with an error, want the zero value", got)
	}
}

// TestLineCapBoundary pins the exact edge, so a future widening of the cap is a
// deliberate act rather than an accident.
func TestLineCapBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cents money.Cents
		ok    bool
	}{
		{"zero", 0, true},
		{"one cent", 1, true},
		{"cap exactly", money.MaxLineTotalCents, true},
		{"cap + 1", money.MaxLineTotalCents + 1, false},
		{"negative cap", -money.MaxLineTotalCents, true},
		{"negative cap - 1", -money.MaxLineTotalCents - 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cents.CheckLineTotal()
			if tc.ok && err != nil {
				t.Fatalf("%d: %v", int64(tc.cents), err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("%d: accepted, want a refusal", int64(tc.cents))
			}
		})
	}
}

// TestUnknownTreatmentIsRefusedOnTheReadPath is the review's F2. ParseTreatment
// guards the write path; this asserts the arithmetic refuses a bad value that
// came from storage, rather than silently treating it as GST-free and
// under-declaring 1/11 of an invoice that still says "Tax invoice".
func TestUnknownTreatmentIsRefusedOnTheReadPath(t *testing.T) {
	for _, tr := range []Treatment{"gst free", "GST", "", "exempt"} {
		t.Run(string(tr), func(t *testing.T) {
			line := Line{Description: "x", UnitPrice: 11000, Quantity: 1000, Treatment: tr}
			if _, err := line.Amounts(true); err == nil {
				t.Fatalf("Amounts() accepted the unknown treatment %q", string(tr))
			}
			if _, err := ComputeTotals([]Line{line}, true); err == nil {
				t.Fatalf("ComputeTotals() accepted the unknown treatment %q", string(tr))
			}
		})
	}

	// The three real treatments must all still work, in both GST modes.
	for _, tr := range []Treatment{TreatmentGST, TreatmentGSTFree, TreatmentInputTaxed} {
		for _, reg := range []bool{true, false} {
			if _, err := (Line{UnitPrice: 11000, Quantity: 1000, Treatment: tr}).Amounts(reg); err != nil {
				t.Errorf("legal treatment %q with gstRegistered=%v errored: %v", string(tr), reg, err)
			}
		}
	}
}
