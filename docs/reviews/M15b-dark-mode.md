# M15b — dark mode: adversarial review

**Snapshot:** working tree at 2026-11-29 21:38 AEST. The tree was edited while this review ran
(`web/input.css` 21:38:01, `web/static/app.css` 21:37:14, `scripts/css-check.py` 21:36:24);
findings F1 and F3 were live when found and are fixed in the submitted tree — recorded because
they say something about the checks, not just the code. Review copy: `/tmp/review-m15b2`.
**Reviewer:** adversarial subagent, read-only. The only file written is this one.

Verdict up front: **no P1.** The security-relevant surface is allow-listed on both paths, the
write is POST+CSRF behind the auth gate, the schema refuses unknown values, the migration is
safe on a live database and refuses downgrades, and nothing about a colour scheme can touch a
credential or a session. F4–F7 were fixed before merge.

## Reviewed

`internal/store/theme.go` + tests, `internal/store/migrations/0008_account_theme_v8.sql`,
`internal/web/{cookies,render,settings,login,server}.go`, `internal/web/theme_test.go`,
`web/input.css`, `web/static/app.css`, `web/templates/layout.html`,
`web/templates/pages/settings.html`, `scripts/css-check.py`, `Makefile`, plus the doc changes.

## Verified — commands run and results

| Command | Result |
|---|---|
| `go build ./...` | ok |
| `go vet ./...` | ok |
| `gofmt -l .` | no output |
| `go test ./... -count=1` | all packages ok offline |
| `python3 scripts/css-check.py` | 198 classes, 5 print rules, 11 contrast pairs — exit 0 |
| `cp app.css /tmp/before.css && make css && diff` | empty diff in the submitted tree |

Extra probes in a scratch copy: a v7→v8 upgrade against a real pre-existing account row with
TOTP enabled (row, secret, step and enabled-at all preserved; `theme` NULL reads light;
`'sepia'`/`''`/`'Dark'` refused by the CHECK); a `user_version = 99` database refused loudly;
forged hint shapes (5 forms) all inert; anonymous POST/none-token POST/GET to
`/settings/theme` all refused with nothing written; WCAG contrast recomputed independently of
the project's own script.

## What is correct, and why

- **Three independent allow-lists** on the value that becomes a CSS attribute: `Theme.Valid()`
  on the read path, `ParseTheme` on the write path, the SQL CHECK — plus `html/template`'s
  escaping. Each is mutation-proven.
- **The write is properly guarded**: `POST /settings/theme` only (GET is 405), behind
  `authMiddleware`, whose CSRF check covers every unsafe method, with a 64 KiB body cap.
- **Auth-adjacent writes are safe.** `SetTheme` issues exactly `UPDATE account SET theme = ?,
  updated_at = ?`; sessions are not keyed on `updated_at`, so saving a preference cannot sign
  anyone out, and no password/TOTP/recovery write happens. There is no half-authenticated
  session to bypass: `auth.Login` checks the second factor and advances the replay guard before
  returning a session, so the route is unreachable from the 2FA step.
- **The token flip is complete** — mechanically checked: every colour token the utilities
  reference is overridden in the dark block (`referenced but NOT overridden: []`). That is the
  property the whole design rests on, and it holds.
- **Print really is light**, and the reset is asserted by name in `css-check.py` (deleting
  `color-scheme: light` fails it).

## Findings

### P1 — blocking

None found.

### P2 — fixed before merge

- **F4 — the hint cookie's stated justification was false.** `cookies.go` claimed a row read on
  `/login` "would be an unauthenticated database read ... and leak account state", as the reason
  the cookie exists — but `loginModel` already calls `store.AccountExists` and
  `store.CredentialsForUsernameFirst` on that path. The cookie bought no protection and added a
  second source of truth, which had already produced one bug (sign-out) and left a live stale
  case (choice changed on another device). **Fixed:** cookie, `setThemeHint`, `themeFromHint`,
  the cookie-name plumbing and the two hint tests deleted (~90 lines net); `shellFor` reads the
  row unconditionally, and the sign-in page gets the palette from it.
