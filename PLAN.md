# PLAN.md — caff-invoices

Execution plan for an orchestrating agent. Read [`AGENTS.md`](AGENTS.md) first, then this
file, then `docs/requirements.md` for the spec. Tick checkboxes as work lands; append to
`PROGRESS.md` at the end of every session.

Status legend: `[ ]` not started · `[~]` in progress · `[x]` done and verified ·
`[!]` blocked (reason recorded in `PROGRESS.md`)

## Where we are / what is next

- **Completed:** M0–M13. All fourteen milestones. The last handover entry is at the end
  of `PROGRESS.md`.
- **Milestone 14 — Review defects, catch-up, and reachability: the blockers are closed.**
  The adversarial review (`docs/reviews/M14-review.md`) returned **BLOCKED** on four blockers;
  all four are now fixed, each verified by re-running the review's own reproduction against the
  merged tree, and the resolution table is appended to that report. Two further review rounds
  (`M14-review-round2.md` and the round-3 pass) found defects *in the fixes*, which are also
  fixed and recorded — the parser took three rounds, and the honest claim is "every stream this
  parser reaches is bounded", not "unbounded work is impossible".
  **Still open, not blockers:** the round-1 should-fix and note findings (A-F1 "Mark selected
  business" marks not-business, A-F2 the duplicate warning on a successful save, and the
  M-F3…M-F8/P-F3…P-F8 items). They are listed in the resolution table; none is a money or
  data-integrity defect. That is the next task under M14.
- **Also completed: Milestone 15 — item codes (owner feedback, 2026-11-29).** Asked for
  during manual testing; planned in [`docs/plan-line-items-m15.md`](docs/plan-line-items-m15.md)
  and built. The catalogue (`/items`), the code on a line, the picker, the add-from-the-editor
  round trip, and the conditional `ITEM` column on the PDF. ADR-018 records the one decision
  that shaped it. M14's review box stays open and is unaffected.
- **Also completed: Milestone 16 — optional purchase order (owner request, 2026-11-30).**
  "Invoices need an optional Purchase Order field PO." A nullable, length-capped
  `purchase_order` on `invoices` and on `recurring_invoices`, printed on the PDF and repeated
  in the email body only when set. ADR-021 records why it is a snapshot string rather than a
  table. Also does not touch M14's review box.
- **Then:** the owner works `docs/runbooks/deployment.md` § E–I. No agent may mark those
  passed.

---

## 0. Ground rules

- This is a **new project**. Nothing here imports from another repo; sibling projects
  in `~/projects` are reference material for patterns only.
- **One milestone at a time.** Do not start milestone N+1 while N's acceptance criteria
  are unproven. Later milestones assume earlier ones exist.
- **Vertical slices.** Store → service → handler → template → test. Never leave a route
  unregistered or a store function unused.
- Every milestone ends with: `go build ./...`, `go vet ./...`, `gofmt -l .`,
  `go test ./...` all clean and offline; `PLAN.md` ticked; `PROGRESS.md` appended.
- When a decision changes behaviour or trades something away, add an ADR in
  `docs/decisions/`. Not a comment, an ADR.
- **If reality diverges from this plan, edit this plan and say why in `PROGRESS.md`.**
  Never silently reorder or drop a milestone.
- Uncertainty is a deliverable in this plan. Where a milestone must choose something
  (encryption mechanism, PDF library), it is a **spike with written evidence**, not a
  guess taken on faith.

### Definition of done (every milestone)

1. Acceptance criteria **demonstrated** — a command run, a test passing, a file
   inspected. "Implemented" is not evidence.
2. `go build ./...` `go vet ./...` `gofmt -l .` `go test ./...` clean, offline.
3. `docs/requirements.md` updated if behaviour is now defined more precisely than before.
4. `PLAN.md` checkboxes ticked; `PROGRESS.md` entry with what happened, including
   surprises, deferrals, and anything that needs a decision.
5. **Adversarial review** run for M2, M3, M5, M7, M9, M13 (and any milestone that
   touches money, auth, email or parsing). Report committed to `docs/reviews/`.
   Findings fixed or explicitly accepted in writing, in the report.
6. No secret, real customer detail, or key in the repo.

### Milestone dependency graph

```
M0 scaffold
 ├─> M1 encryption + store + backup      (blocks everything: no DB, no app)
 │    ├─> M2 auth/session/ratelimit      (blocks all pages)
 │    │    └─> M3 money + numbering      (pure logic; only needs Go)
 │    │         └─> M4 customers/vendors
 │    │              ├─> M5 invoices ──> M6 PDF ──> M7 email
 │    │              │         └─> M8 payments ──> M9 statements/reconcile
 │    │              └─> M10 expenses
 │    │                        └─> M11 reports (needs M5 + M8 + M10)
 │    │                                  └─> M12 recurring invoices
 │    └─────────────────────────────────────> M13 hardening (last, cross-cutting)
 └─> (M1 spike may fall back to SQLCipher: see ADR-002)
```

M3 can be built in parallel with M1/M2 (it is pure Go, no DB). M10 and M9 can run in
parallel once M5/M8 land. M13 must be last.

**The plan stops at M13's handover.** Nothing in this plan runs Docker, pushes an image,
or touches Coolify or StorJ. Deployment is a separate, owner-executed step documented in
`docs/runbooks/deployment.md`. An agent that cannot run a command must mark the criterion
pending, never pass it by proxy.

---

## Milestone 0 — Scaffold, build, config, deploy skeleton

**Goal:** a container that starts, reports unhealthy without a database, and has a
reproducible build. No features.

**Deliverables**
- `go mod init github.com/CaffeinatedTech/caff-invoices`, Go toolchain pinned in `go.mod`.
- `cmd/caff-invoices/main.go` with subcommands via stdlib `flag`: `serve`, `worker`,
  `migrate`, `bootstrap-admin`, `healthcheck`, `version`.
- `internal/config`: env loading with the table in `AGENTS.md`, validation at startup
  that fails naming the offending variable. Tests for every required-missing case.
- `internal/web`: `net/http` server, middleware chain (security headers, request ID,
  recovery, logging), `GET /healthz` returning unhealthy until M1 wires the DB.
- Templates: `html/template` layout + one page, `//go:embed`. HTMX vendored into
  `web/static/`. Tailwind input + build target.
- `Dockerfile`: multi-stage, distroless or minimal non-root runtime, `HEALTHCHECK`
  calling the binary's `healthcheck` subcommand, `/data` volume.
- `Makefile` with `build`, `test`, `vet`, `fmt`, `css`, `run`.
- `.gitignore` before the first commit: `*.db`, `*.db-wal`, `*.db-shm`, `.env`,
  `data/`, `*.pdf` in fixture dirs holding real statements, backups.
- `README.md`: what it is, how to run, the env table, "losing `CAFF_DB_KEY` is
  permanent data loss" stated plainly.

**Acceptance criteria**
- [x] `make vet fmt test` clean; `go test ./...` offline.
- [x] The binary builds for `linux/amd64` and `linux/arm64` with
  `CGO_ENABLED=0 GOOS=linux go build` — this is the local proof that the pure-Go
  stack (ADR-002) has no C toolchain dependency.
- [x] `./caff-invoices healthcheck` exits non-zero without a DB; the exit-0 half needs
  M1 and is not claimed here.
- [x] Start the server locally, `curl /healthz` returns JSON with an explicit status.
- [x] `CAFF_DB_KEY` missing → startup fails with a message naming it. No silent default.
- [x] Repo contains no secrets: `grep -ri` for a key/secret pattern finds nothing but
  placeholders.
- [!] The `Dockerfile`/`.dockerignore` criteria are **inspection-only and unverified**:
  no daemon exists in this environment. Reviewed against checklist D and recorded in
  `docs/runbooks/deployment.md` § D2; `PENDING OWNER`.

**Docker is written but NOT executed in this plan.** No Docker daemon is available to
the build agent. The `Dockerfile` and `.dockerignore` are deliverables and are
**reviewed by inspection** against checklist D in `docs/runbooks/deployment.md`. M13
records them as "unverified in this environment" rather than pretending they were
tested. This is a deliberate, documented gap — do not mark a Docker-dependent criterion
as passed.

**Review focus:** a reviewer checks the Dockerfile by inspection for: non-root `USER`;
pinned base image digests; no secrets or build args carrying secrets; correct static
build flags; `HEALTHCHECK` invoking the binary's own subcommand; and that the build
needs no CGO now that ADR-002 is pure Go.

---

## Milestone 1 — Encryption, store, migrations, backup/restore

**Goal:** the encrypted database exists, migrates, refuses the wrong key, and can be
backed up and restored. This is the foundation everything else stands on.

**Spike first (time-boxed, evidence or it did not happen) — ADR-002 validation.**
The mechanism is already decided (pure Go, `ncruces/go-sqlite3` + Adiantum VFS). This
spike proves the mechanics work; it does not re-open the choice.
- [x] Write and read a row through the encrypted open path.
- [x] Wrong key → open fails closed, and **no empty database file is created**.
- [x] On-disk file is ciphertext: a known plaintext (e.g. a unique customer name)
      is **not** found by `grep -c` / `strings` on the `.db`, `-wal`, `-shm` files.
- [x] `VACUUM INTO` backup produced from the live connection reopens with the same key
      and yields the same rows.
- [x] Cross-builds for `linux/amd64` and `linux/arm64` with `CGO_ENABLED=0`.
      Evidence: `docs/decisions/README.md` § "ADR-002 validation record". The spike is
      `internal/store/encryption_test.go`, not a throwaway program.
- [x] Record the observed output in ADR-002. **If any check fails, STOP and escalate to
      the owner** — do not switch to SQLCipher/CGO on your own authority; the owner has
      declined CGO (ADR-002).

**Deliverables**
- `internal/store`: `Open(dir, key)`, per-connection initialiser applying the key
  **first**, pragmas (`foreign_keys`, `WAL`, `busy_timeout`, `temp_store=memory`),
  decrypting health ping, `Close`.
- `internal/store/migrations`: embedded `NNNN_name.sql`, forward-only, applied in a
  transaction, `PRAGMA user_version` in lockstep. Refuse to run if the DB version is
  newer than the newest embedded migration.
