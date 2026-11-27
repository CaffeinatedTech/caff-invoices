package auth

import (
	"strings"
	"testing"
	"time"
)

// knownSecret is RFC 6238's SHA-1 test seed ("12345678901234567890" in ASCII,
// base32). Using the RFC's own vector rather than a generated secret is the point:
// if the implementation ever drifts from the standard, every authenticator app
// stops agreeing and the owner is locked out.
const knownSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// TestTOTPMatchesRFC6238Vectors is the interoperability check. The RFC prints
// 8-digit codes; this app uses 6, so each vector is the RFC value mod 10^6 — which
// is exactly what every 6-digit implementation does.
func TestTOTPMatchesRFC6238Vectors(t *testing.T) {
	tests := []struct {
		unix int64
		want string
	}{
		// RFC 6238 Appendix B, SHA-1 column, last six digits.
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, tc := range tests {
		step := TOTPStep(time.Unix(tc.unix, 0))
		got, err := TOTPCode(knownSecret, step)
		if err != nil {
			t.Fatalf("TOTPCode(t=%d) error = %v", tc.unix, err)
		}
		if got != tc.want {
			t.Errorf("TOTPCode(t=%d) = %s, want %s", tc.unix, got, tc.want)
		}
	}
}

// TestTOTPLengthAndFormat keeps the code the shape an authenticator shows: six
// digits, zero padded. "5924" instead of "005924" is a login failure that looks
// like a wrong code.
func TestTOTPLengthAndFormat(t *testing.T) {
	for step := int64(0); step < 64; step++ {
		code, err := TOTPCode(knownSecret, step)
		if err != nil {
			t.Fatalf("TOTPCode(step=%d) error = %v", step, err)
		}
		if len(code) != 6 {
			t.Fatalf("code for step %d = %q, want 6 digits", step, code)
		}
		for _, c := range code {
			if c < '0' || c > '9' {
				t.Fatalf("code for step %d = %q, want digits only", step, code)
			}
		}
	}
}

func TestVerifyTOTPAcceptsTheDriftWindow(t *testing.T) {
	now := time.Unix(1234567890, 0)
	currentStep := TOTPStep(now)

	for _, delta := range []int64{-1, 0, 1} {
		code, err := TOTPCode(knownSecret, currentStep+delta)
		if err != nil {
			t.Fatalf("TOTPCode() error = %v", err)
		}
		res, err := VerifyTOTP(knownSecret, code, now, 0)
		if err != nil {
			t.Fatalf("VerifyTOTP(drift %+d) error = %v", delta, err)
		}
		if !res.OK {
			t.Errorf("VerifyTOTP(drift %+d) = not ok, want ok: ±1 step is the documented tolerance", delta)
		}
	}
}

func TestVerifyTOTPRejectsOutsideTheDriftWindow(t *testing.T) {
	now := time.Unix(1234567890, 0)
	currentStep := TOTPStep(now)

	for _, delta := range []int64{-2, 2, -10, 10} {
		code, err := TOTPCode(knownSecret, currentStep+delta)
		if err != nil {
			t.Fatalf("TOTPCode() error = %v", err)
		}
		res, err := VerifyTOTP(knownSecret, code, now, 0)
		if err != nil {
			t.Fatalf("VerifyTOTP(drift %+d) error = %v", delta, err)
		}
		if res.OK {
			t.Errorf("VerifyTOTP(drift %+d) = ok, want rejected: outside ±1 step", delta)
		}
	}
}

// TestVerifyTOTPRejectsReplay is the attack the review is asked to attempt: the
// same six digits, observed once, retried inside the window. Without the step
// guard a sniffed code is a second login.
func TestVerifyTOTPRejectsReplay(t *testing.T) {
	now := time.Unix(1234567890, 0)
	step := TOTPStep(now)
	code, err := TOTPCode(knownSecret, step)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}

	first, err := VerifyTOTP(knownSecret, code, now, 0)
	if err != nil || !first.OK {
		t.Fatalf("first VerifyTOTP() = %+v, %v; want ok", first, err)
	}

	second, err := VerifyTOTP(knownSecret, code, now, first.Step)
	if err != nil {
		t.Fatalf("second VerifyTOTP() error = %v", err)
	}
	if second.OK {
		t.Error("the same TOTP code was accepted twice within its step: replay guard is not working")
	}
	if !second.Replayed {
		t.Error("second VerifyTOTP() did not report Replayed, so a replay is indistinguishable from a wrong code in the log")
	}

	// A code from the *previous* step is still a replay once that step is used.
	prevCode, err := TOTPCode(knownSecret, step-1)
	if err != nil {
		t.Fatalf("TOTPCode(prev) error = %v", err)
	}
	if res, err := VerifyTOTP(knownSecret, prevCode, now, first.Step); err != nil || res.OK {
		t.Errorf("a code for an already-consumed earlier step was accepted (%+v, %v), want a replay refusal", res, err)
	}

	// And the next step still works, so the guard is not a permanent lockout.
	nextCode, err := TOTPCode(knownSecret, step+1)
	if err != nil {
		t.Fatalf("TOTPCode(next) error = %v", err)
	}
	if res, err := VerifyTOTP(knownSecret, nextCode, now, first.Step); err != nil || !res.OK {
		t.Errorf("the next step's code was refused (%+v, %v) after one login, want it accepted", res, err)
	}
}