- **F6 — `p.font-mono` also repainted every Message-ID** on the invoice's email-attempt table
  (`invoice_detail.html:494`): a full-width white slab per send attempt, and the unlayered rule
  also beat `text-slate-400`. **Fixed:** an explicit `totp-secret` marker class on the two
  blocks that need it.
- **F7 — no test covered "signing in sets the hint"**; deleting the call left the suite green.
  Moot after F4, but the replacement test asserts the property that now matters: the anonymous
  sign-in page is dark with **no cookies at all**, and stays dark across a sign-out.

### P3 — fixed or accepted

- **F1 — the committed `app.css` had diverged from `web/input.css`** (slate-400 was 60% in the
  sheet, 56% in the source) and every check passed, because they all read the committed file.
  **Fixed:** `make css-check` now regenerates to a temp file and diffs. Verified by mutating the
  sheet and, separately, the source — both fail. The contrast floors then run against the
  committed file, which is what ships.
- **F2** — `.invoice-document` matched nothing (the invoice is a PDF download; there is no
  preview element). Selector and the matching claim in Q9/ADR-020 removed.
- **F3** — the migration comment said the CHECK "folds" an empty string to NULL; it refuses it.
  Corrected to say so.
- **F8** — the primary-button exception (unlayered) beat its own `hover:` utility, so 30 buttons
  did not react on hover in dark. Added the hover rule in the same unlayered block.
- **F9** — `shellFromContext` had no callers after `loginModel` took the request. Deleted.
- **F10** — settings read the theme twice and the "do not present a failed read as a choice"
  comment described a distinction the code did not make (`themeOptions("")` marks Light either
  way). Now uses the shell's already-resolved `page.Theme`.
- **F11 (accepted)** — the form-control border floor is 1.5:1, below WCAG 1.4.11's 3:1, at a
  measured 2.41:1. Not a regression (light mode was ~1.47:1) and Q9 asks only for the card
  border; recorded rather than changed, because raising it changes the look of every input.
- **F12 (accepted)** — `bg-slate-50/60` carries a static light fallback for engines without
  `color-mix(in lab)`. Every current browser takes the `@supports` branch and gets the dark
  token; the two uses are table stripes.
- **F13** — ADR-020 said 29 primary buttons, the templates hold 30; the recorded contrast table
  in `PROGRESS.md` still showed the pre-fix muted figure. Both corrected.

## Mutation testing

| Mutation | Result |
|---|---|
| `themeFromHint` returns the raw cookie | killed |
| `SetTheme` skips `Valid()` | killed twice (store test + CHECK) |
| `ReadTheme` returns the stored string | killed |
| `handleLogin` stops writing the hint | survived → F7 (then the mechanism was deleted) |
| Theme select always marks Light | killed |
| Signed-in pages read the cookie instead of the row | killed |
| Print reset loses `color-scheme: light` | killed |
| CHECK removed from `0008` | killed |
| A token pushed below its floor, sheet rebuilt | killed |
| Same token, sheet **not** rebuilt | survived → F1's gap, now closed by the regen-diff |
| `shellFor` never reads the row | killed (anonymous page goes light) |

## Not performed

No browser in the review sandbox, so the rendered result, the focus ring and the native
date-picker/select popups could not be confirmed here. There are **no** `focus:` utilities
anywhere in this app, so the focus indicator is the browser's own outline, which follows
`color-scheme: dark`; that was confirmed visually in Chrome by the author, not by a test. The
375 px / 1440 px check in `AGENTS.md` § DoD 7 therefore rests on the author's browser pass.

## Merge verdict

**OK with notes.** No P1. F4 and F6 were the two that mattered — one deleted unnecessary
machinery whose justification was wrong, the other was a visible wrong-coloured block on a
frequently-visited page — and both are fixed. F1's residual gap was the check that would have
caught the divergence this review found by accident, and it is now in `make check`.
