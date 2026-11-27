// Package money is the only place in this application that holds an amount of
// money.
//
// An amount is a whole number of cents in an int64. There is no float64 in this
// package at all, not even transiently while parsing — parsing scales the digits
// into an integer (parse.go) and formatting divides into cents and a remainder
// (format.go). A test reads these files back and fails on the token
// `float32`/`float64`, so the rule is enforced by the suite rather than by
// discipline (AGENTS.md non-negotiable 2, ADR-006).
//
// Add, Sub and Neg are unchecked, which is safe for any amount this system can
// hold: int64 cents reaches about $9.2e16, so an individual invoice total cannot
// approach the limit where a sum of two amounts would wrap. A product can, which
// is why MulQty returns an error instead of wrapping.
package money

// Cents is an amount of Australian dollars in integer cents. It is a plain
// int64 rather than a struct so that sums over slices and comparisons stay
// obvious; the type exists to stop an untyped int64 carrying dollars.
type Cents int64

// Add returns a + b.
func (a Cents) Add(b Cents) Cents { return a + b }

// Sub returns a - b.
func (a Cents) Sub(b Cents) Cents { return a - b }

// Neg returns -a.
func (a Cents) Neg() Cents { return -a }

// IsZero reports whether a is exactly zero.
func (a Cents) IsZero() bool { return a == 0 }

// IsNegative reports whether a is less than zero, i.e. a credit, a refund, or an
// overpayment.
func (a Cents) IsNegative() bool { return a < 0 }

// Compare returns -1 if a < b, 0 if a == b and 1 if a > b, matching
// cmp.Compare's sign convention.
func (a Cents) Compare(b Cents) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
