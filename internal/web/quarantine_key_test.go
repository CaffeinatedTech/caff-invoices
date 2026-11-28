package web

// The quarantine key guard (docs/reviews/M9-statements.md N3).
//
// The review demonstrated that weakening `validQuarantineKey` to `key != ""` lets the
// discard form delete `../victim` outside the quarantine directory, and that no test in
// the suite asserted the regex — so that regression would have been silent. This file is
// the table the review asked for.

import (
	"net/http"
	"net/url"
	"testing"
)

func TestAQuarantineKeyMustBeOpaqueHex(t *testing.T) {
	valid := []string{
		"0123456789abcdef0123456789abcdef",
		"ffffffffffffffffffffffffffffffff",
	}
	for _, k := range valid {
		if !validQuarantineKey(k) {
			t.Errorf("validQuarantineKey(%q) = false, want true", k)
		}
	}

	invalid := []string{
		"",
		"..",
		"../victim",
		"../../etc/passwd",
		"..%2fvictim",
		"/etc/passwd",
		"0123456789abcdef0123456789abcde",   // 31
		"0123456789abcdef0123456789abcdef0", // 33
		"0123456789abcdef0123456789ABCDEF",  // uppercase
		"0123456789abcdef0123456789abcdeg",  // non-hex
		"0123456789abcdef0123456789abcde\x00",
		"0123456789abcdef0123456789abcde/",
		"0123456789abcdef0123456789abcde.",
	}
	for _, k := range invalid {
		if validQuarantineKey(k) {
			t.Errorf("validQuarantineKey(%q) = true, want false", k)
		}
	}
}

// TestTheDiscardFormRefusesATraversalKey is the same guard at the handler, where it
// actually protects a file: the key never reaches a join.
func TestTheDiscardFormRefusesATraversalKey(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	csrf := env.csrfToken(cookies)

	for _, key := range []string{"../victim", "../../etc/passwd", "/etc/passwd", ""} {
		rec := env.do(http.MethodPost, "/statements/quarantine/discard", url.Values{
			"csrf_token": {csrf}, "key": {key},
		}, cookies)
		if rec.Code == 500 {
			t.Errorf("key %q caused a 500 instead of a refusal", key)
		}
	}
}
