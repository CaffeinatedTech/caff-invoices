package money

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
)

// QuantityScale is the number of QuantityMilli units in one whole unit:
// thousandths.
const QuantityScale = 1000

// MaxQuantityMilli caps a quantity at 9,000,000 whole units, i.e. 9e9
// thousandths. It turns a typo such as "9000001" into an error at the boundary
// instead of an amount no invoice could carry, and keeps the product of a
// quantity and a cent value well inside the 128-bit intermediate MulQty uses.
const MaxQuantityMilli = 9_000_000_000

// QuantityMilli is a line-item quantity in thousandths of a unit: Qty(1) is one
// whole unit (1000), ParseQuantity("1.5") is one and a half (1500), and
// ParseQuantity("0.25") is a quarter (250).
//
// F4.2 allows fractional quantities (hours, part-units), and a float quantity
// multiplied by a unit price would put a float directly into the money
// multiplication — a blocking finding under AGENTS.md non-negotiable 2. So the
// quantity is an integer at a fixed scale, exactly like Cents, and MulQty
// multiplies two integers.
//
// Thousandths is a decision: three decimal places is the finest a line quantity
// here is quoted to (0.25 h, 1.5 h, 2.25 m), and a quantity that cannot be
// represented in thousandths is a parse error rather than a silently rounded
// value. The ceiling is deliberate — if a line ever needs 0.0001 units, that is
// a scale change with a migration, not a float.
type QuantityMilli int64

// Qty returns n whole units as a QuantityMilli. It panics when n is outside the
// supported range: a call site passing a constant is a programming error,
// whereas user input goes through ParseQuantity, which returns an error.
func Qty(n int64) QuantityMilli {
	if n < -(MaxQuantityMilli/QuantityScale) || n > MaxQuantityMilli/QuantityScale {
		panic(fmt.Sprintf("money: quantity %d units out of range", n))
	}
	return QuantityMilli(n * QuantityScale)
}

// ParseQuantity reads a user-entered quantity with up to three decimal places.
// Like Parse it rejects more precision than it can represent rather than
// rounding it: "1.5001" is an error, not 1.5.
func ParseQuantity(s string) (QuantityMilli, error) {
	in := strings.TrimSpace(s)
	if in == "" {
		return 0, errors.New("money: empty quantity")
	}
	neg, err := scanSign(&in)
	if err != nil {
		return 0, fmt.Errorf("money: quantity %q: %w", s, err)
	}
	whole, frac := in, ""
	if i := strings.IndexByte(in, '.'); i >= 0 {
		whole, frac = in[:i], in[i+1:]
	}
	milli, err := scaleDecimal(whole, frac, 3)
	if err != nil {
		return 0, fmt.Errorf("money: quantity %q: %w", s, err)
	}
	milli = withSign(milli, neg)
	if milli < -MaxQuantityMilli || milli > MaxQuantityMilli {
		return 0, fmt.Errorf("money: quantity %q is out of range", s)
	}
	return QuantityMilli(milli), nil
}

// Format renders a quantity without trailing zeros: 1500 is "1.5", 1000 is "1",
// 250 is "0.25", 1 is "0.001". It is the inverse of ParseQuantity, so a value
// read from a form can be rendered back into one.
func (q QuantityMilli) Format() string {
	mag, neg := magnitude(int64(q))
	whole := mag / QuantityScale
	frac := mag % QuantityScale

	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	fmt.Fprintf(&b, "%d", whole)
	if frac != 0 {
		digits := fmt.Sprintf("%03d", frac)
		digits = strings.TrimRight(digits, "0")
		b.WriteByte('.')
		b.WriteString(digits)
	}
	return b.String()
}

// MulQty returns c × q rounded to the nearest cent, halves away from zero ("half
// up" in the sense of the nearest cent, not banker's rounding, which would round
// 2.5c to 2c and 3.5c to 4c).
//
// The product is formed in 128 bits and rounded exactly once, at the end. The
// results, because they are what an invoice line actually shows:
//
//	$10.00 × 1.5   =  $15.00  (exact)
//	$10.00 × 0.5   =  $5.00   (exact)
//	$0.05  × 0.5   =  $0.03   (2.5c: half-up, not banker's, which gives $0.02)
//	$0.01  × 0.5   =  $0.01   (0.5c up)
//	$0.01  × 0.25  =  $0.00   (0.25c down)
//	$0.01  × -0.5  =  -$0.01  (the exact negative of the same charge)
//	$10.00 × 0     =  $0.00
//
// An overflow is returned as an error rather than wrapped or saturated, because
// a wrapped line total is a wrong invoice, and it is reachable from user input
// (a unit price near the int64 cent limit against any quantity). A zero quantity
// always yields exactly zero, whatever the unit price.
func (c Cents) MulQty(q QuantityMilli) (Cents, error) {
	if c == 0 || q == 0 {
		return 0, nil
	}
	a, negA := magnitude(int64(c))
	b, negB := magnitude(int64(q))

	hi, lo := bits.Mul64(a, b)
	if hi >= QuantityScale {
		return 0, fmt.Errorf("money: %s × quantity %s is out of range", c.Format(), q.Format())
	}
	quo, rem := bits.Div64(hi, lo, QuantityScale)
	if rem*2 >= QuantityScale {
		quo++
	}
	if quo > math.MaxInt64 {
		return 0, fmt.Errorf("money: %s × quantity %s is out of range", c.Format(), q.Format())
	}
	if negA != negB {
		return Cents(quo).Neg(), nil
	}
	return Cents(quo), nil
}

// magnitude returns |n| as a uint64 plus the sign, so the most negative int64
// has a magnitude that fits.
func magnitude(n int64) (uint64, bool) {
	if n < 0 {
		return uint64(-(n + 1)) + 1, true
	}
	return uint64(n), false
}
