package auth

import (
	"strings"
	"testing"
)

// cheapParams is the real algorithm at a test-friendly cost. The parameters are
// not the thing under test in most cases, and 64 MiB per hash makes the package
// tests allocate gigabytes for no extra assurance.
var cheapParams = Params{MemoryKiB: MinimumParams.MemoryKiB, Time: MinimumParams.Time, Parallelism: MinimumParams.Parallelism}

func TestHashAndVerifyRoundTrip(t *testing.T) {
	for _, password := range []string{
		"correct horse battery staple",
		"p@ssw0rd with spaces",
		"ünïcødé passphrase ✓",
		strings.Repeat("a", 200),
	} {
		encoded, err := Hash(password, cheapParams)
		if err != nil {
			t.Fatalf("Hash(%q) error = %v", password, err)
		}
		if !strings.HasPrefix(encoded, "$argon2id$v=19$") {
			t.Errorf("Hash(%q) = %q, want an argon2id PHC string", password, encoded)
		}
		ok, needsRehash, err := Verify(password, encoded, cheapParams)
		if err != nil {
			t.Fatalf("Verify(%q) error = %v", password, err)
		}
		if !ok {
			t.Errorf("Verify(%q) = false, want true", password)
		}
		if needsRehash {
			t.Errorf("Verify(%q) needsRehash = true, want false at the same parameters", password)
		}
	}
}

// TestHashIsSaltedPerCall is the property that stops a rainbow table from being
// useful: the same password hashed twice must not produce the same string.
func TestHashIsSaltedPerCall(t *testing.T) {
	a, err := Hash("correct horse battery staple", cheapParams)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	b, err := Hash("correct horse battery staple", cheapParams)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	if a == b {
		t.Fatal("hashing the same password twice produced identical strings: no per-hash salt")
	}
	if ok, _, err := Verify("correct horse battery staple", b, cheapParams); err != nil || !ok {
		t.Errorf("Verify() against the second hash = %v, %v; want true, nil", ok, err)
	}
}

func TestVerifyRejectsTheWrongPassword(t *testing.T) {
	encoded, err := Hash("correct horse battery staple", cheapParams)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	for _, wrong := range []string{"", "correct horse battery stapl", "Correct horse battery staple", "correct horse battery staple "} {
		ok, _, err := Verify(wrong, encoded, cheapParams)
		if err != nil {
			t.Fatalf("Verify(%q) error = %v", wrong, err)
		}
		if ok {
			t.Errorf("Verify(%q) = true, want false", wrong)
		}
	}
}

// TestVerifyDetectsWeakerParameters is F1.2's rehash trigger: a hash stored with
// lower cost must still verify, and must report that it needs rehashing.
func TestVerifyDetectsWeakerParameters(t *testing.T) {
	old := Params{MemoryKiB: MinimumParams.MemoryKiB, Time: MinimumParams.Time, Parallelism: MinimumParams.Parallelism}
	encoded, err := Hash("a long enough passphrase", old)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}

	stronger := Params{MemoryKiB: old.MemoryKiB * 2, Time: old.Time, Parallelism: old.Parallelism}
	ok, needsRehash, err := Verify("a long enough passphrase", encoded, stronger)
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if !ok {
		t.Fatal("Verify() with stronger configured parameters = false, want the old hash still accepted")
	}
	if !needsRehash {
		t.Error("needsRehash = false, want true for a hash weaker than the configured parameters")
	}

	// The reverse must not ask for a "rehash" that would weaken the hash.
	weaker := Params{MemoryKiB: old.MemoryKiB, Time: old.Time, Parallelism: old.Parallelism}
	if _, needs, err := Verify("a long enough passphrase", encoded, weaker); err != nil || needs {
		t.Errorf("needsRehash at equal parameters = %v, %v; want false, nil", needs, err)
	}
}

// TestVerifyRejectsMalformedHashes keeps corruption from looking like a wrong
// password: an unparseable stored hash is an error, and a login must not be able
// to panic on one.
func TestVerifyRejectsMalformedHashes(t *testing.T) {
	for _, encoded := range []string{
		"",
		"not a hash",
		"$argon2i$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
		"$argon2id$v=99$m=65536,t=3,p=2$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=zero,t=3,p=2$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=65536,t=3,p=2$!!!$aGFzaA",
		"$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$",
		// Absurd cost: a tampered row must not ask for a 2 GiB allocation.
		"$argon2id$v=19$m=999999999,t=3,p=2$c2FsdA$aGFzaA",
	} {
		ok, _, err := Verify("whatever", encoded, cheapParams)
		if ok {
			t.Errorf("Verify() on %q = true, want false", encoded)
		}
		if err == nil {
			t.Errorf("Verify() on %q = nil error, want it to report a malformed hash", encoded)
		}
	}
}

func TestHashRefusesWeakParametersAndEmptyPassword(t *testing.T) {
	if _, err := Hash("a long enough passphrase", Params{MemoryKiB: 1024, Time: 1, Parallelism: 1}); err == nil {
		t.Error("Hash() with weak parameters = nil error, want a refusal")
	}
	if _, err := Hash("", cheapParams); err == nil {
		t.Error("Hash(\"\") = nil error, want a refusal to hash an empty password")
	}
}

// TestParamsOfReportsTheStoredCost is what the settings page uses to show what
// the stored hash actually costs, without exposing it.
func TestParamsOfReportsTheStoredCost(t *testing.T) {
	p := Params{MemoryKiB: 32768, Time: 4, Parallelism: 3}
	encoded, err := Hash("a long enough passphrase", p)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}
	got, err := ParamsOf(encoded)
	if err != nil {
		t.Fatalf("ParamsOf() error = %v", err)
	}
	if got != p {
		t.Errorf("ParamsOf() = %+v, want %+v", got, p)
	}
	if s := got.String(); s != "m=32768,t=4,p=3" {
		t.Errorf("Params.String() = %q, want the PHC field shape", s)
	}
}

// TestPasswordStrength is the boundary in one place: length in characters, and a
// repeated character is not a password.
func TestPasswordStrength(t *testing.T) {
	tests := []struct {
		password string
		ok       bool
	}{
		{"short", false},
		{"elevenchars", false},
		{"twelve chars", true},
		{"a much longer passphrase with spaces", true},
		{"éééééééééééé", false}, // 12 runes, but the same character
		{"éééééééééééa", true},  // 12 runes, not all the same
		{strings.Repeat("a", 40), false},
		{strings.Repeat("a", 39) + "b", true},
	}
	for _, tc := range tests {
		err := ValidatePasswordStrength(tc.password)
		if tc.ok && err != nil {
			t.Errorf("ValidatePasswordStrength(%q) = %v, want nil", tc.password, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("ValidatePasswordStrength(%q) = nil, want a refusal", tc.password)
		}
		if err != nil && strings.Contains(err.Error(), tc.password) && len(tc.password) > 4 {
			t.Errorf("the error echoes the password: %v", err)
		}
	}
}
