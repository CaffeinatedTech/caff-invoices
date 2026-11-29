package money

import (
	"math"
	"strconv"
)

// FromDollars returns n whole dollars in cents. It exists so call sites can say
// money.FromDollars(14) rather than counting zeros.
//
// It panics on a value whose ×100 would wrap. This is a constructor for
// programmer-supplied figures and test fixtures, not a trust boundary — user
// input goes through Parse — so a wrap here is a bug in the program, and silently
// producing a small or negative amount from a large literal is the kind of bug
// that surfaces as a wrong total on a real invoice.
func FromDollars(n int64) Cents {
	if n > math.MaxInt64/100 || n < math.MinInt64/100 {
		panic("money: FromDollars argument out of range")
	}
	return Cents(n * 100)
}

// Format renders the amount the way an Australian invoice prints it:
// "$1,234.56", and "-$1,234.56" for a credit. Cents are always shown, because
// "$1,234.5" on a legal document looks like a mistake.
func (c Cents) Format() string {
	mag, frac := splitCents(c)
	if c < 0 {
		return "-$" + groupThousands(mag) + "." + frac
	}
	return "$" + groupThousands(mag) + "." + frac
}

// FormatSigned renders the amount with an explicit "+" for zero and positive
// values: "+$1,234.56", "-$1,234.56". A profit-and-loss column needs the sign
// on every row, including a positive one, or the reader has to infer it.
func (c Cents) FormatSigned() string {
	if c < 0 {
		return c.Format()
	}
	return "+" + c.Format()
}

// FormatInput renders the amount as a form value: plain "110.00", with a leading
// "-" for a credit and no currency symbol or thousands separators.
//
// It exists because Format is what a document prints and Parse is what a form accepts,
// and a value rendered back into an <input> should be the plainest spelling of itself
// rather than one the parser merely tolerates. Zero is "0.00", never "": in a price
// field a zero is a statement (this item is free) where a blank reads as "not filled in".
func (c Cents) FormatInput() string {
	mag, frac := splitCents(c)
	s := strconv.FormatUint(mag, 10) + "." + frac
	if c < 0 {
		return "-" + s
	}
	return s
}

// splitCents returns the whole dollars and the two cent digits of |c|. The
// magnitude is computed in uint64 so that the most negative Cents still
// formats: negating it in int64 would overflow.
func splitCents(c Cents) (dollars uint64, cents string) {
	mag := uint64(c)
	if c < 0 {
		mag = uint64(-(c + 1)) + 1
	}
	cents = strconv.FormatUint(mag%100, 10)
	if len(cents) == 1 {
		cents = "0" + cents
	}
	return mag / 100, cents
}

// groupThousands inserts "," every three digits from the right.
func groupThousands(n uint64) string {
	s := strconv.FormatUint(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b []byte
	lead := len(s) % 3
	if lead > 0 {
		b = append(b, s[:lead]...)
	}
	for i := lead; i < len(s); i += 3 {
		if len(b) > 0 {
			b = append(b, ',')
		}
		b = append(b, s[i:i+3]...)
	}
	return string(b)
}
