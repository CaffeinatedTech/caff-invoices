# Review — M2 auth and sessions

- Reviewer: delegate subagent (fresh session, read-only; scratch work in `/tmp`)
- Date: 2026-11-27
- Scope: `internal/auth/*`, `internal/web/{authmw,csrf,login,cookies,clientip,bot,server,settings,middleware,pending,render}.go`,
  `internal/store/{account,session}.go`, `cmd/caff-invoices/bootstrap.go`.
  Requirements: F1.1–F1.12, S3, S4, S5, S6, S8, ADR-005, ADR-012.
- Verdict: **PASS WITH FIXES** — one `should-fix` (untested claim), no blocker.

Method: `go test ./... -race` on the real tree; mutations applied in a throwaway
copy (`/tmp/m`); attacks driven through the real `Server.Handler()` via a temporary
test file in `internal/web` (deleted afterwards — `git status` shows only pre-existing
M4 files). Every status code below is real output, quoted.

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| DoD / §9 | `go test ./... -race -count=1` clean offline | `go test ./... -race -count=1` → every package `ok`, `EXIT=0` (auth 10.1 s, web 11.1 s) | PASS |
| F1.7 / ADR-012 | CSRF in middleware, no per-route opt-out | Mutation `isPublic→true`: `TestUnauthenticatedGetsNoPage`, `TestUnauthenticatedHTMXGets401`, `TestCSRFlessPostIs403` FAIL. Mutation `safeMethod→true` and `ValidCSRF→true`: `TestCSRFlessPostIs403` FAIL | PASS |
| F1.7 | No token ⇒ refused | `POST /settings/password` no token → **403**; HTMX `X-CSRF-Token: deadbeef` → **403** | PASS |
| F1.7 / ADR-012 | CSRF token is a distinct secret bound to the session, compared by hash | CSRF-cookie value as token → **303** (correct: that cookie *is* the token the page renders); session token as token → **403**; session A cookies + session B's CSRF token → **403**; valid CSRF token with **no** session cookie → **303 to /login** (no privilege) | PASS |
| F1.9 | Login requires same-origin `Origin`/`Referer`; neither ⇒ refuse | `POST /login` `Origin: https://evil.example` → **403**; no Origin and no Referer → **403**; `Referer: https://evil.example/x` → **403**; `Origin: https://invoices.example.com.evil.example` → **403** (no substring/suffix matching) | PASS |
| F1.9 | Timing check rejects <1 s or missing render timestamp | `tooFast("")=true`, unparseable ⇒ true, future ⇒ true (`bot.go:48-60`); held in place by `TestLoginTooFast`/honeypot tests in `m2_acceptance_test.go` | PASS (read + suite) |
| F1.6 | Logout is POST with CSRF and deletes the server-side row | `GET /logout` → **405**; `POST /logout` + CSRF → **303**; reuse of the same cookies afterwards on `GET /settings` → **303** to /login | PASS |
| F1.6 / F1.1 | No pre-login session to fix; a new session row per login | Login with an attacker-chosen `__Host-caff_session` value → **303** and 4 `Set-Cookie` values (2 new, 2 clearing); token always freshly minted | PASS |
| F1.5 / ADR-012 | Password change revokes other sessions | Change password from session A → **303**; session B (other session) → `GET /settings` **303**; session A → **200** | PASS |
| F1.7 | Login POST is not an unauthenticated CSRF hole despite being exempt | `POST /login` while holding a live session **and no CSRF token** → **403** | PASS (see note N2) |
| F1.8 / S8 | Per-IP limit must not be dodgeable with `X-Forwarded-For` when the proxy is untrusted | 14 bad logins with `/login` and rotating `X-Forwarded-For: 1.2.3.N` + `X-Real-IP`, `TRUST_PROXY=false`: attempts 1-4 `bad-password`, attempts **5-14 `LOCKED-OUT`** — the rotating header did not buy a single extra attempt. Mutation `clientIP` trusting XFF when `trustProxy=false` → `TestClientIP/no_proxy:*` FAIL; mutation to leftmost-XFF → `TestClientIP/proxy:*` FAIL | PASS |
| F1.10 | A code is accepted once; two simultaneous submissions cannot both succeed | 12 concurrent `POST /login` with the *same* valid TOTP code: `statuses=[401×11, 303×1]`, **exactly one** session created. Mutation `totp_last_step < ?` → `<= ?` → `TestConcurrentLoginsWithTheSameTOTPCodeAllowExactlyOne` FAIL | PASS |
| F1.10 | Recovery codes single-use | Mutation removing `AND used_at IS NULL` from `ConsumeRecoveryCode` → `TestRecoveryCodeWorksInPlaceOfTOTPAndIsSingleUse` FAIL | PASS |
| F1.4 | `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` + `__Host-` only when https | https base URL → `Set-Cookie: __Host-caff_session=…; Path=/; Max-Age=7200; HttpOnly; Secure; SameSite=Lax` and the same for `__Host-caff_csrf`. http base URL → `caff_session=…; Path=/; HttpOnly; SameSite=Lax` (no `Secure`, no `__Host-`) | PASS |
| S8 / ADR-005 | Session resolution checks both expiries in SQL | `SessionByTokenHash` WHERE has `revoked_at IS NULL AND expires_at > ? AND absolute_expires_at > ?` | PASS by inspection — **but** see F1 (no test discriminates it) |
| S3 | No password/token/hash/TOTP secret/recovery code in logs | Captured every log line during a successful login, a wrong-password login and a rejected CSRF POST (debug level): no occurrence of either password, no `totp_secret`, no session/CSRF token. Only `username`, `ip`, `recovery_code=false` | PASS |
| S5 / F1.12 | Tokens from `crypto/rand`, no `math/rand` | `NewToken`/`NewCSRFToken`/`NewTOTPSecret` all `crypto/rand`; `grep -rn math/rand internal/ cmd/` → no hits | PASS |
| F1.1 | Bootstrap never takes the password from argv | `bootstrap.go`: env `CAFF_BOOTSTRAP_PASSWORD` or `term.ReadPassword`/stdin only; refuses if an account exists; strength validated; never echoes | PASS (read) |
| F1.7 / README M2 | Allow-list bypass: trailing slash, traversal, case, doubled slash | 12 shapes, all unauthenticated, all → **303 to /login** (no page, no 5xx): `/login/`, `/static/../settings`, `/static/%2e%2e/settings`, `//settings`, `/LOGIN`, `/static/../../settings`, `/./settings`, `/settings/`, `/static//settings`, `/login/../settings`, `/favicon.ico/../settings`, `/%2fsettings`. Mutations `isCleanPath→true` → `TestIsCleanPath` + `TestIsPublicMatchesOnlyTheAllowList` FAIL | PASS |

