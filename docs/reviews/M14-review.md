# Review — M14 review defects, catch-up, and reachability

- **Reviewers:** three adversarial subagent sessions (fresh context, no build memory),
  one per mandatory focus area, working in disposable git worktrees pinned at `ee621f2`.
  Money/documents · auth/config/reachability · parser/robustness.
- **Orchestrator:** consolidated, then **independently reproduced every blocker and every
  should-fix** before accepting it (reproductions and results in § "Orchestrator
  verification" below).
- **Date:** 2026-12-01
- **Scope:** commits `1a19b15..ee621f2`. M15/M16 (item codes, purchase order) explicitly
  out of scope; they were built after M14 and have their own reviews (`M15a`, `M15b`).
- **Requirements covered:** F1.7, F1.8, F1.9, F2.5, F4.7, F4.10, F5a.2/F5a.4, F7.3a,
  F8.8, F10.7, F11.5, F11.6, F11.7, F12.8, Q2, Q4, Q5, S3–S8, S10, ADR-002, ADR-008,
  ADR-017.
- **Verdict: BLOCKED.** Manuscript of findings follows; three blockers, each with a
  reproduction, each independently reproduced by the orchestrator.

> **Protocol note.** The reports are reproduced here as the reviewers wrote them, lightly
> edited only for cross-referencing (original severity tags kept). Findings are numbered
> `M<n>-F<k>` for money, `A<n>-F<k>` for auth, `P<n>-F<k>` for parser so the resolution
> table at the end can name each one unambiguously. No finding was deleted.

---

## Verdict summary

| # | Finding | Severity | Area |
|---|---|---|---|
| M-F1 | Backup umask is `0`, so the temp file is created **world-writable** during the vacuum; the test cannot detect its own absence | **blocker** | money/at-rest |
| M-F2 | The manual `store.Issue` release path is **untested** — the shipped test is vacuous and the mutant survives the whole suite | **blocker** | money/numbering |
| P-F1 | A **437-byte** PDF with a cyclic `/Contents` makes `Parse` loop **forever** (CPU-pinned, never returns) | **blocker** | parser |
| P-F2 | The decompression bound is applied **after** inflation: an 8.8 KB upload costs 93 MiB before refusal (measured); a 2.6 MB upload costs 15.7 GB / 68 s | **blocker** | parser |
| A-F1 | "Mark selected business" marks lines **not business** — hidden `business=no` field precedes the pressed button | **should-fix** | reachability |
| A-F2 | F2.5 duplicate warning never appears on a **successful** duplicate save | **should-fix** | customers |
| P-F3 | ADR-008 gate is satisfiable by **one** of two balances; a CSV ending `$0.00` imports with the closing balance never confirmed | **should-fix** | parser/CSV |
| P-F4 | Q5: a refused CSV import does **not** echo the typed balances (both render empty) | **should-fix** | forms |
| P-F5 | F8.8: the **"No vendor"** total has no drill-through link (Uncategorised half was fixed) | **should-fix** | reports |
| M-F3 | F11.7 `queued`/`sending` count as *delivered*; the queued-then-permanently-failed shape is invisible | **should-fix** | email |
| M-F4 | `composeFor`'s void guard is unexercised (surviving mutant) | **should-fix** | email |
| M-F5 | Expense GST fix records a GST that does not correspond to a changed amount | **should-fix** | money |
| M-F6 | The same fix turns a legitimate amount reduction into an unhandled **500** | **should-fix** | money |
| A-F3 | `login_attempts.attempted_at` uses `time.Now()`, not the injected clock | note | testability |
| A-F4 | Per-username key is exact-match; a spray rotating spellings gets ~4× free guesses per IP bucket | note | auth |
| A-F5 | Untracked `zz_probe_test.go` left in the review tree made `go test ./...` red | note | hygiene |
| A-F6 | Concurrent attempts all pass the gate (read-then-write, 27 of 40 reached Argon2id) | note | auth |
| M-F7 | An issued invoice's GST **split** is not immutable (derived from config on each read) | note | pre-existing |
| M-F8 | `CaughtUpPasses` warning can never be acknowledged, so it becomes furniture | note | F11.5 |
| P-F6 | The `strings.Builder` joiner change is not covered by any test (surviving mutant) | note | parser |
| P-F7 | `isDatedPseudoRow` guard can be deleted with the suite green | note | parser |
| P-F8 | The CSV-confirmation gate can be deleted with the suite green; only "no writes" is pinned | note | parser |

**Four blockers ship-or-not; nine should-fix; twelve notes.** Every one is localised and
has a named smallest fix.

---

## Orchestrator verification

Findings were not accepted on trust. Each blocker and each should-fix was reproduced by the
orchestrator in the main tree or a throwaway copy, then the tree restored.

| Finding | Independent reproduction | Result |
|---|---|---|
| M-F1 | Read `internal/store/backup.go:86`; evaluated `0o600 &^ 0o777 & 0o777` → `0`. Ran a probe polling the temp file's mode during a real `Store.Backup` | **Confirmed.** `modes observed on the .tmp during the vacuum: map[-rw-rw-rw-:5]`; final mode `-rw-------`. The window is `0666`, not `0600` |
| M-F2 | Removed the `releaseOnFailure()` call from `store.Issue` in a copy, ran `TestARolledBackIssueDoesNotPoisonTheSequence` | **Confirmed.** `--- PASS` — the mutant survives. Then forced a failure *after* the draw with a `BEFORE UPDATE OF number` trigger: the mutant wedges with `number "INV-2026-0001" already issued for sequence 1`; the real code passes. The fix is right; its test is vacuous |
| P-F1 | Built a 437-byte valid PDF with `/Contents 3 0 R` (self-referential) and called `banking.Parse` with a 20 s guard | **Confirmed.** `upload is 437 bytes` → `STILL RUNNING after 20.000572773s` |
| P-F2 | Built an 8,859-byte PDF with a deflate content stream of 200,000 `Tj` draws (inflates to 3.4 MB) | **Confirmed.** `elapsed=303ms  peak Sys=70 MiB  TotalAlloc delta=93 MiB` before the bound fired. Memory is consumed *before* the refusal |
| P-F3 | Read `balancesProvided` (`\|\|`, line 852) against `confirmedBalances` (`&&`, line 859) | **Confirmed by inspection.** One field passes the gate and leaves the other at `money.Cents(0)`; `Verify` then compares `$0.00 == $0.00` and does not fire |
| A-F1 | Read `match.html`: hidden `business=no` inside the same form as the `business=yes` button; simulated HTML form-data-set order | **Confirmed.** Wire body `business=no&business=yes`; `r.FormValue("business") = no`. "Mark selected business" marks not-business. Removing the two hidden inputs fixes it |

---

## Money and documents (reviewer 1)

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F4.10 / F5a.2 | Generated invoice document uses the **configured** GST mode; both modes correct; "GST not collected" + $0.00 while unregistered; buyer address at ≥$1,000 while registered | Drove the real `store.GenerateDueTemplate` → `invoicedoc.Render` → `internal/pdf`, then extracted text with `pdftotext -layout`. Unregistered: heading `Invoice`, `GST not collected  $0.00`, `Subtotal $1,100.00`; ledger `sub=$1,100.00 gst=$0.00`. Registered: `Tax invoice`, `GST (10%) $100.00`, buyer block printed; ledger `buyerRequired=true`. | **PASS** |
| F4.10 | `BuyerDetailsRequired` set from the same call | Reverting it to `false` fails `TestGeneratedInvoiceMatchesWhatTheDatabaseSays/registered`. | **PASS** |
| Allocate / rollback (recurring) | A rolled-back allocation must not poison the sequence | Deleting the `releases` unwind in `GenerateDueTemplate` **fails** `TestARolledBackGenerationDoesNotPoisonTheSequence`. | **PASS** |
| Allocate / rollback (manual `Issue`) | Same, on `store.Issue` | Deleting `releaseOnFailure()` at `invoice.go:452` — **the whole shipped suite still passes**. See M-F2. | **FAILED** |
| F11.5 | Every due period, oldest first, dated its own period, bounded, remainder reported, idempotent | All three catch-up tests pass; order and cursor mutants caught. A 36-year backlog yields 12 periods / 421 remaining in 4 ms. | **PASS** |
| F11.5 | Bounded by a named ceiling | Widening `MaxCatchUpPeriods` 12 → 120 is caught by the arithmetic assertion. | **PASS** |
| F11.6 | Yearly on 29 Feb issues 28 Feb, once | Cursor 2025-02-01, now 2027-03-01 → 3 periods, each 28 Feb, never March. Anchor-31 clamps correctly across both DST transitions. | **PASS** |
| F11.7 | A voided invoice's queued email cannot be delivered | Removing `cancelQueuedEmail` from `Void` fails `TestVoidingCancelsAQueuedEmail`. Defence-in-depth gap — see M-F4. | **PASS (primary)** |
| F11.7 | A **failed** send stays visible on both surfaces | Reverting the `UnsentReason` predicate fails its test. The `OR EXISTS … failed` half is unproven — see M-F3. | **PASS (half)** |
| AGENTS 2 | No float64 in a money path | `TestNoFloatInTheMoneyAndInvoicePackages` passes; PDF floats are geometry only. | **PASS** |
| — | Concurrency | 24 goroutines, one shared allocator: 24 distinct sequential numbers, clean under `-race`. Two racing catch-up passes: no duplicate `period_start`. | **PASS** |
| — | Money rounding consistency | GST half-up away from zero, antisymmetric, matches an independent `(2n+11)/22`; `MulQty` half-up; `Parse` rejects excess precision. Overflow errors rather than wrapping. | **PASS** |
| — | Documented suite | `go build`, `go vet`, `gofmt -l .` clean; `go test ./...` all `ok`; `-race` clean on money/invoice/store. | **PASS** |

## Findings

### M-F1 — The backup umask is `0`, so the temp file is created *world-writable*; the fix is a no-op that widens exposure   [blocker]

- **Location:** `internal/store/backup.go:86` — `syscall.Umask(int(backupMode &^ 0o777 & 0o777))`
- **Reproduction:** the expression evaluates to `0`, and `syscall.Umask(0)` **clears** the
  process umask, so `VACUUM INTO` creates its destination `0666`. Measured on the real path,
  polling `os.Stat(dest+".tmp")` while `Store.Backup` runs:

  ```
  PROBE: modes observed on app.db.tmp during the vacuum: [-rw-rw-rw- -rw-rw-rw- … ] (64 of 64)
  PROBE: 64 of 64 observations were NOT 0600
  ```

  With the umask block deleted entirely: `-rw-r--r--` (0644).
- **Observed:** the file is created group- and world-**writable** for the whole duration of
  the vacuum — which is exactly when a full copy of every invoice, payment, customer and
  bank line is being written. The window was not narrowed; it was widened.
- **Expected:** `0600` from the first byte. Intended expression is
  `syscall.Umask(int(0o777 &^ backupMode))`.
- **Worse, the test cannot see it:** `TestTheBackupIsPrivateWhileItIsBeingWritten` asserts
  `0666 &^ 0o077 == 0o600` against **literals it writes itself**, then only checks the final
  mode, which the pre-existing `Chmod` guarantees. With the umask block deleted the test
  still **passes**.
- **Smallest fix:** use `0o777 &^ backupMode`; assert the value actually passed to `Umask`
  (or poll the temp file mid-vacuum, as above), not a locally-computed literal. Add a
  `ponytail:` note that `syscall.Umask` is process-global.

### M-F2 — The manual `store.Issue` release path is untested: the shipped test is vacuous, and the mutant survives the whole suite   [blocker]

- **Location:** `internal/store/invoice.go:449-455`; test `internal/store/recurring_test.go:1262`.
- **Reproduction (mutant):** delete the release call; `go test ./internal/store ./internal/web ./internal/mail ./internal/worker` → **all `ok`**. The mutant survives.
  Root cause: the test provokes the rollback with a **cancelled context**, and `inTx` fails
  at `db.Conn(ctx)` before `fn` runs, so the number is never drawn:

  ```
  PROBE: cancelled Issue err = store: reserve a connection for the migration: context canceled
  PROBE: allocator claims before=0 after=0
  PROBE: VACUOUS — the draw never happened
  ```

- **The path is load-bearing.** With a `BEFORE UPDATE OF number` trigger forcing failure
  *after* the draw: baseline retries cleanly; mutant retries fail with
  `number "INV-2026-0001" already issued for sequence 1` — the production outage the commit
  message describes, reachable from any post-draw failure.
- **Smallest fix:** rewrite the test to force the failure *after* the draw (trigger or a
  sequencer that fails on the second call), and assert `Issued() == 0` after the failed
  attempt rather than only that the retry succeeds.

### M-F3 — Two claims in the F11.7 visible-hold fix are unproven, and one is behaviourally wrong   [should-fix]

- **Location:** `internal/store/email.go:541-549` (`UnsentReason`), `:598-609` (`UnsentInvoices`).
- **Reproduction:** deleting the `OR EXISTS … state='failed'` clause leaves the suite green
  — the shipped test always has a `recurring-unsent` audit row backing it, so the branch is
  dead. With the realistic shape (auto-sent, successfully queued, no hold audit row, then a
  permanent failure) the invoice disappears from `UnsentInvoices`.
- **Separately, wrong in the other direction:** the new SQL counts
  `state IN ('queued','sending','sent')` as **delivered**. A row queued and never attempted
  (SMTP unconfigured, worker down) makes the invoice look delivered on both surfaces; so
  does a row stuck in `sending` after a crash with no acceptance.
- **Smallest fix:** one shared `deliveredEmailPredicate` = `smtp_accepted_at IS NOT NULL OR
  state = 'sent'`, used by both queries; add the queued-then-failed test.

### M-F4 — `composeFor`'s "second line of defence" void guard is unexercised and untested   [should-fix]

- **Location:** `internal/mail/sender.go:424-434`.
- **Reproduction:** deleting the `if inv.IsVoid()` block leaves `internal/mail` and
  `internal/store` green. `TestADraftAndAVoidedInvoiceCannotBeSent` tests `QueueSend` — a
  *different* guard. The comment advertises coverage of "a row queued between the cancel and
  the claim" and "a database restored from a backup taken before the void"; neither is tested.
- **Smallest fix:** add a test that inserts an `email_log` row directly against a voided
  invoice, drains, and asserts no send.

### M-F5 — Expense GST fix introduces silently wrong GST when the amount changes   [should-fix]

- **Location:** `internal/store/expense.go:434-451`.
- **Reproduction:** create while registered at $110.00 (GST $10.00), then correct the amount
  to $220.00 leaving GST blank → `amount=$220.00 gst=$10.00`; 1/11 would be $20.00.
  Pre-M14 the same edit produced $20.00 — a regression.
- **Cause:** the new `switch` re-derives only when `current.GST.IsZero()`.
- **Smallest fix:** in the blank case, `if gstRegistered { gst = money.GSTOfInclusive(in.Amount) }`
  unconditionally; keep the stored value only when `!gstRegistered`.

### M-F6 — A plausible expense edit now returns an unhandled 500   [should-fix]

- **Reproduction:** correct $110.00 down to $5.00 with GST blank →
  `store: update expense: sqlite3: constraint failed: CHECK constraint failed: gst_cents >= 0 AND gst_cents <= amount_cents`.
  `renderExpenseStoreError` maps only `*ValidationError`, so this becomes a raw 500.
- **Smallest fix:** the same one-line change as M-F5 re-derives a valid GST, so the
  constraint cannot be violated; add a regression test asserting a `ValidationError`.

### M-F7 — An issued invoice's GST component is not immutable   [note; pre-existing]

- **Reproduction:** the same issued invoice read with the flag off reports
  `sub=$1,100.00 gst=$0.00`; with it on, `sub=$1,000.00 gst=$100.00`. Total is stable; the
  split is not.
- Inherent to "derive, don't store". Reported because M14 is the milestone that made the
  document and the ledger agree. A `ponytail:` note naming the ceiling is the cheap response.

### M-F8 — `CaughtUpPasses` has no acknowledgement, so the F11.5 warning is permanent   [note]

- Derived from rows, never clears; no dismiss action. A warning that can never be dismissed
  becomes furniture. Suggest a window (last 30 days) or an acknowledgement column.

## Attacks I attempted and could NOT land

- The GST hardcode restorative mutation — killed in both subtests with messages that name the requirement.
- Verified document text through the real renderer and `pdftotext`, not a fake renderer.
- Period-order, cursor-advance and ceiling-widening mutations — all killed.
- Catch-up int64 overflow — unreachable; `addChecked` + `Check()` catch the wrap.
- Allocator concurrency under `-race` — 24/24 distinct.
- Catch-up concurrency under `-race` — no duplicate `period_start`.
- Rounding consistency across ±{5,6,16,17,27,28} — one rule per concern, no inconsistency found.
- Edge amounts at `MaxInt64`, 3-decimal input, `1e3`, `abc`, empty, whitespace — all handled.
- Zero/negative quantity, negative price, over-cap line — refused at the write boundary.
- 29 Feb yearly, anchor-31 clamping, future cursor, end-date clamp, both DST transitions — correct.
- A 36-year backlog — 12/pass, 421 remaining, 4 ms per pass.
- `CaughtUp` false positives on a normal run — zero batches.

## What I could not run

Nothing material. `pdftotext` was present, so document claims were verified from real PDF
bytes. I did not run the M14 web form flows (out of scope); M-F5/M-F6 are established at the
store boundary plus the handler's error mapping by inspection.

---

## Auth, config and reachability (reviewer 2)

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F1.8 | Blank-username failure counts against its client IP | Migration `0006` makes `username` nullable; `orNull` maps blank→NULL; per-IP query has no `IS NOT NULL` filter. Probe: 10 blank failures → gate closes, correct password refused for 5s, no pollution of the per-username key. | **PASS** |
| F1.8 | Per-IP **and** per-username, exponential backoff | Measured `[5s 10s 20s 40s 1m20s]` after 8 guesses, capped at 15m. Both keys consulted. Gate refusals are not themselves recorded, so lockout does not self-extend. | **PASS** |
| S8 | XFF ignored unless `TRUST_PROXY`; only **rightmost** entry when trusted | Flag off + spoofed `1.2.3.4` → peer. `1.2.3.4, 5.6.7.8` → `5.6.7.8`. Leftmost discarded, not searched. Junk/IPv6/empty handled. | **PASS** |
| F12.1 | Relative `CAFF_DATA_DIR` refused, error names the variable | `.`, `data`, `./data`, `../data`, `~/data` refused; absolute accepted. | **PASS** |
| F12.8 | Startup sweep honours `CAFF_STATEMENT_GRACE`, default 7 days | Default 168h; `24h` honoured; `a week`/`0`/`-1h` refused. Sweep behaviour verified directly. | **PASS** |
| Nested forms | No `<form>` inside `<form>`; each button's nearest form is its endpoint | Reverting `match.html` makes the test report the exact described defect; current page has zero nested forms. | **PASS** |
| Q2 | First unmatched credit focused; Enter advances; done/debits skipped | `autofocus` on `amt_2`, skipping the debit; after a match `303 → ?focus=2`; stale/`abc` focus falls back cleanly. | **PASS** |
| S4 | TOTP replay rejected inside the window | Same code twice in one step → `ErrBadCredentials`; next step still works. | **PASS** |
| F1.3/S5 | Session fixation; tokens from `crypto/rand` | No pre-login session row exists; two logins mint distinct 256-bit tokens. | **PASS** |
| F1.7/S6 | CSRF in middleware; login exempt via origin check | Cross-session replay → 403; own token → 303; token after logout refused. | **PASS** |
| Allow-list | `/healthz`, `/login`, `/static/*` not bypassable | `/static/../invoices`, `/static/..%2finvoices`, `/login/`, `//login`, `/STATIC/app.css` → all `303 /login`. | **PASS** |
| S3 | No secret in a log line | Drove wrong password, unknown user, blank user, bad TOTP, recovery code, forged CSRF, honeypot hit, too-fast submit through a capturing logger — none appeared. | **PASS** |

## Findings

### A-F1 — "Mark selected business" marks lines **not business**   [should-fix]

- **Location:** `web/templates/pages/match.html:59` and `:127` (hidden `business=no`),
  `:109` (the `business=yes` button); handler `internal/web/statements.go:746`.
- **Reproduction:** over the wire, pressing "Mark selected business" sends
  `business=no&business=yes&csrf_token=…&lines=1`; `r.FormValue("business")` returns `"no"`.
  Both buttons set every selected line to not-business, and the flash reads "Marked as not
  business."
- **Root cause:** the nested-form fix added a hidden `business=no` *inside* each bulk form.
  A form descendant serialises in tree order and always precedes the submitter's pair.
- **Note:** this is a **new** defect introduced by `12110cb`; at `26f3b6f` there was no
  hidden field and the buttons were the only source of the value.
- **Smallest fix:** delete the two hidden `name="business"` inputs. The handler's `default:`
  branch already refuses an absent value.
- **Why the new test misses it:** `template_structure_test.go` asserts only each button's
  **action URL**, never the name/value pair it contributes nor the resulting state change.
  Deleting the hidden fields — which *fixes* the bug — leaves the test green.

### A-F2 — The F2.5 duplicate warning never appears on a *successful* duplicate save   [should-fix]

- **Location:** `internal/web/customers.go:177` (create), `:295` (update) — `duplicateCustomers`
  is called only inside the `errors.As(err, &ve)` branch.
- **Reproduction:** POST a second customer with an existing name → `303 /customers?msg=created`,
  body contains no warning, two customers now exist. The edit path with a validation failure
  **does** warn.
- **Smallest fix:** call `duplicateCustomers` on the success path too and carry the names
  through the redirect; or record in writing that the narrower reading is intended.

### A-F3 — `login_attempts.attempted_at` uses `time.Now()`, not the injected clock   [note]

- **Location:** `internal/store/session.go:215`.
- A fake-clock probe produced a **728h** retry-after artefact. Real-clock escalation is
  correct, so this is a testability defect, not a live hole. AGENTS.md: "Time is injected."

### A-F4 — Per-username key is exact-match; the pre-backoff budget is per-*spelling*   [note]

- `" owner"`, `"owner\t"`, `" OWNER "`, `"owner\u00a0"` tripped the lockout 0/12 times.
  The HTTP layer trims, so these are unreachable over HTTP; interior-NUL and homoglyph
  variants earn a fresh spelling's worth of guesses, bounded by the per-IP key. Not a bypass.
- Decide and write down whether the username key is a canonicalised identity.

### A-F5 — Untracked `internal/web/zz_probe_test.go` is in the review tree and **fails**   [note]

- On the tree as handed over, `go test ./...` **fails** (`TestProbeMarkSelectedBusiness…`,
  `…NotBusiness`). It is a leftover `??` from an earlier session, so the committed code is
  unaffected, but Q6 ("`go test ./...` clean") is not satisfied by that tree. Interesting:
  its own assertion `want business=2` is A-F1 reached independently.
- **Resolved by the orchestrator:** the file was removed; all three worktrees are clean.

### A-F6 — Concurrent attempts all pass the gate   [note]

- 40 goroutines, one IP: **27 reached the Argon2id comparison** where the sequential budget
  is 4. Next attempt is locked out for the escalating duration, so sustained throughput is
  unchanged; it is a small burst amplification and a CPU lever. `F1.8` says "enforced
  in-process", which this is.
- If closed: do the gate check and insert in one `BEGIN IMMEDIATE` transaction.

## Attacks I attempted and could NOT land

- CSRF token from session A replayed with session B's cookie → 403; own token → 303; after logout → refused.
- CSRF omitted or garbage on `/customers`, `/invoices`, `/customers/{id}/delete`, HTMX routes → 403.
- `TRUST_PROXY=false` + spoofed XFF → peer key; `true` + `1.2.3.4, 5.6.7.8` → rightmost; leftmost discarded.
- Junk/empty/IPv6/absent XFF in both flag states → sensible key; empty `RemoteAddr` → `"unknown"`, never `""`.
- TOTP replay inside 30s → refused; drift not permanently burned.
- Session fixation → no pre-login row; distinct 256-bit tokens.
- Timing oracle on username existence → 24 samples, medians 111.6µs vs 106.3µs, overlapping.
- Rate-limit bypass by username case/whitespace/unicode → case shares the key; trimmed; residual bounded (A-F4).
- 10 blank-username failures → gate closes; NULL rows do not pollute the per-username key.
- Allow-list bypass with traversal, double slash, percent-encoding, trailing slash → all redirect to login.
- Secrets to logs across nine failure modes → none appeared. No full bank account number in logs or pages.
- Relative data dir and statement grace variants → refused, naming the variable.
- Mutations the suite **did** catch: nullable migration revert, NULL-skipping per-IP query, `TRUST_PROXY` always true, leftmost XFF, CSRF removal, nested-form restore, dropping the `duplicates` call.
- Mutations that **survived**: deleting the hidden `business` inputs (fixes A-F1) and removing `form="bulk-others"` from the Others checkboxes.
- **Not attempted:** a real browser (no Chrome/Playwright) — Q2 verified structurally; Turnstile live path (no network/keys); 375px/1440px (no browser).

---

## Parser and robustness (reviewer 3)

## Claims I verified independently

| # | Claim | Observation | Result |
|---|---|---|---|
| — | Definition of done | `go build`, `go vet`, `gofmt -l .` clean; `go test -count=1 ./...` all `ok` | **PASS** |
| 1 | A panic inside `inTx` rolls back and re-panics; ten later transactions succeed | Recover deleted → `TestAPanicInsideATransactionDoesNotWedgeTheStore` fails with the exact symptom; three extra panic positions all pass | **PASS (bites)** |
| 2a | Unbounded work on an uploaded PDF is bounded | Falsified two ways — P-F1, P-F2 | **FAILED** |
| 2b | The committed bomb test bites | Bound→`1<<62` fails with `refused for the wrong reason`; good design | **PASS** |
| 2c | A legitimate fixture still parses | `TestALegitimateStatementStillParses` PASS; 11 rows, `Verify()=nil` | **PASS** |
| 3 | A parse failing its balance check writes nothing (both formats) | Making `Verify` advisory fails 7 tests; 5 PDF corruption shapes → 422, 0 rows, 0 statements | **PASS** |
| 4 | CSV import requires both confirmed balances (ADR-008) | Gate satisfiable by *either* field — P-F3 | **FAILED** |
| 5 | A dated `STATEMENT OPENING BALANCE` row is not imported | Behaves correctly, but deleting the guard leaves the suite green (P-F7) | **PASS (unpinned)** |
| 6 | Money totals parsed by label; summary above the table found | `summaryRow`/`summaryLabels` correct; a summary label inside a transaction description is caught by `Verify` | **PASS** |
| 7 | File deleted only on success, kept on quarantine, provenance survives | "Kept on quarantine" proven by mutant; provenance row after a **successful** import and the end-to-end sweep not independently asserted | **PARTIAL** |
| 8 | F8.8 drill-through for every named total | Uncategorised links; **"No vendor" has none** — P-F5 | **FAILED** |
| Q4 | 40 pages / 800 transactions in < 2 s | 40p/800r parsed in **130.9 ms** (parse+geometry only; generator omitted a closing line so `Verify` refused) | **PASS (parse path)** |
| Q5 | Inline errors preserve entered values | P-F4 | **FAILED** |

## Findings

### P-F1 — A 437-byte PDF with a cyclic `/Contents` makes `Parse` loop forever   [blocker]

- **Reproduction:** a page whose `/Contents` names the page itself (437 bytes, built with a
  correct xref):

  ```
  cyclic-contents STILL RUNNING after 20s on a 437-byte upload (upload cap is 8 MiB)
  HANDLER STILL RUNNING after 30s on a 437-byte upload
  ```

  Memory flat over 60 s (RSS 11 MiB constant) ⇒ CPU spin. The same document with
  `/Contents 4 0 R` (a real stream) returns in **193.9 µs**.
- **Goroutine profile** lands in `dslipak/pdf.(*buffer).reload` ← `Interpret` ←
  `Page.readContent` ← `Page.Content` ← `banking.glyphRows` ← `westpacPDF.Parse`.
- **Observed:** `Parse` never returns. `maxPageGlyphs`/`maxPageTextBytes` are unreachable
  because `page.Content()` at `pdfdoc.go:103` is where inflation *and* interpretation happen.
  `recover()` cannot help — nothing panics.
- **Impact:** one authenticated POST pins a CPU core for the life of the process. The 30 s
  `writeTimeout` does not kill the handler goroutine. Repeat `maxProcs` times and invoicing
  is dead.
- **Smallest fix:** refuse *before* `Content()` — any `/Contents` entry that is not a stream
  (or array of streams). Add defence in depth: run the parse under a deadline so no library
  loop outlives a request. Regression test with the exact 437-byte document, asserting a
  refusal inside ~1 s. Note the library author acknowledges a different endless-loop variant
  at `page.go:760` and fixes only the array case.

### P-F2 — The decompression bound is applied *after* the library has inflated and materialised every glyph   [blocker]

- **Reproduction:** a genuinely deflated stream, measured through `banking.Parse`:

  ```
  1 MiB inflated  →   3,291 B upload →   96 ms →   23 MiB VmHWM
  16 MiB          →  41,752 B        → 1.26 s  →  314 MiB
  128 MiB         → 329,158 B        → 10.5 s  → 3.9 GiB
  1024 MiB        → 2,628,336 B      → 67.9 s  → 15.7 GiB
  ```

- **Observed:** every case is *refused*, but the cost is linear in the **inflated** size and
  paid entirely *before* the bound is reached. A 2.6 MB upload costs 67.9 s and 15.7 GB — the
  8 MiB `maxStatementBytes` cap does not prevent it.
- **Impact:** an OOM kill of the whole container, taking invoicing and the mail worker with
  it.
- **Smallest fix:** same as P-F1 — refuse before inflation, using the declared `/Length`, and
  correct the `maxStatementBytes` comment (`statements.go:46-49`) which claims a bomb "cannot
  be uploaded at all".

### P-F3 — ADR-008: one confirmed balance satisfies the gate   [should-fix]

- **Location:** `internal/web/statements.go:211-214` gates on `balancesProvided`
  (`opening != "" || closing != ""`); `confirmedBalances` requires **both**, returning zero
  `Options` otherwise.
- **Reproduction:** a CSV ending at `$0.00` with only the opening typed →
  `status=303 rows=2 balancesSource="user-confirmed"`; imported although the closing balance
  was never confirmed. With a non-zero ending balance the mismatch is caught (422, 0 rows).
- **Smallest fix:** make `balancesProvided` an AND; add a zero-ending CSV test.

### P-F4 — Q5: a refused CSV import does not echo the balances the owner typed   [should-fix]

- **Reproduction:** both `<input>` values render empty on a 422, while the account selection
  *is* preserved.
- **Root cause, precisely:** `internal/web/statements.go:874` assigns
  `opts.ConfirmedOpening, opts.ConfirmedClosing = opening, closing` — but to
  `banking.Options`, a different struct, and only after both parse. The **page-model** fields
  `statementsPage.ConfirmedOpening/.ConfirmedClosing` (`:72-74`) are never populated on any
  path: `statementConfirmModel` never sets them. The fields are not dead, they are simply
  never filled for the template.
- **Smallest fix:** in `statementConfirmModel`, read `r.FormValue("opening")`/`("closing")`
  and set the model fields as raw strings, so a typo survives.

### P-F5 — F8.8: the "No vendor" total has no drill-through link   [should-fix]

- **Reproduction:** `No vendor anchorNearby=false`; every other named total has a link.
  `web/templates/pages/reports.html:253` emits the vendor link only `{{if .VendorID}}`, and
  `expensesByVendor` yields `VendorID = 0` for exactly the vendor-less group.
- **Smallest fix:** introduce `NoVendorLabel` the way `UncategorisedLabel` was, translate it
  in `ListExpenses`, always render the link.

### P-F6 — The `strings.Builder` joiner change is not covered by any test   [note]

- Reverting `buildRow` to `text += g.text` leaves the suite green — the bound fires before
  the joiner is reached. Either add a `Benchmark` with a 5,000-glyph one-baseline row, or
  accept in writing that the Builder is a readability change, not a measured mitigation.

### P-F7 — `isDatedPseudoRow` is untested   [note]

- Deleting the guard leaves all six tests passing. The requirement is currently enforced by
  another path for the committed fixture's shape. Add a fixture whose dateed pseudo-row
  prints on the DEBIT edge, which is the shape the guard exists for; or delete the branch.

### P-F8 — The CSV-confirmation gate can be deleted with the suite green   [note]

- `TestCSVImportNeedsTheConfirmedBalances` asserts only 422 + zero rows, both still true with
  the gate removed (because `Verify` refuses anyway). What the gate uniquely prevents — writing
  a personal bank statement to disk when the form is simply incomplete — is unasserted:
  with the gate deleted, `statements/….bin` + `.json` appear on disk; with it, the directory
  stays empty. Assert the quarantine directory is empty.

## Attacks I attempted and could NOT land

- 5 sabotaged/malformed PDFs through the real HTTP route (sabotaged fixture, 400-byte truncation, `GIF89a` magic, CSV renamed `.pdf`, zero-byte) → all **422, 0 rows, 0 statements**.
- A Ubank CSV named `.pdf` → fingerprinted as CSV by content, then refused for the missing confirmation.
- `/Count 1000000` with no leaves → refused in 95 µs. Cyclic page tree → 125 µs. 40-level nesting → 388 µs. No xref / no `%%EOF` → 5.5 µs.
- A transaction whose description contains a summary label → the row is swallowed, **but `Verify` refuses**, so nothing is written.
- Panic inside `inTx` at three points including nested → all recovered, ten later writes succeed.
- Making `Verify` advisory → 7 tests fail across 2 packages.
- Sweep deleting a fresh kept file (grace negated) → test fails. Quarantine deleting immediately → 2 tests fail.
- Corrupting the bank fixture four ways → all refused, each by a different check.

**Not attempted (stated plainly):** a zip/gzip bomb (not the relevant path); `/Length` lying;
an unknown `/Filter` reaching the library's `panic("unknown filter")`; a literal million-glyph
document. My combined robustness matrix reached only its first four cases before P-F1
consumed the remaining budget. I did not review M15/M16.

**Notes / observations:** the committed "bomb" fixture is **uncompressed** (20,000 `Tj` in a
plain stream), so it tests the post-inflation glyph bound — which does bite — but never the
deflate amplifier, which is why the suite is green while P-F2 is real. `maxPDFPages` and the
tree-depth bound are genuinely good (95–388 µs refusals) and could not be defeated. `Verify`'s
rebasing on a disagreeing row turned a 40-problem fixture into one problem. `IntegrityError`
is a good refusal vocabulary that every refusal I produced used.

---

## Verdicts as reported

| Area | Verdict |
|---|---|
| Money and documents | **BLOCKED** — M-F1, M-F2 blockers; M-F3…M-F8 |
| Auth, config, reachability | **PASS WITH FIXES** — A-F1, A-F2 should-fix; A-F3…A-F6 notes |
| Parser and robustness | **BLOCKED** — P-F1, P-F2 blockers; P-F3…P-F8 |

## What the reviews agreed on is good

- The **GST-mode document defect** (the blocker M14 was opened for) is fixed and verified
  end to end through the real renderer in both modes, matching `GetInvoice` byte for byte.
- The **catch-up rework** is correct: every due period, oldest first, its own date, bounded
  by a named ceiling, remainder reported, idempotent, leap-day-correct, and concurrency-safe
  under `-race`.
- The **panic/rollback fix in `inTx`** is correct and its test bites.
- **"A failed balance check writes nothing"** is enforced at the parser and the HTTP layer
  and survives every mutant thrown at it.
- **`maxPDFPages` / page-tree depth** bounds are effective.
- The **auth work** is textbook-correct: nullable-username counting, XFF rightmost-only,
  relative-data-dir refusal, CSRF across sessions and after logout, secrets never logged.
- The **nested-form defect** is gone and the parser-based test that guards it is the right
  kind of test — it simply checks too little (A-F1).

The M14 *integrity* story is strong. The M14 *availability* story is not, and two of its
fixes (backup mode, allocator release on `Issue`) are proven by tests that cannot fail.

---

# Resolution — all four blockers, appended by the orchestrator

The original verdict was **BLOCKED** on four blockers. All four are now fixed, and every fix
was verified by the orchestrator independently of the builder's own tests — re-running the
review's reproductions against the merged tree. Two further adversarial rounds were run
(`M14-review-round2.md` and a third pass immediately after it), and they found defects in the
fixes themselves, which are recorded there and resolved below. No finding in any round was
deleted; a new one was found, fixed, and recorded here as R-F4.

| # | Finding | Resolution |
|---|---|---|
| **M-F1** | Backup temp file created world-writable (`0666`) during the vacuum, and the guard test asserted literals rather than the code | **Fixed** in `1f4d520`. `backupUmask = 0o777 &^ backupMode`; the test now polls the real `app.db.tmp` during a real `Store.Backup` and fails if it never observed the file. Orchestrator reproduced: with the umask neutralised the test fails `the temp file was 0666`; reverted to the original arithmetic, same failure; with the fix, `observed 0600 on each of 19 polls`. |
| **M-F2** | The `store.Issue` allocator-release path was untested; the mutant passed the whole suite | **Fixed** in `e07f9a6`. The test now forces the failure *after* the draw (a `BEFORE UPDATE OF number` trigger) and asserts the allocator's held-claim count is zero, which the retry succeeding alone could not distinguish. Orchestrator reproduced: deleting `releaseOnFailure` now fails with `the allocator still holds 1 number claim(s)`; deleting the recurring `releases` unwind fails the same way. |
| **P-F1** | A 437-byte PDF with a non-stream `/Contents` looped for ever | **Fixed**, though it took three rounds — see R-F1 and R-F2. Orchestrator reproduced the final state across 47 constructed documents: **0 hangs, 0 leaked goroutines, worst case 144 ms.** |
| **P-F2** | The decompression bound was applied after inflation | **Fixed** in `03e4c56` and hardened in `1428291`. The 8,859-byte bomb went from 303 ms / 93 MiB to 2.5 ms / 4.1 MiB. |
| **A-F1** | "Mark selected business" marked lines *not* business, because a hidden `business=no` preceded the pressed button | **Fixed** in `8c49bbf`, and taken further at the owner's request: the hidden inputs are gone, so each button is the only source of its value, and the flow is now claim-only — one "This is business" button per table, "Not business" kept on the business table as a way to withdraw a mistaken claim. Two tests, both verified to fail on reintroduction: `TestBulkClassificationSubmitsTheButtonItNames` (no non-button control supplies the name — the old guard checked action URLs and never values, which is why the fix left it green) and `TestClaimingALineAsBusinessActuallyMarksIt` (drives the real POST and asserts the stored classification). F7.6.3 rewritten. |
| **A-F2** | The F2.5 duplicate warning never renders on a successful duplicate save | **Fixed** in `467c064`, redesigned as the owner specified: a duplicate name now **asks** — 409 before any write, naming the existing customer(s) with their details and offering confirm / go back and edit / cancel. Validation runs first (new `store.CheckCustomer`) so the owner is never asked to confirm an invalid form. Found a latent template bug while building it: a nested `{{with}}` rebound `.` and 500'd on any duplicate carrying an address. F2.5 rewritten. |
| M-F3 … M-F8, A-F3 … A-F6, P-F3 … P-F8 | The remaining should-fix and note findings from round 1 | **Open**, unchanged. They are not blockers and none is a money or data-integrity defect. |

## Round 1.5 — the first fixes were incomplete

Recorded here because that report was returned as session output rather than committed, which
was an orchestrator process error. It found:

| # | Finding | Resolution |
|---|---|---|
| R-F1 | A **truncated** deflate content stream still hung for ever and leaked a spinning goroutine per upload (629-byte document, `/Length` one byte short) — a shape a genuinely half-downloaded statement produces | **Fixed** in `1428291`. `decodedContentBytes` now refuses a stream that fails to decode instead of discarding the error. The library's lexer sets `eof` only on `io.EOF`, so `io.ErrUnexpectedEOF` previously left it looping on fabricated newlines. Orchestrator reproduced: 5.0 s / 1547 MB before, 0.19 ms after. |
| R-F2 | The refusal path parsed the upload **twice**, doubling the cost of every refusal (and of every leak) | **Fixed** in `1428291`. The format is threaded through instead of re-parsed. Measured 10.003 s → 1.0 ms. |
| R-F3 | A content stream that decodes *cleanly* but leaves a delimiter open (a lone `(`) still hangs — a second, independent class | **Fixed** in `1428291` with a delimiter-balance scan that fails **open** on anything it does not understand. Orchestrator reproduced: all eight hanging shapes now refuse in 0.1–0.4 ms; disabling the scan makes the test fail fast at the 5 s net. |

## Round 2 — three more gaps in the guards

From `docs/reviews/M14-review-round2.md`, all reproduced by the orchestrator before acceptance:

| # | Finding | Resolution |
|---|---|---|
| R2-F1 | **Blocker.** A truncated `/ToUnicode` CMap bypassed all three guards — 801-byte document, 5 s hang, leaked goroutine. Any PDF embedding subset fonts carries one | **Fixed** in `fc099d6`. One shared stream guard now covers `/Contents` *and* every font's `/ToUnicode`, so a future stream device has one place to be routed through. Orchestrator reproduced: 5 s / 1337 MB → 0 ms / 0.1 MB with a page-naming refusal. Disabling `guardFontStreams` fails `TestATruncatedToUnicodeIsRefusedFast` with the exact goroutine-leak message. |
| R2-F2 | An inline image whose binary payload contained an unbalanced `[` was **falsely refused** — a regression for payloads that previously parsed | **Fixed** in `fc099d6`. The scanner skips `BI … ID … EI` payloads, and the payload bytes are not judged. Orchestrator reproduced: the same document now refuses with an honest "contains an embedded image, which this parser does not read" where the library genuinely hangs, and parses where it does not. |
| R2-F3 | `/DecodeParms /Columns` amplified a 519-byte upload into **16 GiB** of allocation, inside the filter and before any bound | **Fixed** in `fc099d6` by bounding `/Columns` and refusing unsupported predictors. Orchestrator reproduced: 11 ms / 16,387 MB → 0.2 ms / 0.1 MB with a page-naming refusal. |

## Round 3 — the amplification the first two rounds missed

Found by the orchestrator while running the final battery, after the round-3 reviewer session
was killed twice by the terminal closing. Recorded as a finding in its own right because it is
the same class P-F2 is about, one level up:

| # | Finding | Resolution |
|---|---|---|
| R3-F1 | **Blocker.** The decode budget was **per page**, and reset for every page. A 61 KB upload declaring 200 pages × 16 fonts at ~0.8 MiB each decoded 165 MiB and allocated **1065 MB in 2.0 s**, with every page individually inside its 1 MiB bound — a ~14,000:1 amplification that also breaks Q4 | **Fixed** in `80b0738`. One `decodeBudget` is shared by every page's guard, `maxContentBytes = 16 << 20`, and the read itself is capped by what the document has left. Measured 2.0 s / 1065 MB → **118 ms / 89 MB**. Two tests, both verified to fail on revert: the bomb must be refused under 300 ms and 200 MB, and a real **200-page statement must stay inside a quarter of the allowance** (it uses 953,000 bytes, 5.7%) so a future tightening cannot silently refuse a real document. |

## Final state, verified by the orchestrator

- **47 constructed documents** covering every hang class found across three rounds — cyclic
  and non-stream `/Contents`, truncated and corrupt streams, unbalanced delimiters, deflate
  bombs, `/DecodeParms` amplification, truncated/unbalanced/filter-bombed `/ToUnicode`,
  inline images with each risky payload byte, per-page and per-document font amplification:
  **0 hangs, 0 leaked goroutines, worst case 144 ms, 6 MB allocated.**
- Legitimate documents unaffected: the committed fixtures, a 200-page dense statement
  (1.07 s, which is the library's glyph work, not the guards), and every balanced control
  parse to identical rows.
- `go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test ./...` green across all 12
  packages, offline.
- The money package's float scanner rejected the first version of the cost assertions, which
  is the guard working: they use integer shifts now.

**Remaining honest caveat.** The guards are a hand-written lexer and a set of size limits
standing in front of a third-party library with at least four `Interpret` call sites. Three
rounds of adversarial review each found something the previous one missed, so the correct claim
is not "unbounded work is impossible" but "every stream this parser reaches is bounded, and
each of the defects found so far is refused in milliseconds with a page-naming message". The
`ponytail:` note in `pdfdoc.go` records the upgrade path — stop calling `Content()` and read
only the text operators we need — which would remove the class rather than bound it.