- Schema v1: `customers`, `vendors`, `invoices`, `invoice_lines`, `payments`,
  `expenses`, `bank_accounts`, `bank_statements`, `bank_transactions`,
  `bank_matches` (ADR-010; PLAN previously said `reconciliations`), `email_log`, `email_bounces`, `suppressions`,
  `invoice_sequences`, `recurring_invoices`, `sessions`, `login_attempts`, `settings`,
  `audit_log`. Constraints carry the invariants from day one:
  - `invoice_sequences` primary key on `(prefix)` with the counter as the value.
  - `payments.invoice_id` FK with `ON DELETE RESTRICT`.
  - `bank_transactions` unique on `(statement_id, seq)` **and** an index supporting the
    dedupe key `(bank_account_id, date, description_norm, amount_cents, occurrence)`.
  - **Added (2026-11-27, during M1):** `recurring_invoice_lines`, mirroring `invoice_lines`,
    because F11.1/F11.2 require template line items to exist and to be snapshot-copyable
    and this list had nowhere to put them.
  - **Quantity is not a float.** F4.2 allows fractional quantities (hours), and a `REAL`
    quantity multiplied by a price puts a float into a money path, which AGENTS.md
    non-negotiable 2 forbids. Quantity is an integer scaled by a documented factor
    (`quantity_milli`, thousandths) on both line tables.
  - **Corrected (2026-11-27, during M1):** F11.1 makes `recurring_invoices` the *template*
    table, and a template has no `period_start`, so a unique key on that table cannot
    express F11.4. The uniqueness lives on the **generation**: `invoices` carries
    `recurring_template_id` and `period_start`, with a UNIQUE index on the pair where the
    template is not null. One period is generated once, ever. See F11.4.
  - `invoices.number` unique where not null.
- `--healthcheck` does a decrypting read; exit code drives Docker/Coolify.
- `runbooks/backup-restore.md` + `scripts/backup.sh`: `sqlite3 .backup` to staging,
  tar+gzip, `aws s3 cp` to StorJ, retention, monitor ping — same shape as the sibling
  projects (`staticsend/backup.sh` is the reference).
- **A restore drill executed and written down** — not a documented procedure, an
  actual run: backup, destroy a scratch DB, restore, verify row counts and that the
  key still opens it.

**Acceptance criteria**
- [x] Migrations apply from empty to v1 in one transaction; re-running is a no-op.
- [x] `go test` covers: wrong key fails closed; a migration that fails mid-way rolls back;
  the DB file and its WAL contain no plaintext marker.
- [x] The restore drill is recorded in `runbooks/backup-restore.md` with the commands and
  the observed output, dated.
- [x] `VACUUM INTO` backup size is sane and the archive restores.
- [!] The live-StorJ half of the drill is `PENDING OWNER` (deployment § G). The local
  drill is done; the bucket is not, and is not claimed.

**Review focus (adversarial):** wrong-key behaviour, whether any code path can open
unencrypted, whether backups are restorable, whether the key can leak via a URI, log,
or error string.

---

## Milestone 2 — Auth, sessions, CSRF, rate limiting, bot mitigation

**Goal:** one account, long-lived sessions, everything else locked behind it.

**Deliverables**
- `internal/auth`: Argon2id hashing with parameters in config and rehash-on-login
  when they change; constant-time verification.
- `bootstrap-admin` subcommand: password from **stdin or env**, never argv; refuses if
  an account exists; prints nothing sensitive.
- Sessions per ADR-005: server-side rows, `crypto/rand` token in a `__Host-` cookie,
  only SHA-256 hashes stored, absolute TTL + sliding on use, expired-row sweep at
  startup, POST-only logout.
- CSRF: per-session token, validated on every mutating request including HTMX
  (`hx-headers` on the shell + hidden field in forms). Token rotation on login.
- Rate limiting: token bucket keyed on client IP **and** username, exponential
  backoff, persisted so it survives restart. Correct proxy handling via
  `CAFF_TRUST_PROXY`.
- Bot mitigation: minimum-response-time check, honeypot field, optional Turnstile
  (disabled when unset).
- TOTP (F1.10) — **off by default, enabled from inside the app** at Settings, not via
  env/CLI/bootstrap. Single-use enrollment confirm, hashed recovery codes shown once,
  password-gated disable, `DISABLE_2FA` break-glass with a loud startup warning. The
  login page renders the TOTP field only when the account has it enabled.
- Auth middleware with an explicit, tiny allow-list: `/healthz`, `/login`,
  `/static/*`, `/favicon.ico`. A route not on the list is authenticated by default
  (deny-by-default wiring, not allow-by-default).
- Login/logout pages, "signed in as" shell, session list with revoke.

**Acceptance criteria**
- [x] Unauthenticated request to any route except the allow-list → redirect to
  `/login`, never a 500 and never a rendered page. (`TestUnauthenticatedGetsNoPage`,
  `TestUnauthenticatedHTMXGets401`, `TestAllowListCannotBeBypassedByPathShapes`.)
- [x] A session survives a restart (it is a DB row) and an idle active user within the
  sliding window is not logged out. Tested. (`TestSessionSurvivesRestart`,
  `TestSlidingExpiryDoesNotLogOutAnActiveUser`.)
- [x] Replay of a CSRF-less POST → 403. Tested for both form and `HX-Request` paths,
  and for logout. (`TestCSRFlessPostIs403`.)
- [x] 20 wrong passwords → lockout with backoff; a correct password during lockout is
  refused. Tested at the service and HTTP layers.
  (`TestLockoutAfterRepeatedFailures`, `TestLockoutThroughTheForm`.)
- [x] Wrong key or missing account → the app serves only `/login`/bootstrap, never
  data. (`TestNoSessionForNoAccount`; the key half is M1's `store.Open` refusal, which
  `serve` treats as a startup error.)
- [x] `grep` proves no password, token, or secret in any log line at debug level.
  (`TestNoSecretsInLogs` runs a wrong password, a login, a page view and a logout
  against a capturing debug logger and asserts none appear.)
- [x] Bot mitigation is on the login path and off by default:
  honeypot and timing tests, and Turnstile only when both keys are configured.
- [x] TOTP: enrolment, single-use confirm, hashed single-use recovery codes, and
  password-gated disable, all through the UI. (`TestTOTPEnrolmentThroughTheUI`,
  recovery-code tests in `internal/auth`.)
- [x] The allow-list is a closed list in one place (`publicRoutes`, `authmw.go`), and
  the gate is deny-by-default: a route not listed is authenticated.

**Review focus (adversarial, mandatory):** session fixation, CSRF bypass via HTMX,
rate-limit bypass via `X-Forwarded-For` when proxy is off, timing attack on password
compare, TOTP replay within the drift window, and whether the allow-list can be
bypassed by path traversal or a trailing slash.

---

## Milestone 3 — Money core and invoice numbering

**Goal:** the two pieces of pure logic that the whole app's correctness rests on. No
DB, no HTTP — this milestone is testable in isolation and should be built in parallel
with M1/M2.

**Deliverables**
- `internal/money`: an `int64`-cents type with parse, format (AUD), add, subtract,
  multiply-by-quantity with documented rounding, and GST at 1/11.
  - `GSTInclusive(total) = round_half_up(total / 11)`
  - `GSTExclusive(sub) = round_half_up(sub * 10 / 100 * 100/100)` — derive from the
    inclusive amount, never by two independent roundings.
  - Explicit, tested rule: line GST is computed per line and summed; the document GST
    is that sum; `subtotal + gst == total` is asserted.
- `internal/invoice`: totals computation from lines (mixed GST treatments:
  `gst`, `gst-free`, `input-taxed`), status derivation (`draft`, `issued`,
  `part-paid`, `paid`, `void`, and `overdue` as a *function* of due date + outstanding),
  and the number allocator interface.
- Number allocator against `invoice_sequences` (ADR-007): single transaction,
  `UPDATE ... RETURNING` or a guarded `UPDATE`; format `INV-{year}-{seq}` with
  `{year}` = calendar year of issue; **sequence continuous forever**, seeded once from
  `INVOICE_START` and refused if invoices already exist; minimum-width padding;
  `R` prefix support (F11.3); rendered string also `UNIQUE`; never reuses.
- Australian financial year helpers: `FYFor(t)`, `FYBounds("2026-27")`, label
  formatting, and leap-day-safe boundaries.

**Acceptance criteria**
- [x] Table-driven tests for: 1/11 rounding at every boundary cent ($0.01..$1.00, and
  the classic cases where naive truncation differs), mixed GST lines, zero-quantity,
  fractional quantity, and a 1000-line invoice.
- [x] **Concurrency test:** 50 goroutines issuing invoices simultaneously produce 50
  distinct, gapless numbers. Run under `-race`.
- [x] Status derivation tests, including "issued, due yesterday, unpaid → overdue" and
  "paid in full → paid even though the due date passed".
- [x] FY bounds tests: 30 June vs 1 July boundary at 00:00, and 29 February.
- [x] Property-ish test: for random totals, `subtotal + gst == total` always.
- [x] Adversarial review: `docs/reviews/M3-money-and-numbering.md`. Two real money
  defects found and fixed (silent sum overflow; unknown GST treatment treated as
  GST-free), plus three smaller ones. M5 must refuse a negative unit price or quantity
  at the boundary — see that report's F4.

**Review focus (adversarial, mandatory):** rounding direction, double-rounding,
float contamination, allocator race, `R`-prefix collision with a manual number, and
whether a voided number can be reissued.

---

## Milestone 4 — Customers and vendors

**Goal:** the first real screens; establishes the CRUD + HTMX + template pattern every
later milestone copies.

**Deliverables**
- Store: create, update, archive, list with search, get. Unique-ish advisory
  duplicate warning (F2.5). Email normalisation (F2.3).
- Handlers + templates: list (searchable, HTMX live filter), create/edit form with
  inline validation, archive with confirmation, detail page showing related invoices
  and payments (empty at this stage).
- Shared template components extracted here: form field with error, flash toast via
  `HX-Trigger`, confirm dialog, empty state, pagination. **These are reused by every
  later screen — get them right once.**

**Acceptance criteria**
- [x] Create with only a name works (F2.1). Everything else optional.
  (`TestCustomerCreateWithOnlyAName`, `TestCustomerMinimumIsAName`.)
- [x] Validation errors return the same form partial with values preserved (Q5).
  (`TestValidationReturnsTheSameFormWithValuesPreserved` asserts the form comes back,
  the submitted phone and notes are still there, the message is rendered and the field
  is `aria-invalid`.)
- [x] Works with JavaScript disabled: full-page submit, full-page redirect (Q1).
  (`TestWorksWithoutJavaScript`; and the HTMX search is proved to be an enhancement by
  `TestHTMXSearchReturnsOnlyTheResults` returning a fragment only when asked.)
- [x] Archived customer disappears from pickers, and their existing invoices still
  render and re-PDF correctly. The picker half is
  `TestArchivedCustomerDisappearsFromPickers` / `TestArchiveHidesFromPickersButKeepsTheRow`;
  the invoice half is M5 (the row and its number are untouched by archiving, and
  `TestDeleteRefusesWhileAnInvoiceReferences` proves the invoice still pins the
  customer).
- [x] Attempting to archive a customer is allowed; attempting a hard delete while
  referenced is refused with a clear message (F2.4).
  (`TestDeleteReferencedCustomerIsRefusedWithAMessage` — the refusal reaches the user as
  `?err=referenced` and a sentence naming archiving, not a 500.)
- [x] Mobile check at 375 px documented in `PROGRESS.md`. The responsive structure
  (viewport meta, `overflow-x-auto` tables, `min-w-0 flex-1` search, stacked then
  `sm:` grid address fields, wrapping nav) is in place; the visual check is recorded as
  an owner step, not claimed.