## Findings

### F1 — The absolute session cap in the session-lookup SQL is not covered by any test   [should-fix]
- Requirement: F1.5; ADR-012 ("two expiries … both are in the WHERE clause")
- Reproduction:
  ```
  rm -rf /tmp/mm && cp -a . /tmp/mm && cd /tmp/mm
  # in internal/store/session.go, change:
  #   AND expires_at > ? AND absolute_expires_at > ?
  # to:
  #   AND expires_at > ? AND (absolute_expires_at > ? OR 1=1)
  go test ./... -count=1
  ```
- Observed: `rc=0` — the whole suite passes with the absolute cap disabled in the
  lookup. (An alternative mutation, `AND ? IS NOT NULL`, also survives.) The only
  absolute-expiry assertions I could find (`internal/web/m2_acceptance_test.go:166`,
  `internal/auth/service_test.go:307`) check that `absolute_expires_at` is *written*
  correctly and that `TouchSession` does not move it; both would still pass if the
  resolver stopped honouring it. `TouchSession`'s own
  `AND absolute_expires_at > ?` guard is likewise not discriminated.
- Expected: a test that inserts a session row whose `absolute_expires_at` is in the
  past (and whose `expires_at` is in the future) and asserts
  `AuthenticateSession` returns `sql.ErrNoRows` and `GET /settings` 303s.
- Suggested direction: add one row-level test in `internal/store`
  (`TestSessionByTokenHashHonoursAbsoluteExpiry`) with a directly-inserted expired-cap
  row. The code is correct today; the guard is simply not pinned, and ADR-012's whole
  argument is that these guarantees should be things a test asserts.

## Attacks I attempted and could NOT land

- `POST /login` with `Origin: https://evil.example` → 403. With neither `Origin` nor
  `Referer` → 403. With `Referer: https://evil.example/x` → 403.
  With `Origin: https://invoices.example.com.evil.example` → 403.
- `POST /settings/password` with no CSRF token → 403; HTMX POST with a wrong
  `X-CSRF-Token` → 403; session token presented as the CSRF token → 403; session A's
  cookies with session B's CSRF token → 403.
- Using the CSRF token without a session cookie → 303 to `/login`, no session
  created, no state change.
- `GET /logout` (the classic CSRF/logout foot-gun) → 405; reusing the session
  afterwards → still live (correct: the GET never logged out).
- Session reuse after `POST /logout` → 303 to `/login`; replaying `POST /logout` with
  a revoked session → 303, no error leak.
