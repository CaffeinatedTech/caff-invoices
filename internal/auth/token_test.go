package auth

import (
	"strings"
	"testing"
)

func TestTokensAreUniqueAndOpaque(t *testing.T) {
	seen := make(map[string]bool, 512)
	for i := 0; i < 512; i++ {
		tok, err := NewToken()
		if err != nil {
			t.Fatalf("NewToken() error = %v", err)
		}
		if seen[tok] {
			t.Fatalf("NewToken() repeated %q after %d draws", tok, i)
		}
		seen[tok] = true
		if len(tok) < 40 {
			t.Fatalf("token %q is only %d characters; 256 bits of base64url is 43", tok, len(tok))
		}
		for _, c := range tok {
			// Cookie-safe by construction: no '=' padding, no '/', no '+'.
			if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", c) {
				t.Fatalf("token %q contains %q, which is not cookie-safe base64url", tok, c)
			}
		}
	}
}

// TestHashTokenIsSHA256 is what makes a leaked database useless as a cookie jar.
func TestHashTokenIsSHA256(t *testing.T) {
	const token = "a-test-token"
	h := HashToken(token)
	if len(h) != 64 {
		t.Fatalf("HashToken() = %q, want 64 hex characters (the schema CHECKs this length)", h)
	}
	if HashToken(token) != h {
		t.Error("HashToken() is not deterministic")
	}
	if strings.Contains(h, token) {
		t.Error("HashToken() contains the token")
	}
}

func TestEqualToken(t *testing.T) {
	if !EqualToken("abc", "abc") {
		t.Error("EqualToken(same) = false")
	}
	for _, other := range []string{"", "abd", "abcd", "ab"} {
		if EqualToken("abc", other) {
			t.Errorf("EqualToken(\"abc\", %q) = true, want false", other)
		}
	}
}

func TestValidCSRFComparesHashes(t *testing.T) {
	token, err := NewCSRFToken()
	if err != nil {
		t.Fatalf("NewCSRFToken() error = %v", err)
	}
	stored := HashToken(token)

	if !ValidCSRF(stored, token) {
		t.Error("ValidCSRF() with the right token = false")
	}
	// Presenting the *hash* must not work: that is the shape of an attacker
	// reading the database and replaying what is in it.
	if ValidCSRF(stored, stored) {
		t.Error("ValidCSRF() accepted the stored hash as the token")
	}
	for _, wrong := range []string{"", "not-it", token + "x"} {
		if ValidCSRF(stored, wrong) {
			t.Errorf("ValidCSRF() with %q = true, want false", wrong)
		}
	}
	if ValidCSRF("", token) {
		t.Error("ValidCSRF() with no stored hash = true, want false")
	}
}

// TestRecoveryCodesAreDistinctAndHashed is F1.10's storage rule plus the practical
// one: eight codes that are all different, none containing a look-alike character
// that gets misread during the lockout they exist for.
func TestRecoveryCodesAreDistinctAndHashed(t *testing.T) {
	codes, hashes, err := NewRecoveryCodes(RecoveryCodeCount)
	if err != nil {
		t.Fatalf("NewRecoveryCodes() error = %v", err)
	}
	if len(codes) != RecoveryCodeCount || len(hashes) != RecoveryCodeCount {
		t.Fatalf("got %d codes and %d hashes, want %d of each", len(codes), len(hashes), RecoveryCodeCount)
	}
	seen := make(map[string]bool, len(codes))
	for i, code := range codes {
		if seen[code] {
			t.Fatalf("recovery code %q was issued twice", code)
		}
		seen[code] = true
		if len(hashes[i]) != 64 {
			t.Errorf("hash %d = %q, want 64 hex characters", i, hashes[i])
		}
		for _, bad := range []string{"0", "O", "1", "I", "L"} {
			if strings.Contains(code, bad) {
				t.Errorf("recovery code %q contains the look-alike character %q", code, bad)
			}
		}
		if !strings.Contains(code, "-") {
			t.Errorf("recovery code %q is not grouped, so it is harder to read aloud", code)
		}
		// The hash must match the normalised code, which is what the login path
		// computes from whatever the user typed.
		if HashToken(NormalizeRecoveryCode(code)) != hashes[i] {
			t.Errorf("hash %d does not correspond to its code", i)
		}
	}
}

func TestNormalizeRecoveryCode(t *testing.T) {
	tests := map[string]string{
		"ABCDE-FGHJK":  "ABCDEFGHJK",
		"abcde-fghjk":  "ABCDEFGHJK",
		" abcde fghjk": "ABCDEFGHJK",
		"ABCDE FGH-JK": "ABCDEFGHJK",
	}
	for in, want := range tests {
		if got := NormalizeRecoveryCode(in); got != want {
			t.Errorf("NormalizeRecoveryCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRecoveryCodeRejectsNonPositiveCount(t *testing.T) {
	for _, n := range []int{0, -1} {
		if _, _, err := NewRecoveryCodes(n); err == nil {
			t.Errorf("NewRecoveryCodes(%d) = nil error, want a refusal", n)
		}
	}
}

func TestSessionCookieNames(t *testing.T) {
	// F1.4: __Host- requires Secure, Path=/ and no Domain, so it can only be used
	// over https. The plain name exists for local development over http; that is
	// a real trade-off and it is confined to `secure == false`.
	if got := SessionCookieName(true); !strings.HasPrefix(got, "__Host-") {
		t.Errorf("SessionCookieName(true) = %q, want a __Host- prefix", got)
	}
	if got := SessionCookieName(false); strings.HasPrefix(got, "__Host-") {
		t.Errorf("SessionCookieName(false) = %q: a __Host- cookie would be refused by the browser over http", got)
	}
	if CSRFCookieName(true) == SessionCookieName(true) {
		t.Error("the CSRF cookie has the same name as the session cookie")
	}
}