- [x] XSS through name/notes is escaped (`TestCustomerNotesAreEscaped`), SQL injection
  and wildcard escaping in search are tested
  (`TestCustomerSearchIsParameterisedAndEscaped`), and the new screens sit behind the
  M2 gate and CSRF (`TestCustomerPagesRequireAuthAndCSRF`).

**Review focus:** XSS through name/notes (template escaping), SQL injection in search,
and whether archive can orphan or hide financial history.

---

## Milestone 5 — Invoices

**Goal:** create, issue, and read invoices. The core legal document.

**Deliverables**
- Store: invoice CRUD in `draft` only, line item CRUD, issue (allocates number, makes
  immutable), void with reason, list/filter by status and customer and FY.
- Handlers + templates: draft editor with dynamic line items (HTMX add/remove row,
  server-computed totals on each change so the total is never client-authoritative),
  issue confirmation showing the number that **will** be allocated, invoice detail,
  void with reason, list with filters.
- Immutability enforcement **in the store layer**, not just the UI: any update to an
  issued invoice's amounts is an error the tests assert.
- Status + outstanding derived on read (F4.5).
- Register the routes with auth + CSRF.

**Acceptance criteria**
- [x] Draft has no number; issuing allocates exactly one, atomically.
  (`TestDraftHasNoNumberAndIssueAllocatesExactlyOne`; the allocation is
  `UPDATE ... RETURNING` inside the issue transaction, and
  `TestAllocatorConcurrentGaplessAgainstSQL` proves 50 concurrent issues produce 50
  distinct gapless numbers under `-race`.)
- [x] Editing an issued invoice is impossible through any route; a store-level test proves
  it (not just a missing UI button). (`TestIssuedInvoiceIsImmutableThroughEveryRoute`,
  `TestEditingAnIssuedInvoiceIsRefusedAtEveryRoute`; mutation-verified — dropping
  `AND issued_at IS NULL` fails it.)
- [x] Totals computed server-side; client-submitted totals are ignored. Tested by posting
  a forged total. (`TestClientSubmittedTotalsAreIgnored` posts `total`, `gst`, `subtotal`,
  `amount`, `line_total` and the stored total is still the arithmetic one.)
- [x] Void keeps the number and the record; the number is never reissued.
  (`TestVoidKeepsTheNumberAndTheRecord`, `TestVoidThroughTheFormKeepsTheNumber`,
  `TestIssueRefusesAVoidedInvoice`.)
- [x] Invoice list filters by FY and by status with correct boundaries.
  (`TestListFiltersByFinancialYearAndStatus` — 30 June 2026 in FY2025-26, 1 July 2026 in
  FY2026-27, and an unknown status is a validation error rather than an empty page.)
- [x] Attempting to issue a draft with no lines or a missing customer is refused inline.
  (`TestIssueWithNoLinesIsRefusedInline`, `TestMissingCustomerIsRefusedInline`; the
  refused issue allocates nothing — asserted on the counter.)
- [x] The issue confirmation shows the number that will be allocated, without drawing it.
  (`TestIssueConfirmationShowsTheNumberThatWillBeAllocated`,
  `TestNextInvoiceSequencePeekDoesNotDraw`.)
- [x] The M3 review's transferred obligation is closed: a negative unit price or quantity
  is refused at the boundary with a field message, and the schema refuses it too.
  (`TestNegativeLinesAreRefusedAtTheBoundary`, four sub-cases.)
- [x] The M4 pattern rules reach the new screens: archived customers out of the picker,
  LIKE wildcards escaped, `on*=` handlers absent (CSP), and the ten new routes behind the
  gate and CSRF. (`TestDraftCustomerPickerOmitsArchived`,
  `TestInvoiceListSearchIsParameterised`, `TestInvoiceScreensRequireAuthAndCSRF`,
  `TestNoInlineEventHandlersAnywhere`.)

**Review focus (adversarial, mandatory):** client-supplied money fields being trusted,
immutability bypass, number allocation under failure/retry, IDOR (fetching another
customer's invoice by id — there is one user, but the pattern still matters for
correctness), and void-then-reissue number handling.

- [x] **Adversarial review run and resolved.** `docs/reviews/M5-invoices.md`; two
  blocker-class money defects found and fixed with tests that fail when the fix is
  reverted (a mis-typed price became `$0.00` and could be issued; the per-line cap was
  enforced only on the read path, so a fat-fingered price made every invoice screen 500
  with no way to correct it), plus four should-fix/note findings. Two accepted in writing.
  `PROGRESS.md` records which of my own mutation-audit rows missed them and why.

**Known gaps, recorded rather than claimed:** the concurrency test proves gaplessness but
cannot detect a non-atomic increment, because `inTx` takes `BEGIN IMMEDIATE` and
serialises writers. `UPDATE ... RETURNING` is kept for correctness without relying on that
mode, and the test does not claim more than it shows — the reviewer independently agreed,
and added that relaxing the mode makes a read-then-write fail with `database is locked`
rather than duplicate numbers. See `PROGRESS.md` for both mutation audits.

## Milestone 6 — PDF invoices

**Goal:** a deterministic, stored, correctly-named PDF that satisfies ATO tax-invoice
requirements.

**Deliverables**
- ADR-003 spike: pick and pin the pure-Go library with a rendered sample of the real
  invoice layout. Record what was evaluated and why.
- `internal/pdf`: renderer producing the invoice document. Layout is code, with the
  business identity and payment details from config.
- Document content: heading **"Invoice"** with `GST_REGISTERED=false` (the actual
  state) showing a **`$0.00` GST line with "GST not collected"** (F5a), seller identity
  + ABN, issue date, description of supply, invoice number, due date, and payment
  details (BSB, account number, account name, **PayID**). With `GST_REGISTERED=true`
  the heading becomes "Tax invoice", GST is 1/11, and the $1,000 buyer-detail rule
  applies. **Both modes tested.**
- Storage: render on issue, store the bytes. **Identity is the content hash**, not
  the generator version — a config change alters the document without altering the
  layout, and a layout-version key would refuse the corrected document. Re-render
  appends a version; the emailed bytes are never silently replaced.
- Determinism (F9.2): no wall-clock, no random document ID per render, and the
  library's map-ordered resource catalog sorted. Tested by rendering twice, across
  a second boundary, and across processes.
- Filename: `2026-0001-Acme-Pty-Ltd-INV.pdf` (F9.3), sanitised, RFC 2231-safe.

**Acceptance criteria**
- [x] Rendering the same invoice twice yields **byte-identical** output. Tested
  (`TestRenderIsDeterministic`, `…AcrossAChangedClock`); a removed `SetCatalogSort`
  fails it (mutation-verified).
- [x] The PDF passes a validity check (`pdfinfo`/`qpdf --check`) and opens in a
  viewer. `TestPDFPassesAValidityCheck`; live download ran `pdfinfo` clean.
- [x] A generated sample is committed under `docs/reviews/fixtures/` (synthetic data
  only) and visually inspected; `PROGRESS.md` records what was looked at.
  `docs/reviews/fixtures/invoice-sample.pdf` + a rasterised check of both GST modes.
- [x] Amounts in the PDF match the store exactly, including the GST line.
  `TestEachLineTotalIsTheStoredOne`, `TestEveryFigureOnThePageComesFromTheDocument`;
  recompute-at-render mutation fails.
- [x] The $1,000 threshold path is tested: buyer details present above, absent
  below. `TestBuyerDetailsAppearOnlyWhenRequired` + live drill.
- [x] Render time < 200 ms for a 20-line invoice (Q3). Measured: ~1 ms; the suite
  asserts < 200 ms with a 5× note in `TestRenderIsUnder200ms`.
- [x] ADR-003 spike resolved: `phpdave11/gofpdf` v1.4.3, with evidence in
  `docs/research/pdf-library-spike.md` and the resolution appended to ADR-003.
- [x] **Adversarial review run and resolved.** `docs/reviews/M6-documents.md`: one
  blocker (a configuration change could not be re-rendered, so the stored document
  disagreed with the invoice — found by the live drill) and one should-fix (the page
  showed the same version twice), both fixed with mutation-verified tests. The
  review records its own process weakness: it was self-review, not a fresh session.

**Known gap, recorded rather than claimed:** the M6 review was the orchestrator
reviewing its own work, which the protocol calls worthless. An independent M6
review is recommended before M7 ships the stored bytes, since M7's attachment is
produced here.

**Review focus:** is the document actually a valid tax invoice (check against
`requirements.md` F4.10 line by line), and does any amount on the page come from
somewhere other than the store.

---

## Milestone 7 — Email

**Goal:** invoices arrive in customer inboxes. `docs/research/email-deliverability.md`
is normative and this milestone implements it in full.

**Deliverables**
- `internal/mail`: message construction with `go-mail` — `Message-ID` generated and
  **recorded**, `Date`, `From` with display name, `Reply-To`, envelope sender,
  `multipart/alternative` with a real plain-text part, one PDF attachment with the
  descriptive filename and explicit content type. `Auto-Submitted: auto-generated` on
  reminders only.
- Body templates per §5 of the deliverability doc: invoice number, amount, due date,
  payment reference, bank details, human signature, no images, no tracking.
  Three variants: initial, re-send, reminder. Each with a distinct subject.
- Queue: persisted `email_log` rows, states `queued → sending → sent/failed`, bounded
  retries, **no resend once SMTP accepted** (F10.7). Worker drains the queue.
  *(Landed in M7: `internal/store/email.go`, `internal/mail/sender.go`,
  `internal/worker`; `caff-invoices worker` runs the loop and `--once` runs a drill pass.)*
- Fake transport for tests that captures the built message; tests assert the headers
  and the presence of a plain-text alternative (this is how a regression that drops
  either gets caught).
- Bounce handling: DSN parse into `email_bounces`, hard bounce marks the address
  suspect and warns before the next send, soft bounce retries, suppression list
  honoured absolutely (F10.8/F10.10).
- A startup preflight that refuses to send when SMTP config is incomplete, and a
  visible warning in the UI when it is unconfigured (rather than silent failure).

**Acceptance criteria**
- [x] A captured test message contains: `Message-ID`, `Date`, `MIME-Version`,
  `multipart/alternative` with both parts, one `application/pdf` part with the
  expected filename, and **no** tracking pixel and no link.
  `TestCapturedMessageCarriesEveryHeaderF10Names`, `TestBothAlternativePartsArePresent`,
  `TestBodyIsNotThePhishingTemplate` (a table of prohibited features plus a word count that
  fails for "please see attached"), `TestAttachmentIsNotTruncated`,
  `TestTheSignatureDoesNotRepeatTheBusinessName`.
- [x] Queue idempotency: processing a `sending` row after a simulated crash does not
  double-send if the acceptance was recorded; it does resend if it was not. Both
  branches tested. `TestACrashAfterAcceptanceDoesNotResend` (transport sees **zero**
  messages on the second drain) and `TestACrashWithNoAcceptanceResends` (one message,
  same `Message-ID`), plus the store-level
  `TestRecoveryTreatsAnAcceptanceAsSentEvenWithNoSentAt`.
