package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

// TOTP parameters. S4 fixes them: RFC 6238, SHA-1, 6 digits, 30-second period,
// ±1 step of drift. They are constants rather than configuration because a user
// who could change them could weaken them, and every authenticator app on earth
// defaults to exactly these.
const (
	totpDigits = 6
	totpPeriod = 30 * time.Second
	totpSkew   = 1
	// totpSecretSize is 160 bits: the RFC 4226 recommendation, and what every
	// authenticator accepts. Longer secrets get truncated or refused by some
	// apps, which is a lockout.
	totpSecretSize = 20
)

// totpEncoding is uppercase base32 without padding — the form in an otpauth://
// URI and therefore the form every app shows and accepts.
var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a fresh base32 secret for enrolment.
func NewTOTPSecret() (string, error) {
	b := make([]byte, totpSecretSize)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("%w: %v", ErrNoToken, err)
	}
	return totpEncoding.EncodeToString(b), nil
}

// TOTPURI renders the otpauth:// URI that a QR code encodes (F1.10). The label
// is issuer:account, both escaped, so an issuer with a space or a colon does not
// produce a URI that apps disagree about.
func TOTPURI(issuer, account, secret string) string {
	label := escapeLabel(issuer) + ":" + escapeLabel(account)
	return "otpauth://totp/" + label +
		"?secret=" + secret +
		"&issuer=" + escapeLabel(issuer) +
		"&algorithm=SHA1&digits=6&period=30"
}

// escapeLabel percent-escapes the characters that matter for an otpauth label.
// url.QueryEscape would also turn a space into "+", which some authenticators
// render literally.
func escapeLabel(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c == ':' || c == '/' || c == '?' || c == '&' || c == '=' || c == '%' || c == ' ' || c == '@':
			b.WriteString("%" + strings.ToUpper(fmt.Sprintf("%02x", c)))
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// TOTPStep is the 30-second counter for an instant. It is exported because the
// replay guard stores it and a test sets it.
func TOTPStep(t time.Time) int64 { return t.Unix() / int64(totpPeriod/time.Second) }

// TOTPCode computes the code for a secret at a given step. It is a separate
// function from Verify so a test can generate the code a real app would show
// without ever accepting a code.
func TOTPCode(secret string, step int64) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))

	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	// RFC 4226 §5.3 dynamic truncation.
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	mod := uint32(1)
	for i := 0; i < totpDigits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", totpDigits, value%mod), nil
}

// decodeTOTPSecret accepts the secret as an authenticator shows it: base32,
// upper case, hyphens and spaces ignored. A pasted grouped secret that was
// rejected would look like a wrong secret.
func decodeTOTPSecret(secret string) ([]byte, error) {
	clean := strings.ToUpper(strings.TrimSpace(secret))
	clean = strings.NewReplacer(" ", "", "-", "").Replace(clean)
	if clean == "" {
		return nil, fmt.Errorf("auth: empty TOTP secret")
	}
	key, err := totpEncoding.DecodeString(clean)
	if err != nil {
		// Never echo the secret: it is a credential (S3).
		return nil, fmt.Errorf("auth: TOTP secret is not valid base32")
	}
	return key, nil
}

// TOTPResult reports the outcome of a verification attempt.
type TOTPResult struct {
	// OK reports that the code matched within the drift window and had not been
	// used before.
	OK bool
	// Step is the counter the matched code belonged to. The caller persists it
	// as the replay guard; it is meaningless when OK is false.
	Step int64
	// Replayed reports that the code was correct for a step at or before the
	// last accepted one. This is a distinct outcome from a wrong code because
	// it is the shape of an intercepted code being retried (F1.10).
	Replayed bool
}

// VerifyTOTP checks code against secret at time now, honouring ±1 step of drift
// and rejecting a step that has already been used.
//
// lastStep is the step of the last accepted code, or 0 for "never accepted". The
// guard is why the step is returned: a code valid for step N must not be
// accepted again once N has been consumed, which is the whole difference between
// TOTP and a static password (the reviewer is asked to attack exactly this).
func VerifyTOTP(secret, code string, now time.Time, lastStep int64) (TOTPResult, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return TOTPResult{}, nil
	}
	// A code of the wrong length cannot match; comparing anyway would be a
	// wasted HMAC per attempt, which is a cheap way to make the rate limit
	// less useful.
	if len(code) != totpDigits {
		return TOTPResult{}, nil
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return TOTPResult{}, nil
		}
	}

	current := TOTPStep(now)
	// A matched step at or below lastStep is a replay. The check is done inside
	// the loop so a correct code for an already-used step is reported as
	// Replayed rather than as simply invalid — the caller logs the difference.
	for delta := int64(-totpSkew); delta <= totpSkew; delta++ {
		step := current + delta
		if step < 0 {
			continue
		}
		want, err := TOTPCode(secret, step)
		if err != nil {
			return TOTPResult{}, err
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) != 1 {
			continue
		}
		if lastStep != 0 && step <= lastStep {
			return TOTPResult{Replayed: true, Step: step}, nil
		}
		return TOTPResult{OK: true, Step: step}, nil
	}
	return TOTPResult{}, nil
}