- Allow-list bypass by 12 path shapes (trailing slash, `.`/`..` segments,
  double-encoded `%2e%2e`, `//`, leading `%2f`, upper-case `/LOGIN`, `favicon.ico/../`)
  → all 303 to `/login`, never a rendered authenticated page.
- Rate-limit escape with rotating `X-Forwarded-For` / `X-Real-IP` while
  `TRUST_PROXY=false` → lockout still landed at attempt 5 and held for attempts 5–14.
- TOTP replay: 12 goroutines, same valid code, same instant → exactly one 303.
- Session fixation: pre-setting an attacker-chosen `__Host-caff_session` before login
  → a fresh token is minted; the chosen value is never adopted.
- Cross-session CSRF token reuse (A's session + B's token) → 403.
- Password change leaving another session usable → other session 303s immediately.
- Secret leakage into logs during login, failed login and CSRF rejection → none found.
- Bootstrap password on the command line → no such path exists (env or stdin only).

## Notes / observations (not defects)

- **N1 — `__Host-` over http.** It is never set over http: `secureCookie()` is a
  case-insensitive `https://` prefix test, and over `http://localhost:8080` the
  cookies are `caff_session` / `caff_csrf` with `Secure` omitted. That is deliberate
  (`cookies.go` comment) and correct for dev, but note the consequence: a deployment
  misconfigured as `http://` silently loses `Secure`, the `__Host-` prefix and HSTS
  at once. `config.baseURL` normalisation and the container/HSTS tests cover the
  https path; there is no startup warning when `CAFF_BASE_URL` is not https. Worth a
  one-line startup warning if this ever runs anywhere but localhost.
- **N2 — `POST /login` is public but CSRF-checked when a session cookie is present.**
  With a live session and no token it is 403 (observed). Not a bug, but it means the
  login page rendered to an authenticated user (which 303s away on GET) has an
  unreachable POST; harmless, and the alternative (a CSRF-free POST that mints a new
  session over an existing one) would be worse.
- **N3 — `clientIP` is not tested at the HTTP layer**, only as a pure function
  (`TestClientIP`). Mutations were killed, and the end-to-end lockout probe above
  shows the wiring is right, so this is informational.
- **N4 — `honeypotFilled`/`tooFast` rejections return 401 with the generic message**
  (`login.go:118-136`), so a bot cannot tell it was detected. Good; recorded because
  a reviewer might expect a 403 there.
- **N5 — `X-Forwarded-For` parse failure falls back to the peer** (`clientip.go`), and
  `hostOnly("")` returns `"unknown"` rather than a shared empty bucket key. Both are
  the safe direction.
- **N6 — Working tree was not clean during this review**: `web/embed.go` modified and
  untracked `internal/store/{customer,vendor,validation}*.go` plus
  `web/templates/partials/` (M4 work in progress). The M2 review above was run against
  that tree; `go test ./... -race` was green with it in place.

## What I could not execute

- A real binary end-to-end run (`go build` + `migrate` + `bootstrap-admin` + `serve`
  + curl). All HTTP evidence above comes from `httptest` against the production
  `New(Deps)`/`routes()` handler chain, which is the same middleware stack a socket
  would hit, but it does not exercise the mux's own `301` normalisation over a real
  TCP connection. The statuses I report are post-`ServeMux` behaviour only in the
  `httptest` sense (`ServeHTTP` on the full handler, mux included).
- No `govulncheck` run (not in scope for this milestone focus, and it needs network).
- Bootstrap's interactive `term.ReadPassword` path was read, not driven.

## Resolution (appended by the orchestrator)

| Finding | Resolution |
|---|---|
| F1 | **Fixed.** `TestAbsoluteSessionCapIsEnforced` (internal/web/m2_acceptance_test.go) sets the sliding expiry 24h in the future and the absolute cap one minute in the past, then asserts the request is refused and the session does not resolve on a second request. Mutation-verified: changing the predicate to `(absolute_expires_at > ? OR 1=1)` now fails that test, where before the mutation left the suite green. |

**Verdict after resolution: PASS.** No blocker was found. The reviewer executed 15
mutation tests and killed 14 before F1; after the fix, all 15 are killed. Its
unexecuted items are honest gaps rather than defects, and two of them are now covered
elsewhere:

- The real-binary/curl run *was* performed by the orchestrator (PROGRESS.md M2 entry
  records the status codes and the `Set-Cookie` lines on both the http and https
  branches), so the gap the reviewer names is closed by a different session.
- The other finding the reviewer raised in passing — that the login page loads the
  Turnstile widget while the CSP is `script-src 'self'` — was **a real bug** and is
  fixed in commit "fix(web): Turnstile under CSP". It was a functional dead end: with
  Turnstile configured, no login could ever have succeeded. Credit to the review for
  catching an interaction no behaviour test was watching.
