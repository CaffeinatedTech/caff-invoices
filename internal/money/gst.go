package money

// GST is 10%, so the GST component of a GST-inclusive amount is exactly one
// eleventh of it (F5a, ADR-006).
const gstDivisor = 11

// GSTOfInclusive returns the GST component of a GST-inclusive amount: one
// eleventh of it, rounded half-up to the cent, halves away from zero.
//
// This is the only GST rounding in the application. The ex-GST amount is
// derived by subtraction (GSTExclusive), never by a second independent rounding,
// so GSTExclusive(t) + GSTOfInclusive(t) == t for every t — that identity is
// what an invoice's "subtotal + GST = total" line actually relies on, and doing
// it as two roundings of the same total breaks it by a cent.
//
// Overflow: the only arithmetic is a division by 11, so every int64 total is
// safe; there is no bound on the total beyond Cents itself.
//
// A credit note is symmetric: GSTOfInclusive(-t) == -GSTOfInclusive(t), so a
// reversal never gains or loses a cent.
func GSTOfInclusive(total Cents) Cents {
	return Cents(roundDivHalfUp(int64(total), gstDivisor))
}

// GSTExclusive returns the GST-exclusive amount of a GST-inclusive total. It is
// the complement of GSTOfInclusive, which is why it cannot double-round.
func GSTExclusive(total Cents) Cents {
	return total - GSTOfInclusive(total)
}

// GSTRateLabel is the rate as a document prints it.
const GSTRateLabel = "10%"
