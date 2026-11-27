package money

// roundDivHalfUp returns n/d rounded to the nearest integer, halves away from
// zero, for a positive divisor d.
//
// Away-from-zero rather than half-up-toward-+Inf is a decision, not an accident:
// a credit note is the exact negative of the charge it reverses, so
// roundDivHalfUp(-n, d) == -roundDivHalfUp(n, d) must hold or the same 5.5c
// would become 6c as a charge and -5c as a credit. Both are tested.
//
// Go's integer division truncates toward zero, so the remainder carries the sign
// of n and only the magnitude needs comparing.
func roundDivHalfUp(n, d int64) int64 {
	q, r := n/d, n%d
	switch {
	case r*2 >= d:
		q++
	case -r*2 >= d:
		q--
	}
	return q
}
