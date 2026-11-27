package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// TokenSize is 256 bits of entropy, the size F1.3/S5 ask for. It is not a
// tuning knob: a shorter session token is a brute-forceable one.
const TokenSize = 32

// ErrNoToken means crypto/rand failed. It is an error rather than a panic
// because a process that cannot generate a session token must refuse to log
// anyone in, not crash mid-request.
var ErrNoToken = errors.New("auth: could not generate a token")

// NewToken returns a fresh URL-safe opaque token from crypto/rand.
//
// base64url with no padding: it goes in a cookie and a hidden form field, so the
// character set matters, and RawURLEncoding is exactly the cookie-safe subset.
func NewToken() (string, error) {
	b := make([]byte, TokenSize)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("%w: %v", ErrNoToken, err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken returns the hex SHA-256 of a token. This is the only form ever
// stored (F1.3, ADR-005): a leaked database yields hashes, and a hash is not a
// replayable cookie.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// EqualToken compares two tokens in constant time. Comparing session tokens with
// == leaks a prefix match through timing, which is the difference between one
// guess and a search.
func EqualToken(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// SessionCookieName is the session cookie. The `__Host-` prefix requires
// Secure, Path=/ and no Domain, which is exactly the cookie this app sets when
// it is behind TLS (F1.4). It is chosen per request by the web layer, because a
// `__Host-` cookie cannot be set over plain http on localhost.
func SessionCookieName(secure bool) string {
	if secure {
		return "__Host-caff_session"
	}
	return "caff_session"
}

// CSRFCookieName is the companion double-submit cookie. It holds the token in
// the clear on purpose: it is not a server-side secret, it is proof that the
// request came from a page this browser rendered. The authority is the hash
// stored with the session row, and that is what is compared.
func CSRFCookieName(secure bool) string {
	if secure {
		return "__Host-caff_csrf"
	}
	return "caff_csrf"
}

// NewCSRFToken returns a fresh CSRF token. It is deliberately a different token
// from the session token: rotating one must not invalidate the other.
func NewCSRFToken() (string, error) { return NewToken() }

// ValidCSRF reports whether presented hashes to the stored hash. Both sides are
// hashed first, so the comparison is over fixed-length values and cannot leak
// the token's length or a prefix.
func ValidCSRF(storedHash, presented string) bool {
	if storedHash == "" || presented == "" {
		return false
	}
	got := HashToken(presented)
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash)) == 1
}

// RecoveryCodeCount is how many one-time codes an enrolment issues (F1.10).
const RecoveryCodeCount = 8

// recoveryAlphabet omits look-alike characters (0/O, 1/I/L) because these codes
// get printed, and a code read over the phone that is wrong is a support call
// during a lockout. 30 characters, 10 per group: ~49 bits per code, which is far
// more than a login form's rate limit allows to be guessed.
const recoveryAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// recoveryGroups and recoveryGroupLen shape a code as XXXXX-XXXXX.
const (
	recoveryGroups   = 2
	recoveryGroupLen = 5
)

// NewRecoveryCodes returns n plaintext codes and their hashes, in the same
// order. The plaintext is shown once and never stored (F1.10); the hash column
// is what survives, exactly like a password.
func NewRecoveryCodes(n int) (codes []string, hashes []string, err error) {
	if n <= 0 {
		return nil, nil, fmt.Errorf("auth: recovery code count must be positive, got %d", n)
	}
	codes = make([]string, n)
	hashes = make([]string, n)
	for i := range codes {
		code, err := newRecoveryCode()
		if err != nil {
			return nil, nil, err
		}
		codes[i] = code
		hashes[i] = HashToken(NormalizeRecoveryCode(code))
	}
	return codes, hashes, nil
}

func newRecoveryCode() (string, error) {
	buf := make([]byte, recoveryGroups*recoveryGroupLen)
	// Rejection-free sampling: 30 does not divide 256, so a byte is only used
	// when it falls in the unbiased range. The alternative (modulo) quietly
	// favours the first 16 letters of the alphabet.
	const unbiased = 256 - (256 % len(recoveryAlphabet))
	groups := make([]string, recoveryGroups)
	for g := 0; g < recoveryGroups; g++ {
		out := make([]byte, recoveryGroupLen)
		for i := 0; i < recoveryGroupLen; {
			if _, err := rand.Read(buf[:]); err != nil {
				return "", fmt.Errorf("%w: %v", ErrNoToken, err)
			}
			for _, b := range buf[:] {
				if int(b) >= unbiased {
					continue
				}
				out[i] = recoveryAlphabet[int(b)%len(recoveryAlphabet)]
				i++
				if i == recoveryGroupLen {
					break
				}
			}
		}
		groups[g] = string(out)
	}
	return strings.Join(groups, "-"), nil
}

// NormalizeRecoveryCode folds the shapes a person actually types into the one
// form that is hashed: uppercase, no spaces or hyphens. Without this a correct
// code pasted with its hyphen would be rejected, which reads as a lost code.
func NormalizeRecoveryCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	return strings.NewReplacer("-", "", " ", "").Replace(code)
}