- [x] A hard-bounce fixture marks the address and blocks the next send with an inline
  message; overriding is possible but explicit. `TestHardBounceIsClassifiedHardAndNamesTheMessage`
  (committed DSN fixture), `TestPollRecordsAHardBounceAndMarksTheAddress`,
  `TestAHardBounceOnRecordIsOverridableNotSilent` (the error carries the server's own
  diagnostic), and at the screen `TestAHardBounceWarnsAndNeedsTheOverride`.
  The address is **not** suppressed: `TestAHardBounceStopsTheRetryButDoesNotSuppressTheCustomer`.
- [!] Real send to Gmail + Outlook/365 test accounts, with the received
  `Authentication-Results` headers pasted into `docs/runbooks/email-verification.md`,
  dated, showing `spf=pass`, `dkim=pass`, `dmarc=pass`, and inbox (not spam)
  placement. **This is the milestone's actual proof — and it is `PENDING OWNER`.** No
  account, no DNS control and no sending domain exist in this environment. What was done
  instead, and is recorded in `PROGRESS.md`: a real STARTTLS SMTP delivery to a local sink
  over TLS 1.3 with real AUTH, whose received message was parsed back and whose attached
  PDF was byte-identical (`sha256` compared) to the stored document. That proves the
  transport and the MIME shape; it does not prove authentication or inbox placement, and
  it is not claimed to.
- [x] Over-size attachment fails loudly rather than truncating. `TestOversizeMessageFailsLoudly`
  (`ErrTooLarge` naming the built size and the limit).

**Additional criteria this milestone added (see `PROGRESS.md`):**
- [x] A suppressed address is refused at the send path, not only hidden in the UI
  (`TestASuppressedAddressIsRefusedBeforeQueueing`, `TestASuppressedAddressIsRefusedAtTheScreen`),
  and the refusal leaves **zero** queue rows.
- [x] An unconfigured SMTP block refuses to queue, rather than writing a row the worker can
  never send — a bug the live drill found (`TestQueueSendRefusesAnUnconfiguredSMTPBlock`).
- [x] A preview is readable before the mail server is configured and can never be sent
  (`TestAPreviewWorksWithNoMailboxAndCannotBeSent`, `TestAnUnconfiguredServerRefusesToQueueAndStillPreviews`).
- [x] The attachment is the **pinned** stored document: a re-render after a send was queued
  does not change what goes out (`TestThePinnedDocumentIsWhatIsSent`).

**Review focus (adversarial, mandatory):** header injection via customer name/subject,
recipient spoofing, double-send after crash, whether a bounce can be forged into
marking a real invoice undelivered (per `brygen-2`'s lesson: prefer polling our own
logged state over trusting an inbound webhook), and whether the plain-text part can be
silently dropped.

- [x] Review executed: `docs/reviews/M7-email.md`, a fresh adversarial session. It could not
  break the message builder (it dropped the plain-text part two ways, reintroduced a tracking
  pixel and a phishing link, and injected CRLF through the name, `From`, `Message-ID` and
  filename — the suite caught every one). It found a **blocker** (a suppression added after
  queueing, or during a retry backoff, was ignored — F10.10 calls that control absolute), plus
  two should-fix findings (a DSN naming a different recipient failed the real invoice's row; a
  recovery sweep that requeued a live send under the rolling deploy the runbook requires).
  All fixed; see the report's § Resolution.

---

## Milestone 8 — Payments and manual reconciliation

**Goal:** record payments against invoices; derive outstanding correctly.

**Deliverables**
- Store: payment CRUD (soft delete with audit), partial/over payment handling,
  outstanding recomputation.
- Handlers + templates: record payment against an invoice, payment list, invoice
  detail showing payments and outstanding, overpayment flag.
- Derived status wiring: recording a payment moves the invoice to `part-paid`/`paid`
  without any status write (F4.5).
- Audit rows for payment deletion (F5.5).

**Acceptance criteria**
- [x] Two partial payments summing to the total → `paid`. One summing to less →
  `part-paid` with the correct outstanding. `TestTwoPartialPaymentsSummingToTheTotalMakeItPaid`,
  `TestRecordingPaymentsThroughTheFormMovesTheStatus`.
- [x] Overpayment is recorded, flagged, and does not silently change the invoice total.
  `TestOverpaymentIsRecordedFlaggedAndDoesNotMoveTheTotal`,
  `TestOverpaymentIsShownAsAFlagNotAnError`.
- [x] Deleting a payment returns the invoice to the correct status and records an audit
  row. `TestDeleteIsSoftWithOneAuditRowAndRestoresTheStatus`,
  `TestDeletingAPaymentRestoresTheStatus`.
- [x] Outstanding is never stored as a column (schema assertion + a test that it is
  computed). `TestOutstandingAndAmountPaidAreNotStoredColumns`.
- [x] Money math in cents end to end; a grep proves no float in the payment path.
  `grep -nE 'float32|float64|ParseFloat|math\.Round' internal/store/payment.go internal/web/payments.go` → none.
- [x] A payment on a draft or a voided invoice is refused at the store and at the screen
  (`TestPaymentOnADraftIsRefused`, `TestPaymentOnAVoidedInvoiceIsRefused`, and the
  `...AtTheScreen` pair), and a matched payment cannot be deleted out from under its
  bank line (`TestAMatchedPaymentCannotBeDeleted`).
- [x] Concurrent inserts do not lose updates: 50 goroutines each record $1 and the
  derived `AmountPaid` is exactly $50 (the probe in this session's log; the derived sum
  is a query, so there is no counter to race).
- [x] Screens checked at 375 px and 1440 px: the payments panel and list hide the
  reference/customer/method columns below `sm`/`md` rather than clipping the amount.

**Review focus (adversarial, mandatory):** can a payment be attached to a voided
invoice, can the same bank line be matched twice, negative or zero payments,
concurrent payment inserts, and whether deletion can corrupt the derived status.
- [x] Review executed: `docs/reviews/M8-payments.md`. No blocker; two should-fix
  findings, both fixed — a refused payment's reference/notes error was rendered nowhere
  on the page, and the voided/draft guard on `RecordPayment` was a read that a mutation
  showed nothing forced inside the transaction (now an `INSERT ... SELECT` predicate).

---

## Milestone 9 — Statements, parsing, income/expense matching

**Goal:** upload a statement, prove it parsed completely, delete the file, then make the
few business lines easy to match. **This is matching, not reconciliation (ADR-010).**

**Deliverables**
- `internal/banking`: a `Parser` interface and per-institution implementations.
  Start with **Westpac AU PDF** (port the proven prototype in `prototype/`, which already
  reconciles a real statement) and **Ubank CSV** (verified sample: 32 rows, 0 drift, no
  header/summary block). Storage of the source format + printed-vs-confirmed balances.
- Parsing rules from `prototype/` and `research/bank-statement-parsing.md` §1-§7: glyph
  coordinates not character offsets; columns learned per page from the header; money
  matched by right-aligned column edge; sign derived from the balance delta then
  cross-checked; summary parsed by label; dated `STATEMENT OPENING BALANCE`/
  `CLOSING BALANCE` rows skipped; decoy amounts inside descriptions ignored by column
  position, not by heuristic. Two date formats (`01/10/26` and `01 Oct 2026`).
- **Three integrity checks** (F7.3): movements vs closing−opening, per-column totals vs
  the printed summary, running balance on every row. Plus the **CSV balance
  confirmation** (F7.3a/ADR-008): the user confirms opening and closing; import is
  refused on mismatch. A failure quarantines the document — rows shown, **nothing
  written**.
- Idempotent import with the F7.4 dedupe key and an occurrence counter; overlapping
  statements merge cleanly (F7.5).
- **Transient file handling (F12.8/ADR-011):** delete the file on successful import, keep
  it only for a failed/quarantined import with an explicit discard, sweep orphans at
  startup.
- **The matching screen** — the most important UI in the project, and deliberately small:
  - One list of statement lines, **business lines filtered to the top**, not a
    completion queue.
  - Per credit: match to an invoice payment (suggested by amount then date, reference
    never required), split across several invoices, or mark not-business.
  - Per debit: **create an expense in one action** (pre-filled), or mark not-business.
  - **Bulk "not business"** — one keystroke, multi-select — because that is the common
    case on a personal account.
  - Keyboard-first: type an amount, Enter, advance (Q2).
  - **No unreconciled counter as a task, no progress bar, no zero-variance rule, no
    adjustment records** (ADR-010).
- Fixtures: the real Westpac statement and Ubank CSV (gitignored) plus synthetic
  committed fixtures covering multi-line entries, page-break splits, decoy amounts, and a
  negative closing balance.

**Acceptance criteria**
- [x] A Westpac eStatement PDF and a Ubank CSV both import clean with all applicable
  checks passing; row counts and totals match. **The real files were NOT used in the
  test suite** — they are gitignored PII (AGENTS.md); the parsers are proven against
  committed/generated synthetic fixtures that reproduce every hard case, and against the
  real Westpac statement once, by hand, during the M1-era prototype (research §6).
  Importing the real PDF was re-confirmed manually in this session's drill.
- [x] **Sabotage tests:** corrupt an amount, delete an interior row, flip a sign, duplicate
  a row — each rejected (`westpac_pdf_test.go`). **CSV-specific:** truncate the final row
  and the confirmed-balance step catches it (`ubank_csv_test.go`).
- [x] Importing the same file twice produces zero new transactions. Tested at the store
  (`TestReimportIsIdempotent`) and demonstrated live (11 transactions after two imports).
- [x] Overlapping statements (month N and N+1 sharing days) merge with no duplicates
  (`TestOverlappingStatementsMergeWithoutDuplicates`).
- [x] A statement that fails the check writes **zero** `bank_transactions` rows. Tested
  (`TestFailedArithmeticWritesNothing`, `TestFailedPDFImportWritesNothing`).
- [x] A successful import deletes the file from disk; a failed import keeps it and the
  discard action removes it. Both tested (`TestSuccessfulImportDeletesTheFileAndRefusedKeepsIt`)
  and demonstrated live (the quarantined `bad.pdf` appeared with a Discard button).
- [x] Marking many lines not-business is one action and commits in a single transaction
  (`TestBulkNotBusinessIsOneCommit`, `TestBulkNotBusinessIsOneAction`).
- [x] **No code path presents an unreconciled count as a task** — `TestMatchingScreenHasNoReconciliationCounter`
  and `TestNoReconciliationCompletenessColumn` (a schema scan for any `reconcil|unmatched|percent|…` column).
- [x] Creating an expense from a debit — **delivered in M10** (`26f3b6f`): the matching
  screen offers "record an expense from this line", the form pre-fills date, amount and
  description, and saving links it in one action (F7.6.2). `TestADebitOffersTheOneActionExpense`
  and `TestRecordingAnExpenseThroughTheForm` (which asserts the link row). A credit is
  refused, so the two halves of F7.6 stay apart (`TestACreditCannotBecomeAnExpense`).

