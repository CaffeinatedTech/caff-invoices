package money

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Parse reads a user-entered Australian dollar amount and returns exact cents.
//
// Accepted: an optional sign, an optional "$", grouped thousands ("1,234.56"),
// and zero, one or two decimal places. Anything else is an error rather than a
// silent reinterpretation — in particular three decimal places is rejected
// instead of rounded, because "10.005" typed by a human is a typo, not a
// request to round. No float is involved: the digits are accumulated as an
// integer one decimal at a time, with an overflow check.
func Parse(s string) (Cents, error) {
	in := strings.TrimSpace(s)
	orig := in
	if in == "" {
		return 0, errors.New("money: empty amount")
	}

	neg, err := scanSign(&in)
	if err != nil {
		return 0, fmt.Errorf("money: %q: %w", orig, err)
	}
	in = strings.TrimPrefix(in, "$")

	whole, frac := in, ""
	if i := strings.IndexByte(in, '.'); i >= 0 {
		whole, frac = in[:i], in[i+1:]
	}
	if whole != "" {
		digits, err := ungroup(whole)
		if err != nil {
			return 0, fmt.Errorf("money: %q: %w", orig, err)
		}
		whole = digits
	}
	if whole == "" && frac == "" {
		return 0, fmt.Errorf("money: %q has no digits", orig)
	}

	cents, err := scaleDecimal(whole, frac, 2)
	if err != nil {
		return 0, fmt.Errorf("money: %q: %w", orig, err)
	}
	return Cents(withSign(cents, neg)), nil
}

// ungroup validates the thousands grouping of the whole-dollar digits and
// returns them without separators: the first group is one to three digits and
// every later group is exactly three, so "1,234" and "1234" are both accepted
// and "1,23" is not. Grouping is a display convention, not a value, so accepting
// a malformed one would mean silently reinterpreting a typed amount.
func ungroup(whole string) (string, error) {
	groups := strings.Split(whole, ",")
	if len(groups) > 1 {
		if len(groups[0]) < 1 || len(groups[0]) > 3 {
			return "", fmt.Errorf("misplaced thousands separator in %q", whole)
		}
		for _, g := range groups[1:] {
			if len(g) != 3 {
				return "", fmt.Errorf("misplaced thousands separator in %q", whole)
			}
		}
	}
	for _, g := range groups {
		for i := 0; i < len(g); i++ {
			if g[i] < '0' || g[i] > '9' {
				return "", fmt.Errorf("unexpected character %q", g[i])
			}
		}
	}
	return strings.Join(groups, ""), nil
}

// scanSign strips an optional sign from in place and reports whether it was
// negative.
func scanSign(s *string) (bool, error) {
	if *s == "" {
		return false, errors.New("empty")
	}
	switch (*s)[0] {
	case '-':
		*s = (*s)[1:]
		return true, nil
	case '+':
		*s = (*s)[1:]
		return false, nil
	}
	return false, nil
}

// scaleDecimal returns the digits whole.frac as an integer scaled by 10^places.
// It rejects more fractional digits than `places` rather than rounding them,
// and rejects an empty string. This is the one decimal parser in the package;
// Parse and ParseQuantity differ only in the scale they ask for.
func scaleDecimal(whole, frac string, places int) (int64, error) {
	if whole == "" && frac == "" {
		return 0, errors.New("no digits")
	}
	if len(frac) > places {
		return 0, fmt.Errorf("more than %d decimal places", places)
	}
	for len(frac) < places {
		frac += "0"
	}

	var acc int64
	for _, part := range []string{whole, frac} {
		for i := 0; i < len(part); i++ {
			d := int64(part[i] - '0')
			if part[i] < '0' || part[i] > '9' {
				return 0, fmt.Errorf("unexpected character %q", part[i])
			}
			if acc > (math.MaxInt64-d)/10 {
				return 0, errors.New("out of range")
			}
			acc = acc*10 + d
		}
	}
	return acc, nil
}

// withSign applies a parsed sign to a magnitude.
func withSign(n int64, neg bool) int64 {
	if neg {
		return -n
	}
	return n
}