func TestVerifyTOTPRejectsMalformedInput(t *testing.T) {
	now := time.Unix(1234567890, 0)
	for _, code := range []string{"", "12345", "1234567", "abcdef", "12 34 56", "１２３４５６"} {
		res, err := VerifyTOTP(knownSecret, code, now, 0)
		if err != nil {
			t.Errorf("VerifyTOTP(%q) error = %v, want no error for a well-formed refusal", code, err)
		}
		if res.OK {
			t.Errorf("VerifyTOTP(%q) = ok, want rejected", code)
		}
	}
}

func TestTOTPSecretFormatsAreAccepted(t *testing.T) {
	// A person pastes the secret the way their app shows it: sometimes grouped
	// with spaces, sometimes lower case. All of those must be the same secret.
	now := time.Unix(1234567890, 0)
	step := TOTPStep(now)
	code, err := TOTPCode(knownSecret, step)
	if err != nil {
		t.Fatalf("TOTPCode() error = %v", err)
	}
	variants := []string{
		knownSecret,
		strings.ToLower(knownSecret),
		knownSecret[:4] + " " + knownSecret[4:],
		"  " + knownSecret + "  ",
	}
	for _, secret := range variants {
		if res, err := VerifyTOTP(secret, code, now, 0); err != nil || !res.OK {
			t.Errorf("VerifyTOTP(secret=%q) = %+v, %v; want ok", secret, res, err)
		}
	}
}

func TestTOTPURIIsScannable(t *testing.T) {
	uri := TOTPURI("Acme Welding", "owner", knownSecret)
	for _, want := range []string{
		"otpauth://totp/",
		"secret=" + knownSecret,
		"algorithm=SHA1",
		"digits=6",
		"period=30",
	} {
		if !strings.Contains(uri, want) {
			t.Errorf("TOTPURI() = %q, want it to contain %q", uri, want)
		}
	}
	// The display name has a space in it; url.QueryEscape would emit "+", which
	// some authenticators render literally, so it must be %20.
	if !strings.Contains(uri, "Acme%20Welding") {
		t.Errorf("TOTPURI() = %q, want the issuer space percent-encoded as %%20", uri)
	}
	if strings.ContainsAny(uri, " \t\n") {
		t.Errorf("TOTPURI() = %q, want no whitespace in a URI", uri)
	}
}

func TestNewTOTPSecretIsBase32AndUnique(t *testing.T) {
	seen := make(map[string]bool, 32)
	for i := 0; i < 32; i++ {
		s, err := NewTOTPSecret()
		if err != nil {
			t.Fatalf("NewTOTPSecret() error = %v", err)
		}
		if seen[s] {
			t.Fatalf("NewTOTPSecret() repeated %q", s)
		}
		seen[s] = true
		if len(s) != 32 {
			t.Fatalf("secret %q is %d characters, want 32 (160 bits, no padding)", s, len(s))
		}
		if _, err := TOTPCode(s, 1); err != nil {
			t.Fatalf("TOTPCode() on a generated secret error = %v", err)
		}
	}
}

func TestTOTPSecretErrorDoesNotEchoTheSecret(t *testing.T) {
	const secret = "NOT*VALID*BASE32"
	_, err := TOTPCode(secret, 1)
	if err == nil {
		t.Fatal("TOTPCode() on an invalid secret = nil error, want a refusal")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("the error echoes the TOTP secret: %v", err)
	}
}

// TestTOTPStepIsThirtySeconds pins the period the RFC vector tests assume.
func TestTOTPStepIsThirtySeconds(t *testing.T) {
	// Step-aligned, so "29 seconds in" is 29 seconds into this step rather than
	// straddling a boundary. 1e9 is not divisible by 30; 1e9+20 is.
	base := time.Unix(1_000_000_020, 0)
	step := TOTPStep(base)
	if same := TOTPStep(base.Add(29 * time.Second)); same != step {
		t.Errorf("step changed 29s into a period: %d -> %d", step, same)
	}
	if next := TOTPStep(base.Add(30 * time.Second)); next != step+1 {
		t.Errorf("step after 30s = %d, want %d", next, step+1)
	}
}
