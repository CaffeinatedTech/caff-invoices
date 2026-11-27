package web

// Bot mitigation on the login form (F1.9). Three independent, cheap checks, none
// of which is load-bearing on its own:
//
//   - a honeypot field that a human cannot see and will not fill;
//   - a minimum time between rendering the form and submitting it, which rejects
//     an instant request while never affecting a person (even a fast one);
//   - optional Turnstile, off unless both keys are configured so a self-hosted
//     instance has no third-party dependency by default.
//
// None of these is a substitute for the rate limit; they exist to make the cheap,
// high-volume attempts fail before they reach a password comparison at all.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// honeypotField is a form input hidden with CSS and marked aria-hidden. A real
// browser autofill and a real person never touch it; the naive scrapers and
// "fill every field" bots do.
const honeypotField = "website"

// minFormFloor is how long a login form must have existed before its submission is
// considered plausible.
//
// 400 ms, and the number is measured rather than guessed: driving the real form in
// Chrome (fill both fields, click) took 718 ms and 721 ms from render to POST. A
// one-second floor — the first value here — rejected those, which is to say it
// rejected a physical click. A password manager autofilling and submitting is faster
// still, so the floor has to sit well below one second.
//
// What the check is actually worth: it catches a bot that fetches the form and posts
// it without ever waiting, which is the cheapest kind of script. It is not a
// defence against a patient attacker — anyone who can fetch the timestamp can wait —
// so the real controls remain the rate limit and the honeypot. That is why the floor
// is set to catch only the trivially fast, and never a person.
const minFormFloor = 400 * time.Millisecond

// formRenderField carries the render time so the server can measure it. It is an
// HMAC-free plain timestamp: its only job is to bound how fast a submission can
// follow a render, and a forged value gains a bot nothing it could not get by
// waiting one second.
const formRenderField = "rendered_at"

// tooFast reports whether a submission arrived sooner than a human could type.
//
// A missing or unparseable timestamp is treated as "too fast": a submission with
// no evidence of having seen the form is exactly the shape being filtered. The
// cost of a false positive is that a hand-crafted curl login fails, which is not a
// use case this app supports.
func tooFast(renderedAt string, now time.Time) bool {
	if renderedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, renderedAt)
	if err != nil {
		return true
	}
	// Clock skew: a rendered_at in the future is a forged or a badly-set clock,
	// and either way it is not a reason to accept the submission.
	elapsed := now.Sub(at)
	return elapsed < minFormFloor || elapsed > 24*time.Hour
}

// honeypotFilled reports whether the hidden field was populated.
func honeypotFilled(r *http.Request) bool {
	return strings.TrimSpace(r.FormValue(honeypotField)) != ""
}

// turnstileClient verifies a Turnstile token. It is an interface so tests do not
// reach the network, and the only implementation posts to Cloudflare's siteverify
// endpoint. When no keys are configured the verifier is nil and the check is
// skipped entirely (F1.9: off by default, no third-party dependency).
type turnstileClient interface {
	Verify(ctx context.Context, token, remoteIP string) (bool, error)
}

// cloudflareTurnstile is the real verifier.
type cloudflareTurnstile struct {
	secret string
	http   *http.Client
}

const turnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

// Verify posts the token to Cloudflare. A network failure is a verification
// failure, not a pass: failing open on a bot check is the same as not having one.
func (c cloudflareTurnstile) Verify(ctx context.Context, token, remoteIP string) (bool, error) {
	if token == "" {
		return false, nil
	}
	form := url.Values{
		"secret":   {c.secret},
		"response": {token},
	}
	if remoteIP != "" {
		form.Set("remoteip", remoteIP)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, turnstileVerifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("turnstile: unexpected status %d", resp.StatusCode)
	}
	var body struct {
		Success    bool     `json:"success"`
		ErrorCodes []string `json:"error-codes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, fmt.Errorf("turnstile: decode response: %w", err)
	}
	return body.Success, nil
}

// TurnstileVerifier is the exported interface a caller passes in Deps. It is the
// same shape as turnstileClient so a test can supply a fake and a caller can
// supply the real one.
type TurnstileVerifier = turnstileClient

// NewTurnstile returns the Cloudflare verifier for a secret.
func NewTurnstile(secret string) TurnstileVerifier {
	return cloudflareTurnstile{
		secret: secret,
		http: &http.Client{
			// A bot check must not be able to hang a login: the context already
			// bounds it, and this bounds the connection establishment too.
			Timeout: 5 * time.Second,
		},
	}
}
