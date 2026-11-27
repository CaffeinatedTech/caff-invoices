package auth

import (
	"testing"
	"time"
)

func TestBackoffFor(t *testing.T) {
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{0, 0},
		{1, 0},
		{FreeAttempts, 0},
		{FreeAttempts + 1, BaseBackoff},
		{FreeAttempts + 2, BaseBackoff * 2},
		{FreeAttempts + 3, BaseBackoff * 4},
		{FreeAttempts + 4, BaseBackoff * 8},
		// Capped, not unbounded: a personal tool must not lock its owner out for
		// a day because of a typo session.
		{FreeAttempts + 20, MaxBackoff},
		{1000, MaxBackoff},
	}
	for _, tc := range tests {
		if got := BackoffFor(tc.failures); got != tc.want {
			t.Errorf("BackoffFor(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
}

func TestLockout(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

	t.Run("under the free allowance is never locked", func(t *testing.T) {
		locked, wait := Lockout(FreeAttempts, now, now)
		if locked || wait != 0 {
			t.Errorf("Lockout(%d) = %v, %v; want false, 0", FreeAttempts, locked, wait)
		}
	})

	t.Run("just over the allowance is locked for the base delay", func(t *testing.T) {
		locked, wait := Lockout(FreeAttempts+1, now, now)
		if !locked {
			t.Fatal("Lockout() = false just over the allowance, want true")
		}
		if wait != BaseBackoff {
			t.Errorf("wait = %v, want %v", wait, BaseBackoff)
		}
	})

	t.Run("waiting the delay clears it", func(t *testing.T) {
		locked, wait := Lockout(FreeAttempts+1, now.Add(-BaseBackoff), now)
		if locked || wait != 0 {
			t.Errorf("Lockout() after the delay = %v, %v; want false, 0", locked, wait)
		}
	})

	t.Run("partway through reports the remainder", func(t *testing.T) {
		locked, wait := Lockout(FreeAttempts+1, now.Add(-BaseBackoff/2), now)
		if !locked {
			t.Fatal("Lockout() partway = false, want true")
		}
		// Rounded *up* to a whole second, deliberately: the page renders this,
		// and a rounded-down value invites a retry that is still rejected.
		if want := BaseBackoff/2 + 500*time.Millisecond; wait != want {
			t.Errorf("wait = %v, want the remaining 2.5s rounded up to %v", wait, want)
		}
	})

	// The remainder is rendered in a page, so a sub-second value must not round
	// down to "0 seconds" and invite an immediate retry.
	t.Run("never reports a zero retry after", func(t *testing.T) {
		locked, wait := Lockout(FreeAttempts+1, now.Add(-BaseBackoff+time.Millisecond), now)
		if !locked {
			t.Fatal("Lockout() = false one millisecond before the delay elapses")
		}
		if wait < time.Second {
			t.Errorf("wait = %v, want at least one second so the page does not say 0", wait)
		}
	})
}

// TestConsecutiveFailuresStopsAtASuccess is the property that makes the backoff
// usable: a correct password clears the delay, so a person who eventually types it
// right is not punished for earlier typos.
func TestConsecutiveFailuresStopsAtASuccess(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	attempts := []Attempt{
		{At: now.Add(-1 * time.Minute), Succeeded: false},
		{At: now.Add(-2 * time.Minute), Succeeded: false},
		{At: now.Add(-3 * time.Minute), Succeeded: true},
		{At: now.Add(-4 * time.Minute), Succeeded: false},
	}
	count, last := ConsecutiveFailures(attempts, now)
	if count != 2 {
		t.Errorf("ConsecutiveFailures() = %d, want 2 (the two after the success)", count)
	}
	if !last.Equal(now.Add(-1 * time.Minute)) {
		t.Errorf("last failure = %v, want the most recent one", last)
	}
}

// TestConsecutiveFailuresIgnoresOldAttempts is the window: last week's failures
// must not delay today's login.
func TestConsecutiveFailuresIgnoresOldAttempts(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	attempts := []Attempt{
		{At: now.Add(-AttemptWindow - time.Hour), Succeeded: false},
		{At: now.Add(-AttemptWindow - 2*time.Hour), Succeeded: false},
	}
	count, last := ConsecutiveFailures(attempts, now)
	if count != 0 {
		t.Errorf("ConsecutiveFailures() = %d, want 0 for attempts outside the window", count)
	}
	if !last.IsZero() {
		t.Errorf("last = %v, want the zero time when nothing is in the window", last)
	}
}

func TestRateLimitKeyString(t *testing.T) {
	k := RateLimitKey{Kind: "ip", Value: "203.0.113.9"}
	if got := k.String(); got != "ip:203.0.113.9" {
		t.Errorf("String() = %q, want ip:203.0.113.9", got)
	}
}
