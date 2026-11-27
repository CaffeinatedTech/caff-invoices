// Package auth is the authentication logic that is not HTTP and not SQL:
// password hashing, opaque tokens, TOTP, recovery codes, the login backoff
// policy, and the one Service that composes them.
//
// It deliberately has no template and no *http.Request: this is the part of the
// security surface that can be tested without a socket, which is where the
// interesting mistakes live (a comparison that is not constant-time, a TOTP code
// accepted twice, a backoff that resets on the wrong event).
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2" // stdlib has no Argon2; S4 requires Argon2id.
)

// DefaultParams is the Argon2id cost used when nothing overrides it. These are
// the RFC 9106 recommended "second" option (19 MiB) raised to 64 MiB, which is
// what a single-user login form can afford: one verification per login, not a
// server-side fleet of them.
var DefaultParams = Params{MemoryKiB: 64 * 1024, Time: 3, Parallelism: 2}

// MinimumParams is the floor config.Load enforces. Below this a stolen hash is
// cheap to attack, so it is a startup error rather than a comment.
var MinimumParams = Params{MemoryKiB: 19 * 1024, Time: 2, Parallelism: 1}

// Params are the Argon2id cost parameters (F1.2). They are part of every stored
// hash, so raising them is safe: existing hashes keep verifying and are rehashed
// on the next successful login.
type Params struct {
	MemoryKiB   uint32
	Time        uint32
	Parallelism uint8
}

// Validate rejects parameters too weak to be worth calling a password hash.
func (p Params) Validate() error {
	switch {
	case p.MemoryKiB < MinimumParams.MemoryKiB:
		return fmt.Errorf("argon2id memory must be at least %d KiB, got %d", MinimumParams.MemoryKiB, p.MemoryKiB)
	case p.Time < MinimumParams.Time:
		return fmt.Errorf("argon2id time must be at least %d, got %d", MinimumParams.Time, p.Time)
	case p.Parallelism < MinimumParams.Parallelism:
		return fmt.Errorf("argon2id parallelism must be at least %d, got %d", MinimumParams.Parallelism, p.Parallelism)
	}
	return nil
}

const (
	argonVersion = argon2.Version
	// argonSaltSize is 16 bytes: generous for a per-hash salt, and what the PHC
	// string in the database is sized against.
	argonSaltSize = 16
	argonKeySize  = 32
)

// ErrInvalidHash means the stored value is not a PHC Argon2id string. It is a
// corruption or a migration bug, never a wrong password, so the two are kept
// distinct and the wrong-password path never returns it.
var ErrInvalidHash = errors.New("auth: stored password hash is not an argon2id PHC string")

// Hash returns the PHC string for password:
//
//	$argon2id$v=19$m=65536,t=3,p=2$<base64 salt>$<base64 key>
//
// The parameters travel with the hash, which is what makes rehash-on-login
// possible without a second table and without guessing what a 2024 hash used.
func Hash(password string, p Params) (string, error) {
	if err := p.Validate(); err != nil {
		return "", fmt.Errorf("auth: %w", err)
	}
	if password == "" {
		return "", errors.New("auth: refusing to hash an empty password")
	}
	salt := make([]byte, argonSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Parallelism, argonKeySize)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argonVersion, p.MemoryKiB, p.Time, p.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// Verify checks password against an encoded hash.
//
// It returns whether the password matched and whether the stored parameters are
// weaker than want, so the caller can rehash on success (F1.2). A malformed
// stored hash is an error, not a failed login: masking corruption as "wrong
// password" would leave the owner locked out with no explanation.
func Verify(password, encoded string, want Params) (ok bool, needsRehash bool, err error) {
	p, salt, key, err := decodeHash(encoded)
	if err != nil {
		return false, false, err
	}
	got := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Parallelism, uint32(len(key)))
	// constant-time compare (S4-adjacent: a byte-at-a-time compare leaks how much
	// of the hash matched, which is enough to forge one with enough attempts).
	if subtle.ConstantTimeCompare(got, key) != 1 {
		return false, false, nil
	}
	weaker := p.MemoryKiB < want.MemoryKiB || p.Time < want.Time || p.Parallelism < want.Parallelism
	return true, weaker, nil
}

// decodeHash parses the PHC string. Every field is length-checked before use so
// a truncated stored value cannot turn into a panic on a login path.
func decodeHash(encoded string) (Params, []byte, []byte, error) {
	// $argon2id$v=19$m=65536,t=3,p=2$salt$key
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return Params{}, nil, nil, ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argonVersion {
		return Params{}, nil, nil, ErrInvalidHash
	}

	var p Params
	var m, t, par int
	if n, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &par); err != nil || n != 3 {
		return Params{}, nil, nil, ErrInvalidHash
	}
	if m < 8 || t < 1 || par < 1 || m > 1<<21 || t > 64 || par > 64 {
		// Bounded so a tampered row cannot ask for an allocation that takes the
		// process down; a hash with absurd parameters is corruption, not a login.
		return Params{}, nil, nil, ErrInvalidHash
	}
	p = Params{MemoryKiB: uint32(m), Time: uint32(t), Parallelism: uint8(par)}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return Params{}, nil, nil, ErrInvalidHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return Params{}, nil, nil, ErrInvalidHash
	}
	if len(salt) < 8 || len(key) < 16 {
		return Params{}, nil, nil, ErrInvalidHash
	}
	return p, salt, key, nil
}

// ParamsOf reads the cost parameters out of a stored hash, for reporting what a
// rehash changed. It does not verify anything.
func ParamsOf(encoded string) (Params, error) {
	p, _, _, err := decodeHash(encoded)
	return p, err
}

// String renders the parameters in the same shape as the PHC field, so a log
// line or a settings page reads like the stored hash without exposing it.
func (p Params) String() string {
	return "m=" + strconv.FormatUint(uint64(p.MemoryKiB), 10) +
		",t=" + strconv.FormatUint(uint64(p.Time), 10) +
		",p=" + strconv.FormatUint(uint64(p.Parallelism), 10)
}
