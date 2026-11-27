package auth

import (
	"fmt"
	"time"
)

// Login backoff policy (F1.8). The numbers are small and explicit so they can be
// argued about in one place rather than discovered in a test.
//
// The shape is exponential after a free allowance, capped, and measured from the
// most recent failure. A cap matters: an uncapped backoff on a personal tool
// means a fat-fingered evening locks the owner out of their own invoices for a
// day, which pushes people towards writing the password on a sticky note.
const (
	// FreeAttempts is how many consecutive failures are allowed before any
	// delay. A person does mistype a password twice.
	FreeAttempts = 3
	// BaseBackoff is the delay imposed for failure number FreeAttempts+1.
	BaseBackoff = 5 * time.Second
	// MaxBackoff caps the delay. 15 minutes is long enough that guessing is
	// hopeless and short enough that the owner waits rather than works around it.
	MaxBackoff = 15 * time.Minute
	// AttemptWindow is how long a failure keeps counting. A failed login three
	// days ago should not add a delay today.
	AttemptWindow = 24 * time.Hour
)

// BackoffFor returns the delay that must have elapsed since the last failure
// before another attempt is accepted, given the number of consecutive failures
// recorded inside AttemptWindow.
//
// It is a pure function so the policy is testable without a clock, a database or
// a request, and so the web layer cannot invent a second, different policy.
func BackoffFor(failures int) time.Duration {
	if failures <= FreeAttempts {
		return 0
	}
	d := BaseBackoff
	for i := FreeAttempts + 1; i < failures; i++ {
		if d >= MaxBackoff/2 {
			return MaxBackoff
		}
		d *= 2
	}
	if d > MaxBackoff {
		return MaxBackoff
	}
	return d
}

// Lockout reports whether an attempt at now is refused, and how long the caller
// must wait if so.
//
// RetryAfter is rounded up to a whole second because it is rendered in a page and
// returned in a header; a sub-second remainder would show as "0 seconds".
func Lockout(failures int, lastFailure, now time.Time) (locked bool, retryAfter time.Duration) {
	wait := BackoffFor(failures)
	if wait <= 0 {
		return false, 0
	}
	if now.Sub(lastFailure) >= wait {
		return false, 0
	}
	remaining := wait - now.Sub(lastFailure)
	if r := remaining.Round(time.Second); r < remaining {
		remaining = r + time.Second
	} else {
		remaining = r
	}
	if remaining <= 0 {
		remaining = time.Second
	}
	return true, remaining
}

// Attempt is one recorded login attempt, as the store returns it.
type Attempt struct {
	At        time.Time
	Username  string
	ClientIP  string
	Succeeded bool
}

// ConsecutiveFailures counts the failures since the last success, ignoring
// attempts older than AttemptWindow, and returns the time of the most recent
// failure.
//
// Counting "since the last success" rather than "in the last N minutes" is what
// makes a correct password reset the counter: a successful login is the one event
// that should clear a well-behaved user's delay.
func ConsecutiveFailures(attempts []Attempt, now time.Time) (count int, last time.Time) {
	// attempts are assumed newest-first, which is the order the store query
	// returns; iterating forward and stopping at a success makes that contract
	// explicit rather than incidental.
	for _, a := range attempts {
		if now.Sub(a.At) > AttemptWindow {
			break
		}
		if a.Succeeded {
			break
		}
		if a.At.After(last) {
			last = a.At
		}
		count++
	}
	return count, last
}

// RateLimitKey identifies one rate-limit subject. Two keys are enforced per
// login (F1.8): the client IP and the username, because each alone is bypassable
// — a botnet spreads one username over many IPs, and one IP can try many usernames.
type RateLimitKey struct {
	Kind  string // "ip" or "username"
	Value string
}

// String renders the key for a log line without exposing anything sensitive: an
// IP and a username are both already in the login form's domain.
func (k RateLimitKey) String() string {
	return fmt.Sprintf("%s:%s", k.Kind, k.Value)
}