**Review focus (adversarial, mandatory):** whether a failed parse can partially commit;
whether the file is really gone after import (a test that stats the path); PDF upload
hazards (zip bomb, huge page count); the dedupe key on genuine same-day same-amount
repeats; whether a credit can be matched twice; and whether the UI has quietly grown a
reconciliation-completeness notion.

- [x] Review executed: `docs/reviews/M9-statements.md`. Three findings, all fixed in
  `75a6214`:
  - **F1 (blocker)** a 618-byte PDF declaring `Pages /Count 1000000` hung the page walk
    (4.1 s at 1 000, unfinished at 300 s at 1 000 000) because the library returns the
    uploader's integer verbatim; the 8 MiB cap bounds bytes, not work. The walk now
    follows the document's real page leaves. Pinned by
    `TestAnAbsurdPageCountIsNeverWalked` (asserts elapsed time *and* result) and
    `TestAPageCountClaimCannotInventPages`.
  - **F2 (should-fix)** an unsupported PDF filter panicked the library and surfaced as a
    500 instead of a refusal. Now an `IntegrityError` with `ProblemUnreadable`; pinned by
    `TestAnUnsupportedFilterIsARefusalNotAPanic`.
  - **F3 (should-fix, orchestrator's own finding while verifying F1/F2)** the startup
    sweep could never remove a kept file: it was keyed on the *uploaded* filename while
    quarantined files are named by a generated opaque key, so `os.Remove` was always
    `ErrNotExist` and swallowed. The real sweep was exported, documented as "called at
    startup", and called from nowhere. `serve.go` now calls `web.SweepQuarantine`; the
    store-side sweep is deleted; pinned by the four `quarantine_sweep_test.go` cases and
    `TestStatementsDirMatchesTheQuarantineDirectory`.
  Two traps found while fixing, recorded so a future reader does not re-derive them: the
  library's `Page(n)` returns a *copy of page 1* past the real count rather than a null
  (so an `IsNull` guard was useless), and `SweepQuarantine` appends one entry per file
  discovered, not per path removed.

**Status: core done and reviewed. Expense creation from a debit is deferred to M10.**

## Milestone 10 — Expenses

**Goal:** record expenses with GST and categories; feed the P&L.

**Deliverables**
- Store: expense CRUD, categories (a small fixed list plus free-text), GST default of
  `amount/11` rounded half-up with an override, optional vendor, optional receipt
  attachment (opaque key, F6.4).
- Handlers + templates: expense list with filters (FY, category, vendor), create/edit,
  attachment upload/download with `Content-Disposition: attachment` and nosniff (S10).
- Receipt storage on the data volume, size-capped, magic-byte validated. **Receipts are
  business records and are retained for the ATO five-year requirement** — unlike
  statement files, they are never auto-deleted (F12.8/ADR-011), and they are plaintext
  (S11).

**Acceptance criteria**
- [x] GST default and override both tested; a GST-free expense keeps GST at zero.
  `TestGSTDefaultsToEleventhWhenRegistered` (five amounts incl. the 1-cent and 6-cent
  rounding boundaries), `TestGSTIsZeroWhenNotRegistered`, `TestAnExplicitGSTAlwaysWins`
  (explicit zero under both flag settings), `TestGSTFollowsTheRegistrationFlagAtTheScreen`
  (through the form). The default calls `money.GSTOfInclusive`, so there is still one
  rounding rule in the app.
- [x] Uploading a non-PDF/non-image is refused by magic bytes, not by extension.
  `TestANonPDFReceiptIsRefusedByItsBytes` (a shell script named `invoice.pdf`, through the
  real multipart handler) and `TestAnEmptyOrUnsupportedReceiptIsRefused`.
- [x] Receipts are not servable without auth and never inline-rendered.
  `TestAReceiptNeedsAuth`, `TestAReceiptIsStoredAndServedAsAnAttachment` (asserts
  `Content-Disposition: attachment`, `nosniff`, and byte-for-byte equality),
  `TestATraversalKeyIsNotAReceipt` (five hostile keys).
- [x] Expenses filter correctly across the FY boundary.
  `TestExpensesFilterAcrossTheFYBoundary` (30 June in FY2025-26, 1 July in FY2026-27) and
  `TestAnExpenseListFiltersByFYAndCategory` at the screen.
- [x] **Additional, from the M9 review's F4/F5/F6** (all fixed rather than deferred):
  one payment cannot be claimed by two credit lines, the matching screen's suggestions
  and un-match form are reachable, and the account number is masked rather than rendered.
- [x] Receipts are never expired by the app, and an edit that omits the file keeps it:
  `TestEditingWithoutAnUploadKeepsTheReceipt`, `TestRemovingAReceiptIsDeliberate`,
  `TestAReplacedReceiptDropsTheOldFile`, `TestAFailedCreateLeavesNoReceiptFile`
  (the orphaning rule — an orphan would be permanent, given no expiry exists).

**Review focus:** upload handling, path traversal in the opaque key, and whether
attachments are excluded from anything that might leak them.

**Status: done, reviewed, and gate-clean.** No dependency of M11 is missing: the P&L needs
`expenses` with GST and categories, which exists and is tested at the FY boundary.

- [x] Review executed: `docs/reviews/M10-expenses.md`. **PASS WITH FIXES**, no blocker.
  All six should-fix findings fixed and mutant-verified in `a61daff`, `b316688` and
  `1689b48`:
  - **F1 (uncapped upload body)** — and the report's prescribed fix did not work: the CSRF
    check reads the form, so the body is parsed before any handler runs. The cap now lives
    in `authMiddleware`. The test that was meant to pin it had passed for the wrong reason
    (it asserted the refusal, which the store's own cap provides) and now counts bytes
    read.
  - **F2 (a checksum claimed but never checked)** — `ReadVerified` now verifies the
    uploaded bytes' hash on the download path, and the metadata row attests to the upload
    rather than to a re-read.
  - **F3 (create-and-match lost the bank link on any refusal, silently recording an
    unmatched expense)** — the context now survives a refused submit.
  - **F4/F5/F6 (three load-bearing guards whose tests passed for the wrong reason)** —
    `requireDebitLine`, `ValidBlobKey` and the served receipt filename each now have a
    test that fails without them.
  - **N-7 (an empty receipt silently became "no attachment")** — fixed, because it was
    silent data loss.
  Three notes are carried as stated debt: N-2 (`receipt_blobs` rows are never pruned),
  N-3 (the closed-list `business` value has no pin), N-4 (expense deletion is hard, with no
  audit row — flagged for M13).

---

## Milestone 11 — Reports (P&L by financial year)

**Goal:** an Australian P&L per FY that says whether it is accrual or cash and is
printable.

**Deliverables**
- `internal/reports`: FY-bounded aggregates — income from issued invoices by issue date
  (accrual primary), payments received as a separate line, expenses by category,
  GST collected vs credited shown separately and clearly **not** as income, printed as
  a zero line with **"GST not collected"** while `GST_REGISTERED=false` (F5a.5).
  Income by customer, expenses by vendor (F8.6).
- Handlers + templates: report page with FY selector, print stylesheet, CSV export.
  The report states its basis on the page (F8.2).
- A drill-through from a P&L line to the underlying invoices/expenses.

**Acceptance criteria**
- [x] FY boundaries exact: an invoice issued 30 June 2026 is in FY2025-26 and one issued
  1 July 2026 is in FY2026-27. `TestReportFYBoundaryIsExact`, and
  `TestReportUsesTheIssueDateNotTheIssueInstant` for a backdated invoice.
- [x] Voided invoices are excluded from income; the test asserts it.
  `TestReportExcludesDraftsAndVoidedInvoices` (a voided row keeps its number, so filtering
  on `number IS NOT NULL` alone would have counted it).
- [x] `sum(category totals) == total expenses` and `income − expenses == net` asserted in
  tests over a seeded dataset. `TestReportArithmeticHolds`, including the uncategorised
  row and a vendor-less expense; `TestTotalsForRowsAgreesWithASQLSum` cross-checks the
  arithmetic against the database's own aggregate.
- [x] Printable without JavaScript; CSV export matches the on-screen figures exactly
  (same code path, tested). Both are rendered from one `store.ProfitAndLoss` value, so it
  holds by construction; `TestReportCSVMatchesThePage` asserts the figures agree, and
  `scripts/css-check.py` asserts the print rules are in the committed sheet.
- [x] Report explicitly labels accrual vs cash. The page. Asserted in
  `TestReportPageStatesItsBasis`.
- [x] The report's per-invoice figures agree to the cent with the invoice's own arithmetic
  (per-line GST summed, ADR-006), not a document-level 1/11.
  `TestReportUsesPerLineGSTRounding`.

**Review focus (adversarial, mandatory):** double counting between accrual income and
payments received, GST accidentally included in income, voided/draft invoices leaking
into totals, and timezone at the FY boundary.

- [x] Review executed: `docs/reviews/M11-reports.md`, a fresh adversarial session. No
  blocker in the arithmetic, but three P1s: the CSV omitted raw cents for exactly the four
  cash figures a spreadsheet reader sums (contradicting the spec's own words); a vendor name
  beginning `=` reached the file verbatim and would run on open (CWE-1236, now fixed and
  pinned); and the income total's drill-through listed voided invoices the total excluded.
  All eight findings closed with mutation-verified tests; see the report's § Resolution.

---

## Milestone 12 — Recurring invoices

**Goal:** templates that generate invoices on a schedule, with the `R` prefix and the
next available number.

**Deliverables**
- Store: recurring template CRUD (customer, lines, notes, frequency, anchor day, end
  condition, auto-issue flag), `(template_id, period_start)` uniqueness.
- Scheduler in `worker`: a controllable clock, per-period idempotency, catch-up
  behaviour (one catch-up plus an explicit skipped-periods warning — F11.5), and
  `R`-prefixed numbering (F11.3).
- Templates + handlers: manage templates, show next run and last generated invoice.
- **Auto-issue and auto-email, ON by default** per F11.7, in the same transaction that
  records generation. Held as `unsent` with a loud flag when it cannot be sent
  (suppressed, hard-bounced, no address). Draft-only is a per-template opt-out.

**Acceptance criteria**
- [x] Running the scheduler twice for the same period generates **one** invoice. Tested
  with a fake clock. `TestRecurringRunTwiceGeneratesOneInvoice`; the transaction makes the
  UNIQUE index unreachable in normal operation, so `TestStaleCursorDoesNotDuplicateORRetryForever`
  reaches it (a restored/rewound cursor) and proves the index — not the cursor check — is
  the authority, and that a refusal advances the cursor instead of retrying for ever.
- [x] A monthly template over 12 fake months produces 12 invoices numbered `R<seq>` with
  the sequence advancing normally for manual invoices in between.
  `TestTwelveMonthlyRunsProduceTwelveRInvoices` issues a manual invoice at month 6 and
  asserts the last recurring number is not `RINV-2026-0012`.
- [x] Yearly on 29 February issues once on 28 February in a non-leap year. Tested.
  `TestYearlyOnLeapDayIssuesOnceOnTwentyEighth` (2024-02-29 then 2025-02-28, and the
  invoice's own `issue_date` is the 28th, not 1 March), plus `TestYearlyOnLeapDayIssuesOnTheTwentyEighth`
  on the pure arithmetic.
- [x] Container down across two periods → one catch-up invoice and a warning listing the
  skipped period. Tested, and the behaviour matches F11.5 exactly.
  `TestCatchUpAcrossTwoPeriodsGeneratesOneAndWarns` (April generated, February and March
  counted skipped, exactly two invoices in the table) and `TestSettleCatchesUpExactlyOnce`.
- [x] Generated invoices snapshot the template's prices; editing the template afterwards
  does not change them. Tested. `TestGeneratedInvoiceSnapshotsTheTemplatesPrices` (and the
  next period does use the new price, so it is a snapshot rather than a stale copy) and
  `TestRecurringTemplatesDoNotChangeIssuedInvoices` through the form.
- [x] **F11.7's compensating control** — the criterion the plan calls its highest-risk
  default: a generation that cannot be sent is issued and flagged, never skipped and never
  sent to a bad address. `TestHeldInvoiceIsIssuedAndFlagged`, and
  `TestHeldInvoiceIsVisibleOnTheInvoicePageAndTheList` proves it surfaces on both screens a
  person looks at. `TestGenerationRollsBackWithTheSend` proves the same-transaction
  promise: a failed delivery decision leaves no invoice and an un-advanced cursor.
- [x] A paused template cannot fire, and a mis-typed price on the template form is a
  refusal rather than a $0.00 line a template would then generate unattended monthly.
  `TestPausedTemplateDoesNotFire`, `TestRecurringTemplateRefusesAMisTypedPrice`,
  `TestRecurringRefusalKeepsTheAutoSendChoice`.

**Review focus (adversarial):** double generation under a worker restart mid-run,
timezone/DST at month boundaries, whether a disabled template can still fire, and
whether catch-up can backfill a flood.

**Design decision recorded in ADR-016:** catch-up is computed arithmetically
(`Schedule.Settle` returns the last due period plus a skipped count), never by walking and
collecting. That is what makes "one catch-up, never a flood" true by construction — there
is no function that returns a list of missed periods to iterate.

---

## Milestone 13 — Hardening, local verification, and handover for deployment

**Goal:** prove the security and correctness claims that can be proven locally, and hand
over an explicit, checkable list of what remains to be done on the deploy host.

**Boundary: this milestone stops before anything requiring Docker, a registry, Coolify,
or a network path to StorJ.** Those are executed by the owner later using
`docs/runbooks/deployment.md`. Do not simulate them, and do not claim them as done.

**Deliverables**
- Full adversarial review pass across auth, money, email, and parsing (`docs/reviews/`).
- `govulncheck` clean; dependency list audited with a one-line justification each.
- At-rest verification executed, and stated **honestly**: the database and WAL contain
  no plaintext marker (S2 proof); **and** the runbook/report records that expense
  receipts in `/data/blobs/` are plaintext by decision (S11), and that no statement files
  remain after import (F12.8). The proof must not imply more than it shows.
- Restore drill executed **locally** (temp dir + a scratch "bucket" directory standing
  in for S3, or `aws s3` against a local endpoint if one is available without
  credentials), timed and recorded. The live StorJ path is a handover item.
- Deployment readiness review: `docs/runbooks/deployment.md` completed and every
  Docker/host criterion marked as **pending owner execution**, not as passed.
- Log redaction test: run with debug logging through a login, an email send, and an
  invoice issue, then grep the log for every secret type.
- Accessibility and mobile pass at 375/768/1440 on the screens that matter
  (reconcile, invoice detail, report).
- `README.md` finalised: env table, backup/restore, "what losing the key means", and a
  link to the deployment runbook.
- **Handover checklist** in `PROGRESS.md`: every remaining deploy step, as a concrete
  command or click, with the value it needs (e.g. "set `CAFF_DB_KEY` to the 32-byte hex
  in your password manager and in Coolify").

**Acceptance criteria (all provable without Docker)**
- [x] Cross-builds succeed for `linux/amd64` and `linux/arm64` with `CGO_ENABLED=0`.
  Both "statically linked", `ldd` says "not a dynamic executable".
- [x] The at-rest proof and the local restore drill are both written down with observed
  output. `scripts/at-rest-proof.sh`, `scripts/restore-drill.sh`, `make at-rest`,
  `make restore-drill`; output in `docs/runbooks/backup-restore.md` and PROGRESS.
- [x] Log redaction test passed: debug-level run through login, email send and invoice issue,
  then grep the log for every secret type. `scripts/log-redaction-drill.sh`,
  `make log-redaction`. Writing it found the level was hardcoded to info; `CAFF_LOG_LEVEL`
  now exists and the drill refuses a run with no DEBUG lines.
- [x] Every finding from every adversarial review is either fixed or explicitly accepted
  with a reason, in the report. M11's eight and M12's eight are all fixed.
- [x] `go build/vet/gofmt/test` clean from a fresh clone, offline. Verified from a
  `git clone` in `/tmp` with `GOPROXY=off`.
- [x] `docs/runbooks/deployment.md` exists and lists, unambiguously, the steps that need
  Docker/registry/Coolify/StorJ, each marked `PENDING OWNER` (36 markers).
- [x] `govulncheck` clean, and `docs/dependencies.md` audits every direct module with the
  one-line justification S12 requires.
- [x] Accessibility and mobile pass at 375/768/1440 on the screens that matter, in a real
  browser (`docs/runbooks/deployment.md` § J).
- [x] `README.md` finalised: the env table, backup/restore, what losing the key means, and
  the deployment handover link.
- [x] Handover checklist in `PROGRESS.md` § "M13 — handover checklist", one concrete command
  per remaining step.

- [x] Review executed: `docs/reviews/M13-hardening.md`, a whole-surface pass. **OK with notes**:
  one P1 (a 100 KB search was an unhandled 500 on `/customers` and `/vendors` — the length
  bound lived in three of five list screens) and three P2s, all fixed and mutation-verified.

**Explicitly NOT verified here (recorded as pending, never as done)**
- `docker build`, image size, non-root and no-shell assertions at runtime.
- Registry push, multi-arch image manifest.
- Coolify configuration, volume mount, zero-downtime redeploy.
- Live StorJ upload and restore of a real backup.

---

## Milestone 14 — Review defects, catch-up, and reachability

**Goal:** close what a whole-product review found after M13 was declared complete, and
fix the one requirement whose intent had been read too strictly. **This milestone changes
behaviour that `docs/requirements.md` already specifies — read the requirement before the
diff, and update the requirement in the same commit as the code.**

**Origin:** a full review at `ce0668c` found four blockers and six should-fix defects, all
in code paths the suite exercises through a seam the tests stub differently from
production. The lesson to carry: a test that passes for the wrong reason is worse than no
test. Every fix below gets a test that **fails when the fix is reverted**.

**Scope boundary:** no new features. No schema change unless named below (one is: a
nullable `login_attempts.username`). No reordering of other milestones.

### Deliverables

**1. Money and documents (blockers)**
- [x] A generated recurring invoice's document must use the **configured** GST mode, not
  a hardcoded `true`. Root cause: `store.generatedInvoice` computes totals with
  `ComputeTotals(arith, true)` and `Amounts(true)`, then the worker renders that `Invoice`
  with `cfg.GSTRegistered`. While unregistered the customer receives an invoice captioned
  **"GST not collected"** showing **$100.00** of GST and a subtotal $100 short of the
  figure every screen reports. Fix: pass `gstRegistered` in; set `BuyerDetailsRequired`
  from the same call so the $1,000 buyer-address rule (F4.10) is honoured on generated
  invoices too. Test: render a generated invoice through `invoicedoc.Render` in both
  modes and assert the printed GST, subtotal and buyer address — a test that compares the
  generated `Invoice` with what `GetInvoice` returns for the same row, because that
  equality *is* the requirement.
- [x] The number allocator must not be poisoned by a rolled-back allocation. Root cause:
  `Allocator.Allocate` records the rendered number in memory, but the sequence increment
  lives in the caller's transaction; a rollback un-draws the counter while the allocator
  keeps the claim, so every retry re-draws the same value and is refused for ever. Fix:
  `Allocate` returns a release to be called when the caller does not commit, **or** the
  record is made only on the success path — decide at the call sites (`store.Issue`,
  `store.GenerateDueTemplate`) and state it. Test: draw inside a transaction, roll it
  back, retry with the *same* allocator, and require success. The existing tests build a
  fresh allocator per call and would not notice; the new test must share one.

**2. Catch-up (owner decision — behaviour change)**
- [x] **F11.5's intent is corrected: a period that came due while the container was down
  must still be invoiced.** The recipient did nothing wrong by not being sent an invoice
  on time, so skipping periods is the wrong answer. Replace Settle's "one invoice plus a
  count" with: generate **every** due period, oldest first, each dated its own period so
  the history is right; bound the work by a named ceiling (a template cannot generate
  more than `MaxCatchUpPeriods` in one pass) and when the cursor is further behind than
  that, generate the oldest `MaxCatchUpPeriods` and report honestly how many remain, so
  the backlog is visible rather than silently dropped. Idempotency is unchanged: the
  `(template_id, period_start)` UNIQUE index still makes a second pass a no-op.
- [x] The owner is told. A catch-up that generated more than one invoice raises a visible
  warning on `/recurring` naming the periods, instead of a `slog` field nobody reads.
- [x] **ADR-016 is superseded, not deleted.** Write ADR-017 recording the owner's
  decision, what it replaces, the two risks (a flood of genuine invoices after a long
  outage; a customer receiving several months at once) and the mitigations (the ceiling,
  one email per period unless merged is chosen, the ledger warning). Leave ADR-016 in
  place with a `Superseded by ADR-017` line, because the reasoning it records — why a
  naive walk is dangerous — is what makes the ceiling necessary.
- [x] `docs/requirements.md` F11.5 rewritten to match, including the sentence the owner
  used as the rule: it is not the recipient's fault that the invoice was late.

**3. Reachability (blockers and gaps)**
- [x] The matching screen's forms are valid HTML. Root cause: `line_actions` opens forms
  inside the bulk form, and the HTML parser drops nested forms, so **every per-line action
  posts to `/statements/match/business`**. Matching a credit to a payment cannot be done
  from the UI at all. Fix: one form per table (the bulk checkboxes use `form="..."`
  attributes pointing at a form outside the table, or the per-line forms move out of the
  bulk form's subtree) — a `<form>` element may not contain another. Test: parse the
  rendered page with an HTML parser and assert every submit button's nearest form action
  is the endpoint its handler expects. `golang.org/x/net/html` is a new dependency; it is
  test-only, so justify it in `docs/dependencies.md` as "the stdlib has no HTML parser".
- [x] F2.5's duplicate-customer warning becomes real: `store.DuplicateNames` is called by
  the create and edit handlers on a validation failure *and* on the pre-save check, so
  the warning in `customer_form.html` can actually render.
- [x] Q2's keyboard operation: the matching screen must be operable by typing an amount
  and pressing Enter, advancing to the next line. Implement as a per-line form whose
  amount field autofocuses on the first unmatched credit and whose submit lands on the
  next line — no JavaScript required for the submit path; the client script only moves
  focus.

**4. Robustness**
- [x] A panic inside `store.inTx` must roll back. Root cause: no `recover` in the helper,
  so a panic returns the connection to the pool with `BEGIN IMMEDIATE` open and **every
  later write fails** with "cannot start a transaction within a transaction" until the
  process restarts. Fix: `defer` the rollback and re-panic, so the HTTP layer still sees
  the panic. Test: panic inside a transaction, recover, then require ten subsequent
  transactions to succeed.
- [x] Unbounded work on an uploaded PDF. Root cause: content streams are inflated by the
  PDF library with no size limit, and glyphs sharing a baseline are joined quadratically;
  measured 4 KB → 100 s and 458 GB allocated. Fix: bound the produced text per page (a
  `maxPageTextBytes` on the glyph loop, refusing the document when exceeded) and build
  rows with a `strings.Builder`. Test: a small deflated bomb must be refused in bounded
  time and bounded allocation, and a legitimate fixture must still parse.

**5. Requirement gaps named in the review**
- [x] F12.8's sweep grace period becomes configurable: `CAFF_STATEMENT_GRACE`, default
  `168h` (7 days), validated at startup, defaulting when unset.
- [x] F1.8: a login attempt with a blank username must still count against the per-IP
  limit. Root cause: `login_attempts.username` is `NOT NULL CHECK (length(trim(...))>0)`,
  so the insert fails and is swallowed. Fix: make `username` nullable (migration), record
  NULL for a blank one, and keep the username limit query ignoring NULLs. Test: ten blank
  -username failures trip the per-IP lockout.
- [x] F11.7's failed-send visibility. Root cause: `UnsentReason` and `UnsentInvoices`
  treat *any* `email_log` row as "delivered", so a permanent send failure removes an
  undelivered invoice from both surfaces. Fix: the predicate is "no email in an accepted
  state", and a failed row keeps the hold reason with the server's diagnostic.
- [x] Voiding an invoice cancels its queued email, and the send path refuses a voided
  invoice at compose time. Nothing should be able to deliver a withdrawn invoice.
- [x] Report drill-through: the `Uncategorised` total must link to the rows behind it (the
  list filter accepts an explicit "no category" value), and every total F8.8 names gets a
  link.
- [x] Config: a relative `CAFF_DATA_DIR` is refused at startup (a `file:` DSN makes SQLite
  resolve it against `/`).
- [x] Small ones: the error chain from `mail.QueueSend` must survive so the handler can
  distinguish a hard bounce from a suppression; a backup's temporary file must be created
  `0600` rather than tightened after the fact; an expense edit must not silently zero a
  stored GST when the flag is off (either preserve it or say so on the page).

### Explicitly NOT in this milestone (owner decisions)

- **F4.1's tax-invoice flag**: not added. The heading is derived from `GST_REGISTERED`,
  and one business has one registration status. Recorded here so a future reader does not
  re-file it as a defect.
- **F12.4 backups in the worker**: not implemented, by decision — backups are external,
  run by the script. The requirement's "backups if asked" sentence is corrected in
  `docs/requirements.md` instead of the code being grown to match it.
- **Deleting emails from the UI**: no. The only "deleted" message that was unreachable
  belonged to a *recurring template*, not an email; email history is evidence (F10.1) and
  is never deleted. That message is the thing to fix, not a feature to build.

### Acceptance criteria

- [x] Every blocker above has a test that **fails when the fix is reverted**, and the
  mutation was run to prove it.
- [x] Catch-up generates every due period, oldest first, dated correctly, and a second run
  generates nothing (`go test ./internal/store -run CatchUp`).
- [x] A rendered matching page has one form per action, proven by parsing the HTML.
- [x] `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean and offline.
- [x] `docs/requirements.md` updated: F11.5 (rewritten), F12.4 (corrected), F12.8
  (grace configurable), Q2 (keyboard flow), F2.5 (warning is real), F1.8 (blank
  username counts).
- [x] ADR-017 written; ADR-016 marked superseded.
- [x] `PROGRESS.md` entry with what changed, the mutation results, and what is deferred.
- [x] Adversarial review in `docs/reviews/M14-review.md`: money, auth and parser are all
  touched, so all three were mandatory focus areas and ran as three fresh sessions in
  disposable worktrees. **Verdict BLOCKED** — three blockers (backup umask 0666 during the
  vacuum, a vacuous allocator test on `store.Issue`, a 437-byte PDF that loops forever, and
  a decompression bound applied after inflation) and nine should-fix. Findings are not yet
  resolved; that is the next task under M14, one fix and one reproduction each.

---

## Milestone 15 — item codes (owner feedback)

Requested by the owner after manual testing. Plan:
[`docs/plan-line-items-m15.md`](docs/plan-line-items-m15.md). Requirements: F3a, F4.2b.
Decision: ADR-018.

- [x] Migration `0007_items_v7.sql`: `items`, the `items_in_use` view, and a nullable
  `item_code` on `invoice_lines` and `recurring_invoice_lines`.
- [x] `internal/store/item.go`: create, update (code rename propagates), archive,
  unarchive, delete-while-unused, case-insensitive uniqueness, bounded search.
- [x] The code is carried through create → read → issue → generated recurring invoice, and
  through `invoicedoc` into the PDF.
- [x] `ITEM` column on the PDF and the detail page, present only when a line has a code;
  `GeneratorVersion` bumped to 2 and the committed fixture regenerated.
- [x] `/items` screens (list, new, edit, archive, restore, delete refusal) and the nav entry.
- [x] The invoice editor: an item column, a `datalist` picker, the add-item expander, the
  server-side fill for the JavaScript-off path, and `app.js` autofill for the same.
- [x] The recurring form carries the same column and picker.
- [x] Tests: store (uniqueness, propagation, delete refusal, archive, issuing, generated
  template codes), money (`FormatInput` round trip), PDF (column present/absent, bytes
  change), web (picker rendered, server fill, unknown code kept, add-item round trip,
  duplicate, auth+CSRF, CRUD).
- [x] Browser pass at 375 px and 1440 px: the fix for a pre-existing sideways-scroll defect
  at 375 px (`sr-only` labels escaping the table's scroll container) is included.
- [x] Owner feedback round two (same session): the line description is a **textarea**
  (F4.2c), and **Add a line no longer deletes the table** — the recalculation selected a
  bare `<dl>` out of a response that never contains one on its own, and a triggering
  element's `hx-target` overrode the form's. Both are pinned by structural tests in
  `template_structure_test.go` (the swap contract, the response shape, the field type and
  the stored-newline round trip), and the caret is restored after each swap.
- [x] Owner feedback round three: a line can be **removed** (F4.2d), and the page measure is
  **wider** — `max-w-6xl` instead of `max-w-3xl` (Q8) — because the eight-column lines table
  squeezed the description to a few words. The description column also carries a `min-w`
  floor so it stays usable at 375 px, where the table scrolls in its own wrapper as before.
- [x] Owner feedback round four, all on the invoice page: **voiding** is a collapsed
  disclosure (F9.7), the **record-a-payment form** is offered only while something is owing
  (F9.7), and a **payment re-renders the PDF** so it shows Paid/Outstanding and a PAID mark
  when settled (F9.6, ADR-019). `GeneratorVersion` 3; fixture regenerated.
- [x] Owner feedback round five, on recurring templates: **Add another line no longer saves
  and navigates away** (F11.8 — it was a plain submit, so the one control that was not the
  Save button wrote and redirected), the form now shows **what each invoice comes to**
  (F11.9, through the same arithmetic as the generated invoice), and the template page lists
  **the invoices it has issued** (F11.10), which it did not before.
- [x] `make check` clean; `docs/requirements.md`, ADR-018, `PLAN.md`, `PROGRESS.md` updated.
- [x] Defect from real use: **the PDF's line figures printed in the wrong columns** once an
  invoice carried an item code — QTY and UNIT PRICE sat under the description and AMOUNT was
  empty. The row's figures were positioned from the description column alone, forgetting the
  optional ITEM column. `GeneratorVersion` 3 → 4, fixture regenerated, and a coordinate-based
  test (`pdftotext -bbox-layout`) now asserts each figure is inside its column — flat text
  could see the figure and not its place, which is how it got through.

### Milestone 15a — dashboard (owner feedback)

Owner request: "make the dashboard more useful — unpaid invoices, recent payments, income
and expenses in the last 30 days, customer search bar, upcoming recurring invoices."
Requirements: F11a.

- [x] `internal/store/dashboard.go`: one read for the whole page — the unpaid list and its
  totals (through `ListInvoices`, so the derivation is the invoice page's own), the 30-day
  Sydney calendar window, recent payments (through `ListPayments`, so deleted rows stay
  excluded), the active templates' next run (through the same `invoice.Schedule` the worker
  uses), and the bounded customer search (through `ListCustomers`).
- [x] `internal/web/dashboard.go` and `GET /search/customers`: thin handlers, the clock
  injected into the store, and a per-section error so one failed read costs one panel.
- [x] `web/templates/pages/home.html` replaces the placeholder; the search results come from
  `web/templates/partials/customer_suggestions.html` so an HTMX swap and a full render cannot
  drift.
- [x] Tests: the window is an inclusive range of Sydney calendar days; drafts and voided
  invoices never appear as unpaid; deleted payments leave both the list and the total; the
  window splits income (ex GST), expenses (inc GST) and payments received; upcoming excludes
  inactive and ended templates; the search reports what a customer owes and refuses an
  oversized query with a message; the search route is behind the gate and is a GET; the page
  parses and every submit button has a form.
- [x] Browser pass at 375 px and 1440 px, with a fix for two measured defects: the unpaid
  table needed 424 px of a 342 px card at 375 px (the customer and due date move under the
  number below `sm` now), and a suggestion rendered inside an `<li>` was de-flexed by the
  unlayered prose touch-target rule in `app.css`, truncating the name to "Test…".
- [x] Adversarial review in `docs/reviews/M15a-dashboard.md` (no P1; two P2, five P3), all
  findings fixed: the injected clock is now used for `overdue` (P2-1, a real bug — the
  parameter was dead), the search's per-customer figure is tested against a draft, a void and
  a paid invoice (P2-2), one failed read now costs one section rather than the page, the two
  invoice scans became one, and the search takes the GST flag.
- [x] `make check` clean; `docs/requirements.md` (F11a), `PLAN.md`, `PROGRESS.md` updated.

### Milestone 15b — dark mode (owner request)

Owner ask: "add a dark mode, switchable in the settings." Requirement: Q9, ADR-020.

- [x] `web/input.css`: the dark palette as a token override under `[data-theme="dark"]`, so
  every existing utility follows with **no template changes**; the two exceptions handled by
  name (the primary button, and document content: `<pre>`, the TOTP secret); a print block
  that resets to light.
- [x] Migration `0008_account_theme_v8.sql`: one nullable `theme` column on the account row
  with a CHECK allow-list. NULL reads as light, so an upgrade changes nobody's view.
- [x] `internal/store/theme.go`: read (defaults to light, unknown stored value reads as
  light), write (allow-listed, touches only the theme, refuses with no account).
- [x] Server-rendered `data-theme` on `<html>` from the account row on every render, plus a
  non-secret hint cookie so the session-less sign-in page honours it.
- [x] Settings: an Appearance section, POST-only with CSRF, `?msg=theme` confirmation.
- [x] Tests: store (default, round trip, refusal of an unknown value, credentials untouched,
  no-account refusal, schema CHECK, migration on an existing row); web (the attribute is in
  the served HTML for every page, a second browser sees it, the sign-in page follows it, the
  hint survives sign-out, GET/POST/CSRF/allow-list all enforced).
- [x] Contrast measured with the WCAG formula for every text pair and the card edge; the
  numbers are in `PROGRESS.md`.
- [x] `scripts/css-check.py` asserts the dark-print rule exists.
- [x] Adversarial review in `docs/reviews/M15b-dark-mode.md` (no P1; six findings), all fixed:
  the hint cookie deleted because `/login` already read the account row (F4 — this also
  removed the sign-out bug and the stale-choice case), the `p.font-mono` slab on the invoice
  page scoped to an explicit marker (F6), the missing sign-in-cookie test (F7), and
  `make css-check` now regenerates and diffs the committed sheet so source/artefact drift
  fails the build (F1).
- [x] Browser pass: 1440 px and 375 px, light and dark, plus the settings page, reports, the
  invoice editor, the match screen, the invoice detail page and a genuinely cookie-free
  sign-in page.
- [x] `make check` clean; `requirements.md` (Q9), ADR-020, `PLAN.md`, `PROGRESS.md` updated.

### Milestone 16 — optional purchase order (owner request)

Owner request, 2026-11-30: "Invoices need an optional Purchase Order field PO."
Requirements: F4.1b (new), F11.1, F11.2. Decision: ADR-021.

- [x] Migration `0009_invoice_purchase_order_v9.sql`: nullable `purchase_order TEXT` on
  `invoices` and `recurring_invoices`, each with a `CHECK` refusing `''`/whitespace and
  capping the length — so "no PO" has one stored spelling.
- [x] `internal/store`: `Invoice.PurchaseOrder`, the draft input and both recurring shapes,
  `MaxPurchaseOrderLen = 60` enforced at the write boundary with a field error, read back in
  `scanInvoice`/`scanRecurring`, written by create/update/generation.
- [x] `internal/pdf`: the PO row in the invoice-details block, printed only when set.
  `GeneratorVersion` 4 → 5; committed fixture regenerated.
- [x] `internal/mail`: a `PO` fact line in both body parts, only when present.
- [x] Web: the editor field, the `PO …` marker on the detail page, and the same field on the
  recurring template form (the only place a standing order's PO can be typed, because a
  generated invoice is issued immediately).
- [x] Tests: store (blank stores `NULL`, round trip, survives issue, 60/61 boundary, template
  PO snapshotted and not rewritten by a later edit), migration (schema refuses `''` and 61
  characters on both tables), PDF (present/absent, meta block intact, bytes change), mail
  (present in both parts, absent when unset), web (editor → stored → redisplayed → detail
  page → issued PDF; the negative case prints no label; over-long is a 422 keeping the text;
  template PO persisted and redisplayed).
- [x] `make check` clean (`gofmt -l` empty, `css-check` green — no new class was needed,
  `go vet`, `go build`, `go test ./...` offline).
- [x] `requirements.md` (F4.1b, F11.1, F11.2), the email-deliverability sample, ADR-021,
  `PLAN.md`, `PROGRESS.md` updated.

**Not done, deliberately:** no PO column on the invoice list or in reports, and no PO in the
list search. A PO is a per-document reference; nobody has asked to sort or search by it.

---

## UI design system

- Tailwind, compiled at build time, one CSS file. No inline styles in templates.
- HTMX for: live search, add/remove line rows, inline validation, confirm dialogs,
  toast on success (`HX-Trigger`). Full-page fallback always works (Q1).
- Templates live under `web/templates/`, partials named for what they render
  (`invoice_line_row.html`), shared components in `web/templates/components/`.
- Every form keeps a real `action`/`method`.
- Money is right-aligned, tabular figures, AUD formatted from cents by one helper.
- Dates render as `2 Dec 2026` in prose and ISO in tables; the FY label is always
  `FY2026-27`.
- Keyboard-first on the reconciliation screen (Q2), with a visible focus ring and
  Enter-to-commit.

---

## Orchestration: how to run this with subagents

This plan is written to be executed by an orchestrator that delegates to subagents.
The orchestrator's job is **sequencing, verification and restraint** — not writing every
line.

### Roles

| Role | Does | Does not |
|---|---|---|
| **Orchestrator** | Picks the milestone, slices it, dispatches, verifies acceptance evidence, updates `PLAN.md`/`PROGRESS.md` | Write feature code in parallel with builders; skip acceptance verification |
| **Builder** | One milestone (or one slice of it), in its own worktree, tests included | Touch other milestones' files, reorder the plan, change an ADR unilaterally |
| **Reviewer** | Adversarial read-only review of a finished milestone, writes `docs/reviews/M<n>-<topic>.md` | Fix anything, or soften a finding to be agreeable |
| **Researcher** | Answers one specific question with sources, output is a doc | Write code |
| **Spike** | A time-boxed evidence-gathering task that resolves an ADR (M1 encryption, M6 PDF) | Gold-plate; the output is a decision record, not a feature |

### Sequencing rules

1. **One writer per working tree.** Parallel builders must be in separate git
   worktrees with disjoint file ownership. Never two builders on the same package.
2. **Respect the dependency graph** in §0. Do not start M5 before M3's allocator is
   proven; do not start M9 before M8's payment model is stable.
3. **Genuinely parallel pairs** (different packages, no shared files): M3 ∥ M1/M2;
   M10 ∥ M9 once M5/M8 exist; M6 ∥ M7's message construction (the PDF *bytes* can be a
   fixture) — but M7's end-to-end proof needs M6 done.
4. **Serial always:** M1 before M2 (needs the DB), M2 before any authenticated page,
   M13 last.
5. **Reviews block the next milestone** for M2, M3, M5, M7, M9. A reviewer finding of
   "money can be forged" or "auth can be bypassed" stops the line.

### Review protocol (adversarial, and it must actually be adversarial)

The failure mode of agent review is agreeing with the builder. Guard against it:

- The reviewer gets the **requirements section and the diff**, not the builder's
  summary of what it did. It must derive intent from the spec.
- The review prompt requires: a list of **specific failure scenarios** that were
  attempted, with the command/URL and the observed result. "Looks correct" is not a
  review.
- Reviewers must state, for each high-severity area, **what they tried to break and
  failed to** — an empty attack list is itself a finding ("no adversarial testing was
  performed").
- Findings are severity-tagged (blocker / should-fix / note) and each needs a
  reproduction. A finding without a repro is a note.
- The report goes in `docs/reviews/` and is committed. The orchestrator then either
  fixes, or records an explicit acceptance with a reason in the report. Never delete
  a finding; resolve it in writing.
- Use a **fresh session** for review, with no memory of building it.

### Verification discipline

"Done" requires observed evidence, recorded in `PROGRESS.md`:

- a command and its output (test name, curl response, `pdfinfo` result, header dump),
- not a claim that the code was written.

If a milestone's acceptance criterion cannot be demonstrated offline, it is either
tested with a fake (SMTP, clock, statement fixture) or it is a **manual runbook step**
recorded with a dated output — never an unticked box claimed as complete.

### Context discipline

- Each builder gets: `AGENTS.md`, the relevant `requirements.md` section, the relevant
  ADR, and the milestone block from this plan. Not the whole repo.
- Deep-dive research is a separate agent producing a doc that gets committed, so the
  finding survives the session (`docs/research/`).
- The orchestrator keeps `PLAN.md` as the single source of ordering. Divergence is an
  edit to this file plus a `PROGRESS.md` note, never a silent reorder.

### Decisions settled by the owner (2026-11-27)

All previously open questions are answered. Do not re-litigate them; they are in
`requirements.md` and the ADRs.

| # | Question | Decision | Where recorded |
|---|---|---|---|
| 1 | Encryption mechanism | **Pure Go** (`ncruces/go-sqlite3` + Adiantum VFS). No CGO, no SQLCipher. | ADR-002 (confirmed) |
| 2 | Invoice numbering | `INV-<calendar-year>-<seq>`, **continuous sequence forever**, configurable start for migration | F4.8, ADR-007 |
| 3 | TOTP | **Off by default**, enabled from inside the app | F1.10 |
| 4 | Recurring invoices | **Auto-issue AND auto-email**, on by default; failed sends held as `unsent` with a flag | F11.7 |
| 5 | Payment details on PDF/email | **Yes**: BSB, account number, account name, **and PayID**, on both | F9.4, F10.5 |
| 6 | GST | **Not registered.** Print `$0.00` GST with "GST not collected", heading "Invoice", ABN still shown, no "Tax invoice" | F5a |
| 7 | Ubank | **CSV** (PDF not supplied). Parser cannot prove completeness on a CSV — see `research/bank-statement-parsing.md` §7 | F7.3, ADR-008 |
| 8 | Backup retention | **Keep indefinitely**; manual cleanup by the owner. The script must never prune. | F12.5, ADR-009 |
| 9 | File encryption (S11) | **None.** Statement files are **transient** (deleted after import); expense receipts are retained plaintext — accepted, documented | S11, F12.8, ADR-011 |
| 10 | Reconciliation scope | **Matching only.** Personal accounts, most lines non-business. No unreconciled-count task, no zero-variance, no adjustments, no balance agreement | F7.6, ADR-010 |

Two of these changed the plan in ways worth noting for the orchestrator:

- **Auto-send (4) is the highest-risk default in this plan.** An invoice that issues and
  emails itself while nobody is watching must never fail silently, which is why F11.7
  requires the `unsent` hold state and the error badge. Do not simplify that away — it
  is the compensating control for the automation.
- **Ubank CSV (7) weakens the completeness guarantee** that is the whole justification
  for statement parsing (ADR-004). That is an accepted, documented reduction in
  assurance, mitigated by the fact that every CSV row carries a balance. See ADR-008.
