package auth

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// MinimumPasswordLength is characters, not bytes: a passphrase typed in a
// non-Latin script must not be rejected for being "8 bytes short".
//
// Length is the only rule enforced. Composition rules ("one digit, one symbol")
// measurably push people to Password1! shapes; a long passphrase is stronger and
// this is a single-user app with a rate-limited login and an optional second
// factor.
const MinimumPasswordLength = 12

// ErrWeakPassword is returned by ValidatePasswordStrength.
var ErrWeakPassword = errors.New("auth: password is too weak")

// ValidatePasswordStrength rejects what cannot be a real password. It is called
// by bootstrap and by change-password, never by login: an existing weak password
// must still be able to sign in so it can be changed.
func ValidatePasswordStrength(password string) error {
	n := utf8.RuneCountInString(password)
	if n < MinimumPasswordLength {
		return fmt.Errorf("%w: use at least %d characters (this one is %d)", ErrWeakPassword, MinimumPasswordLength, n)
	}
	// A password of one repeated character satisfies a length rule and nothing
	// else. This is a cheap check, not a strength meter.
	if allSameRune([]rune(password)) {
		return fmt.Errorf("%w: it is the same character repeated", ErrWeakPassword)
	}
	return nil
}

// allSameRune reports whether every character is identical.
//
// It is rune-based on purpose: iterating bytes would call "ééééé" (two bytes per
// character) "not all the same" and let the cheapest possible password through a
// check whose whole job is to catch it.
func allSameRune(runes []rune) bool {
	for i := 1; i < len(runes); i++ {
		if runes[i] != runes[0] {
			return false
		}
	}
	return true
}
