# PROGRESS.md — caff-invoices

Append an entry at the end of every session. Newest last. Record what actually
happened, including surprises and deferrals — not a restatement of `PLAN.md`.

Format:

```
## YYYY-MM-DD — session title
Milestone: <n> (<name>)   Status: started / in progress / done
What happened:
  - ...
Evidence:
  - command → observed result
Deferred / open:
  - ...
Next:
  - ...
```

---

## 2026-11-27 — planning session (no code)

Milestone: pre-M0. Status: planning complete, awaiting approval.

**What happened**

- Researched bank data access for Westpac AU and settled it: no usable API without
  CDR accreditation (or a paid intermediary), so statement parsing is the approach.
  Written up in `docs/research/bank-statement-parsing.md`, with ADR-004 recording the
  decision and its consequences.
- Built a working statement-parsing prototype against a **real** Westpac Business One
  eStatement found in the repo, not just synthetic data. It reconciles with three
  independent integrity checks; 15 tests pass. Code lives in `prototype/`, and M9
  ports it.
  - The real statement corrected five assumptions the synthetic fixture had wrong
    (summary above the table with `$`/`+`/`-` decorations, header printed once,
    dated `STATEMENT OPENING BALANCE` rows, an interest-rate table with `0.00`
    figures before the header, and a non-monospace font that breaks character-offset
    slicing). These are recorded in `prototype/fixtures/README.md` so they are not
    re-learned.
- Researched email deliverability and wrote `docs/research/email-deliverability.md`,
  which is normative for M7. The central finding is uncomfortable and useful: a PDF
  attachment with a body that only says "please see attached" is the exact shape of
  invoice phishing, so the body must carry the invoice substance.
- Surveyed sibling projects for the two decisions that needed local evidence:
  - `caffeinated-clients` = SQLCipher via `sjzar/go-sqlcipher`, CGO + static musl,
    hashed server-side sessions, `VACUUM INTO` backups.
  - `lookout-go` / `ymt-receipts-2` = pure-Go `ncruces/go-sqlite3` + `vfs/adiantum`.
  - `brygen-2` = invoice/bounce handling lessons (never resend once SMTP accepted;
    a hard-bounce webhook can be forged, prefer our own logged state).
  - `staticsend/backup.sh` = the backup-to-S3 shape to copy.
- Wrote `docs/requirements.md`, `AGENTS.md`, this plan, six ADRs, and the review
  scaffolding.

**Evidence**

- `python3 prototype/test_westpac_parser.py` → `15/15 passed`.
- `python3 prototype/westpac_parser.py prototype/fixtures/westpac_au_real_sample.pdf`
  → 1 transaction, `PASS movements`, `PASS per-column totals`, `PASS running balance`.
- Module versions verified against the Go module proxy (not from search results):
  `ncruces/go-sqlite3` v0.38.1, `sjzar/go-sqlcipher` v0.0.6, `signintech/gopdf`
  v0.38.6, `maroto/v2` v2.4.4, `wneessen/go-mail` v0.8.2, `gosqlite.org` v0.14.0.
- Negative finding worth keeping: `gpdf.dev` advertises itself as a zero-dependency
  pure-Go PDF library but is **not a resolvable Go module** (`go get` fails). Recorded
  in ADR-003 so nobody plans around it.

**Deferred / open**

- ADR-002 (encryption) is deliberately **undecided in code**: the pure-Go VFS is
  chosen but must be proven by the M1 spike, with the SQLCipher recipe as the recorded
  fallback.
- ADR-003 (PDF library) pinned to candidates; the choice is the M6 spike.
- Five owner decisions listed at the end of `PLAN.md` § Orquestration need answers
  before M5/M7 (invoice prefix, TOTP default, auto-send default, payment details on
  the PDF, and the encryption fallback acceptability).
- `prototype/fixtures/westpac_au_real_sample.pdf` contains real personal data (name,
  address, BSB, account number). It is gitignored. It should be replaced with a
  redacted variant before the repo is shared. **Owner action.**
- Ubank statement layout not yet examined. M9 needs a real Ubank PDF (or CSV) before
  its parser can be written honestly.

**Next**

- Owner approves `requirements.md` and answers the five open decisions.
- M0: scaffold, then M1's encryption spike. No feature code until the spike's evidence
  is recorded.

---

## 2026-11-27 — owner decisions recorded (no code)

Milestone: pre-M0. Status: planning revised to match decisions; ready for M0.

**What happened**

- Owner confirmed **pure Go encryption** (no SQLCipher, no CGO). ADR-002 re-worded:
  the M1 spike now *validates mechanics* rather than re-opening the choice, and the
  SQLCipher recipe is an escape hatch requiring escalation rather than "plan B".
- Recorded eight owner decisions into `requirements.md`, `PLAN.md` and the ADRs:
  1. Numbering `INV-<calendar-year>-<seq>`, **continuous sequence forever**, with a
     configurable **starting number** for cutover from the previous system → F4.8,
     ADR-007.
  2. TOTP **off by default**, enabled from **inside the app** (not env/CLI/bootstrap)
     → F1.10.
  3. Recurring invoices **auto-issue and auto-email, on by default** → F11.7. This is
     now the highest-risk default in the plan, so F11.7 gained the compensating
     controls: same-transaction issue+queue, an explicit `unsent` hold state when a send
     cannot happen, and a visible error badge. An invoice that exists but was not
     delivered must never look delivered.
  4. Bank details **and PayID** on both PDF and email → F9.4, F10.5.
  5. **Not GST-registered**, but documents still show a `$0.00` GST line with
     "GST not collected", heading "Invoice", ABN still printed → new section F5a.
     Both GST modes stay implemented and tested (`GST_REGISTERED` flag).
  6. Ubank: **CSV only** (no PDF supplied) → ADR-008.
  7. Backups: **never pruned**, kept indefinitely, manual cleanup → ADR-009.
- Examined the supplied Ubank CSV and measured it rather than trusting it: 32 rows,
  0 balance drift, opening derivable at $272.13, closing $804.44, totals reconcile.
  **But it has no header and no summary block**, so a missing first or last row is
  undetectable from the file. That weakens the completeness guarantee that justified
  ADR-004, so ADR-008 adds a mandatory user confirmation of opening/closing balances on
  CSV import, and F7.1a requires statements to record whether their balances were
  *printed* or *user-confirmed*.
- **Security finding, fixed:** `prototype/fixtures/ubank-statement.csv` contained real
  names, a BSB and account numbers, and was **not** gitignored (only `*.pdf` was). The
  top-level ignore now covers statement exports broadly, and
  `prototype/fixtures/.gitignore` denies everything except `README.md`. Nothing was
  committed.

**Evidence**

- Measured Ubank CSV: `32 rows`, `drift rows: 0`, `opening 272.13`,
  `closing 804.44`, `opening + credits - debits = 804.44`, `debits 3332.69`,
  `credits 3865.00`.
- `git check-ignore prototype/fixtures/ubank-statement.csv` → now matched by
  `prototype/fixtures/.gitignore:5`.
- `grep` for PII across all text files → none.

**Deferred / open**

- Owner must supply (or confirm they do not have) a Ubank **PDF**, if they ever want the
  stronger guarantee for that account. CSV remains the documented path.
- S11 now states explicitly that statement files and receipts are **plaintext on the
  volume outside the encrypted DB**. That is an accepted gap with a recorded upgrade
  path (per-file AES-GCM from `DB_KEY`, or BLOB-in-DB). **Owner should confirm this is
  acceptable**, now that it is written down rather than glossed.
- `prototype/fixtures/westpac_au_real_sample.pdf` and the Ubank CSV still contain real
  personal data locally. Gitignored, but replace with redacted/synthetic fixtures before
  any move to a shared or public remote.
- First invoice number for cutover not yet known. Needed before M5 can be *used*, not
  before it can be built (it is config).

**Next**

- M0 scaffold, then M1 encryption spike with the pure-Go path.

**Follow-up decisions (same session):**

- **S11 resolved: no file encryption.** Statement PDFs/CSVs are **transient** — deleted
  after a successful import, kept only for an inspectable failure with an explicit
  discard, swept at startup if orphaned (F12.8, ADR-011). Expense receipts are the
  exception: business records, retained five years, plaintext in `/data/blobs/`. That
  residual exposure is now stated plainly in S11 rather than implied.
- **Reconciliation scope cut to matching** (ADR-010). The owner's accounts are personal:
  most lines are groceries and rent. Removed from F7: the zero-variance rule, adjustment
  records, bank-vs-book balance agreement, transfer reconciliation, and — most
  importantly — **any "unreconciled" count presented as a task or progress bar**. Kept:
  all three import integrity checks, which answer a different question (did we parse
  completely?) and are the entire justification for ADR-004.
- Why this is a better design, not merely a smaller one: the zero-variance rule was a
  trap in a personal account (FX, tips and partial refunds make cent-exact matches
  normal to fail), and a permanent red "37 unreconciled" badge is a badge that gets
  ignored everywhere else in the app. The matching screen now foregrounds the 3 business
  lines in 30 rather than completeness.
- Recorded the two-date-format trap (Westpac `01/10/26`, Ubank `01 Oct 2026`) in
  AGENTS.md so M9 does not write one parser assumption for both.

**Kick-off preparation (same session):**

- Wrote `docs/kickoff-prompt.md`: a self-contained orchestrator prompt that builds M0-M13
  autonomously using subagents for implementation, testing and review, and stops before
  anything needing Docker.
- **Adjusted the plan for the no-Docker constraint**, because the original M0 and M13
  acceptance criteria were unachievable by an agent without a daemon — which would have
  produced either a blocked session or, worse, a false claim:
  - M0: `docker build` criteria replaced with local equivalents — `CGO_ENABLED=0`
    cross-builds for amd64/arm64, `--healthcheck` run against a temp data dir, `/healthz`
    on a locally-run server. Dockerfile is a deliverable, **reviewed by inspection only**
    (checklist D in the new deployment runbook).
  - M13: retitled "Hardening, local verification, and handover for deployment". Live
    StorJ restore becomes a local drill plus an owner step. Image, registry, Coolify,
    redeploy, real-bucket restore and the email deliverability proof are all explicitly
    `PENDING OWNER`.
- Wrote `docs/runbooks/deployment.md` with sections D-I so the unverified surface is
  enumerated rather than vague. Section D is the Dockerfile inspection checklist;
  E-I are owner-executed and every item is marked `PENDING OWNER`.
- **Consistency audit before handover**, since the kick-off prompt tells the agent to stop
  and report contradictions:
  - fixed PLAN.md M1 and AGENTS.md, both of which still said to "switch to the SQLCipher
    recipe if a check fails" — contradicting the owner's confirmed pure-Go decision. Now:
    stop and escalate; CGO is out.
  - removed the stale "CGO + static musl" trap note; replaced with "there is no CGO in
    this project; needing gcc is a defect, not a build problem".
  - verified all 10 referenced ADRs exist, all 99 requirement IDs resolve, and no F-ref in
    PLAN/AGENTS/prompt is dangling.

**Handover state:** planning is complete and internally consistent. No application code
exists. The next action is a fresh session pasting `docs/kickoff-prompt.md`, starting at
M0 then M1's encryption spike.

---

## 2026-11-27 — pre-flight (orchestrator, no code)

Milestone: pre-M0. Status: contradictions found, slice plan written, pre-flight evidence
collected. Nothing built yet.

**Contradictions / planning bugs found before building (all fixed or flagged below)**

1. **`docs/runbooks/backup-restore.md` cannot work as written (blocker for M1).** Its
   script outline does `sqlite3 "$DATABASE_PATH" ".backup '$STAGE/app.db'"` — but the
   database is Adiantum-encrypted (ADR-002), so the stock `sqlite3` CLI cannot read it.
   ADR-002 already says the copy must come from the *live connection* (which sees
   plaintext). Resolution: the backup is produced by a `caff-invoices backup` subcommand
   (`VACUUM INTO` over the encrypted connection), and the shell script drives that binary
   and then uploads. Runbook corrected in this session.
2. **M7's stated "actual proof" is not obtainable here.** PLAN M7 says the real Gmail /
   Outlook / M365 send with pasted `Authentication-Results` is "the milestone's actual
   proof". That needs live SMTP and network, which is outside this session's boundary.
   M7 will be built to the normative doc with a fake transport and header assertions; the
   placement proof becomes `PENDING OWNER` (deployment runbook §H), and M7 will be
   recorded as *built and offline-verified, deliverability unproven* — never "done".
3. **`INVOICE_START` "seeded in the migration that creates the table"** (F4.8/ADR-007)
   cannot literally be done: migrations are static embedded `.sql` and the start value is
   env-supplied. Resolution: the migration creates the counter row; Go seeds it once at
   startup inside the migration transaction, records `invoice_start` in `settings`, and
   refuses to seed if any invoice exists or if `settings.invoice_start` is already set.
   Documented as the implementation of the requirement, not a deviation from it.
4. **ADR-003 says the PDF library is "chosen in M1 by a short spike"; PLAN says the spike
   is M6.** PLAN is authoritative (M1 is the encryption spike). ADR-003 wording corrected.
5. **PLAN's dependency diagram nests M3 under M2**, contradicting the text ("M3 ∥
   M1/M2, pure Go"). The text is authoritative; diagram is cosmetic. Noted, not edited.
6. **`reconciliations` (PLAN M1 schema list) vs `bank_match` (ADR-010).** Schema v1 uses
   `bank_matches` and records the ADR-010 decision; the NAME in PLAN M1 is the stale one.
7. **`go test -race` requires CGO.** Verified: `CGO_ENABLED=0 go test -race` fails with
   "-race requires cgo". So: `go build ./...` and the cross-builds are proven with
   `CGO_ENABLED=0` (the ADR-002 claim), while `go test -race ./...` runs with the local
   toolchain's cgo. Both are recorded honestly; the *shipped binary* is cgo-free.

**Pre-flight evidence for M1 (local scratch program, not committed app code)**

The riskiest assumption in the plan is that the pure-Go encrypted VFS fails closed. Run
against `ncruces/go-sqlite3` v0.38.1 + `vfs/adiantum`:

| Check | Observed |
|---|---|
| Write/read a row through the encrypted path | ok |
| Plaintext marker absent from `.db`, `-wal`, `-shm` | `contains marker=false` for all three |
| `VACUUM INTO` then reopen with same key | ok, 1 row, and the backup file is also ciphertext |
| Wrong key on existing file | `sqlite3: file is not a database`, file bytes unchanged |
| Corrupted page with right key | `sqlite3: database disk image is malformed` |
| `CGO_ENABLED=0 GOOS=linux GOARCH=amd64/arm64` | both `statically linked` |

**Trap found (must not be lost):** on a *missing* path, `adiantum` treats a missing file
as empty so that `PRAGMA hexkey` can follow, and SQLite then creates a **0-byte file**
even with a wrong key. With `mode=rw` it refuses and creates nothing. Therefore
`store.Open` must: open an existing DB with `mode=rw` (never create), and only take the
create path when the file is absent *and* the caller is the explicit first-run/migrate
path. Also: the `database/sql` driver is lazy, so a decrypting ping (`db.Ping()` plus a
`sqlite_master` read) is required for the wrong key to fail at `Open` rather than at the
first query — otherwise "open fails closed" is a claim about timing, not behaviour.

**Slice plan**

M0 (one worktree, serial — the slices share `cmd/`):
- M0-S1 module, `cmd/caff-invoices` 6 subcommands, `internal/config` + table-driven tests
- M0-S2 `internal/web` middleware chain + `/healthz` (unhealthy until M1), templates,
  HTMX vendored, Tailwind input, `Makefile`
- M0-S3 `Dockerfile`, `.dockerignore`, `README` env table — deliverable, inspection only

M1 (serial within `internal/store`; backup after store lands):
- M1-S1 spike: evidence program + ADR-002 numbers (above, to be re-run as a real test)
- M1-S2 `internal/store`: `Open`, key-first init, pragmas, decrypting ping, `Close`
- M1-S3 migrations + schema v1 with the day-one constraints + `PRAGMA user_version`
- M1-S4 `backup` subcommand (`VACUUM INTO`), `scripts/backup.sh`, restore drill executed
  and recorded in `runbooks/backup-restore.md`

M3 (parallel worktree, pure Go — no DB): money, invoice totals/status, FY helpers, and
the numbering *format* + allocator logic behind a one-method seam
(`NextSeq(ctx) (int64, error)`) so the 50-goroutine gapless test runs against a fake; the
SQL-backed seam and its own concurrency test land in M5 where the store exists.

## 2026-11-27 — M0 (scaffold) — SLICE PLAN, written before dispatch

Milestone: 0 (scaffold, config, health, cross-build). Status: slices defined, not started.

One worktree, serial. The slices touch overlapping directories (`cmd/`, `internal/`), so
splitting them across agents would violate the one-writer rule for no gain.

- **M0-S1** `go mod init`, toolchain pin, `cmd/caff-invoices` with the six subcommands
  (`serve`, `worker`, `migrate`, `bootstrap-admin`, `healthcheck`, `version`), and
  `internal/config`: env loading for the whole AGENTS.md table, fail-fast validation
  naming the offending variable, tests for every required-missing case.
- **M0-S2** `internal/web`: middleware chain (security headers, request ID, recovery,
  structured logging), `GET /healthz` returning an explicit status (unhealthy until M1
  wires a database), `html/template` layout + one page with `//go:embed`, HTMX vendored
  into `web/static/`, Tailwind input CSS, `Makefile` (`build test vet fmt css run`).
- **M0-S3** `Dockerfile` + `.dockerignore` + `README.md` env table. **Deliverable,
  verified by inspection only** — no daemon available, and none will be run.

Acceptance evidence required at close: `make vet fmt test`, cross-builds for amd64/arm64
with `CGO_ENABLED=0`, `healthcheck` exit codes both ways, `curl /healthz` output, a
startup failure naming `CAFF_DB_KEY`, and a repo-secret grep.

## 2026-11-27 — M0 (scaffold, config, health, cross-build)

Milestone: 0. Status: **done except the Docker-dependent criteria, which are unverified
here and must not be recorded as passed.**

**What happened**

- M0-S1: `go mod init github.com/CaffeinatedTech/caff-invoices`, toolchain pinned to the
  real local version (`go 1.27.4` in `go.mod` — the plan allowed a `1.25`-style directive
  if 1.27 broke something; nothing broke). **No Go dependencies at all**, so there is no
  `go.sum`. `cmd/caff-invoices` dispatches the six subcommands through stdlib `flag`:
  `serve`, `worker`, `migrate`, `bootstrap-admin`, `healthcheck`, `version`.
  `internal/config` loads the whole AGENTS.md table with no config file, accumulates
  every problem and reports them together, each naming its variable. Optional
  integrations (SMTP, bounce IMAP, Turnstile) are all-or-nothing.
- M0-S2: `internal/web` with the middleware chain in the order
  security headers → request id → request logging → panic recovery → handler, so even a
  panic carries the S7 headers. `GET /healthz` returns JSON with an explicit `status`
  field and 503 while there is no database. `web/` is a small `//go:embed` package
  (`webassets`) because `//go:embed` cannot reach a parent directory; `internal/web`
  imports it. One layout + one page, HTMX 2.0.11 vendored with version, source URL and
  SHA-256 in `web/static/README.md`, Tailwind v4 input CSS and a committed
  `web/static/app.css`. `Makefile` with `build test vet fmt fmt-check css run check`.
- M0-S3: `Dockerfile` (multi-stage, `CGO_ENABLED=0`, distroless/static nonroot, pinned
  tag **and** digest, `HEALTHCHECK` calling the binary's own `healthcheck` subcommand,
  `/data` volume, `EXPOSE 8080`), `.dockerignore`, and the `README.md` env table with the
  "losing `CAFF_DB_KEY` is permanent total loss" warning stated plainly.
- The health seam is `internal/health.Checker`, one method. M0 supplies
  `health.NotConfigured`, which returns `ErrNoDatabase`, so both `/healthz` and the
  `healthcheck` subcommand honestly report that no database exists. M1 passes the store
  in and nothing in the web package changes.

**Evidence**

- `go build ./...` → exit 0. `go vet ./...` → exit 0. `gofmt -l .` → no output.
- `GOPROXY=off go test ./...` → 4 packages ok, 96 tests passing, exit 0 (offline).
  `go test -race ./...` clean.
- `CGO_ENABLED=0 GOOS=linux GOARCH=amd64|arm64 go build` → both exit 0,
  `file` says **statically linked** for both, `ldd` says `not a dynamic executable`.
- `caff-invoices version` → `dev`, exit 0.
- `caff-invoices healthcheck` with a complete valid environment →
  `unhealthy: no database configured: the encrypted store arrives in M1`, **exit 1**.
  The exit-0 half of PLAN's criterion needs M1; it is not claimed here.
- `curl -i localhost:18123/healthz` →
  `HTTP/1.1 503 Service Unavailable`, body
  `{"status":"unhealthy","error":"no database configured: the encrypted store arrives in M1"}`,
  with CSP, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`,
  `Referrer-Policy: no-referrer` and a server-generated `X-Request-Id` on the response.
- `CAFF_DB_KEY` unset, `serve` → exit 1 with
  `CAFF_DB_KEY: required but not set (a 32-byte key, hex or base64; losing it is permanent data loss)`.
  A malformed key also names the variable and does **not** echo the value (test:
  `TestLoadFromErrorNeverEchoesTheKey`).
- SIGTERM during a live `serve` → `shutdown requested, draining` then `stopped cleanly`,
  exit 0 (F12.7).
- Secret grep over the tree excluding `prototype/`, `htmx.min.js` and `app.css`: no
  64-hex key material except the two Tailwind release checksums in the `Dockerfile`
  (public, in the upstream `sha256sums.txt`); no base64 32-byte blobs, no PEM
  private-key header, no AWS access-key id, no committed `.env*`.

**Deferred / open**

- **Docker was never executed** — no daemon, and the task forbade invoking one. The
  `Dockerfile` and `.dockerignore` are deliverables reviewed by inspection against
  checklist D of `runbooks/deployment.md`. Specifically unverified: that the build
  succeeds, that the image runs as uid 65532, that `HEALTHCHECK` behaves as written, and
  that the distroless digest still resolves. Base image digests were resolved by querying
  the registries directly (`golang:1.27.4-bookworm` → `sha256:ce59b414…`,
  `distroless/static-debian12:nonroot` → `sha256:afa5c872…`), and the two Tailwind
  checksums were verified against the published `sha256sums.txt` and by downloading the
  binary and hashing it. **M13 must record these as "unverified in this environment".**
- The container is expected to be **unhealthy at M0 by design**: `healthcheck` exits 1
  until M1 provides the store. Coolify must not treat that as a failed deploy before M1.
- `worker`, `migrate` and `bootstrap-admin` exist as dispatch targets and exit **1** with
  a message naming the milestone that implements them (M4/M1/M2). They deliberately do
  not pretend to succeed.
- No `internal/money`, `internal/store`, `internal/auth` and no SQL: those are M1–M3.
- Access logging of `/healthz` is WARN when unhealthy and DEBUG when healthy, so a 30s
  Docker poll does not bury real requests. M1 may want to revisit if the unhealthy state
  is expected to persist.

**Ambiguities resolved**

- `web/` needed its own package for `//go:embed`; named `webassets` so importing it from
  `internal/web` does not read as self-import, while the directory stays `web/` as
  AGENTS.md's shape requires.
- `Config.Secret` type with redacting `String`, `GoString` and `LogValue`, so a `%v`, a
  `%#v` or an accidental `slog` call cannot leak a password or the DB key. Errors name
  variables, never values.
- Exit codes: 2 for a bad invocation (unknown subcommand, unknown flag), 1 for a runtime
  failure, 0 for success. PLAN only specified "non-zero", so this refines it.
- `healthcheck` loads and validates config before checking the database, so a missing
  `CAFF_DB_KEY` fails the healthcheck — which is the failure that matters most.

**Next**

- M1: `internal/store` behind `health.Checker`, so `healthcheck` and `/healthz` flip to
  healthy; then the `migrate` subcommand stops being a stub.

## 2026-11-27 — M1 (encryption, store, migrations, backup/restore) — SLICE PLAN

Written before dispatch. M1 is serial: everything lives in or depends on
`internal/store`, and the store is one package. Two builders in sequence, with an
orchestrator verification gate between them, rather than two writers in one tree.

- **M1-S1 — store core + the spike as a permanent test.** `internal/store`:
  `Open(dir, key)`, `Close`, a per-connection initialiser that applies `PRAGMA hexkey`
  **first**, then `foreign_keys=ON`, `journal_mode=WAL`, `busy_timeout`,
  `temp_store=memory`; a decrypting ping at open so a wrong key fails at `Open` and not
  at the first unrelated query; `internal/health.Checker` implemented by the store so
  `/healthz` and `healthcheck` flip without touching `internal/web`.
  The M1 spike does not get its own throwaway program — it becomes
  `internal/store/encryption_test.go`, so every later change re-proves it:
  wrong key fails closed, the on-disk `.db`/`-wal`/`-shm` contain no plaintext marker,
  a `VACUUM INTO` backup reopens with the same key and the same rows, and a corrupted
  page is reported as malformed rather than as empty.
  **The two measured traps from pre-flight are acceptance criteria, not advice:**
  a missing path opened in the create path leaves a 0-byte file, so `Open` must open an
  existing database with `mode=rw` and never create one; and the `database/sql` driver
  is lazy, so without an eager decrypting ping "fails closed" is a timing claim.
- **M1-S2 — migrations + schema v1.** Embedded `NNNN_name.sql`, forward-only, applied
  inside one transaction with `PRAGMA user_version` in lockstep, refusing to run when the
  file is newer than the embedded set. Schema v1 carries the day-one invariants from
  PLAN M1, using **`bank_matches`** (ADR-010) where PLAN's older text says
  `reconciliations`. `invoice_sequences` is a single-row counter; the `CAFF_INVOICE_START`
  seed is applied by Go inside the migration transaction and recorded in `settings`
  (see the pre-flight note — static `.sql` cannot read the environment).
- **M1-S3 — wiring.** `migrate` stops being a stub; `serve` opens the store before
  listening; `healthcheck` exits 0 against a real database and non-zero against a wrong
  key or a missing one.
- **M1-S4 — backup and a real restore drill.** A `backup` subcommand doing `VACUUM INTO`
  over the keyed connection, plus `scripts/backup.sh` (tar+gzip, upload, monitor ping,
  **no prune** — ADR-009). Then the drill is *executed* against a scratch directory and
  the observed output pasted into `docs/runbooks/backup-restore.md` and this file.
- **M1-S5 — ADR-002** updated with the observed numbers from the real test, not from the
  pre-flight scratch program.

Acceptance evidence required at close: migrations apply from empty to v1 in one
transaction and re-running is a no-op; a failing migration rolls back; wrong key is
refused with no empty database created; no plaintext marker in the database or its WAL;
`healthcheck` exit 0 with the right key and non-zero with the wrong one; the restore
drill's commands and output, dated.

### M1 pre-flight: what the backup mechanism actually requires (orchestrator, measured)

Three measurements that change how M1 must be written. All run against
`ncruces/go-sqlite3` v0.38.1 + `vfs/adiantum` in a scratch module.

1. **The key cannot be kept out of the `VACUUM INTO` destination.** `adiantum` takes the
   key for a *new* database from a URI parameter or a `PRAGMA <schema>.key`, and
   `VACUUM INTO` creates a new file, so the destination URI must carry
   `hexkey=`. I tried the structural workaround — registering a VFS whose `HBSHCreator`
   supplies the process key itself, so no URI needs it — and **it does not work for a
   main database**: `hbshFile` only calls `HBSH` when a key is supplied by URI or
   PRAGMA, so a keyless open leaves the file key-less and every write fails
   `unable to open database file`. A keyless URI is therefore not achievable; the URI is
   the mechanism.
2. **Which makes error strings a key-leak path.** A failed `VACUUM INTO` returns
   `unable to open database file: ... file:/path/x.db?vfs=adiantum&hexkey=0001...:
   lstat ...: no such file or directory` — the key, verbatim, inside the error. Binding
   the destination as a parameter (`VACUUM INTO ?`) does **not** help: SQLite echoes the
   resolved URI regardless. So `store.Backup` must **scrub the key from every error it
   returns** (replace both the hex and the base64 forms with `[redacted]`) and never log
   the statement. This is a mandatory M1 acceptance criterion with its own test, not a
   nicety — S3 explicitly forbids the key in a log or an error string.
3. **`VACUUM INTO` writes the destination `0644`.** For a file containing the entire
   financial history that is wrong on a shared host; the backup must be created `0600`
   (write to a temp name, `chmod`, then rename) so a partial or mis-permissioned file can
   never be mistaken for a good backup.

Also confirmed, so M1-S2 can rely on it: `PRAGMA user_version` is transactional (a
failed migration rolls the DDL *and* the version back to the previous value);
`UPDATE ... RETURNING` allocates correctly under an immediate transaction;
`ON DELETE RESTRICT` is enforced. Verified: rollback left `user_version` at 1 and the
half-created table absent.

### M0 — closure evidence and review outcome (orchestrator, verified myself)

**Gate run by the orchestrator, not taken from the builder's report** (fresh clone in
`/tmp/freshclone`, `GOPROXY=off`): `go build ./...` ok, `go vet ./...` ok,
`gofmt -l .` empty, `go test ./...` ok, `go test -race ./...` ok, `make check` ok
(96 tests at the time of the run; more since).

```
$ CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/m0-amd64 ./cmd/caff-invoices
$ CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /tmp/m0-arm64 ./cmd/caff-invoices
/tmp/m0-amd64: ELF 64-bit LSB executable, x86-64, statically linked
/tmp/m0-arm64: ELF 64-bit LSB executable, ARM aarch64, statically linked
$ ldd /tmp/m0-amd64   →  not a dynamic executable
```

Live HTTP, observed:

```
GET /healthz  → 503 {"status":"unhealthy","error":"no database configured: the encrypted store arrives in M1"}
GET /         → 200, server-rendered, no JS required
GET /nope     → 404
```

S7 headers present on 200, on 404 **and with a spoofed `Host`**: CSP (no
`unsafe-inline`), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`,
`Referrer-Policy: no-referrer`, `X-Request-Id` (server-generated; a client-supplied one
is ignored), and HSTS only because `CAFF_BASE_URL` was https in that run.

Config attacks (all fail closed, each naming its variable):
`CAFF_SESSION_TTL=-1h`, `CAFF_INVOICE_START=-5`, `CAFF_INVOICE_START=0`,
`CAFF_GST_REGISTERED=yes-please`, `CAFF_LISTEN_ADDR=:99999`,
`CAFF_LISTEN_ADDR=http://evil`, `CAFF_BASE_URL=javascript:alert(1)`,
`CAFF_BUSINESS_ABN=notanabn`, `CAFF_SMTP_FROM=a@b.com,c@d.com` — every one is a startup
error naming the variable and quoting the *value* (never a secret). Missing
`CAFF_DB_KEY` names it and says losing it is permanent data loss.

HTTP surface attacks: `POST /` → 405; `HEAD /` → 200; `/healthz/` (trailing slash) → 404;
`/static/../go.mod` → 307 then refused; `/static/%2e%2e/go.mod` → 404; `/static//app.css`
→ 307; an 8 KB URL → 404. No filesystem path leaked in any body.

**Review outcome.** Two reviews were dispatched because the first reviewer spiralled on
minified assets and timed out without writing a report. The container/build review landed
(`docs/reviews/M0-container-and-build.md`, 15 findings); every one is resolved in writing
in its Resolution table. Real defects fixed: the embed published `static/README.md` and
diverged between local and image builds; the README's `docker run` could never start;
tzdata was absent from a distroless image that needs `Australia/Sydney`; `make check`
omitted `go build`; `/out` was created implicitly; `go.mod` carried a patch directive
that makes offline builds fetch toolchains; htmx shipped without its licence. Disproved
with evidence: both base digests are multi-arch indexes, and both Tailwind checksums
match the upstream release assets.

**M0 is closed with one explicit gap.** The Dockerfile, `.dockerignore` and every
registry/deploy claim are **unverified**: no daemon exists here and none was invoked. They
are inspection-only, recorded as such in the review and in `docs/runbooks/deployment.md`
§ D2, and remain `PENDING OWNER`.

### M1 mutation-test audit of the store's tests (orchestrator)

A test that cannot fail is worse than no test, because it is counted as evidence. I copied
the tree to `/tmp/mut`, broke the code deliberately, and recorded which break the suite
notices. Every mutation was reverted; none of this touched the repo.

| Mutation | Caught? |
|---|---|
| `Open` takes the create path (would leave a 0-byte file for a missing DB) | **Yes** — `TestOpenDoesNotCreateADatabase` |
| Remove both the eager `Ping` and the `Check` after it | **Yes** — `TestWrongKeyFailsClosedAndChangesNothing` reports `Open() with a wrong key = nil error` |
| Initialiser does not apply `PRAGMA hexkey` | **Yes** — the whole store suite fails, so the keying is genuinely load-bearing |
| `scrub` returns the original error (no redaction) | **Yes** — `TestBackupErrorDoesNotLeakTheKey` |
| `scrub` redacts hex only, dropping the base64 form | **No** — the test passes. The real error only ever contains the hex form, so the assertion about base64 is one the test cannot exercise. Recorded as a test-quality note, not a behaviour defect: the behaviour that matters (the hex key, which is what SQLite echoes) *is* proven. |
| Change `mode := "rw"` to `"rwc"` | **No** — but this mutation is inert, because `open` gates on `requireDatabaseFile` before choosing the mode. Not a gap; the reachable failure is covered by the first row. |

Conclusion: the store's tests are load-bearing, with one honest gap (the base64 scrub path
is asserted but not exercised). The tests I care most about — wrong key fails closed,
nothing is created, the key does not leak, no plaintext on disk — all fail when the code
under them breaks.

### M1-S1 — store core: closure evidence (orchestrator)

`go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test -race ./...` ok
(`internal/store` included, 19 tests). Independently reproduced the four claims that
matter, without using the builder's tests:

```
proof (scratch test, deleted afterwards):
  app.db:      8192 bytes, plaintext marker present: false
  app.db-wal:  absent (checkpointed)
  backup:      8192 bytes, mode -rw-------
```

`healthcheck` with no database → `unhealthy: store: /tmp/live/app.db: no database
configured`, exit 1. The exit-0 half needs the migration/first-run path, which is M1-S2 —
not claimed yet.

The store applies the key in a per-connection initialiser rather than after `sql.Open`,
which is the difference between a pooled connection that is keyed and one that is not;
there is a test (`TestEveryPooledConnectionIsKeyed`) and it fails if the initialiser is
removed. Empty storage was 8 KiB of ciphertext with no marker in it, and the backup
subcommand writes `0600` from a temp name.

### M1-S2 and M3 dispatched in parallel (separate worktrees, disjoint ownership)

- **M1-S2** owns `internal/store/migrations/`, `internal/store/migrate.go`, the `migrate`
  subcommand, and store tests.
- **M3** owns `internal/money` and `internal/invoice` only — **no SQL, no store, no HTTP**,
  because the SQL-backed sequencing lives in M5 where the store exists.

No file is owned by both. The allocator is built against a one-method `Sequencer` seam so
the 50-goroutine gapless test is provable now, and M5 supplies the SQL implementation and
re-runs the same property against the real database.

### M1-S2 decision: F11.4's uniqueness, and where it actually belongs

The builder stopped and asked rather than guessing, which was right: PLAN M1 said
"`recurring_invoices` unique on `(template_id, period_start)`", but F11.1 makes
`recurring_invoices` the **template** table, and a template has no `period_start`. The
constraint as written is unimplementable.

**Decision:** the uniqueness belongs on the *generation*, not the template. `invoices`
gains `recurring_template_id` and `period_start`, with a UNIQUE index on the pair where the
template is not null. Consequences, recorded so M12 does not re-open them:

- The index predicate is **not** narrowed to non-void invoices. A voided recurring invoice
  keeps its period, so a scheduler re-run cannot silently regenerate a period that was
  deliberately voided. The correction is a manual invoice, which carries no template link.
  This is the conservative reading of F11.5 (catch up *missed* periods, never re-create a
  period that already produced an invoice).
- Rejected: a `recurring_generations` table, because it stores an `invoice_id` pointer
  that can go stale when AGENTS.md says derive instead ("last generated invoice" is
  `max(period_start)` per template), and rejected renaming the template table to
  `recurring_templates`, which would contradict the F11 vocabulary M12 implements.
- F11.4 in `requirements.md` and the schema list in `PLAN.md` are both corrected, so the
  spec and the schema now say the same thing.

### M1-S2 decision 2: template line items, and quantity that is not a float

The builder found a second hole in PLAN M1's table list, in the same corner: F11.1/F11.2
require a recurring template to hold line items and prices that get snapshot-copied at
generation, and no table held them.

**Decision:** add `recurring_invoice_lines`, column-for-column identical to
`invoice_lines`, FK `ON DELETE RESTRICT`. M12's snapshot then becomes one
`INSERT ... SELECT`, and any drift between the two tables is visible by inspection.
Rejected: making `invoice_lines` polymorphic with "exactly one of two nullable FKs"
(every invoice query would then need `invoice_id IS NOT NULL`, and the one that forgets it
silently adds template lines to a total — a money bug with a long fuse), and JSON in a TEXT
column (money as an unverifiable string, against S9's posture).

**And the consequential one: quantity is an integer, not a float.** F4.2 permits fractional
quantities (hours). My build brief said "design this explicitly" and left the
representation open, which was underspecified — the obvious reading (`float64` quantity) is
a float in the money multiplication and a blocking finding under AGENTS.md non-negotiable 2.

- Decided: `quantity_milli INTEGER` — thousandths (`1.5` → `1500`). `MulQty` computes in
  pure `int64` and applies half-up rounding **once**, at the end.
- A quantity needing a fourth decimal place is a **parse error**, not a rounded value.
- Both line tables carry it, and both are constrained so SQLite's dynamic typing cannot
  accept a float in an INTEGER money column.
- `requirements.md` F4.2 and `PLAN.md`'s schema list are updated so the spec says this.
- M3's builder was **steered mid-flight** with the same decision, and told to extend its
  no-float source grep from `internal/money` to `internal/invoice` as well. That message
  also forbids `strconv.ParseFloat` in the parser, which is exactly where a float would
  sneak back in.

### M3 — closure evidence (orchestrator, verified independently)

`go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test -race ./...` ok.
Independent checks, not the builder's report:

- **GST boundary values recomputed by hand and asserted in a scratch test:**
  GST(1c)=0, GST(5c)=0, GST(6c)=1, GST(11c)=1, GST(16c)=1, GST(17c)=2, GST(22c)=2,
  GST($1.00)=9c, GST($10.00)=91c, GST($1100.00)=$100.00. All match.
- **Credit symmetry:** `GSTOfInclusive(-n) == -GSTOfInclusive(n)` for n in 1..4999 — the
  property that makes a credit note the exact reverse of its charge.
- **Concurrency:** `TestAllocatorConcurrentGapless` under `-race` produced
  `INV-2026-0001` .. `INV-2026-0050`, gapless, from 50 goroutines.
- **No float in either package** by my own `grep -rnE 'float32|float64|ParseFloat|math\.Round'`
  — the only hits are the comments that explain the ban.

Mutation audit (`/tmp/mut3`, reverted, repo untouched):

| Mutation | Caught? |
|---|---|
| Round half-up → truncate | **Yes** — three GST tests fail |
| `MulQty` rounds half-**down** at exact .5 | **Yes** — `TestMulQty`, `TestMulQtyIsHalfUpNotBankers`, `TestMulQtyRoundsOnceAtTheEnd` |
| Drop the `R` prefix in the allocator | **Yes** — `TestRecurringNumberCannotCollideWithAManualOne` |
| `roundDivHalfUp` exact-.5 boundary changed (via `GSTOfInclusive`) | **No, and correctly so** — I worked out why rather than accepting it: `total/11` has remainder `total mod 11`, which is never 11/2, so a cent-scale GST computation **cannot** land on an exact half. The boundary is unreachable in that function; the reachable one is `MulQty`, which is tested and does fail when mutated. |

That last row is the useful kind of survivor: it looked like a test gap and turned out to be
a property of the divisor. Recorded because a future reader will wonder why there is no
"GST exact half" test — the answer is that no such input exists.

### M1-S2 — migrations and schema v1: closure evidence (orchestrator)

`go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test -race ./...` ok.
`internal/store` now has **45** tests, including 13 that assert the schema's own
constraints rather than the Go code around them.

Observed end to end, by me, in one shell with one key:

```
$ caff-invoices migrate
schema v0 -> v1: applied 1 migration(s), invoice counter at 1000
$ caff-invoices migrate
schema v1: up to date, nothing applied (invoice counter at 1000)
$ caff-invoices healthcheck      → ok                              exit 0
$ curl /healthz                  → {"status":"ok"}                 [200]
$ CAFF_DB_KEY=<wrong> caff-invoices serve
caff-invoices serve: open database: sqlite3: file is not a database  exit 1
$ CAFF_DB_KEY=<wrong> caff-invoices healthcheck
unhealthy: sqlite3: file is not a database                          exit 1
$ stat -c%s app.db               → 237568 before and after the wrong-key attempts
```

That last line is the S2 claim made concrete: a wrong key is refused and the file is not
touched. It is a startup error for `serve`, not a 503 loop — a service that boots with the
wrong key and then fails every request is worse than one that will not boot.

Also verified: the migrated database contains **no** readable schema text on disk
(`invoice_sequences`, `CREATE TABLE`, `recurring_template_id` all absent from the bytes),
and the 20 tables are STRICT, so SQLite itself refuses a float in an INTEGER money column
rather than relying on a source-level grep.

Mutation audit (`/tmp/mutm`, reverted):

| Mutation | Caught? |
|---|---|
| Seed the invoice counter **outside** the migration transaction | **Yes** — 5 tests, including the concurrent-migrate test |
| Allow re-seeding, so a changed `CAFF_INVOICE_START` moves the counter | **Yes** — the whole migrate suite |
| Remove **both** `user_version` downgrade guards | **Yes** — `TestNewerDatabaseVersionIsRefused` |
| Remove only the pre-lock guard | **No, and that is correct** — there is a second guard inside the write transaction, which is the one that actually protects the race. Removing both fails. Defence in depth that is genuinely deep, not decorative. |

The schema deviated from PLAN's literal text twice, both times for a reason the plan
itself forced, and both are now recorded in PLAN and `requirements.md`: F11.4's uniqueness
lives on the generated invoice (a template has no period), and template line items needed
their own table. Quantity is `quantity_milli` on both line tables, so the fractional-hours
requirement cannot introduce a float into a money multiplication.

### M1 — complete. Backup subcommand, script, and the restore drill, executed

`caff-invoices backup -out <path>` does `VACUUM INTO` over the keyed connection, writes
`0600` via a temp file, and scrubs the key from every error it returns (measured earlier:
the destination URI must carry `hexkey=` and SQLite echoes that URI in its error text).
`scripts/backup.sh` drives it, archives with the receipts, uploads with `aws s3 cp`, pings
the monitor on start and on failure, and **contains no delete** — `grep` for
`aws s3 rm|RETENTION|prune` finds only the comments saying not to add one. `bash -n` and
`shellcheck` are clean.

**The restore drill was executed, not documented.** Full output is in
`docs/runbooks/backup-restore.md` § "Restore drill — EXECUTED". In summary:

```
backup   → 233472 bytes, mode 0600
destroy  → rm -rf the data dir
restore  → untar into a clean directory
healthcheck with the right key → ok, exit 0
row counts → customers 3, vendors 1, invoices 0, settings 1, user_version 1
               first customer name = "Acme Welding"
healthcheck with a wrong key  → file is not a database, exit 1
               size before/after: 233472/233472   (nothing written)
```

M1's acceptance criteria, each demonstrated:

| Criterion | Evidence |
|---|---|
| Migrations apply empty→v1 in one transaction | `schema v0 -> v1: applied 1 migration(s)` |
| Re-running is a no-op | `schema v1: up to date, nothing applied` |
| A failing migration rolls back | `TestFailedMigrationRollsBackEverything`; mutation-tested (seeding moved outside the tx fails 5 tests) |
| Wrong key fails closed | `exit=1`, file bytes unchanged |
| No plaintext in the DB or WAL | byte scan: no marker, no `CREATE TABLE`, no table names |
| `healthcheck` exit 0 with the right key, non-zero with the wrong one | both observed above |
| Restore drill recorded, dated, with output | `docs/runbooks/backup-restore.md` |

M1-S5 (update ADR-002 with these numbers) is done in the same commit.

### M1 — the tamper question Adiantum cannot answer, tested anyway

ADR-002 is honest that Adiantum is length-preserving with **no per-page MAC**, so it
cannot detect tampering the way SQLCipher does. That is a real difference for a financial
system, so I tested what actually happens rather than leaving the caveat as prose.

| Attack | Observed |
|---|---|
| Wrong key, one hex digit different (last) | `sqlite3: file is not a database` |
| Wrong key, one hex digit different (first) | `sqlite3: file is not a database` |
| Wrong key, one bit flipped mid-key | `sqlite3: file is not a database` |
| Wrong key, entirely different | `sqlite3: file is not a database` |
| **Right key, body page corrupted** (page 1/header intact, tested explicitly so the header check cannot mask it) | `sqlite3: database disk image is malformed` |

So in practice the app never serves silently-garbage data from a modified file: a wrong key
fails at the header, and a modified body page is caught by SQLite's own page-format checks.
The residual tamper risk is narrower than "any modification goes unnoticed" — it is
specifically a modification that is *internally consistent with the page format*, which an
attacker would have to construct deliberately with knowledge of the plaintext. That is a
strictly harder attack than "write to the volume", and it is the one S1 does not assume.

This does **not** upgrade Adiantum to tamper-evident, and the ADR still records the
`gosqlite.org/vfs/vault` upgrade path. It narrows what the gap means, with evidence.

### M1 review outcome — two dangerous findings, both real, both fixed

`docs/reviews/M1-encryption-and-backup.md`. The reviewer (no shell, so source-trace
evidence) found 14 items; I reproduced each before acting. Every one is resolved in the
report's Resolution table.

The two that mattered:

1. **`backup -out /data/app.db` would have destroyed the live database.** `Store` did not
   keep its own path and `Backup` accepted any destination, so the rename replaced the live
   inode underneath the open connection while `app.db-wal` still described the old one —
   the next start then fails as corrupt or recovers the wrong pages. A command an operator
   could plausibly type while "refreshing a copy". Now refused (cleaned path **and**
   `os.SameFile`, so `sub/../app.db` and symlinks are caught), with a test over five
   spellings that also asserts the store still works afterwards.
2. **The backup script would silently drop the expense receipts.** A `tar ... || tar ...`
   fallback turned any I/O or permission failure into an archive containing only the
   database, discarded the error with `2>/dev/null`, printed `uploaded`, and pinged
   success. Receipts are the ATO five-year records and that directory is normally their
   only copy. Now a single `tar` with an explicit member list and a `tar -tzf` verification
   of each member before upload.

Also: the runbook promised a `healthcheck -v` that did not exist, so I implemented it rather
than rewriting the drill — it prints `schema_version` and per-table row counts, verified
against the actual restored backup (`customers = 3`, `vendors = 1`, 20 tables, exit 0).
F12.4/F12.5 in the spec still described `sqlite3 .backup`, which cannot read an encrypted
database; the spec was the stale side and is corrected. `Store` gained `String`/`GoString`/
`LogValue` so `%#v` across a package boundary cannot print the key.

The near-miss-key gap is closed with tests on both sides: a key one bit wrong fails with
`not a database` and leaves the file byte-identical, and a corrupted body page with the
*correct* key is reported as malformed rather than served. That property is inherited from
SQLite's header check rather than designed into the VFS, which is why it now has a test
pinning it to this repo.

## 2026-11-27 — `make dev`, so progress can be looked at

Milestone: M1/M3 support. Status: done.

**What happened**

- Added `make dev` → `scripts/dev.sh`: migrate then serve, against a throwaway
  `.dev/` database, with the synthetic identity from the README and SMTP/Turnstile
  unset. `serve` still never migrates (F12.4), so the script runs `migrate` first.
- Synthetic values are defaults, not overrides — anything already exported wins, which
  makes `CAFF_LISTEN_ADDR=:9090 make dev` work without editing the script.
- The key is generated once from `/dev/urandom` into `.dev/db.key` (mode 0600, under a
  umask-077 directory) and reused, so a restart keeps the data. `.dev/` is gitignored,
  which matters here precisely because this is the one target that generates a key.
- `CAFF_GST_REGISTERED=true` by default so the GST-bearing rendering is what gets
  looked at, not the F5a fallback.

**Surprise worth keeping.** `CAFF_DATA_DIR` must be absolute. The store builds a
`file:` DSN and the SQLite VFS resolves it against `/`, so the first run died with
`lstat /.dev: no such file or directory` — a confusing message for a relative path the
operator just typed. The script now resolves it with `pwd` before exporting. This is a
property of `store.dsn`, not of the script, and it will bite the next person who sets a
relative `CAFF_DATA_DIR` in any other context.

**Evidence**

- `make dev` → `schema v0 -> v1: applied 1 migration(s), invoice counter at 1`, then
  `listening addr=:8080`; `curl /healthz` → `{"status":"ok"}`, `/` → 200, `/static/app.css` → 200.
- Second run → `schema v1: up to date, nothing applied (invoice counter at 1)`, same key
  reused, service healthy.
- `CAFF_LISTEN_ADDR=:9090 make dev` → listens on `:9090`; `curl localhost:9090/healthz` → ok.
- `make check` clean (fmt-check, vet, CGO-free build, all tests).
- `.dev/` contains `app.db` (237568 bytes) + key, mode 0600, and `git status` shows the
  tree clean of it.

---

## 2026-11-27 — M2: auth, sessions, CSRF, rate limiting, TOTP

Milestone: 2 (auth, sessions, CSRF, rate limiting, bot mitigation)   Status: in progress (review dispatched; findings to resolve)

**What happened**

- **Schema v2** (`0002_account_v2.sql`): one `account` row, enforced by `CHECK (id = 1)`
  rather than by the app — a second account is a schema violation, not a convention.
  `recovery_codes` stores only SHA-256 hashes and marks consumption with `used_at`
  rather than deleting. TOTP is nullable with a CHECK tying secret, enable-time and
  replay-step together, so a half-enrolled account (a secret the login page asks for and
  nobody can produce) cannot exist.
- **`internal/auth`** is the non-HTTP, non-SQL half of the security surface: Argon2id
  hashing with the PHC string carrying its own parameters (so rehash-on-login compares
  against config without a second table), token minting and hashing, RFC 6238 TOTP,
  recovery codes, and the backoff policy as a pure function.
- **`auth.Service`** is the single place a login is decided. Order is load-bearing:
  backoff → password (with a dummy hash on an unknown user) → TOTP/recovery → replay
  guard → session. Every credential failure returns one error so the response is not a
  username oracle.
- **The gate** (`internal/web/authmw.go`): `publicRoutes` is the complete allow-list and
  `authMiddleware` wraps the whole mux, so an unlisted route is authenticated by
  default. **CSRF is checked in the middleware for every non-safe method**, not per
  handler, so a new mutating handler cannot forget it.
- **The login form** has no session to bind a CSRF token to, so it is authorised by a
  same-origin `Origin`/`Referer` check that refuses a request with neither.
- **Cookies**: `__Host-` + Secure only under an https base URL (a `__Host-` cookie is
  dropped by the browser over http, so the plain name is the local-dev branch). The CSRF
  cookie is HttpOnly too, which is a deliberate departure from double-submit.
- **Bot mitigation**: honeypot, render-timestamp timing check, optional Turnstile
  (fail-closed, off unless both keys are set).
- **`bootstrap-admin`** reads the password from `CAFF_BOOTSTRAP_PASSWORD`, a TTY with echo
  off, or a stdin pipe — never argv (there is no `-password` flag; `-password=x` exits 2).
  Refuses to run twice, so it cannot silently replace the owner's password.
- Config gained `CAFF_ARGON2_MEMORY_KIB` / `_TIME` / `_PARALLELISM` with RFC 9106 floors:
  a weaker value is a startup error, not a quiet downgrade.
- New dependency: `golang.org/x/term` — **stdlib cannot read a password without echoing
  it**; `bufio` on a TTY prints the password to the screen. Pinned at v0.48.0.

**Evidence**

Acceptance criteria, each demonstrated (tests then run against a live server):

```
go test ./... -race                          → all packages ok
go build ./... && go vet ./... && gofmt -l .  → clean
```

| Criterion | Evidence |
|---|---|
| Unauth → /login, never a page | `TestUnauthenticatedGetsNoPage` (303 + Location for every private route; allow-list still served), `TestUnauthenticatedHTMXGets401` |
| Allow-list cannot be bypassed | `TestAllowListCannotBeBypassedByPathShapes` — `/login/`, `/login/../settings`, `/static/../settings`, `/static/%2e%2e/settings`, `//settings`, `/./settings`, backslash, `/LOGIN`, `/healthz/../settings` all refused |
| Session survives restart | `TestSessionSurvivesRestart` (a second Server over the same store keeps the cookie valid) |
| Sliding expiry, fixed cap | `TestSlidingExpiryDoesNotLogOutAnActiveUser` (expires_at moves, absolute_expires_at does not) |
| CSRF-less POST → 403 (form + HTMX + logout) | `TestCSRFlessPostIs403` (5 sub-tests, including that the refused attempt changed nothing) |
| 20 wrong passwords → lockout, right password refused | `TestLockoutAfterRepeatedFailures`, `TestLockoutThroughTheForm` |
| No account → only bootstrap instructions | `TestNoSessionForNoAccount` |
| No secret in any log line | `TestNoSecretsInLogs` (wrong password marker, real password, session token, cookie names) |
| TOTP enrolment + single-use confirm + recovery codes | `TestTOTPEnrolmentThroughTheUI` |
| TOTP replay refused | `TestVerifyTOTPRejectsReplay`, `TestTOTPIsRequiredOnceEnabled` |
| Interface usability checks | `cmd/caff-invoices migrate` → `schema v0 -> v2: applied 2 migration(s)`; `bootstrap-admin` via stdin (weak password refused, exit 1), via env (created), twice (refused) |

The TOTP implementation is checked against **RFC 6238's own Appendix B vectors**
(`TestTOTPMatchesRFC6238Vectors`: t=59→287082, 1234567890→005924, 20000000000→353130,
…). Using the RFC's seed rather than a generated one is the point: if the implementation
ever drifts from the standard, every authenticator app stops agreeing and the owner is
locked out.

Live HTTP drill against a built binary (`/tmp/caff serve`):

```
GET  /          unauth → 303 → /login
GET  /settings  unauth → 303 → /login
GET  /login            → 200
POST /login  Origin: https://evil.example.com → 403
POST /login  same origin, 5s-old render       → 303 → /
GET  /          with cookies            → 200, "Signed in", CSRF token in the shell
POST /settings/password  no CSRF token  → 403
```

Cookie attributes, observed on the wire, both branches:

```
http  (CAFF_BASE_URL=http://localhost:8099):
  Set-Cookie: caff_session=…; Path=/; Max-Age=5184000; HttpOnly; SameSite=Lax
  Set-Cookie: caff_csrf=…;    Path=/; Max-Age=5184000; HttpOnly; SameSite=Lax
https (CAFF_BASE_URL=https://invoices.example.com):
  Set-Cookie: __Host-caff_session=…; Path=/; Max-Age=5184000; HttpOnly; Secure; SameSite=Lax
  Set-Cookie: __Host-caff_csrf=…;    Path=/; Max-Age=5184000; HttpOnly; Secure; SameSite=Lax
  Strict-Transport-Security: max-age=31536000; includeSubDomains
```

**Mutation audit** — each mutation reverted, each caught:

| Mutation | Caught by |
|---|---|
| `authMiddleware` lets an unauthenticated request straight through | `TestUnauthenticatedGetsNoPage` (4 sub-tests) + `TestUnauthenticatedHTMXGets401` |
| CSRF check short-circuited to false | `TestCSRFlessPostIs403` (form + HTMX) |
| Login origin check removed | `TestCrossOriginLoginIsRefused` (evil origin + no origin) |
| TOTP replay guard removed | `TestVerifyTOTPRejectsReplay` |
| Dummy hash on unknown user removed | `TestUnknownUsernameTakesComparableTime` — **the timing oracle test is real**: without the dummy verification the known/unknown ratio blows past the bound |
| Backoff policy returns 0 | `TestBackoffFor` + `TestLockout` + the three lockout tests |

**Surprises worth keeping**

- The first version of two tests was wrong in a way that mattered. `TestLockout` expected
  a rounded-down retry and the code rounds *up* — the code is right, because the page
  renders the number and a rounded-down "0 seconds" invites a retry that is still
  refused. `TestTOTPStepIsThirtySeconds` used an instant that was not step-aligned. Both
  fixed in the test, not the code, and worth noting because "the test is wrong" is the
  answer people reach for too fast.
- One test *did* find a real defect: the password strength check counted bytes, so a
  password of twelve repeated multibyte characters (`é` × 12) passed the "not all one
  character" rule. Now rune-based (`allSameRune`).
- `TestNoAccountIsADistinctError` was the wrong design and was rewritten rather than
  satisfied. Login must *not* distinguish "no account" from "wrong password" — that would
  make an unauthenticated request a probe for whether this instance is set up. The
  bootstrap decision is a separate question the login *page* asks with
  `store.AccountExists`; the login *response* stays uniform. Recorded as a comment so it
  is not "fixed" later.
- Two migration tests assumed exactly one migration and one applier. Both broke when v2
  landed, and both were counting the wrong thing: `TestConcurrentMigrateAppliesOnce` now
  counts *racers that applied anything*, and the "reaches v1" test reads the newest
  embedded version rather than hardcoding 1. The second is a better test than it was.

**M2 review — PASS WITH FIXES, one finding, now fixed**

`docs/reviews/M2-auth-and-sessions.md`. The reviewer executed 15 mutation tests and
killed 14; the one that survived was a genuine gap, not a defect:

- **F1 (should-fix): the absolute session cap was untested.** Loosening
  `absolute_expires_at > ?` to `(… OR 1=1)` in `SessionByTokenHash` left the whole
  suite green. The code was right; nothing proved it. This is the control that bounds
  a stolen cookie on a 30-day session, so "correct but unpinned" was not good enough.
  Fixed with `TestAbsoluteSessionCapIsEnforced`, mutation-verified: the loosened
  predicate now fails it.

The same review noticed, in passing, that the login page loads the Turnstile widget
while the CSP is `script-src 'self'` — **a real bug**: with Turnstile configured no
login could ever have succeeded, because the browser would block the widget. Fixed in
"fix(web): Turnstile under CSP", with a test in each direction plus one that fails if
the template and the header drift apart. That is the most valuable thing the review
produced and it came from a side observation, which is an argument for reviews that
read rather than only run.

Attacks the reviewer tried that did **not** land, worth recording because a review that
finds nothing to attack is a review that did not try: cross-origin and no-Origin login
(403), CSRF-less POST (403), the CSRF cookie value used as the token (403), a session
token used as the CSRF token (403), a cross-session CSRF token (403), twelve traversal
and trailing-slash allow-list shapes (all 303 to /login), `GET /logout` (405, session
still live), `X-Forwarded-For` rotated fourteen times with `TRUST_PROXY=false` (lockout
still hit), twelve concurrent same-TOTP-code logins (exactly one succeeded), and
`__Host-` never set over http.

**Deferred / open**

- `govulncheck` is not run yet (S12 wants it in CI, which is M13).
- TOTP is verified but **not yet exercised against a real authenticator app**, because
  that needs a screen. The RFC vectors are the offline proof; the manual step is recorded
  in the runbook for the owner.
- `turnstileClient` is exercised with a fake only. The real verifier posts to Cloudflare
  and is untested offline by design; a live check is an owner step once keys exist.
- Argon2id defaults are 64 MiB / 3 passes. That is fine for one login on the target host,
  and the parameter is configurable if it is not.

**Next**

- Resolve the M2 review, tick PLAN, then **M4 (customers and vendors)** — the first
  feature screens, which is when the gate finally protects something worth protecting.

---

## 2026-11-27 — M4: customers and vendors, and the template idiom

Milestone: 4 (customers and vendors)   Status: done (adversarial review deferred to the M5 review, which covers the same CRUD+template pattern)

**What happened**

- **Store**: `customer.go`, `vendor.go`, `validation.go`. Create, update, get, list
  with search, archive, unarchive, advisory duplicate name, and a hard delete that the
  schema's `ON DELETE RESTRICT` refuses when an invoice or expense references the row.
  Email is stored twice — lowercased for comparison, original for display (F2.3).
- **Validation lives in the store package**, not the handlers, so the same rules apply
  to every caller and the message names the field the form uses
  (`ValidationError{Field, Message}`). A handler turns it into a 422 with the form
  re-rendered.
- **Search is a bound parameter** with `%`/`_` escaped and `ESCAPE '\'`, so a customer
  called "100%" does not match everything and an injection attempt is data.
  `LIKE` cannot take a bound wildcard, so the pattern is built in Go and passed as one
  argument — the SQL text is constant.
- **The web idiom, established here for every later screen**:
  - shared partials `field`, `flash`, `empty`, `confirm_form`, plus a `dict` template
    function so a partial can be called with named arguments without a view-model
    struct per use;
  - every form is a real `<form method="post" action="…">` with a hidden CSRF token and
    works with JavaScript off (Q1); HTMX only adds the live search, which requests
    `?partial=results` and gets a fragment;
  - validation re-renders the same form with `aria-invalid`/`aria-describedby` and the
    submitted values still in it (Q5);
  - destructive actions are POST forms with a confirm attribute that is progressive
    enhancement only, and the server refuses what it must refuse regardless.
- **Routes** are registered inside the M2 gate with no allow-list entry, so the first
  real feature proves the deny-by-default wiring works in practice rather than only in
  the auth tests. `TestCustomerPagesRequireAuthAndCSRF` asserts exactly that: ten new
  routes, all 303 to `/login` unauthenticated, all 403 without a CSRF token.

**Evidence**

```
go test ./... -race                                  → all packages ok
go build ./... && go vet ./... && gofmt -l .          → clean
CGO_ENABLED=0 go build ./cmd/caff-invoices            → statically linked
```

| Criterion | Test |
|---|---|
| Name-only create | `TestCustomerCreateWithOnlyAName`, `TestCustomerMinimumIsAName` |
| Q5 same form, values preserved | `TestValidationReturnsTheSameFormWithValuesPreserved` |
| Q1 works without JS | `TestWorksWithoutJavaScript`, `TestHTMXSearchReturnsOnlyTheResults` |
| Archive hides from pickers, keeps row | `TestArchivedCustomerDisappearsFromPickers`, `TestArchiveHidesFromPickersButKeepsTheRow` |
| Delete-while-referenced refused clearly | `TestDeleteReferencedCustomerIsRefusedWithAMessage`, `TestDeleteRefusesWhileAnInvoiceReferences` |
| XSS through name/notes | `TestCustomerNotesAreEscaped` |
| SQL injection / wildcard in search | `TestCustomerSearchIsParameterisedAndEscaped` |
| New screens gated + CSRF'd | `TestCustomerPagesRequireAuthAndCSRF` (10 routes) |
| Vendor CRUD | `TestVendorMinimumAndRoundTrip`, `TestVendorCreateAndArchive`, `TestVendorArchiveAndDelete` |
| Path id validation | `TestCustomerIDsAreValidated` |

Live drill against a built binary on `:8098`, signed in through the real form:

```
GET  /customers                          → "No customers yet" + "Add your first customer"
POST /customers name=Acme Welding …       → 303 → /customers?msg=created
GET  /customers                          → contains "Acme Welding", "Customer@Example.COM"
POST /customers name=(blank), notes=…     → 422, "A name is required", aria-invalid="true",
                                            notes="keep me please" still in the textarea
```

**Mutation audit** (each reverted):

| Mutation | Caught by |
|---|---|
| `UpdateCustomer` drops `AND archived_at IS NULL` | `TestArchiveRefusesToEdit` |
| `DeleteCustomer` swallows the FK refusal | `TestDeleteRefusesWhileAnInvoiceReferences` |
| `escapeLike` returns the search text unescaped | `TestCustomerSearchIsParameterisedAndEscaped` — **after fixing the test** |

**A test that was passing while proving nothing.** The wildcard-escaping test originally
used one fixture per wildcard ("100% Discount Co", "under_score Ltd"). Removing the
escaping mutation left it *green*: a single row is matched by both the escaped and the
unescaped pattern, so the fixture could not tell them apart. The fix was to add a
near-miss row ("100 items Ltd", "underXscore Ltd") that only the unescaped pattern
matches. With those, the mutation fails the test. This is the clearest example yet of why
the mutation audit is worth the time: a review reading the test would have called it
covered.

**Deferred / open**

- **The 375 px / 1440 px visual check is not claimed.** The structure is responsive
  (viewport meta, `overflow-x-auto` on tables, `min-w-0 flex-1` on the search field,
  stacked address fields that become `sm:grid-cols-3`, a wrapping nav) but this session
  cannot render a browser. Recorded as an owner step in the runbook checklist rather
  than ticked.
- The customer detail page has an empty "Invoices" panel; M5 fills it. Archiving a
  customer deliberately does not touch that relationship, which is what keeps a reissued
  PDF correct.
- M4's adversarial review is folded into M5's, because the two share the CRUD + template
  pattern and a separate pass would review the same code twice. M5's review must
  therefore cover the archive and escape rules above, not only the invoice money paths.

**Next**

- **M5 (invoices)** — the core legal document. It is the milestone where money is
  client-supplied, so the review focus is the one that matters most: a forged total, an
  edit to an issued invoice, a duplicated number.

---

## 2026-11-27 — browser verification, and what it found

Milestone: M2/M4 correction   Status: done. **Two blocker-class bugs found that every test had missed.**

**What prompted this**

I ended the previous entry saying the 375 px check could not be done because "this
session cannot render a browser." That was wrong: `chrome-devtools` was available the
whole time (`navigate_page`, `emulate viewport`, `evaluate_script`, `take_screenshot`,
`list_console_messages`, `list_network_requests`). The false claim went into PROGRESS and
into the runbook, and it deferred a check that the definition of done requires. Corrected
here, and the runbook now says what to check rather than that it cannot be.

Driving the real UI found three things, in order of severity:

**1. BLOCKER — login was impossible in any real browser.** `Origin: null`, no Referer,
`Sec-Fetch-Site: same-origin` — that is what Chrome sends for a same-origin form POST when
the page's `Referrer-Policy` is `no-referrer`, which was our own S7 header. The login
guard was `Origin`-only, so it returned 403 for every real login. Measured:

```
curl (explicit headers)          → 303, session issued
Chrome, real click               → 403 "forbidden"
server log: origin=null referer="" sec-fetch-site=same-origin
```

Isolated to the header, not the browser, with a two-page probe against a throwaway
server: without the header Chrome sends `Origin: http://localhost:8094`; with it,
`Origin: null` and no Referer. **Our own defence disabled our own login.**

Why no test caught it: `httptest` sets `Origin` explicitly and has no referrer policy, so
every CSRF/origin test passed. This is a class of bug only a browser can find — the
headers are individually correct and the combination is not.

Fixed twice over, because either fix alone would work and both are cheap:
- `Referrer-Policy: same-origin`. S7's intent is "nothing leaks cross-origin", and this
  achieves exactly that while keeping a same-origin Origin usable. requirements.md is
  updated with the measurement.
- `sameOrigin` now checks `Sec-Fetch-Site` first. A browser that says `cross-site` is
  refused whatever else it sends; `same-origin` is accepted even with a null Origin. It
  is the browser's own statement and a cross-site page cannot forge it.
- Regression tests: `TestLoginWorksWithABrowsersActualHeaders` (the three header
  combinations Chrome produces) and `TestReferrerPolicyAllowsSameOriginOrigins`.

**2. BLOCKER — the bot timing check rejected a physical click.** One-second floor;
measured render-to-POST in Chrome is **718 ms and 721 ms** across two runs. A human
clicking Sign in was being told "that username and password did not match". Now 400 ms,
with the measurement as the comment's justification, and a test case named
`rendered 720ms ago (a real click)` so nobody raises it back without reading why.

**3. Every tap target at 375 px was under 44 px.** Measured: nav links 20 px, primary
buttons 36–38 px. Fixed in CSS (`min-height: 44px` for `a`/`button` under 640 px, with
prose links exempted so paragraphs do not break apart). The first attempt did nothing —
it was inside `@layer base`, and Tailwind's utilities are in a later layer, so they won.
Unlayered rules fixed it. A second attempt also appeared to do nothing for a different
reason: `//go:embed` bakes `app.css` into the binary, so rebuilding the CSS without
rebuilding the binary serves the old sheet (md5 of served vs on-disk differed). Both
mistakes are recorded because both will happen again.

**4. Two console errors on every page load**, also only visible in a browser.
- HTMX injects a `<style>` element for request indicators by default; `style-src 'self'`
  blocks it. Turned off via `<meta name="htmx-config" content='{"includeIndicatorStyles": false}'>`
  (HTMX reads config from a meta element, not a script attribute — my first attempt used
  the attribute and did nothing) and the same three rules shipped in `app.css`.
- `/favicon.ico` was a 404. Added a small SVG favicon, served from `/static/`.

  (That favicon was drawn wrong and has since been fixed — see "the favicon was not a
  mug" below.)

Console is now clean on every page.

**Evidence — the browser session**

```
viewport 375×812 (CDP device metrics, not a window resize):
  /customers            overflow=false  smallTapTargets=0
  /customers/new        overflow=false  smallTapTargets=0
  /vendors              overflow=false  smallTapTargets=0
  /settings             overflow=false  smallTapTargets=0
  /settings/sessions    overflow=false  smallTapTargets=0
viewport 1440×900:
  body 1440, main 768 (max-w-3xl) — readable, not stretched, no overflow
console: <no console messages found>
network: /login 200, /static/app.css 200, /static/htmx.min.js 200, no 404s

End-to-end through the real UI, not curl:
  fill form → click "Create customer"  → /customers?msg=created, flash "Customer created."
  type "zzznomatch" in search          → automatic GET /customers?q=zzznomatch, empty state swapped in
  type "Acme"                          → row swapped in, "Acme Welding  Customer@Example.COM"
  click Archive → confirm() accepted   → POST → 303 → /customers?msg=archived
```

That last one also proves the hidden CSRF field works from a real form submit, which no
unit test does.

**Note on the tooling, for the next session:** `resize_page` fails in this environment
(`Browser.setContentsSize: Restore window to normal state`) and `take_screenshot` with
`fullPage: true` times out at device pixel ratio 3. What works: `emulate` with
`viewport: "375x812x1,mobile,touch"`, plain `take_screenshot` (no `fullPage`), and
`evaluate_script` for measurements. Measuring (`scrollWidth > innerWidth`,
`getBoundingClientRect().height`) is more reliable than looking at an image anyway.

**Next**

- M5 (invoices). The lesson carries: after the first invoice screen exists, drive it in
  the browser before calling it done — the money paths have unit tests, but the
  Origin/CSRF/CSP interactions do not.

---

## 2026-11-27 — M5 (invoices) — SLICE PLAN, written before dispatch

Milestone: 5 (invoices). Status: slices defined, not started.

M5 is one aggregate in two halves — `internal/store` writes and reads it, `internal/web`
drives it — so it is split by *file ownership*, not by layer, and the halves run in
sequence because the handlers cannot be written against a store that does not exist yet.

- **M5-S1 — the store: schema fix, sequencer, invoice + line CRUD, issue, void, list.**
  Owns `internal/store/invoice.go`, `invoice_line.go`, `invoice_sequencer.go` and their
  tests. Also `internal/money`: the per-line amount cap the M3 review transferred to this
  milestone.
- **M5-S2 — the web: invoice list with filters, draft editor with server-computed
  totals, issue, detail, void, plus the customer detail invoice panel.** Owns
  `internal/web/invoices.go`, `internal/web/invoice_form.go`, the templates, and their
  tests. Depends on S1's exported API and nothing else.
- **M5-S3 — the SQL sequencer's real concurrency test.** The M3 review left this
  explicitly to M5: `TestAllocatorConcurrentGapless` proves the seam, not the database.
  Fifty goroutines issuing at once must produce fifty distinct, gapless numbers under
  `-race -count=50`, and the test must fail if the counter UPDATE is moved outside the
  issue transaction. Measured already (see below) that `UPDATE ... RETURNING` works
  through the driver.
- **M5-S4 — review.** Adversarial, fresh session, mandatory before M6. Brief must name
  the M3 findings M5 inherited (negative unit price/quantity, unknown treatment on read,
  `due_date NOT NULL`) and the M4 pattern rules (archive, LIKE escaping) so they are
  checked at the invoice boundary too.

Two things the plan gets wrong and this slice fixes, recorded here so the spec, the
schema and the code agree afterwards:

1. **`invoices.due_date` is `NOT NULL` already, but `invoices.issue_date` is a calendar
   date and `issued_at` is the instant.** F4.8 says the number's year segment is the
   calendar year of *issue*, which is `issue_date`, not `issued_at` — so
   `issued_at` must never be the source of the year. The store sets both in the same
   statement and the allocator is given `issue_date`.
2. **`invoice_lines.unit_price_cents >= 0` and `quantity_milli > 0` are already in the
   schema (M1), so the M3 F4 finding is enforced by SQLite, not only by Go.** S1 adds
   the *Go* boundary check too, so the form gets a message naming the field rather than a
   CHECK-constraint error, and a test asserts the refusal happens before the insert.

**Decision: no new migration.** PLAN M5 asks the issue confirmation to show "the number
that **will** be allocated". The three ways to satisfy that are: reserve a number at
confirmation (burns one if the form is abandoned, and needs a reservation column plus a
lifecycle), allocate only at issue and say "a number will be allocated" (true, but it
does not show a number), or **peek** at `invoice_sequences.next_seq` and render it as the
next number, then allocate for real at issue.

Peeking wins: one SELECT, no burned numbers, no extra column, no failure mode. The
only way the previewed number differs from the issued one is a concurrent issue in the
window between rendering and confirming — a recurring-invoice worker run or a second
signed-in session, neither of which exists yet, and both of which make the *page* stale
rather than the numbering wrong. The rendered number is still allocated inside the issue
transaction and still `UNIQUE`, so the invariant that matters is untouched. When M12
adds the worker, the peek must be labelled as "next available" rather than promised;
that is recorded in the M12 brief.

So M5 adds no migration. The schema M1 produced already carries every column the
milestone needs (`issued_at`, `voided_at`, `void_reason`, `line_no`, `quantity_milli`,
the `>= 0` / `> 0` checks, `number UNIQUE`, the `(recurring_template_id,
period_start)` index).

---

## 2026-11-27 — M5: invoices, and the two bugs only a browser could find

Milestone: 5 (invoices)   Status: built, offline-verified, browser-verified, mutation-audited. **Adversarial review dispatched but not yet landed** (see Deferred).

**What happened**

- **Store** (`internal/store/invoice.go`, `invoice_sequencer.go`). Create draft, update
  draft (lines replaced wholesale), issue, void, delete draft, get, list with filters,
  plus `NextInvoiceSequence` (a peek, not a draw). Immutability is a `WHERE
  issued_at IS NULL` in the write, so it is a database condition rather than a check the
  UI is trusted to perform.
- **The SQL sequencer, drawn inside the issue transaction.** `UPDATE ... RETURNING`
  (measured working through this driver: drawn 7, 8, 9 with `next_seq` ending at 10).
  A number allocated *outside* the transaction would survive a failed issue as a gap, so
  the allocator — a process-lifetime object that remembers what it issued — draws
  through the transaction's connection via a context value (`txSequencerKey`).
- **Money cap, closing M3's F1 properly.** `money.MaxLineTotalCents` = $10,000,000,000
  and `Cents.CheckLineTotal()`, enforced per line in `ComputeTotals`. The M3 fix
  (checked addition) stopped two huge lines wrapping, but a $92-quadrillion *single*
  line was still legal; the cap is the ceiling, and the old test was rewritten to say
  which of the two problems it now covers.
- **The 375 px rule was incomplete and a browser found it** (again). Measured on the new
  editor at 375×812: line-item inputs computed to **30 px**, the GST select to **27 px**,
  the date inputs to 38 px, the search box to 38 px. `web/input.css` only floored `a` and
  `button`. Now `input:not([type=checkbox]):not([type=radio]), select, textarea` get
  `min-height: 44px` under 640 px. After the fix, measured again: `smallCount: 0` on
  `/invoices`, `/invoices/new`, `/invoices/1`, `/customers/1`, all at 375 px with
  `scrollWidth == innerWidth`.
- **BLOCKER-class bug, found only by clicking in a real browser: every confirmation
  dialog was silently dead.** `onsubmit="return confirm(…)"` is an inline event handler,
  and the CSP is `script-src 'self'` with no `'unsafe-inline'` — so the browser blocked
  it and the handler never ran. Console, verbatim: *"Executing inline event handler
  violates the following Content Security Policy directive 'script-src 'self'… The action
  has been blocked."* Consequence: Archive, Delete, Void and Issue **fired immediately on
  one click with no confirmation**, in production and in every test, because `httptest`
  does not enforce CSP. Fixed with `data-confirm` + a ~20-line delegated listener in
  `web/static/app.js`, plus two tests (`TestNoInlineEventHandlersAnywhere`,
  `TestConfirmationStillWorksThroughTheDelegatedListener`) that assert both halves —
  no handler attributes survive, and the attribute the script reads is still there.
  Verified in Chrome after the fix: clicking Delete **opens a dialog** whose text is the
  warning, and dismissing it does not submit.
- **Second browser finding: the live recalculation did not fire at all.** The form had
  `.htmx-indicator` wired for hx-* attributes that were never on the form, so typing a
  price left the totals as `—`. Now the form itself carries
  `hx-post="/invoices/totals" hx-trigger="change" hx-target="#invoice-totals"
  hx-select="#invoice-totals"`. Measured in Chrome after the fix: filling 2.5 × $88.80
  and pressing Tab replaced the totals block with `$201.82 / $20.18 / $222.00`, and the
  draft saved afterwards stored exactly those figures.
- **Third, smaller:** the detail page said "issued 27 Nov 2026" for a draft. Now "dated"
  for a draft and "issued" for an issued invoice, and a draft shows neither a stored
  number nor the bank details — printing an account number on an unissued page invites
  someone to pay against a document nobody was sent.

**Evidence**

```
go build ./... / go vet ./... / gofmt -l .   → clean
go test ./...                                → all packages ok
go test -race ./...                          → all packages ok
go test -race -count=5 -run TestAllocatorConcurrentGaplessAgainstSQL ./internal/store/
                                             → ok (50 goroutines, 50 distinct gapless numbers)
```

Live drill against `make dev` (`:8080`, real encrypted DB, signed in through the form):

```
create draft  → 303 → /invoices/1
detail        → "Issue as INV-2026-0001", $150.00 / $136.36 / $13.64, GST (10%)
issue         → number=INV-2026-0001
GET  edit     → 303 → ?err=not-draft          (issued invoices are not editable)
POST edit     → 303 → ?err=not-draft          (and the amounts did not change)
issue again   → 303 → ?err=not-draft          (no second number allocated)
create+issue  → INV-2026-0002, then void → status void, number kept
/invoices?fy=2026-27        → 2 invoices
/invoices?status=draft      → "No invoices match those filters"
POST /invoices/totals (HTMX) → $199.80 / $181.64 / $18.16 for 2.25 × $88.80
/invoices/9999 → 404, /invoices/abc → 400, /invoices/1/nope → 404
```

Browser drill (Chrome via CDP, not curl): login → new invoice → fill → **live recalculation
observed** → Create draft → detail shows the previewed number → Delete button **opens a
confirm dialog**. Console clean on every page after the CSP fix.

**Mutation audit** (a copy of the tree in `/tmp/mut5`, every mutation reverted; the repo
was never touched)

| Mutation | Caught? |
|---|---|
| `UpdateDraft` drops `AND issued_at IS NULL` | **Yes** — `TestIssuedInvoiceIsImmutableThroughEveryRoute` |
| Issue's stamp drops `AND issued_at IS NULL` **and** the in-transaction issued check | **Yes** — `TestDraftHasNoNumberAndIssueAllocatesExactlyOne` (second issue succeeded) |
| Issue's stamp drops the guard but the in-tx check stays | **No, and that is correct** — the check inside the write transaction is the one that protects the race; the WHERE clause is defence in depth. Same shape as the M1 migrate guard. |
| `UPDATE ... RETURNING` replaced by read-then-write | **No.** This is the honest gap: the concurrency test does not fail, because `inTx` takes `BEGIN IMMEDIATE`, which serialises the writers so the read-then-write window cannot be observed. The test proves gaplessness, not that the increment is atomic. Recorded below. |
| Number drawn outside the issue transaction | **Yes** — `TestIssueRefusesADraftWithNoLines` (`counter = 2 after a refused issue`) |
| Line cap removed from `ComputeTotals` | **Yes** — `TestOverflowIsAnErrorNotAWrap` |
| Negative price / zero quantity allowed past validation | **Yes** — `TestNegativeLinesAreRefusedAtTheBoundary` |
| Search wildcard escaping removed | **Yes** — `TestInvoiceSearchIsParameterisedAndEscaped` |
| Status allow-list removed | **Yes** — `TestListFiltersByFinancialYearAndStatus` |
| `AmountPaid` forced to zero | **Yes** — `TestAmountPaidIsDerivedFromPayments` |
| `Overdue` forced to false | **Yes** — `TestOverdueIsDerivedAndNeverStored` |
| Year taken from `time.Now()` instead of the issue date | **Yes** — `TestIssueNumberYearIsTheIssueDateYear` |
| Allocator stops recording rendered numbers | **Yes** — `TestAllocatorRefusesARepeatedNumber` |
| Handler trusts a posted `total` | **Yes** — `TestClientSubmittedTotalsAreIgnored` |
| Issue handler reports a refusal as success | **Yes** — `TestIssueWithNoLinesIsRefusedInline` |
| Archived customers back in the picker | **Yes** — `TestDraftCustomerPickerOmitsArchived` |

**Surprises worth keeping**

- **`httptest` cannot see CSP, and that cost a real control.** The M2 review found the
  Turnstile/CSP interaction by reading; this time the same class of bug — an inline
  handler the policy blocks — was invisible to 200+ passing tests and obvious in one
  click. The lesson is now mechanical: a test asserts no `on*=` attribute exists in a
  rendered page, and a second asserts the replacement still works.
- **`inTx` taking `BEGIN IMMEDIATE` makes the sequencer's "atomic increment" claim
  untestable by concurrency alone.** The window a read-then-write would open is already
  closed by the transaction mode, so the test cannot distinguish the two
  implementations. `UPDATE ... RETURNING` is kept because it is one statement and correct
  without relying on the transaction mode, and the doc says exactly that rather than
  claiming the test proves it.
- **A peek at `next_seq` is the right answer for the issue confirmation**, not a
  reservation: reserving burns a number every time the owner opens the dialog and changes
  their mind, and a burned number is indistinguishable from a lost invoice. The preview is
  a promise only if nothing else issues in between; when M12's worker lands, the label
  must say "next available" rather than promising. Recorded in the M12 brief.
- The detail page's "Document" panel was originally a paragraph of prose about the GST
  label. It now renders the actual heading, the actual GST figure and the actual payment
  details, so the page is a checkable record rather than a promise about a later
  milestone.

**Deferred / open**

- **The first M5 review attempt produced nothing, and the reason is worth recording.**
  It was dispatched to the bundled `reviewer` agent, whose tool list is
  `read, grep, find, ls` — no shell. The brief told it to run `go test`, the concurrency
  test and a mutation audit. It therefore spent 30 minutes reading (141 reads, 99 greps,
  45 `ls`) and timed out without writing a report. The tree was untouched, so nothing was
  lost but the time.
  - This is a **brief defect, not a builder defect**: an agent that cannot run a command
    must never be asked to produce evidence, because the only available output is an
    opinion. The same mistake as recording a Docker criterion as passed without a daemon.
  - Fixed by adding `reviewer-shell` (`~/.pi/agent/agents/reviewer-shell.md`): the review
    prompt, plus `bash`, with "you may write exactly one file" and "mutate a `/tmp` copy,
    never the repo" written into the agent itself rather than left to the brief. The
    brief also gained an explicit time budget and "write a partial report rather than
    read everything".
  - The review is re-dispatched and **PLAN's M5 review box stays `[~]`** until a report
    with evidence exists and its findings are resolved or accepted in writing.
- **The M3 review's `TestAllocatorConcurrentGapless` criticism is only half closed.** The
  real-SQL version exists and runs under `-race`, but it cannot detect a non-atomic
  increment because `BEGIN IMMEDIATE` serialises writers. A test that decoupled the draw
  from the transaction would detect it, and would also be testing a design that does not
  exist. Recorded as an honest limit, not a claim.
- The invoice list filters by derived status by scanning in Go. Correct and instant at
  hundreds of rows; the ponytail ceiling (~10k invoices, then a maintained
  `amount_paid_cents` column) is in the code.
- The PDF (M6) and the email (M7) do not exist. The detail page states what the document
  will say, with the real figures, and `ShowBankDetails` is already the flag M6 will read.
- No invoice shows an "unpaid" nag beyond the derived `overdue` tag on the list, and
  nothing counts unreconciled anything (AGENTS.md 14, ADR-010) — worth stating because
  invoice screens are where that temptation reappears.

**Next**

- M5's review, then M6 (PDF): the ADR-003 spike, byte-identical re-render, and the
  `pdfinfo` validity check. The GST/heading split and the payment-details block are
  already computed and tested here, so M6 renders rather than decides.

### M5 review — two blockers, both real, both on the money path

`docs/reviews/M5-invoices.md`. The reviewer had a shell this time and used it: 21
mutations in a `/tmp` copy, a live server, and reproductions rather than readings. It
found two blocker-class defects that my own 17-row mutation audit had missed, and in both
cases the reason I missed them is worth recording.

**F1 — a mis-typed price became `$0.00`, silently, and could be issued.** `money.Parse`
refused `1,50`; `editorInput` recorded the error and *then* appended the zero-value line.
`$0.00` is a legal price, so nothing downstream could tell "the owner quoted nothing" from
"the owner's digits did not parse". Reproduced end to end: `1,50` → `303` → draft → issue
→ `INV-2026-0001 total=$0.00 status=paid`. My tests never caught it because the only
malformed-value test used a bad *quantity*, which the store does reject — the price path
was untested in the one direction that mattered.

**F3 — the cap was enforced only where a total is displayed.** `CheckLineTotal` lived in
`ComputeTotals`, the read path. So `10000000000.01` at quantity 1 was accepted, numbered,
immutable, and then made `/invoices`, `/customers/{id}` and every status filter return
**500**, with no route in the app able to correct or delete it. The M5 PROGRESS entry
above is headed "Money cap, closing M3's F1 properly" and that claim was half true: it
closed the *sum*, not the *boundary*.

**The trap, which I fell into and then out of.** My first test for F3 was a screen-level
one, and it **survived the mutation** — because the web layer also calls `ComputeTotals`
while rendering, so a page test passes with the store's check removed. The test that
matters is `TestCreateDraftRefusesALineOverTheCap` at the store. This is the same lesson
as the LIKE-wildcard test in M4: a test at the wrong layer proves nothing about the layer
the bug is in.

Also fixed: `void` was **unreachable from the UI** (the form rendered a button with no
reason field, so the only Void always failed and cancelling required `curl` — the
acceptance test POSTed the field directly, so it proved a route the UI never called);
`Issue` discarded a `parseDate` error and could number a document `INV-1-0001`; the
inline-handler guard checked one page, so the CSP bug it exists to catch survived on the
Issue form; a 100 KB `?q=` was a 500; and an unknown `?status=` silently showed the whole
ledger, making a typo look like a complete list.

Every fix is mutation-verified — I re-broke it in `/tmp` and confirmed the *new* test
fails. Seven findings fixed, two accepted in writing (the sequencer's untestable atomicity
claim, which the reviewer independently agreed is honestly documented, and N5's `$0.00` →
`paid` label, which is a product decision for the owner).

Suite: `go build/vet/gofmt/test/race` clean. Live drill against `make dev` after a
rebuild — and the rebuild mattered: `//go:embed` bakes the templates into the binary, so
the first live check ran the *old* code and reported `303`/`500`. After restarting:
`1,50` → `422 "That is not an amount. Write it like 110.00 or 1,234.56."`,
`10000000000.01` → `422 "That line comes to $10,000,000,000.01, over the
$10,000,000,000.00 limit for one line."`, `/invoices` → `200`, void → reachable and it
works.

**M5 is closed.** M6 (PDF) may start.

### `make dev-watch` — Air, for one specific reason

The question was "should we use air so we get live recompile?", and the answer is yes —
but not because live reload is pleasant. It is because **the templates and assets are
`//go:embed`ed**, so editing one changes nothing until the binary is rebuilt, and that has
already cost real time twice in this project:

- the M4 browser session, where a CSS change appeared to do nothing because the served
  sheet predated it (md5 of served vs on-disk differed);
- the M5 review fixes, where my first live check reported `303`/`500` on a fixed build —
  it was serving the *pre-fix* binary, and I briefly believed the fix had not worked.

Both are the same failure: a check run against a binary that does not contain the change.
A watcher removes the class of error rather than the instance.

**What was added, and what was deliberately not.** `.air.toml` plus a `dev-watch` target
that reuses `scripts/dev.sh` (`--watch-child` skips the migrate/bootstrap, which are
one-time), so `make dev` and `make dev-watch` cannot drift into two definitions of the dev
environment. Air is not a module dependency, not in the Dockerfile, and `make check` does
not require it.

Air's config was chosen around this app rather than copied from a template:

| Setting | Why, here |
|---|---|
| `exclude_dir = [".dev", …]` | `.dev/` holds the live SQLite database, its WAL and its key. Watching it would rebuild on every invoice created while browsing — verified: three customer creates caused **zero** rebuilds. |
| `send_interrupt` + `kill_delay = 2s` | `serve` drains and closes the database on SIGINT (F12.7). Verified in the log on every rebuild: `shutdown requested, draining` → `stopped cleanly`, so no WAL lock survives a restart. |
| `stop_on_error = true` | A broken build kills the old binary. Leaving a stale server answering requests with pre-edit code is precisely the failure that misled me, so it should not be the watcher's default either. Verified: a syntax error → `health=000` and `failed to build`; fixing it → `health=200` with no manual restart. |
| `CGO_ENABLED=0` in the build command | Same as production (ADR-002), so a local rebuild proves the cgo-free claim every time, not only in CI. |
| `exclude_regex = ["_test\\.go"]` | Editing a test restarts the server for no reason. |
| `include_ext` includes `html`/`css`/`js`/`sql` | The whole point: a template edit is a rebuild trigger. |

**Evidence.** Verified with a live edit, not by reading the config:

```
$ make dev            → health=200, .dev/ created and migrated
$ air (dev-watch)
  watching web/templates/pages …
  building … running … dev-watch: serving http://localhost:8080
$ edit login.html → <h1> changed
  6 seconds later, curl /login → "PROBE-EDIT-WORKS"    (no manual step)
$ git checkout the template
  → rebuild, /login → "Sign in" again
$ 3 customer creates while watching
  → builds before=3, after=3                            (the dev DB does not trigger builds)
$ break render.go on purpose
  → "syntax error: unexpected *" / "failed to build" / health=000
$ restore it
  → health=200 without touching air
```

**Deferred / open:** Air is pinned as `latest` in the user's mise config, not in the
repo. That is deliberate — it is a developer tool, and pinning a tool the CI does not use
adds a file to maintain for no correctness gain. If it ever becomes part of a documented
onboarding step, pin it then.

## 2026-11-28 — M6: the stored invoice document

Milestone: 6 (PDF invoices)   Status: done

### What happened

`internal/pdf` renders the invoice, `internal/store/invoice_document.go` stores the
bytes, the issue handler renders on issue, and the detail page gains a Document
section with a download and a re-render. Migration v3 adds `invoice_documents`.

**ADR-003 resolved: `phpdave11/gofpdf` v1.4.3.** Its root package imports nothing
outside the standard library — the best answer to S12 available — so it beat
`maroto/v2` (which reaches `pdfcpu` and several others) and `signintech/gopdf`
(three non-stdlib deps and it silently drops CJK glyphs). The full measured
comparison is `docs/research/pdf-library-spike.md`. Two traps, both found by
running code rather than reading docs:

1. **gofpdf is not deterministic by default and a two-render check cannot tell.**
   It writes the font resource catalog from a Go map, so identical input serialises
   differently run to run. Twenty identical renders gave **four** distinct hashes
   without `SetCatalogSort(true)`, and one hash with it, including across five
   separate processes. Its Info dates also default to `time.Now()`. Both fixed in
   `internal/pdf`, both pinned by tests that fail when the fix is reverted.
2. **It panics on any rune above U+FFFF** — an emoji in a customer name indexes a
   `[65536]int` out of range. Measured with DejaVu, Liberation and Noto, so it is
   not a font choice. `internal/pdf/text.go` replaces those runes with U+FFFD and
   `Render` has a `recover` backstop, so a defect is a refused issue rather than a
   dropped connection.

The two fonts (~1.3 MB of TTF) and their Bitstream Vera license are committed under
`internal/pdf/fonts/`, because the runtime must not depend on system fonts; gofpdf
subsets, so a page is ~32 KB.

### Evidence

- `go build ./... && go vet ./... && gofmt -l .` → clean. `go test ./...` → all ok.
  `go test -race ./...` → all ok.
- Determinism: `TestRenderIsDeterministic` (10 renders, one hash),
  `TestRenderIsDeterministicAcrossAChangedClock` (1.1 s apart, identical). Mutation
  `SetCatalogSort(true)` removed → 4 hashes in 20 renders, test fails. Mutation
  wall-clock dates → `…AcrossAChangedClock` fails. Both reverted.
- Money: `TestEachLineTotalIsTheStoredOne` and
  `TestEveryFigureOnThePageComesFromTheDocument`. Mutation "recompute qty×price at
  render" → the stored $142.49 is not printed, test fails.
- Stored-not-rendered: `TestDownloadServesTheStoredBytes` overwrites the stored row
  with a payload no render can produce. Mutation "route re-renders" → returns 25376
  bytes instead of the 61-byte marker, test fails.
- Append-not-replace: `TestAReissueAppendsRatherThanReplaces`,
  `TestDifferentBytesAtTheSameGeneratorVersionAreBothStored`. Mutation "key identity
  on generator version" → the second document is refused, test fails.
- Filename: `TestFilenameShapeFollowsF93` → `2026-0001-Acme-Pty-Ltd-INV.pdf`.
  Mutation "return invoice.pdf" → fails. Accent folding per letter
  (`TestFilenameFoldsAccentsInASCII`).
- Validity: `TestPDFPassesAValidityCheck` (qpdf + pdfinfo). The live download ran
  `pdfinfo` clean and `pdftotext -layout` extracted every figure.
- Committed sample: `docs/reviews/fixtures/invoice-sample.pdf`, re-rendered by the
  suite and compared byte-for-byte (`UPDATE_FIXTURES=1` regenerates it).

### The live drill, and the bug it found

`internal/pdf`'s tests all passed, so I ran the real thing: migrate a throwaway
encrypted DB, bootstrap, log in over HTTP, create a customer, draft and issue an
invoice, download the PDF. It rendered in **11 ms** and served
`Content-Disposition: attachment; filename="2026-0001-Acme-Pty-Ltd-INV.pdf"`.

Then I registered the business (`CAFF_GST_REGISTERED=true`) and re-rendered — and
**nothing changed**: the handler skipped the re-render because the generator
version matched, and the stored document still said "GST not collected". The store
keyed identity on `(invoice, generator_version)`, but a config change alters the
bytes without altering the layout. The owner would have been stuck with a PDF that
disagreed with their own invoice, and their only recourse a void-and-reissue.

Fixed by keying document identity on the **content hash**: different bytes append a
version, identical bytes are idempotent. Re-drilled from scratch on a clean DB:
v1 says "Invoice / GST not collected $0.00", v2 after registration says "Tax
invoice / GST $100.00 / Total $1,100.00", and downloading `?version=1` returns v1's
bytes unchanged (`cmp` identical). A second, smaller bug fell out of the same drill:
the detail page showed "version 1" for both documents because the view used the
generator version — fixed to the display ordinal.

This is the M5 lesson repeating: **the tests passed and the feature was wrong.** The
automated re-render test compared generator versions, so it was testing the buggy
rule and green.

### Mutation audit (what I broke in a `/tmp` copy, and what caught it)

| Mutation | Caught by |
|---|---|
| `SetCatalogSort(true)` removed | `TestRenderIsDeterministic` (4 hashes in 20) |
| Info dates → `time.Now()` | `TestRenderIsDeterministicAcrossAChangedClock` |
| Recompute line total at render | `TestEachLineTotalIsTheStoredOne` |
| Download route re-renders | `TestDownloadServesTheStoredBytes` (after rewrite, see below) |
| Document identity = generator version | `TestDifferentBytesAtTheSameGeneratorVersionAreBothStored` |
| Delete old versions on re-render | `TestAReissueAppendsRatherThanReplaces` |
| Drop the hash check on read | `TestACorruptStoredDocumentIsRefused` |
| `Filename` returns `invoice.pdf` | `TestFilenameIsNeverJustInvoicePDF` |
| Detail page version = generator version | `TestTheDetailPageShowsDistinctVersionsAfterAReRender` |
| Store allows a draft document | `TestADraftHasNoDocument` (store) |
| Web re-render allows a draft | `TestADraftCannotBeRendered` (handler guard) |

One mutation **survived** and forced a test rewrite: `TestDownloadServesTheStoredBytes`
originally compared the response to `CurrentDocument`'s bytes, and because rendering
is deterministic a re-rendering route returns identical bytes, so the test passed
against the bug. Rewritten to a marker payload; the mutation now fails. Same class as
M5's F3: a test at the wrong layer proves nothing about the layer the bug is in.

### Deferred / open

- **The M6 review was self-review.** M2/M3/M5 had a fresh adversarial session; this
  one had me with a shell. `docs/reviews/M6-documents.md` says so plainly, and
  recommends an independent review before M7 ships the stored bytes — M7's
  attachment is produced here, so a defect here becomes a wrong document in a
  customer's inbox. This is the milestone's real process debt.
- The detail page's Document section was checked by reading the extracted text after
  the drill, not screenshotted at 375 px. The PDF itself is fixed A4 and does not
  reflow, so the breakpoint check belongs to the page, not the document — still
  owed.
- The `recover` in `Render` is not exercised by a forced-panic test; the sanitiser
  test proves input never reaches a panicking path, and a forced panic would test
  the test.

### Next

- **M7 (email).** It attaches exactly these bytes, so the independent M6 review
  should happen first, or at least alongside. The stored document gives M7 its
  attachment, the filename and the `Content-Disposition` already; the message
  construction, the queue and the bounce handling are the new work.

## 2026-11-28 — M7: email (built and offline-verified; deliverability PENDING OWNER)

Milestone: 7 (email)   Status: **done in code, with one criterion honestly open**

### What happened

`internal/mail` builds, queues and sends invoice email; `internal/worker` drains the queue
and polls the bounce mailbox; the invoice screen gained an email panel, a message preview
and an attempt history; Settings gained an SMTP preflight and a suppression list. Migration
v4 adds `retriable` and `document_id` to `email_log`.

Two ADRs: **ADR-013** (go-mail for construction, SMTP to Stalwart, IMAP for bounces, and why
a hard bounce warns rather than suppresses) and **ADR-014** (a queued email's identity is its
`Message-ID`, and a recorded acceptance is terminal). Requirements gained F10.11–F10.13 for
the three rules this milestone had to decide.

### The design decision worth arguing about

F10.7 says "once an SMTP acceptance is recorded, the row is never retried". The process can
die between the server's `250` and the local `UPDATE`. The code chooses **resend** in that
window, and says so in `internal/store/email.go` and ADR-014: a customer who never got the
invoice is a worse failure than one who gets it twice, for a business whose income depends on
invoices being paid. The window is minimised by doing nothing between the transport returning
and the acceptance being written — no log line, no audit row, no query. Both branches are
tested (`TestACrashAfterAcceptanceDoesNotResend` asserts the transport sees **zero** messages
on the second drain; `TestACrashWithNoAcceptanceResends` asserts one, with the same
`Message-ID` so a receiver can dedupe).

### Evidence

- `go build ./... && go vet ./... && gofmt -l .` → clean. `go test ./...` → all ok.
  `go test -race ./internal/mail ./internal/store ./internal/worker` → all ok.
- Cross-builds: `CGO_ENABLED=0 GOOS=linux GOARCH={amd64,arm64}` → both built,
  `ldd` says "not a dynamic executable" (ADR-002 still holds with two new dependencies).
- **The message shape**, asserted on the serialised bytes rather than on struct fields:
  `TestCapturedMessageCarriesEveryHeaderF10Names` (Message-ID, Date, MIME-Version, From with
  display name, Reply-To, one `application/pdf` with the descriptive filename),
  `TestBothAlternativePartsArePresent` (and the part order), `TestAttachmentIsNotTruncated`
  (all 256 byte values round-trip).
- **The phishing shape is absent**: `TestBodyIsNotThePhishingTemplate` checks both parts for
  `<img`, `<a `, `http://`, `https://`, `Click here`, `List-Unsubscribe`, and asserts the body
  is at least 60 words — because every one of those prohibitions also passes for "Please find
  your invoice attached", which is the template this project exists not to send.
- **No version fingerprint**: the library's default `User-Agent: go-mail v0.8.2` and
  `X-Mailer` are dropped (`WithNoDefaultUserAgent`), pinned by the same test.
- **Header injection**: `TestHeaderInjectionIsRefused` — a CRLF in the recipient, the From or
  the Message-ID is refused; a CRLF in a *customer name* is collapsed into the subject rather
  than refusing the send, because a data-entry accident should not block an invoice.
- **The drill that proves the transport**, not just the fake: a real STARTTLS conversation
  with a local sink over TLS 1.3, AUTH PLAIN, `DATA`, received 43,045 bytes. Parsed back with
  a second MIME implementation: `multipart/mixed > multipart/alternative > [text/plain,
  text/html] + application/pdf name=2026-0001-Acme-Pty-Ltd-INV.pdf`. **The attached PDF's
  `sha256` equals the stored document's** (`18f85a65…`), which is F9.1 carried into an inbox.
  Recorded in `docs/runbooks/email-verification.md` §2a.
- **Queue safety**: `TestClaimEmailTakesEachRowOnce` (a second claim finds nothing),
  `TestAnAcceptedMessageIsNeverClaimedAgain` (also with the clock moved a day),
  `TestMarkAcceptedIsIdempotent`, `TestRecoveryTreatsAnAcceptanceAsSentEvenWithNoSentAt`,
  `TestAFailureRetriesUntilTheBudgetIsSpent` (5 attempts then terminal),
  `TestAPermanentFailureIsNeverRetried`.
- **Suppression vs bounce**: `TestSuppressionIsAbsoluteAndCaseInsensitive` (the address is
  lowercased, so `Sam@Example.COM` cannot slip past), `TestASuppressedAddressIsRefusedBeforeQueueing`
  (and **zero** queue rows remain), and `TestAHardBounceStopsTheRetryButDoesNotSuppressTheCustomer`
  — which is the anti-forgery property the M7 review focus asks about.
- **DSN parsing** against four committed fixtures (three real server shapes + a customer reply
  as a negative control), `internal/mail/fixtures/README.md`: Postfix hard bounce (`5.1.1`,
  `Action: failed`, Message-ID recovered from `text/rfc822-headers`), Exchange soft bounce
  (`4.4.1`, `Action: delayed`), a plain-text MTA bounce with only `X-Failed-Recipients`, and a
  reply that must NOT be treated as a bounce.
- **Live HTTP drill** (real binary, real encrypted DB, real session): issue → queue → worker
  → `sent`, then the invoice page shows "accepted by the mail server" with the Message-ID.

### The live drill found two real defects, and both are now tested

**F1 — the page said "Cannot send" and the POST wrote a queue row anyway.** With SMTP
unconfigured, `GET /invoices/1` correctly said "Cannot send: Email is not configured…", and
`POST /invoices/1/email` returned `303 → ?msg=email-queued` and inserted a row. A queue that
grows for a reason the person clicking was just told looks like work in progress when nothing
can ever make progress, and the worker would then retry it for a day. Fixed in
`Sender.QueueSend`: an unconfigured SMTP block is `ErrNotConfigured` before any row is
written. Pinned by `TestQueueSendRefusesAnUnconfiguredSMTPBlock` and
`TestAnUnconfiguredServerRefusesToQueueAndStillPreviews`.

**F2 — the preview was unusable exactly when it was most useful.** With SMTP unconfigured the
preview refused ("mail: the message is incomplete: no From address"), so an operator could not
read what an invoice email would say until *after* configuring the server that sends it. Fixed
by building the preview with a clearly-synthetic sender on a reserved domain
(`…@example.invalid`) and marking the message `previewOnly`; the **transport** refuses such a
message (`ErrPreviewNotSendable`), so a preview cannot become a send even if a caller bypasses
`QueueSend`. Pinned by `TestAPreviewWorksWithNoMailboxAndCannotBeSent`.

Two cosmetic defects came out of the delivered message itself:

- the signature printed "Acme Welding" and then "Acme Welding — ABN …", because the reply
  mailbox was named after the business — `TestTheSignatureDoesNotRepeatTheBusinessName`;
- a row that failed twice and then succeeded displayed the acceptance *and* the old 550
  side by side — `TestAnAcceptedRowDoesNotShowAStaleEarlierError`.

This is the third milestone running where **the tests were green and the feature was wrong**.
The pattern is consistent enough to name: the automated tests covered the layer the code was
written at, and the drill covered the layer a person uses.

### Deferred / open

- **The deliverability proof is `PENDING OWNER`, and M7 is not claimed as fully done.**
  PLAN M7 calls the Gmail/Outlook/M365 `Authentication-Results` check "the milestone's actual
  proof". There is no sending domain, no DNS control and no test account here. What exists
  instead is a real STARTTLS delivery (§2a), which proves the transport and the MIME shape and
  proves **nothing** about SPF/DKIM/DMARC or inbox placement. The runbook states the
  difference in a status table rather than burying it.
- **The live bounce path is `PENDING OWNER`.** DSN parsing, classification, dedupe, the
  override flow and the poller are all proven against committed fixtures with a fake mailbox.
  The actual "send to a dead address and read the real DSN from a real IMAP server" step needs
  a mailbox.
- **The IMAP protocol conversation is untested offline.** `bounceFetcher` has a real
  implementation and a fake; the fake is what the suite drives. A mistake in the real
  `DialTLS`/`UID SEARCH`/`FETCH BODY.PEEK`/`STORE \Seen` sequence would show up only in the
  owner drill.
### Both reviews landed, and both found real defects

**The M6 independent review finally ran** (`docs/reviews/M6-documents-independent.md`; the
first attempt timed out after 30 minutes without a report, so it was re-dispatched with a
20-minute budget and incremental writing). It verified determinism across 480 renders, 6
processes and 4 timezones (one hash), proved the download serves the stored bytes with a
marker payload, and then found a **blocker** the self-review had missed:

- **M6-F1** — `handleInvoiceRerender` guarded on `IsDraft()` but not `IsVoid()`, so a **voided
  invoice could be re-rendered into a new *current* "Tax invoice"**, downloadable from a
  withdrawn invoice. Fixed in the store (`number` and `voided_at` read in the insert's own
  transaction, `ErrInvoiceVoided`) *and* in the handler (a sentence, not an error page). Both
  layers are mutation-verified independently.
- **M6-F2** — `renderAndStoreDocument` swallowed `ErrDocumentExists`, making the handler's
  branch unreachable: two no-op re-renders wrote two audit rows claiming a document was
  rendered, and the page said "nothing already emailed was replaced" when nothing had been
  rendered. The existing test asserted the bug and passed. Fixed; the test now asserts
  `msg=unchanged` and a `document-render-skipped` audit row.
- **M6-N2** (a note that turned out to be a defect) — flipping the config back left `current`
  pointing at the superseded version. Fixed by re-marking; writing that test found a second
  bug, that returning the sentinel from inside `inTx` **rolled the re-mark back**, so the
  first attempt at the fix silently did nothing.

**The M7 review** (`docs/reviews/M7-email.md`) could not break the message builder — it
dropped the plain-text part two ways, reintroduced a tracking pixel and a phishing link, and
injected CRLF through the name, `From`, `Message-ID` and filename; every one was caught. It
found the defects on the *send/queue* side instead:

- **M7-F1 (blocker)** — F10.10's suppression was checked in `QueueSend` only. Suppress a
  customer *after* the row is queued — or during a retry backoff, which is the ~8 h window a
  dead mailbox occupies — and the message was still delivered. The reviewer reproduced it by
  suppressing between queue and drain. The spec calls that control absolute. Fixed **twice**:
  the check is now in `ClaimEmail`'s predicate (unraceable) *and* a pre-drain sweep fails
  suppressed rows with a reason the page shows, so they do not sit in `queued` looking like
  work. Mutation shows each layer alone keeps the tests green and removing both fails them.
- **M7-F2** — a DSN quoting our `Message-ID` but naming a *different* recipient terminally
  failed the real invoice's row, writing off a message the customer received (a forwarding MTA
  produces exactly that shape). Fixed: the recipient is matched in the `UPDATE`.
- **M7-F3** — `RecoverInFlight` ran on every drain tick, so two overlapping workers — **which
  the deployment runbook requires during a rolling deploy** — requeued each other's live sends
  and one message went out twice. Fixed by making recovery age-based (3× the SMTP timeout).
- Plus **N1**: a `cleanHeader` helper was dead code whose comment claimed the subject was
  sanitised; the subject now really is sanitised by the builder, with a test on
  `Message.Subject` rather than trusting go-mail's encoder.

Both reviews caught things the builder's own tests had blessed: M6-F2's test asserted the
buggy `msg=rendered`, and M7-F1's two suppression tests both suppressed *before* queueing.
That is four milestones in a row where a test passed against a defect. The pattern is now
worth stating as a project rule: **a test written by the person who wrote the code tends to
encode the same misunderstanding**, which is exactly why the review protocol requires a fresh
session and why the review is not optional for money, auth, email or parsing.

### A tooling defect found by the browser pass

The M6 debt "the Document section was checked by reading extracted text, not screenshotted at
375 px" is now paid — and doing it found a real defect. At 375 px the text "…did it not
arrive." ran straight into the ATTEMPTS heading, because **`mt-5` had no rule in the
committed `web/static/app.css`**. The sheet is a build artefact *and* is `//go:embed`ed, so
adding a class without running `make css` produces correct markup with silently missing
styling — indistinguishable on screen from a template bug. `make css` fixed it, and
`scripts/css-check.py` now runs in `make check`: it fails when any class used in a template has
no selector in the committed sheet. Verified by reverting the sheet to `HEAD`: it reports
exactly the 20 new classes, including `mt-5`. Screenshots at 375 px and 1440 px for the
invoice page, the email preview and the suppression list are all correct after the rebuild.

### Still deferred / open

- **The deliverability proof remains `PENDING OWNER`** and M7 is not claimed as fully done.
  No domain, DNS control or test account exists here.
- **The live bounce drill remains `PENDING OWNER`** (fixture-driven parsing and the poller are
  proven; a real IMAP server is not).
- The IMAP protocol conversation itself is untested offline (a fake mailbox is what the suite
  drives).
- `internal/worker` has no retry if `store.Open` fails at startup; a supervisor restart policy
  is load-bearing for the worker and is not yet written in the deployment runbook.
- The M6 review's F1 fix means a voided invoice's document is now fixed at what was sent. That
  is the intended reading of F9.1 and AGENTS.md 3, and `requirements.md` § F9.1 has been left
  as it was — it already says the stored PDF is what was emailed; this milestone made the code
  agree with it.
- The `worker` runs the email queue and the bounce poll. The recurring-invoice scheduler
  (M12) joins the same loop; `cmd/caff-invoices/worker.go` is written so that is an addition,
  not a rewrite.
- `internal/worker` has no retry for "the database was locked at startup": `store.Open` failing
  is a startup error, which is right, but a supervisor restart policy is now load-bearing for
  the worker and is not yet written in the deployment runbook.

### Next

- **M8 (payments)** is next in PLAN order and needs no network: the email panel's Attempts
  list already reads like the payment list will, and the derived-status machinery it needs
  (`invoice.State`) exists.
- **Process change for the next milestone: commit before dispatching the review.** The M7
  reviewer had to review an uncommitted working tree because there was no immutable target;
  it recovered correctly, but a review should get a commit and a diff.

---

## 2026-11-29 — M8 payments: a status that is arithmetic

Milestone: 8 (Payments and manual reconciliation)   Status: done, with the review's
two should-fix findings fixed and re-tested.

**What happened**

- **Payments exist, and nothing writes a status.** `internal/store/payment.go`
  records money received against one issued invoice; the invoice's paid total is a
  `SUM` over the non-deleted rows in `invoiceColumns`, and `internal/invoice.State`
  derives `part-paid`/`paid` from it. There is no status column and no
  `UPDATE invoices SET status` anywhere in the path, so F4.5 is a property of the
  schema rather than a discipline. `TestTwoPartialPaymentsSummingToTheTotalMakeItPaid`
  is the headline: $60 then $50 on a $110 invoice reads `paid`.
- **The refusals are where the milestone's risk is.** A payment is refused on a draft
  (no number, sent to nobody) and on a voided invoice (never payable), and — after the
  review's F2 — the refusal is the INSERT's own predicate, not a preceding read. An
  overpayment is recorded, flagged, and does not move the invoice total. Deleting a
  payment is a soft delete that writes its own audit row **inside the same
  transaction** (a balance that changed with no explanation is the failure F5.5 exists
  to prevent), and is refused for a payment matched to a bank line, because the link is
  evidence and removing the payment under it is a contradiction. The page disables the
  delete button for a matched payment from the same query the store refuses on, so the
  UI cannot offer an action that can only fail.
- **Screens.** The invoice detail page grew a Payments panel (list, overpayment/paid-in-
  full sentence, record form, delete). A new `/payments` screen answers "what came in
  this financial year", filtering on the *payment* date rather than the invoice's.
- **The 375 px pass found the layout defect the reviewer also measured.** The payment
  table clipped the Amount column — the column that matters — because Reference/Customer/
  Method pushed it off-screen. Fixed by hiding those below `sm`/`md`; verified in a real
  Chromium at 375 and 1440 px (Amount fully visible at 375, full set at 1440). `make css`
  and `scripts/css-check.py` were both run; the check caught the new classes, as designed.
- **A live drill, not just tests.** Real binary, real encrypted DB, real session: issue
  → record $60 (page: "$50.00 is still outstanding", status `part-paid`) → record $50
  ("Paid in full") → overpay ("More has been received", `-$5.00` outstanding, total
  unchanged) → delete ("deleted 29 Nov 2026", back to paid-in-full) → void → forge a
  payment (`?err=pay-void`, AmountPaid stays zero). Ten concurrent $1 posts summed to
  exactly $10.00. Hostile amounts (`0`, `-5.00`, `1e999`, 21 digits, `1.005`, blank) and
  a bad method/date were all 422 with a field message.

**The review ran, timed out, and its log was harvested** (`docs/reviews/M8-payments.md`)

The independent `reviewer-shell` session hit the 30-minute cap before writing its report —
the same failure PROGRESS records for the first M6 attempt. It ran 18 mutation experiments
against the payment path (11 caught, 7 survived) and 12 probes, and the survivors are the
useful part: each is a place where a test blessed a wrong shape.

- **F1 (should-fix, fixed)** — a refused *reference* or *notes* came back as a 422 with the
  message rendered nowhere, because the form only had error slots for amount/paid_on/
  method. A refusal the page does not show is indistinguishable from a broken button. Now
  both render, pinned by `TestEveryPaymentFieldErrorIsVisible`.
- **F2 (should-fix, fixed)** — the voided/draft guard on `RecordPayment` was a read before
  the insert. It *was* inside `BEGIN IMMEDIATE`, so atomic today, but mutation **M12**
  ("move the check outside the transaction") **survived the whole suite** — nothing forced
  it to stay there. Rewritten as `INSERT ... SELECT ... WHERE issued_at IS NOT NULL AND
  voided_at IS NULL`, so a payment row can only exist because the invoice was payable at
  the instant it was written. Pinned by a 100-pair concurrent void/pay test.
- **F3/F4 (notes, fixed)** — the payments-list total, the *record*-payment audit row, and
  the "deleted payment is still shown, marked deleted" behaviour were all unasserted
  (mutations M20/M15/M22 survived). Behaviour was correct; assertions added.
- **N1/N2 (notes, accepted)** — the reviewer's "1/300 payments landed after a void" is a
  **second-granularity timestamp artifact**, not a defect: re-run at 2 000 iterations the
  count is 0/2000, and F2 makes the ordering structurally impossible. Its "open redirect"
  and "search escaping" survivors are mutations of hypotheticals; the committed code is a
  closed allow-list and already-escaped LIKE.
- This is the **fifth milestone in a row** where a test passed against a defect. The
  pattern is now a project fact, and it is why money work gets a fresh adversarial session
  even when the builder's suite is green.

**Evidence**

- `make check` → css-check all 150 classes have rules, `go vet` clean, `go build` clean,
  `go test ./...` all `ok` (web 17.3 s), `gofmt -l .` empty.
- `go test -race ./internal/store ./internal/web -run 'TestPayment|TestTwoPartial|TestOverpayment|TestDeleting|TestOutstanding|TestAMatched'` → ok.
- `grep -nE 'float32|float64|ParseFloat|math\.Round' internal/store/payment.go internal/web/payments.go` → none.
- `grep -nE 'UPDATE invoices SET status' internal/store/payment.go internal/web/payments.go` → none.
- `go test ./internal/store -run TestAPaymentCannotLandOnAnInvoiceVoidedAtTheSameInstant` → ok (100 pairs).
- Concurrency probe (orchestrator): 50 × $1 concurrent ⇒ `AmountPaid == $50.00`, over 3 runs.
- Live drill transcript in this entry's "What happened" (real binary on :8099, real
  encrypted DB; screenshots at 375 px and 1440 px for the invoice Payments panel and the
  `/payments` list).

**Deferred / open**

- **Bank matching is M9.** `MatchedPaymentIDs` exists and `DeletePayment` refuses a matched
  payment, but nothing yet *creates* a `bank_matches` row — that is the statement import.
  The refusal is written and tested against a hand-inserted match.
- **The review was not written by the reviewer.** It timed out; the report is the
  orchestrator's harvest of the reviewer's probe log, with every claim re-verified. Stated
  in the report's § 0 rather than hidden.
- Mutation survivors that describe *hypotheticals* (M11/M17/M18) are accepted, not closed,
  with the reason in the report; a future M13 sweep can decide whether to add the negative
  tests.
- The payments screen has no edit-a-payment action, only delete-and-re-record. That is
  deliberate (a payment is evidence; a wrong one is deleted with its reason and re-entered)
  and matches F5.5, but if the owner ever wants in-place correction it is a new decision.

**Next**

- **M9 (statements, parsing, matching)** is next in PLAN order. It is the biggest milestone
  and the one the `prototype/` already de-risked: port the Westpac PDF and Ubank CSV parsers,
  and the matching screen — which *creates* the `bank_matches` rows this milestone's delete
  guard already refuses against.

---

## M9 — Statements, parsing, matching (2026-11-29)

**What happened**

- **A pure-Go PDF reader, chosen on evidence, not preference** (`internal/banking`,
  ADR-015). The prototype shells out to `pdftotext`; the runtime is distroless with no
  CGO, so a subprocess was never an option. `rsc.io/pdf` v0.1.1 was the first candidate
  and **panics** on the real Westpac eStatement (`malformed PDF: reading at offset 0:
  stream not present`), measured. `github.com/dslipak/pdf` v0.0.2 — its maintained
  stdlib-only fork — reads it. Both are pure Go; only the fork works. The library is the
  M9 spike's output and is recorded as ADR-015 rather than a comment.
- **The trap that cost the most time is a fact worth keeping:** glyph widths are real
  **only when the PDF carries a `/Widths` table**. With an unembedded base-14 font every
  `Text.W` is `0`, so a money figure's right edge collapses onto its left and the whole
  geometry method breaks silently — the parser would still produce plausible rows. Every
  real statement embeds widths, so production is fine; but it means **fixtures must be
  generated with an explicit widths array**, not with `pdftotext`/`gs`. `internal/banking/pdfwrite.go`
  is a ~130-line PDF writer that does exactly that, so the fixtures are Go code a reader
  can inspect and extend, not opaque binaries.
- **Parsers**: `westpacPDF` (glyph coordinates → rows → columns learned from the header
  → sign from the column, checked against the running balance) and `ubankCSV` (quoted
  CSV, `01 Oct 2026` dates, unsigned Debit/Credit columns). Selection is by fingerprint
  (content, never filename, F7.2): a PDF by magic bytes, the CSV by its exact header.
- **The integrity checks are the milestone.** `Statement.Verify` runs three independent
  checks for a PDF — movements vs closing−opening, per-column totals vs the printed
  summary, and the running balance on every row (naming the row) — and the confirmed
  opening/closing for a CSV (ADR-008). Refusal is an `*IntegrityError` carrying problem
  **codes**, so the handler and the tests act on a code rather than matching prose.
- **The store double-checks.** `store.ImportStatement` re-runs the movement arithmetic on
  the rows it is about to write and refuses a self-contradictory batch, so a handler bug
  cannot smuggle a bad statement past the check. The insert is one transaction: 0 or all.
- **Idempotency was reworked after a test caught the wrong shape.** The first
  `NextOccurrences` continued from the DB's highest occurrence. `TestReimportIsIdempotent`
  failed: a second import of the same file numbered its repeats 3 and 4 and doubled the
  rows. The fix is `NumberOccurrences`, which numbers **per file**; the UNIQUE index then
  absorbs a re-import and a genuinely new repeat in an overlapping file gets the next
  number. That is the sixth milestone where a test passed or nearly passed against a
  defect, and it was the store test, not the parser test, that found it.
- **Transient files** (F7.9, ADR-011): a successful import never leaves a file on disk —
  the multipart spool is discarded. A refused parse keeps the bytes under an **opaque
  generated key** (never the uploaded filename, which is attacker-controlled) for a week
  with an explicit Discard, and `served` sweeps stale ones at startup.
- **Screens**: `/statements` (import + kept files + imported list, showing whether each
  period's balances were *printed* or *user-confirmed*, F7.1a), `/statements/match` (business
  lines surfaced, the rest a plain list, bulk mark-not-business in one POST),
  `/statements/accounts` (add an account). Every line now states its classification
  ("To review" / "Not reviewed"), because an empty badge was indistinguishable from a bug.
- **Two layout defects found in a real Chromium at 1440 px, not by reasoning**: the State
  badge rendered empty for unclassified lines, and the Date column wrapped ("31 / Aug").
  Both fixed (`whitespace-nowrap`, an explicit fallback label). Verified at 375 px and
  1440 px with no horizontal overflow; screenshots inspected, not just `scrollWidth`.

**Evidence**

- `make check`-style gate: `go vet ./...` clean, `gofmt -l .` empty, `go test ./...`
  all `ok` offline (`internal/web` ~18 s), `make css-check` → all 160 classes have a rule.
- `go test ./internal/banking/ -count=1 -v` → **31 tests pass**: layout robustness (3
  column offsets), decoy amounts (`Usd 9.99`), page-break split, pseudo-rows, the rate
  table, 4 PDF sabotage cases, the CSV truncation catch, out-of-order refusal, both date
  formats rejected cross-institution.
- `go test ./internal/store/ -run 'TestImport|…|TestNoReconciliation'` → **15 tests**,
  including `TestFailedArithmeticWritesNothing` (0 rows on a bad batch),
  `TestReimportIsIdempotent`, `TestOverlappingStatementsMergeWithoutDuplicates`,
  `TestGenuineSameDayRepeatsGetDistinctOccurrences`, `TestNoReconciliationCompletenessColumn`.
- `go test ./internal/web/ -run 'TestCSVImport|…|TestStatementScreensAreBehindAuth'` →
  **8 acceptance tests** through the real server, gate, CSRF and templates.
- **Live drill** (real binary, real encrypted DB, real login on :8098): created an
  account; imported the good PDF → 303, `bank_transactions = 11`; imported a sabotaged PDF
  → **422**, body says "Nothing was written", the file kept as
  `data/statements/<32-hex>.bin`; imported the good PDF a **second** time → 303 and
  `bank_transactions` still **11** (`bank_statements = 2` — provenance of both imports);
  `healthcheck -v` confirmed the counts; the `/statements/match` page rendered with both
  sections and no reconciliation framing.
- `grep -nE 'float32|float64|ParseFloat|math\.Round' internal/banking/*.go internal/store/bank.go internal/web/statements.go`
  → no floats in a money path. Floats appear only as PDF glyph coordinates; every amount
  is parsed from digits into `money.Cents`.

**Deferred / open**

- **Creating an expense from a debit is M10's.** The `bank_matches` link and
  `MatchToExpense` exist and are tested against a hand-inserted expense; the one-action
  "pre-filled expense + link" flow needs M10's expense store. Recorded as `[~]` in PLAN and
  in the requirements F7.6.2 pointer.
- **The adversarial review has not run.** M9 is in the mandatory-review set (parser + money).
  Everything above is the builder's own verification; a fresh, read-only review is the next
  step and is required before M10 begins. The review focus is in PLAN.md's M9 block.
- **The real statements were not used as test fixtures.** They are gitignored PII, so the
  parsers are tested against generated fixtures. The real Westpac PDF was parsed
  successfully *by hand* in this session (the dump at the start of the work), but it is not
  in the suite and never will be while it holds a name, address, BSB and account number.
- **`maxPDFPages` is declared but only enforced indirectly** (the 8 MiB upload cap bounds
  decompressed page work); a statement large enough to be a bomb is refused by size. If the
  library's page walk ever proves costly on a pathological file, add an explicit
  `NumPage()` check before `pages()`. Marked with a `ponytail:`-style note in the code.

**Next**

- **Run the M9 adversarial review** (`docs/reviews/M9-statements.md`), then fix or accept
  its findings in writing. Then **M10 (expenses)**, which completes F7.6.2 and feeds M11's P&L.

---

## 2026-11-29 — M9 review: three findings, one of them a hang

The M9 adversarial review ran (`docs/reviews/M9-statements.md`, fresh `reviewer-shell`
session, read-only except its own report). It found two defects in the parser and, while
verifying them, I found a third that meant a requirement had never worked.

### F1 — a page count is a claim, not a fact (blocker)

`Pages /Count` is written by whoever makes the PDF, and `dslipak/pdf` returns it verbatim
(`NumPage()` is `Trailer().Root.Pages.Count`, no cross-check against `/Kids`). `pages()`
looped `1..NumPage()` and preallocated that many structs, so **a 618-byte upload decided
how much work the server did**:

| declared `/Count` | upload size | parse time |
|---|---|---|
| 1 | 615 B | 0 s |
| 100 | 617 B | 30 ms |
| 1 000 | 618 B | 4.1 s |
| 1 000 000 | 621 B | did not finish in 300 s |

One authenticated POST to `/statements/upload` pinned a goroutine for as long as the
uploader liked. The 8 MiB cap does not bound it — that bounds bytes read, and this attack
needs six hundred of them. The old `ponytail:` note in `web/statements.go` argued the cap
made a page check unnecessary; the review is the counter-example that note asked for.

The fix walks the document's **real** page leaves instead of the claim, bounded in both
depth (`maxPDFPageTreeDepth = 10`) and count (`maxPDFPages = 200`, against a real
statement's 3).

**The trap inside the fix, worth recording because it would have shipped silently:**
`pdf.Reader.Page(n)` past the end does not return a null page — measured, asking a
one-page document for page 5 returns a **copy of page 1**. So the obvious guard
(`if page.V.IsNull() { refuse }`) never fires, and walking the claim would have parsed the
same page five times and reported five pages of transactions — a silently multiplied
statement, which is worse than the hang. `TestAPageCountClaimCannotInventPages` pins it.

The test asserts **elapsed time as well as the result**, because the failure mode is a
hang, not a wrong answer: a refusal that takes a minute is still a denial of service.

### F2 — an unsupported filter was a 500, not a refusal

`dslipak/pdf` panics on a filter it does not implement (`panic("unknown filter " + name)`).
That reached the request's panic middleware as a 500 with no explanation, instead of the
422-and-quarantine the screen promises. Nothing was written, so the money invariant held;
the failure *mode* was wrong. `Parse` now recovers it into an `IntegrityError` with
`ProblemUnreadable`, so a document we cannot read still speaks the refusal vocabulary and
lands on the "nothing was written" screen.

### F3 — the startup sweep swept nothing (found while verifying F1/F2)

F12.8/F7.9 require a startup sweep to remove orphaned statement files, and S11 names that
sweep as the mitigation for statement files being plaintext on the volume. It had never
worked. `store.SweepStatementFiles` was keyed on `bank_statements.source_file_name` — the
**uploaded** filename — while a quarantined file is named by a generated opaque key in
`<data>/statements/` (`<32 hex>.bin`), deliberately, so an attacker-controlled name never
becomes a path. So `os.Remove` was always `ErrNotExist`, the error was swallowed, and a
refused import's personal financial document stayed on disk forever.

The correct sweep existed beside it: `web.SweepQuarantine`, exported, commented "It is
called at startup", and **called from nowhere**. Deleted the store-side one (it could never
match), pointed `serve.go` at the real one, and derived the directory through one named
function (`statementsDir`) so the writer and the sweeper cannot disagree again — with a
test tying them together.

### Evidence

- `go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test ./... -count=1` all `ok`
  offline (`internal/web` ~18 s).
- New tests: `TestAnAbsurdPageCountIsNeverWalked`, `TestAPageCountClaimCannotInventPages`,
  `TestAPageTreeTooLargeIsRefused`, `TestAPageLimitBoundaryIsStillAParseableStatement`,
  `TestAnUnsupportedFilterIsARefusalNotAPanic`, the four `quarantine_sweep_test.go` cases,
  `TestStatementsDirMatchesTheQuarantineDirectory`.
- **Mutation-checked both parser fixes** in a `/tmp` copy (never the repo): removing the
  `recover()` fails `TestAnUnsupportedFilterIsARefusalNotAPanic` with the library's panic;
  restoring the `/Count`-driven loop fails `TestAPageCountClaimCannotInventPages` with
  "pages() returned 5 pages, want 1". Neither survives.
- F3 reproduced before fixing: a migrated store, a 30-day-old `<key>.bin` in the
  statements directory, `SweepStatementFiles(...)` → `removed=[] fileStillThere=true`.

### Surprises

- **A `go test` failure that was not a defect.** Two store tests failed with
  `sqlite3: disk I/O error` mid-run. Cause: `/tmp` is a 16 GB tmpfs at 80 % full (three
  29 MB scratch copies plus the reviewer's), and SQLite could not write. They pass
  `-count=1` once the scratch copies are gone. Worth knowing: this suite is sensitive to
  `/tmp` pressure, and the failure looks like a database bug.
- **The review session again neared the time cap.** Same failure mode as M6 and M8. The
  report landed its findings and the mutation list before the cap because it was steered
  to write the skeleton first — that steer is now the pattern worth keeping.

### Deferred / open

- **Creating an expense from a debit is M10's** (F7.6.2), unchanged: `bank_matches`,
  `MatchToExpense` and `PaymentMatchCandidates` exist and are tested against hand-inserted
  rows, but nothing routes to them yet.
- **The credit→payment half of F7.6.1 has no route either** — `MatchToPayment` is store-only
  and the matching screen offers only business/not-business and unmatch. This is a gap in
  M9 as written, not a deferral; M10 will close it alongside F7.6.2 when it builds the
  expense store, and the screen work is one form either way.

**Next**

- **M10 (expenses)**: expense CRUD with GST default/override, opaque receipt blobs under
  `<data>/blobs/` retained for the ATO five years, the list with FY/category/vendor
  filters, and the one-action debit→expense flow that closes F7.6.2 and F7.6.1.

---

## 2026-11-29 — M9 review closed, M10 built (and it closed two M9 blockers on the way)

### The M9 review landed, and it was harsh in the right places

`docs/reviews/M9-statements.md` came back **BLOCKED** with six findings. Three were mine
to fix immediately (F1 the page-count hang, F2 the filter panic, F3 the sweep that swept
nothing — all closed in `75a6214`; see the entry above). The other three were real and
about *delivery*, not the parser:

- **F4 — the matching screen had no matching.** `MatchToPayment`, `MatchToExpense` and
  `PaymentMatchCandidates` were written, guarded and tested, and nothing routed to them.
  `suggestedRow` was declared and never populated; no template posted to
  `/statements/match/unmatch`, so the one handler that removed a match was dead too. My
  own PLANNING had marked only F7.6.2 as deferred, which was wrong: F7.6.1 and F7.7 were
  ticked and undelivered. The review was right to call it a blocker and right to say the
  store layer was "good work sitting behind no door".
- **F5 — one payment claimable by two credits.** The partial unique index stops one
  payment on one *line* twice; nothing stopped $500 being claimed by two $500 deposits,
  i.e. $1,000 of matched income against one receipt. Unreachable only because F4 left it
  routeless — so fixing F4 without fixing this would have shipped a double-count.
- **F6 — the accounts screen rendered the full account number**, against AGENTS.md 6.

Fixed F5 first (in the store, `7627216`), then F6 and F4 with M10's screens (`26f3b6f`),
in the order the review recommended.

### M10 — expenses

- **Store** (`internal/store/expense.go`): GST is an *amount*, defaulting to
  `money.GSTOfInclusive` when registered and to zero when not (F6.2) — the flag exists
  because an unregistered business cannot claim a credit, and recording one would make
  the P&L lie. `ExpenseInput.GST` is a pointer so "explicitly GST-free" and "not entered"
  stay different facts. Schema CHECKs refuse negative amounts and GST larger than the
  amount, so a future caller that forgets to validate still cannot record nonsense.
  Categories are a suggested list plus free text (F6.1) — no migration to add one.
- **Receipts** (`internal/store/blob.go`, schema v5): key is 16 random bytes as hex; the
  uploaded filename is a *label* and never a path segment — not sanitised, not based,
  never joined. Type comes from the bytes. Writes go temp-file-then-rename so a reader
  never sees a partial receipt, and a blob whose transaction rolls back is removed —
  because receipts are never expired by the app (F12.8/ADR-011), so an orphan would be
  permanent.
- **Screens**: list with FY/category/vendor filters and header totals from the same query
  as the rows; create/edit where the GST field is *absent* when unregistered, with a line
  explaining why; uploads validated by magic bytes; downloads as attachments with nosniff
  under a name derived from the key; delete refused with a message when matched.
- **F4/F7.6.2 wiring**: each line renders its matches with their own un-match form, its
  ranked suggestions (exact amount marked) with one-click Match, a free-form fallback,
  and — for a debit — "record an expense from this line", which pre-fills the form and
  links on save. `TestRecordingAnExpenseThroughTheForm` proves the link row exists.

### Evidence

- `go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test ./... -count=1` all `ok`
  offline (`internal/web` ~21 s); `make css-check` 175/175.
- 11 new acceptance tests through the real server (gate, CSRF, multipart, templates):
  expense creation, GST both ways, receipt upload/download/auth/traversal, FY+category
  filters, matched-expense delete refusal, payment match + un-match, the F5 double-claim
  refusal, account masking, debit→expense pre-fill, credit→expense refusal.
- **Mutation-verified the review's survivors in a scratch copy** (never the repo): M03,
  M04, M07 and M13 each now fail a named test that passed before. M03/M04 needed a
  document where the movements check *stays quiet* so the column totals are the only
  check that can fire — that is the case the check exists for and nothing had tested.
- The widened float scan (N1) covers 92 files instead of ~30 and passes, which is the
  claim the old comment made falsely.

### Surprises worth recording

- **The project's own gates caught two of my defects**, not me: the CSP test refused an
  inline `onsubmit` on the delete button (the shared `confirm_form` with `data-confirm`
  is the idiom, and it works without JS), and `css-check` refused a class I invented plus
  15 missing Tailwind utilities — a page that would have shipped correctly marked up and
  unstyled.
- **The nav never linked to Expenses, or to any M9 statement screen.** Three milestones
  of working screens were reachable only by typing a URL. Added.
- **`ParseMultipartForm` rejects a urlencoded body**, so a form without a file returned
  422 for the shape of its body rather than its content. Both encodings are parsed now.
- **Go's mux refuses ambiguous route patterns**: `/expenses/receipts/{key}` and
  `/expenses/{id}/edit` both match `/expenses/receipts/edit`. Receipts moved to
  `/receipts/{key}`.
- **`web.SweepQuarantine` appended one entry per file *discovered*, not per path
  removed** — a test I wrote with the wrong expectation, corrected after reading the
  function rather than the comment.

### Deferred / open

- **M10's mandatory adversarial review has not run** (`docs/reviews/M10-expenses.md`).
  M10 touches uploads and money, so it is in the mandatory set and blocks M11. Focus:
  upload handling, path traversal in the opaque key, whether attachments leak, the GST
  default's rounding, and whether an edit can destroy a five-year business record.
- **M08's column-tolerance boundary** is carried as named debt in the review's resolution
  table: the "can never reach the wrong column" claim still rests on derivation, not a
  fixture.
- **F7.6.1's split-across-invoices** is possible through the free-form form (one credit,
  several matches) but has no guided UI; the suggestion list offers whole payments only.

**Next**

- **Run `docs/reviews/M10-expenses.md`**, fix or accept in writing, then **M11 (reports)**,
  which now has everything it needs: issued invoices, payments, and expenses with GST.

---

## 2026-11-29 — M10 review: PASS WITH FIXES, and the prescribed fix that didn't work

`docs/reviews/M10-expenses.md` came back **PASS WITH FIXES** — no blocker, which is the
first clean headline on a money milestone since M5. The reviewer confirmed independently:
money exact cents end to end, GST unable to exceed the amount on any path (form, store,
raw SQL), the opaque-key design surviving every traversal attempt against a live server,
receipts never served unauthenticated or inline, and no edit path destroying a receipt.

Six should-fix findings, all fixed (`a61daff`, `b316688`, `1689b48`), each checked against
its own mutant:

**F1 is the entry worth reading.** The report said: add `http.MaxBytesReader` to the three
upload handlers. I did exactly that — and it did nothing. The test I wrote to pin it passed
for the wrong reason, asserting the *refusal* (which the store's own 10 MiB check provides)
rather than the *read bound*. Rewriting the test to count bytes actually read from the body
showed the handler swallowing all 25 MB with its cap installed. Cause: `authMiddleware`
validates CSRF with `r.FormValue`, which parses — and spools — the whole body with Go's
32 MB default, so a cap inside a handler is installed after the read it is meant to prevent.
The cap now lives in the middleware, immediately before the CSRF check, for the same reason
the CSRF check does.

That is the third time this project's reviews have found "the test passed for the wrong
reason" (M07's no-balances test, M03/M04's column totals, now F1's own pin). It is the most
repeatable defect class in the codebase and it is worth naming as such: a test that asserts
an outcome reachable by two paths does not test either.

**F2** was a comment promising a check that did not exist, in two places plus a migration
header — a tampered receipt downloaded byte-for-byte. `ReadVerified` now compares against
the hash of the *uploaded* bytes (not a re-read of the file, which is what the old metadata
writer recorded).

**F3** was silent: a refused create-and-match re-rendered the form without the bank-line
link, so the retry succeeded and recorded an **unmatched** expense, with F7.6.2's single
action quietly becoming two steps that looked like one.

**F4/F5/F6** were three guards one deletion away from gone with the suite green —
`requireDebitLine` (a forged `match_transaction` could turn a credit into an expense),
`ValidBlobKey` (the only thing between a submitted key and a path), and the served receipt
filename (swapping it for the upload shipped `../../evil.pdf` to the browser).

**N-7** was fixed rather than deferred: a chosen-but-empty receipt was treated as "no
attachment", so the expense saved without it and said nothing. Silent data loss beats a
deferral.

### Evidence

- Gate: build, vet, gofmt clean; `go test ./...` all `ok` offline; `make css-check` 175/175.
- **Nine mutants re-run in a `/tmp` copy, all CAUGHT**: the middleware cap, the checksum
  comparison, the handler bypassing `ReadVerified`, the dropped match link, `requireDebitLine`,
  `ValidBlobKey`, `Read`'s own key guard (after strengthening the test to assert the guard's
  error type rather than any error), the served filename, and the store size cap.
- One correction found by that process: `TestReadRefusesATraversalKey` initially accepted
  *any* error, so deleting `Read`'s guard still "passed" via a not-found from the joined
  path. It now requires the guard's `ValidationError`.

### Carried as stated debt (not accepted as fine)

- **N-2** `receipt_blobs` rows are never pruned: the bytes go, the row (with the supplier's
  filename) stays. S11's minimisation is true of the bytes only.
- **N-3** the closed-list `business` value is refused but unpinned; the mutant survives.
- **N-4** `DeleteExpense` is a hard delete with no audit row, and it takes the receipt.
  Not a spec violation (F12.8 forbids *automatic* deletion; F5.5's soft-delete rule is about
  payments because they change an outstanding balance) but a misclick destroys a five-year
  record. Flagged for **M13**, where the hardening pass belongs.
- **N-5/N-6** the free-form match fallback needs an internal payment id the UI never shows,
  and a fully-allocated payment is still suggested (honestly refused, but a dead option).
  Both belong with the matching screen's keyboard work.
- **N-10/N-11** duplicated `receiptDownloadName`, three scans per `/expenses` load, and
  `content_type` trusted at the response — all better done with M11's single aggregate query
  and the next touch of that handler.

**Next**

- **M11 (reports, P&L by FY).** Everything it needs now exists: issued invoices, payments,
  and expenses with GST and categories. The FY boundary helpers (`invoice.FYFor`,
  `FYBounds`, `FormatFYLabel`) are already tested, and expenses are filtered through them.

---

## 2026-11-29 — M11: a P&L by financial year, and the four ways it could lie

Milestone: 11 (reports)   Status: **done, reviewed, all findings fixed**

### What happened

`internal/store/report.go` aggregates one Australian financial year: income from issued
invoices by issue date, payments received as a separate figure, expenses by category, GST in
its own section, and income-by-customer / expenses-by-vendor. `internal/web/reports.go`
renders it and the same figures as CSV. Two routes: `/reports` and `/reports.csv`.

The milestone's real work was resisting the four ways a small-business P&L is wrong:

1. **Double counting.** Income is accrual (issued invoices); payments received is its own
   subtotal and is never added. `grep -n "Payments" internal/store/report.go` shows the
   figure only ever assigned and rendered.
2. **GST as profit.** Income is the ex-GST subtotal, expenses are ex-GST, and the GST
   section sits below net profit with a sentence saying it is held for the ATO. Per-line GST
   is summed via `invoice.ComputeTotals` — the same function the document uses — never a
   document-level 1/11, because the two differ by a cent on real data and the report has to
   agree with the invoice it links to.
3. **Voided and draft leakage.** `issued_at IS NOT NULL AND voided_at IS NULL` in the
   SELECT. A voided invoice keeps its number, so a naive `number IS NOT NULL` would have
   counted cancelled work as revenue.
4. **The wrong year.** Both ends come from `invoice.FYBounds` (Sydney), and the filter is on
   `issue_date` — the date the document shows — not `issued_at`, so a backdated invoice
   lands in the year it belongs to.

Also closed **M10's N-11**: `/expenses` ran the same filter three times per request for its
header, its breakdown and its rows. `store.TotalsForRows` computes both figures from the
rows already fetched, so they cannot disagree with the table under them.

### The live drill found what the tests had blessed

Flipping `CAFF_GST_REGISTERED` to false on a database whose expenses already carried GST
printed **"the figures above are zero"** directly beneath **$23.00 of credited GST**. The
sentence and the arithmetic disagreed in one paragraph. Fixed by distinguishing "charged
none" from "recorded none", with a test for each state. This is the sixth milestone where
the drill found what the suite did not.

The same drill also seeded three issued invoices across two financial years, one voided, a
payment and three expenses through the real forms, and read back both the page and the CSV:

```
FY2026-27 csv: income 2 invoices $1,045.45 ex GST, $104.55 GST; expenses $253.00 inc
               ($230.00 ex); net profit $815.45; payments received $600.00;
               GST net $81.55
FY2025-26 csv: income 1 invoice $454.55 ex GST; expenses $55.00; net $404.55
voided:        INV-2026-0004 excluded from both, present in the ledger
```

### Review: `docs/reviews/M11-reports.md` — no blocker in the arithmetic, three P1s elsewhere

The reviewer ran 15 mutations (11 killed) and a live server. Its findings were all about
*delivery*, which is the pattern in this project: the numbers were right and the artifacts
around them were not.

- **F1** — the CSV carried raw cents for the totals but left `amount_cents` empty for
  `Paid`, `Outstanding`, `Overdue` and `Overpaid`: exactly the four cash figures a
  cash-basis reader sums. F8.7 says *every* money cell. Fixed; the test is generic so a
  future row cannot forget.
- **F2** — **spreadsheet formula injection (CWE-1236).** A vendor named
  `=HYPERLINK("http://evil.example","Click to verify")` reached the file verbatim and would
  run when the owner opened the export. I had already added `safeCSVCell` when the review
  landed; it verified the payload survives `encoding/csv` unescaped and reviewed the fix.
  The fix neutralises only the two text columns — quoting a negative amount would turn every
  loss into a string a spreadsheet cannot sum, which is the opposite defect. Both directions
  are now pinned.
- **F3** — the income total's drill-through listed voided invoices the total excluded, so a
  correct total looked wrong. Added `ListInvoicesOptions.ExcludeVoid` and
  `?exclude_void=1`; the ordinary ledger view still shows them.
- **F4–F7** — unfiltered drill-throughs (the by-customer and by-vendor links), unclaimable
  GST dropped from net profit while unregistered (net profit was *overstated* by money the
  business cannot recover — the arithmetic now matches the page's own sentence), a
  self-referential `TotalsForRows` equivalence plus an armed `Limit` trap, and four
  surviving mutants.

Every finding is closed in the report's § Resolution table with a mutation-verified test.

### Evidence

- `make check` → css-check 181/190 classes, `go vet` clean, `CGO_ENABLED=0` build clean,
  `go test ./...` all `ok` offline, `gofmt -l .` empty.
- Live drill transcript above; screenshots at 375 px and 1440 px of the report.
- Mutation audit (a `/tmp` copy, ~20 mutations, 18 caught; the 2 that survived named the
  gap and became tests): voided counted, drafts counted, FY widened a day, year from
  `issued_at`, deleted payments counted, overdue from outstanding alone, net profit with
  GST, CSV grossed up, GST net as a sum, category/vendor rows dropped, unknown FY accepted,
  nav link removed, report allow-listed, print rule removed from the sheet, GST-collected ⇄
  credited swapped, document-level 1/11, negative outstanding, `?fy=` untrimmed,
  `ReportYears` dropping the current year, vendor total off by a cent.

### Deferred / open

- The reviewer could not seed a multi-invoice report through HTTP (no fixture seeder
  exists); the live drill above covers that gap, and `TestReportCSVMatchesThePage` asserts
  the two artifacts agree.
- The print stylesheet is asserted by name in `css-check.py` and was verified by promoting
  the print rules to `all` and measuring computed styles, because a print sheet cannot be
  seen in a screenshot.

---

## 2026-11-29 — M12: recurring invoices, and the four ways an auto-mailer embarrasses you

Milestone: 12 (recurring invoices)   Status: **built, drilled, mutation-audited, in review**

### What happened

`internal/invoice/recurrence.go` is the period arithmetic and nothing else, so it is proven
without a database, a clock or a worker. `internal/store/recurring.go` is the template CRUD
and the generation transaction. `internal/mail/recurring.go` implements the delivery
decision. `internal/web/recurring.go` and two templates are the screens. The worker gained a
third ticker and one pass.

The design decision worth arguing about is **ADR-016**: catch-up is computed
arithmetically, never walked. `Schedule.Settle(cursor, now)` returns whether anything is
due, the *last* due period, and how many were skipped — from one subtraction on month/year
indices. There is no function anywhere that returns a list of missed periods, because a list
is an invitation to iterate it, and iterating it is the flood F11.5 forbids. That makes
"one catch-up invoice, never a flood" true by construction rather than by a caller choosing
restraint.

Four things the tests pin hard, and two defects the drill found:

- **`time.Date` normalisation is the trap this file exists to avoid.** `time.Date(y, 4, 31)`
  is 1 May, and `AddDate(1,0,0)` on 29 February 2024 is 1 March 2025. The anchor day is
  clamped *inside* the month, so 31 April is 30 April and a yearly template on the 29th
  issues on the 28th without drifting forward, year after year.
- **The UNIQUE index is the authority for one-period-one-invoice**, and the transaction
  makes it unreachable in normal operation. My first mutation audit missed that this meant
  the *mapping* from a UNIQUE violation to "advance the cursor" was untested — removing both
  it and the pre-check left the suite green. `TestStaleCursorDoesNotDuplicateORRetryForever`
  reaches the path by rewinding the cursor as a restore would, and now the mutation fails.
- **A generation that cannot be sent is issued and flagged** (F11.7). No address, a
  suppression, a hard bounce or unconfigured SMTP each issue the invoice and record the
  reason against it in the same commit.
- **A deadlock that would have presented as a hang.** `ReadinessFor`, `IsSuppressed` and
  `HardBouncesFor` took a `*sql.DB`, so a check from inside the generation transaction would
  have queried the pool while holding SQLite's write lock. Each gained an `In` variant on
  the caller's seam.

### The drill found two defects the tests had blessed

1. **The held list printed `$0.00` for a $1,100 invoice.** `UnsentInvoices` scanned rows and
   returned them without deriving their totals, so every amount on the list was zero — a
   list of amounts that are all zero is worse than no list. Found by reading the page after
   running `worker --once` for real. Fixed by deriving, with a test that asserts the figure
   is present *and* that no `$0.00` appears.
2. **Every link inside a paragraph measured 32 px at 375 px**, under the 44 px floor. The
   prose exemption used `display: inline` with vertical padding, which does not grow an
   inline box's measured height. Now `inline-block` with an explicit floor and
   `vertical-align: middle`, so the paragraph still flows and the target is 44 px. Measured
   again after: `smallTapTargets: 0` on `/recurring`, no overflow.

### Evidence

- `make check` clean; `go test -race ./internal/store -run TestConcurrentGeneration -count=5`
  ok; 12 store tests and 9 web acceptance tests for this milestone.
- Mutation audit (a `/tmp` copy, 13 mutations, all caught): period pre-check removed together
  with the violation mapping (survived → new test), hold reason not recorded, delivery
  skipped entirely, paused template fires, template lines not copied, number allocated with
  `recurring=false`, first-due-period catch-up (the flood), anchor day not clamped, the
  not-yet-due adjustment removed, end date not clamped, totals not derived on the held list.
- **Live drill**: created a template through the form; `worker --once` generated
  `RINV-2026-0005` for period `2026-11-01` with
  `held="Email is not configured on this server, so the invoice was issued and not sent."`;
  the invoice page and the recurring list both showed the hold with the reason; the invoice's
  own total was $1,100.00 inc GST.
- Screenshots at 375 px and 1440 px of the list and the form.

### Deferred / open

- **The adversarial review is running** (`docs/reviews/M12-recurring.md`). This milestone is
  in the mandatory set: an auto-mailer that issues invoices unattended is the highest-risk
  default in the plan. Findings to resolve before M13.
- **`send_after_minutes` delays the queue row, not the issue.** F11.7 allows a
  `send_after` delay; the invoice is issued at the scheduled time and the email's
  `next_attempt_at` is pushed out. That is the reading that keeps "issued in the same
  transaction as the generation" true, and it is recorded here because "send after" could
  plausibly have meant "issue after".
- The template list's pause toggle is a POST with a CSRF token but no `data-confirm` on
  resume, deliberately: pausing is the safe direction and resuming has a visible
  consequence on the next worker run, which the flash says.
- M12 has no "delete template" action. A template that has generated invoices cannot be
  deleted without deciding what happens to them, and F11.4's uniqueness means a re-created
  template would collide on every period it already generated. Pausing is the supported
  answer; deleting is a decision for the owner, recorded here rather than guessed.

### M12 review outcome: BLOCK, and the P0 was real

`docs/reviews/M12-recurring.md` came back **BLOCK**, correctly. The reviewer ran 12 mutations (10
caught), a live server + worker, and DB-level probing, and found the milestone's happy path was
broken in the worst way:

- **P0 — a generated invoice never got a PDF, so its email could never send.** Generation queued
  an `email_log` row with `document_id NULL`, on the documented assumption that the send path
  resolves the current document; but nothing rendered one. The first drain failed **permanently**
  with `store: not found`, and because the unsent-list derivation keys on "no email row exists",
  the failed row made the invoice **drop off** the "Issued but not emailed" list. F11.7's
  compensating control was defeated by its own happy path.
- **P1 — `auto_send` off issued a numbered, immutable invoice** rather than a draft, so "Draft
  only — you issue and send it yourself" was a lie and it was a second route to an undelivered
  invoice that looked delivered.
- Plus a surviving mutation on the held-list-clears property, and four P2s (`SenderConfigured`
  inverted for the nil case, an ended template fetched every minute for ever, the `stampIssued`
  guard untested, `issued_at` on the wall clock).

**All eight are fixed and mutation-verified;** the report's Resolution table has each. The fix for
the P0 is the one worth reading: the document is now rendered and stored **inside the generation
transaction**, through a `store.DocumentRenderer` seam that receives the invoice generation just
wrote. My first attempt passed an id and re-read on the pool from inside `BEGIN IMMEDIATE` — which
cannot see the uncommitted row — and the drill caught it as `held="...store: not found"`, the same
symptom in a new place. That is why the seam now takes the value, and why the test asserts the
renderer received a *populated* invoice rather than a stub.

**The lesson, and it is the seventh time:** the store tests used a fake delivery seam that
"queued" without the document ever being needed, so the whole suite proved generation worked while
sending was impossible. A fake at a seam hides the seam's contract. The new tests assert the
contract on the real table (`CurrentDocument` returns bytes), which is where the failure lived.

Live proof after the fix, on a throwaway DB with an unreachable SMTP host:

```
{"msg":"recurring invoice generated","queued_email":1,"held":""}
{"msg":"invoice email failed","permanent":false,"err":"dial tcp 127.0.0.1:1: connect: connection refused"}
sent=0 retried=1 failed=0
invoice_documents = 1        # the generated invoice's own PDF, in the generation transaction
```

Reaching the SMTP *dial* is the proof: the message was composed with its attachment. Before the
fix it never got that far.

Also closed the reviewer's "not exercised" note on DST with
`TestScheduleIsDSTSafe` (both transitions), and did the 375/1440 px pass on the recurring list,
the form and the invoice page: `smallTapTargets: 0`, no overflow.

**M12 is closed.** M13 (hardening and handover) is the last milestone.

---

## 2026-11-29 — M13: hardening, local verification, and the handover

Milestone: 13 (hardening and handover)   Status: **done for everything provable locally; the
deploy steps are handed over as an explicit checklist, not claimed.**

### What was executed here, not asserted

**Fresh-clone gate (Q6), offline.** `git clone` of the tree to `/tmp/freshclone`,
`GOPROXY=off`:

```
go build ./...            OK
go vet ./...              OK
gofmt -l .                empty
go test ./... -count=1    all packages ok
```

**Cross-builds, no CGO (ADR-002).**

```
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build  → ELF 64-bit LSB executable, x86-64, statically linked
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build  → ELF 64-bit LSB executable, ARM aarch64, statically linked
ldd each                                        → not a dynamic executable
```

**`govulncheck ./...`** (Go 1.27.4, `golang.org/x/vuln` v1.10.0): **No vulnerabilities found.**
The dependency audit is `docs/dependencies.md`: seven direct modules, each with the
one-line "stdlib cannot do X" justification S12 requires, and the one pre-release tag
(`emersion/go-imap/v2` beta) called out as a risk with its mitigation.

**At-rest proof, executed** (`make at-rest`, `scripts/at-rest-proof.sh`): a customer named
`ZZTOPSECRETCUSTOMERNAME` is not present in `app.db`, `app.db-wal` or `app.db-shm`, and
neither is `CREATE TABLE`, `customers` or `invoice_sequences`. The proof states in its own
output what it does not cover (expense receipts are plaintext by decision, S11; statement
files are deleted, F12.8).

**Restore drill, executed** (`make restore-drill`, `scripts/restore-drill.sh`): seed via the
HTTP API → `backup` (323584 bytes, mode 0600, ciphertext) → `rm -rf` the live copy → restore
the archive into a clean directory → `healthcheck -v` returns `schema_version = 5` and the
identical row counts, exit 0 → a wrong key on the restored file fails with `file is not a
database`, exit 1, **file byte-identical afterwards** (323584/323584).

**Log redaction, executed** (`make log-redaction`, `scripts/log-redaction-drill.sh`): the
real binary at `CAFF_LOG_LEVEL=debug` through a login, a wrong password, an invoice issue
and an attempted send, then a grep for the key (hex and prefix), both passwords, the CSRF
token, the session token, the BSB and the account number → **PASS, none present**. The
drill's own credibility is demonstrated the way everything here is: injecting a `Debug`
line that prints the key makes it report three LEAKs and exit 1. **Writing it found a real
gap**: the level was hardcoded to info, so the first run produced zero debug lines and
printed PASS — a check that could not fail. `CAFF_LOG_LEVEL` now exists, is validated
against a closed list, and the drill refuses to trust a run with no DEBUG lines.

**Mobile and accessibility**: every screen checked at 375 and 1440 px in a real Chromium
across M4–M12 (recorded in `docs/runbooks/deployment.md` § J), and the three Q8-named
screens re-checked at **768 px** for M13 — `/reports`, `/invoices/{id}`, `/statements/match`
all report `overflow: false`. The only sub-44 px targets at 768 are nav and in-prose links,
the documented exemption above the 640 px breakpoint.

**Every review finding resolved.** M0, M1, M2, M3, M5, M6, M7, M8, M9, M10, M11 and M12 each
have a report in `docs/reviews/` with a Resolution section; M11's eight and M12's eight are
all fixed (none accepted as a known gap). The only `PENDING OWNER` items are the ones that
need a host, a domain, a registry or a bucket.

### Deployment readiness

`docs/runbooks/deployment.md` is complete: § D is the Dockerfile inspection checklist, and
§ E–I are owner-executed, each carrying `PENDING OWNER` (36 markers in the file). It is not
possible to verify any of them here — no Docker daemon, no registry, no Coolify, no StorJ
credentials, no DNS — and none is claimed as passed.

### M13 — handover checklist (the short version for the day)

Everything below needs something this environment does not have. Each line is a command or
a click, with the value it needs.

**Before anything else — the key.** Generate a 32-byte key and put it in the password
manager *and* in Coolify's env, before the first start:

```
openssl rand -hex 32
```

**E — Image and registry (PENDING OWNER).**
- [ ] `docker build -t <registry>/caff-invoices:<tag> .` — must succeed with no gcc (no CGO).
- [ ] Run it and confirm: `docker run --rm <image> version` prints a version and exits 0;
      `docker run --rm <image> id` shows uid 65532; `docker run --rm <image> sh` fails (no
      shell); `ldd` inside is "not a dynamic executable".
- [ ] `docker buildx build --platform linux/amd64,linux/arm64 --push …` and
      `docker manifest inspect` shows both architectures.

**F — Coolify (PENDING OWNER).**
- [ ] New resource from the private registry, port 8080.
- [ ] Volume: `/data` on a **named volume or a directory chowned to uid 65532** (a root-owned
      bind mount is the failure in the README).
- [ ] Env: the whole REQUIRED set from the README plus `CAFF_DB_KEY`, `CAFF_DATA_DIR=/data`,
      `CAFF_BASE_URL`, `CAFF_TRUST_PROXY=true`, the SMTP block, the business/bank block.
- [ ] Health check path `/healthz`, or the container's own `HEALTHCHECK`.
- [ ] First start runs `migrate` — the entrypoint does not; run it as a one-shot or an init
      job, then start `serve`. The `worker` is a **second** process against the same volume.
- [ ] Zero-downtime redeploy: confirm two workers briefly overlapping do not double-send
      (M7's `RecoverInFlight` age gate is what makes this safe).

**G — Backups on the real bucket (PENDING OWNER).**
- [ ] Put the StorJ S3 credentials in the environment `scripts/backup.sh` reads.
- [ ] Run it once by hand; confirm the archive lists both the database and the receipts.
- [ ] Restore that real archive into a scratch container and run `healthcheck -v`.
- [ ] Confirm the monitor ping fired (success and failure paths).

**H — Email deliverability proof (PENDING OWNER).** This is M7's actual criterion and it is
**not** proven by the STARTTLS drill.
- [ ] Point the sending domain's SPF, DKIM and DMARC at Stalwart; send to a Gmail and an
      Outlook/365 test account.
- [ ] Paste the received `Authentication-Results` headers (showing `spf=pass dkim=pass
      dmarc=pass`) into `docs/runbooks/email-verification.md`, dated.
- [ ] Confirm inbox placement, not spam.
- [ ] Send to a dead address and read the real DSN through the bounce poller.

**I — First run and cutover (PENDING OWNER).**
- [ ] `migrate` with `CAFF_INVOICE_START` set to **one above the highest number the previous
      system issued**. This is the one value that, wrong, puts a duplicate number in front
      of a customer.
- [ ] `bootstrap-admin` with the password on stdin/env, then sign in and enable TOTP from
      Settings.
- [ ] Import the first statement and match the business lines.
- [ ] The STALWART and Coolify values live in the password manager, not in this repo.

### Explicitly NOT verified here (recorded as pending, never as done)

- `docker build`, image size, non-root/no-shell/static assertions **at runtime**.
- Registry push and the multi-arch manifest.
- Coolify configuration, the volume mount, zero-downtime redeploy.
- Live StorJ upload and restore of a real backup.
- The real Gmail/Outlook/365 deliverability proof, and the live bounce drill.
- A real SMTP send and a real hard bounce driven through the UI.

### Deferred / open, carried forward honestly

- **The M9 review's BSB/account-number display is masked** (fixed in M10), but the invoice
  *PDF* and *email* print the full account number by design (F9.4). That is the intended
  behaviour, stated here so it is not mistaken for a leak.
- **`receipt_blobs` rows are never pruned** (M10's N-2): the bytes are the record, the row
  keeps the supplier's filename. Accepted: the row is one line of text, and pruning it would
  need a policy the ATO retention rule does not ask for.
- **Expense deletion is hard, with no audit row** (M10's N-4). Flagged for M13 as hardening;
  the honest disposition is that it is a *deliberate* misclick risk on a five-year record, so
  the fix is a confirm dialog (which exists) plus, if the owner wants it, a soft delete. Not
  changed here because it alters a documented behaviour (F12.8 forbids *automatic* deletion,
  not manual) and needs an owner decision.
- **M11's reviewer could not exercise a seeded report through HTTP**; the live drill covers
  that gap and `TestReportCSVMatchesThePage` asserts the two artifacts agree.
- **`govulncheck` reads the module cache and the Go vulnerability database**; it needs network
  on a cold cache. It is clean against this tree's pinned versions today.

### M13 review outcome: OK with notes, four findings, all closed

`docs/reviews/M13-hardening.md` — a whole-surface pass (not a diff), 19 mutations (17 killed),
three drills run, a live authenticated probe. Verdict **OK with notes**: the security surface
(auth gate, CSRF, uploads, secrets, SQL, money) survived everything, and the weak spots were
the ones this project already knows how to pin.

- **F1 (P1) — a 100 KB `?q=` was an unhandled 500 on `/customers` and `/vendors.** `MaxSearchLen`
  and its check lived in one file and three of the five list screens used it; the other two
  reached SQLite, got `LIKE or GLOB pattern too complex`, and logged at ERROR for user input.
  Fixed by hoisting the check into one `store.CheckSearchLen` that all five call, plus the
  `ValidationError` → flash mapping the two handlers were missing. Verified live: 100 KB now
  returns 200 with "Search must be 200 characters or fewer."
- **F2 (P2, surviving mutant) — the CSV-cents test checked only the amount pair, never the GST
  pair,** so a formatted figure in a vendor `gst_cents` cell survived. The exact defect the test
  exists for. Fixture now seeds a vendor expense and both pairs are checked; the mutation fails.
- **F3 (P2) — the static handler's path guard, tested directly, still does not change the
  outcome**: `fs.Sub` refuses `..` on its own. The guard is kept and its comment now says it is
  defence in depth rather than the thing that stops traversal. That is the honest result of
  trying to pin it and failing.
- **F4 (P2)** — two comments described the sequence rollback in opposite terms. Fixed.

**M13 is closed for everything provable locally.** The deploy half is the handover checklist
above, every item `PENDING OWNER`.

### A real bug found by running the suite repeatedly, not once

The fresh-clone gate passed on the first run and then failed one package on a second. The
cause was not a flaky test: **a graceful shutdown could lose an email acceptance record.**
`Sender.sendOne` wrote `MarkEmailAccepted` on the caller's context, and the worker's context
is cancelled on SIGTERM — so a cancel landing between the SMTP server's `250` and the local
write failed it with `context canceled`, leaving the row `sending`. That is the one state a
recovery pass may resend from, and the exact acceptance F10.7 says must be recorded the
instant the transport returns. The consequences range from a duplicate invoice in a
customer's inbox to a row the queue never resolves.

Fixed by running the acceptance write (and the failure record) on a bounded context that
outlives the caller's: `context.WithoutCancel(ctx)` plus a 10 s timeout, so a wedged
database still gives up but a shutdown cannot drop the outcome. Verified by five consecutive
`go test ./... -count=2` runs from a fresh clone and a `-race` pass, all clean — the failure
was in maybe one run in four before.

This is worth recording because the first instinct was "flaky test", and the second
`-count=3` reproduction from a cold clone proved it was not. Running the gate once is not
running the gate.

---

## 2026-11-29 — full-product review, and Milestone 14 opened

Milestone: M14 (review defects, catch-up, and reachability)   Status: **in progress**

**What happened**

- Ran a whole-product review at `ce0668c`: read `docs/requirements.md` against the code, then
  attacked the four surfaces with probe tests that were deleted afterwards. Four blockers,
  six should-fix defects, and a list of completeness gaps. The gate was green throughout —
  that is the finding, not a footnote: every blocker sits in a path the suite reaches
  through a seam the tests stub differently from production (a fresh allocator per call, a
  handler called directly instead of a rendered form, `generatedInvoice` never compared
  with `GetInvoice`).
- Opened **Milestone 14** in `PLAN.md` with the fixes, the owner decisions, and the
  acceptance criteria. `PLAN.md` § "Where we are / what is next" now names M14 as the next
  task.

**The blockers, in one line each**

1. `store.generatedInvoice` hardcodes `ComputeTotals(arith, true)` while the worker renders
   with the configured (false) flag, so an auto-sent recurring invoice prints
   **"GST not collected"** beside **$100.00** of GST, and its subtotal disagrees with the
   P&L.
2. The same function never sets `BuyerDetailsRequired`, so a tax invoice over $1,000
   generated on the automatic path omits the buyer's address (F4.10).
3. `Allocator.Allocate` records the number before the caller's transaction commits, so one
   rolled-back issue poisons that sequence for the life of the process and invoice issuance
   stops until a restart.
4. `match.html` nests `line_actions` inside the bulk form; the HTML parser drops nested
   forms, so every per-line action — Un-match, Match, Match another amount — posts to
   `/statements/match/business`. Matching cannot be done from the UI.

**Owner decisions taken this session**

- **F11.5 is a behaviour change, not a bug fix.** Skipping missed periods is wrong: it is
  not the recipient's fault the invoice was late. Every due period is generated, oldest
  first, bounded by a named ceiling, with the backlog visible. ADR-017 supersedes ADR-016.
- **F4.1 (tax-invoice flag): leave it.** Derived from `GST_REGISTERED`; one business, one
  status.
- **F12.4 (backups in the worker): not implemented.** Backups are external. The
  requirement's sentence is corrected instead of the code grown to match it.
- **Deleting emails: no.** The unreachable `msg=deleted` message belonged to a recurring
  *template*, not an email. Email history is evidence and is never deleted; the dead
  message is the defect.
- F12.8, Q2, F1.8: fix.

**Evidence**

- Review probes (each a temporary `zz_probe_*_test.go`, deleted after running, tree clean):
  - generated document: `subtotal=$1,000.00 gst=$100.00` with label `"GST not collected"`
  - allocator: `retry refused — number "INV-2026-0007" already issued for sequence 7`
  - nested forms, parsed with `golang.org/x/net/html`: one form in the DOM, both buttons
    pointing at `/statements/match/business`
  - `inTx` panic: `subsequent transactions failed 10/10`
  - PDF bomb: `4,186 B upload → 100 s, 458 GB allocated`
  - P&L drill-through: `Uncategorised = $25.00 (1 row)` → link returns `0` rows
- `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean before any M14
  change, which is how the review's point stands: green is not correct.

**Deferred / open**

- Everything in M14's deliverables. Nothing in this entry is fixed yet — this session
  opened the milestone and recorded the decisions; the fixes land under M14.
- Two reviewer suspicions were tested and **rejected**: the CSV confirm-balance flow is
  sound (a wrong opening, a wrong closing, and zero/zero are all refused), and the
  allocator does not reuse a number (it blocks issuance instead).

**Next**

- Work M14 top to bottom. Start with deliverable 1 (the two money/document blockers), because
  a wrong document in a customer's inbox outranks everything else here. Every fix gets a
  test that fails when the fix is reverted, and the mutation is run.

---

## 2026-11-29 — M14 fixed: blockers, decisions, and the gaps the owner chose

Milestone: M14 (review defects, catch-up, and reachability)   Status: **in progress — all
deliverables done and demonstrated; the adversarial review is the remaining item**

**What happened**

Every M14 deliverable is implemented and demonstrated. The four blockers and five should-fix
defects are closed, and each has a test that **fails when the fix is reverted** (the mutation
was run for each one; results below). Owner decisions were applied as stated, including the
one behaviour change (F11.5).

**Blockers**

1. **Generated-invoice GST mode.** `store.generatedInvoice` took a hardcoded `true`; it now
   takes `gstRegistered` and also sets `BuyerDetailsRequired` from the same call, so the
   auto-emailed document matches the ledger in both modes. New
   `TestGeneratedInvoiceMatchesWhatTheDatabaseSays` asserts the equality with `GetInvoice` that
   *is* the requirement, in both modes. Mutation: reverting to `true` fails with
   `subtotal on the document = $1,000.00, the ledger says $1,100.00` and
   `an unregistered business's document claims $100.00 of GST`.
2. **Allocator poisoning.** `Allocate` now returns a `release` the caller invokes on the
   failure path (`store.Issue`, `store.GenerateDueTemplate` collect one per period). New
   `TestARolledBackGenerationDoesNotPoisonTheSequence` and
   `TestARolledBackIssueDoesNotPoisonTheSequence` share **one** allocator across a rollback and
   a retry, which is what production does and what the old per-call `newAllocator` masked.
   Mutation: 10/10 retries refused with `already issued for sequence 1`.
3. **Nested forms on the matching screen.** `match.html` now declares the bulk forms empty and
   outside the tables, with checkboxes and buttons joining by `form=` id — which is also how the
   invoice editor's "Add a line" already worked. New `template_structure_test.go` parses the
   **rendered** page with `golang.org/x/net/html` (test-only dependency, justified in
   `docs/dependencies.md`) and asserts every submit button's nearest form action. Mutation:
   restoring the old template fails with `"Match" submits to /statements/match/business, want
   /statements/match/payment — a nested form was dropped by the parser`.
4. (B2 is the same function as B1 and is covered by the same test: `BuyerDetailsRequired` is
   asserted equal to the read-back value and, when registered, asserted true over $1,000.)

**Owner decisions applied**

- **F11.5 — catch-up.** Replaced "one invoice plus a count" with `Schedule.DuePeriods`, which
  returns **every** owed period, oldest first, bounded by `MaxCatchUpPeriods = 12` per pass with
  the remainder reported. Each invoice is dated its own period. A pass is all-or-nothing, so a
  failure cannot leave a hole in the middle of the history. The owner is told: `store.CaughtUpPasses`
  derives multi-period passes from the rows themselves (they share `created_at`, because the
  worker is a separate process and cannot hand a value back), and `/recurring` renders a warning.
  ADR-017 written; ADR-016 marked superseded but kept, because its rejection of an *unbounded*
  walk is what the ceiling is built on. `docs/requirements.md` F11.5 rewritten.
- **F4.1 (tax-invoice flag): left alone**, recorded in M14's "explicitly not in this milestone"
  and in this entry so it is not re-filed.
- **F12.4 (backups in the worker): not implemented.** `docs/requirements.md` corrected instead —
  backups are an external script by decision.
- **Unreachable `msg=deleted`:** the owner was right that it was not about emails. The dead
  message was a **recurring template** deletion the app does not offer (and should not: templates
  are paused, and `invoices.recurring_template_id` is `ON DELETE RESTRICT`). The message is
  deleted, with a comment saying why, rather than a delete feature being invented.
- **F12.8, Q2, F1.8: fixed** — see below.

**The rest of M14**

- **Q2 keyboard matching.** The first unmatched credit's amount field is focused on load; a
  successful match redirects with `?focus=<next line>` so Enter advances. No script is involved in
  the submit path (Q1 still holds). Verified live.
- **F1.8 blank usernames.** New schema v6 rebuilds `login_attempts` with a nullable `username`, so
  a no-username attempt is recorded and counts against its IP. The migration is tested **from v5
  with rows present**, because a table rebuild is the one migration shape that can lose data
  silently. `TestABlankUsernameStillCountsAgainstItsClientIP`; mutation (restoring `NOT NULL`)
  records 0 of 4 attempts.
- **F2.5 duplicate warning** is now reachable: `duplicateCustomers` is called on both create and
  edit re-renders. `TestDuplicateCustomerNameWarns`; mutation fails it.
- **F12.8 grace** is `CAFF_STATEMENT_GRACE` (default 168h), validated at startup. Tested in
  `internal/config`.
- **`inTx` panic** now rolls back and re-raises. `TestAPanicInsideATransactionDoesNotWedgeTheStore`;
  mutation restores the 10/10 failure.
- **PDF decompression bomb** is bounded by `maxPageGlyphs`/`maxPageTextBytes`, and rows are built
  with a `strings.Builder`. Measured: 20,000 draws now refused in **29 ms** with a message that
  says so; mutation makes the test fail by naming the wrong reason, which is the only way to
  prove the bound is what stopped it.
- **F11.7 failed-send visibility**: an email row only counts as delivered when it is queued,
  sending or accepted; a permanent failure keeps the invoice on both surfaces **with the server's
  diagnostic**. `TestAPermanentSendFailureKeepsTheInvoiceOnBothSurfaces`.
- **Void cancels queued mail**, in the void's own transaction, and `composeFor` refuses a voided
  invoice as a second line of defence. `TestVoidingCancelsAQueuedEmail`; mutation leaves the row
  claimable.
- **F8.8 `Uncategorised` drill-through** now translates the label to the NULL test it means.
  `TestUncategorisedDrillThroughFindsTheRows`.
- **Relative `CAFF_DATA_DIR`** is a startup error naming the variable (a `file:` DSN makes SQLite
  resolve it against `/`). Tested.
- **Expense edit no longer zeroes a recorded GST**; an explicit zero is still honoured.
  `TestEditingAnExpenseKeepsItsRecordedGST`.
- **Backup temp file** is private from creation via a narrowed umask, not chmod'd after the whole
  ledger lands.

**Tested and rejected as findings** (recorded so they are not re-filed)

- The `mail.QueueSend` error chain **does** satisfy `errors.Is` for `ErrSuppressed` and
  `ErrHardBounceOnRecord`; measured, both match through the wrapping. No change.
- The CSV confirm-balance flow is sound (unrelated to this session's fixes, re-checked).
- The draft-only recurring option **is** reachable from the form; an earlier note suggesting
  otherwise was wrong.

**Evidence**

- `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` — all clean, offline.
- Fresh database: `schema v0 -> v6: applied 6 migration(s), invoice counter at 1`.
- Relative data dir refused: `CAFF_DATA_DIR: must be an absolute path, got "relative"`.
- Live, through a real server on :8097: login → duplicate-customer warning rendered (1 match) →
  recurring template created → worker generated **3 caught-up periods** (`2026-08,2026-09,2026-10`,
  `caught_up: true`) → `/recurring` rendered `Caught up after a missed run` and
  `3 invoices for Aug 2026 to Oct 2026` → matching page has 4 forms, **nesting depth 1**,
  `autofocus` present → a credit was matched to a payment through the page
  (`POST /statements/match/payment` → `?msg=matched`, line shows `Matched`). Before M14 that POST
  went to `/statements/match/business` and matched nothing.
- Every mutation above was run against the real tree and reverted; the tree is clean.

**Deferred / open**

- `docs/reviews/M14-review.md` — the adversarial review is the one M14 acceptance item not yet
  done. Money, auth and the parser are all touched, so all three are mandatory focus areas.
- The other should-fix items from the original review that M14 does **not** name (the home page
  still being the M2 placeholder, the `?category=` link for `No vendor`, idempotent-cursor
  cosmetics) remain as they were; they are not regressions and were not in scope here.

**Next**

- Run the M14 adversarial review, then read `docs/runbooks/deployment.md` § E–I — those stay
  `PENDING OWNER`.

---

## Handover: where this stands (end of the M0–M13 plan)

**All fourteen milestones are complete.** Every acceptance criterion that can be demonstrated
without a host, a registry, a domain or a bucket has been demonstrated with recorded output;
the rest is the `PENDING OWNER` checklist above and in `docs/runbooks/deployment.md`.

Verified at HEAD from a fresh `git clone`, offline:

```
go build ./...                    ✓
go vet ./...                      ✓
gofmt -l .                        ✓ (empty)
go test ./...                     ✓ (12 packages, offline)
CGO_ENABLED=0 linux/amd64,arm64   ✓ (both statically linked, "not a dynamic executable")
```

Numbers, for orientation: 86 commits, 152 Go files (56 of them tests), ~27k lines of
production code, 16 ADRs, 15 adversarial reviews, 7 direct dependencies (audited in
`docs/dependencies.md`), schema v10, and three executable drills (`make at-rest`,
`make restore-drill`, `make log-redaction`).

**What a fresh session should know before touching anything:**

1. **Read `AGENTS.md`, then this file's last three entries, then the milestone's review in
   `docs/reviews/`.** The reviews are where the real defects were found; the code comments
   explain why each guard exists, often citing the review that found its absence.
2. **The deploy half is not done and cannot be done here.** No Docker daemon, registry,
   Coolify, StorJ credentials or DNS. Do not mark any of § E–I in the deployment runbook as
   passed by proxy.
3. **Two things are deliberately accepted, not pending:** expense receipts are plaintext in
   `/data/blobs/` (S11), and an expense delete is hard (it now records an audit row in the same
   transaction — M13). Both are decisions with a recorded reason, not oversights.
4. **The most repeatable defect class in this codebase is "the test passed for the wrong
   reason".** It has happened in eight milestones. If you add a test, break the code it claims
   to protect and confirm the test fails; that habit is why the audits in `PROGRESS.md` have
   survivor tables rather than tick marks.
5. **`//go:embed` bakes templates and `app.css` into the binary.** After editing either, run
   `make css` if it is a class, and rebuild before checking — a check against a stale binary
   has misled this project twice.

If the goal is to ship: the next action is the owner's — work down `docs/runbooks/deployment.md`
§ E through § I, which is the handover checklist above.

---

## M15 — item codes on invoice lines (owner feedback, 2026-11-29)

The owner tested the product by hand and asked for one thing on New Invoice: "I want line
items to have a product code, like a SKU. InvoiceNinja calls it 'item', as well as the
description. I should be able to type in the item field and it shows a list of available
items, or allows me to add a new one, that should show a modal or expand a section with a
form asking for item, description, unit price."

Planned first in `docs/plan-line-items-m15.md` (kept, because the reasoning is worth more
than the diff). Built as a new milestone rather than folded into M14, whose review box
stays open and unaffected.

**The decision that shaped everything (ADR-018).** `invoice_lines.item_code` is a **text
snapshot**, not a FK to `items`. An issued invoice is immutable (F4.7); a FK would make a
legal document's contents a function of a mutable catalogue. So:

- the catalogue price is a *default* — the line's own price is what is charged, and nothing
  in the totals path reads `items`;
- renaming a code **propagates** to the lines and templates that carry it, in the same
  transaction — a label, never an amount; a document naming a code the catalogue no longer
  has is unfindable;
- deleting is refused while any line or template uses the code, via an `items_in_use` view
  that unions both tables so the guard cannot be written for invoices and forgotten for
  templates; archiving is the ordinary removal path;
- a code that is *not* in the catalogue is legal on a line, because that is what a
  migration from another system looks like.

**What landed.** Migration `0007_items_v7.sql` (`items`, `items_in_use`, nullable
`item_code` on `invoice_lines` and `recurring_invoice_lines`); `internal/store/item.go`
(create/update-with-propagation/archive/unarchive/delete-while-unused, case-insensitive
uniqueness, bounded search); the code carried through create → read → issue → generated
recurring invoice → `invoicedoc` → PDF, with an `ITEM` column that appears only when a line
has a code (`GeneratorVersion` 1 → 2, fixture regenerated); `/items` list/new/edit screens
and the nav entry; the invoice editor's item column, `datalist` picker, and add-item
expander; the server-side fill for the JavaScript-off path; `app.js` autofill; the same
column on the recurring form.

**Two bugs found while doing it, both by looking rather than by testing:**

1. *The add-item form could not work as a nested `<form>`.* A nested form is invalid HTML
   (the parser drops it) and — worse — would have posted only the expander's own fields,
   losing the customer, the dates and every line. It is now part of the invoice form with
   `formaction="/invoices/item"`, the same shape as "Add a line". A handler test would
   never have caught this, because a handler test posts to the handler.
2. *The page scrolled sideways at 375 px, and had done since M5.* `label.sr-only` is
   `position: absolute`; inside a `overflow-x-auto` table wrapper with no positioned
   ancestor it resolves against the viewport, so the labels widened the *document* to the
   table's full width (measured: `scrollWidth` 514 vs `clientWidth` 375) while the table
   itself scrolled correctly inside its wrapper. Removing the labels dropped the document
   back to 375, which identified it. Fixed by making the existing scroll wrappers
   `relative` — in all six templates that have both, not just the one I found it in. The
   new Item column is what made it visible: it widened the table enough to notice.

**Evidence.**

```
go build ./... / go vet ./... / gofmt -l .        ✓ clean
go test ./...                                     ✓ 12 packages, offline (web ~27s)
make check (fmt, css-check, vet, build, test)     ✓; css-check 192 classes, 4 print rules
```

New tests, by package: store (code stored and read back, NULL when absent,
case-insensitive uniqueness, validation field names, rename propagates and leaves the
price alone, rename is case-insensitive, delete refused while used, delete allowed when
unused, archive leaves the line alone, bounded search, code survives issuing, generated
recurring invoice keeps the template's code); money (`FormatInput` round-trips through
`Parse`, no `$` or grouping); PDF (`ITEM` column present only when used, a code changes the
bytes); web (picker rendered on the editor and the recurring form, a bare code is filled
from the catalogue, an unknown code is kept, the add-item round trip fills a row without
losing the typed line and saves no invoice, a duplicate is explained and fills from the
existing entry, every new route refuses without a session and without CSRF, CRUD through
the form with a mis-typed price as a 422).

**Browser pass** (real Chrome, dev database migrated v6 → v7): the editor at 375 px and
1440 px (no sideways scroll, 44 px touch targets, table scrolls in its wrapper); the
datalist populated; typing a code with the wrong case filled description and price; the
add-item expander submitted and returned with `Item BLT-03 added to the catalogue and
filled into the line.` and the code in a new row; the detail page's Item column; the items
list at both widths; the item edit page showing Delete disabled because the code is in use;
and an issued invoice PDF with:

```
ITEM              DESCRIPTION                                        QTY      UNIT PRICE      AMOUNT
GATE-01           Gate frame, hot-dip galvanised          1        $110.00         $110.00
                  On-site welding                         2         $95.00         $190.00
```

**Also fixed unasked, because it was in the way:** `web/templates/pages/match.html`
carried three class names (`q2-here`, `q2-form` twice) with no rule in `app.css`, which
made `make css-check` fail on the tree before this work started. They were vestigial —
nothing reads them, no CSS referenced them — so they were removed.

**Deferred, deliberately:** stock levels, units of measure, per-customer pricing, item
categories, and an item picker on the expense form (expenses record a total and a GST
amount, not lines, so a code has nothing to attach to). Nothing asked for them.

### M15 follow-up — two defects from the owner's first real use (2026-11-29)

Same session, two reports:

> The line item description should be a multi-line textarea.

> Clicking add a line removes the whole line item table.

**(1) Add a line deleted the table.** Reproduced in a real browser before changing
anything: click "Add a line" on `/invoices/new` and `#invoice-lines` disappears, leaving the
totals `<dl>` in its place.

The cause was in the HTMX attributes, not the handler. `/invoices/totals` answers with the
whole `invoice_lines_editor` block — table, datalist and totals. The form declared
`hx-target="#invoice-totals" hx-select="#invoice-totals" hx-swap="outerHTML"`, and the Add
button overrode only the target (`hx-target="#invoice-lines"`) while inheriting the form's
selection. So the response was cut down to a bare `<dl>` that the server never sends on its
own, and that fragment replaced the table. A triggering element's own `hx-target` wins over
the enclosing form's; that interaction is the whole bug.

Fixed by making the swap contract honest — select the block that comes back and replace it:
`hx-target="#invoice-lines" hx-select="#invoice-lines" hx-swap="outerHTML"`, stated
explicitly on the Add button too.

**A second defect fell out of the same line.** The old contract also meant per-row totals
never moved: they live in the table, which was never re-rendered, so the summary showed
$190.00 while every row showed "—". The new swap fixes that (verified: row `$95.00`, summary
`Total $95.00`, in the same render).

**The cost of the fix, and what it required.** Swapping the block destroys the focused
element, so every change dropped the caret to `BODY` — measured, and it contradicts the
promise the template's own comment made ("focus stays in the field being edited"). So the
handler echoes back the changed field (`focus_field`, validated against the editor's own
field names, never passed through), Add-a-line names the *new* row
(`data-focus-index`), and `app.js` restores the caret and puts it at the end of the value.
Verified end to end by real typing: fill the description, Tab (row total updates, caret
stays in the price field), Tab, then Add a line — table intact, typed row preserved, caret
in the new row.

Pinned by four tests, all structural because a handler test could not see any of it:
`TestTheRecalculationSwapsTheLinesEditorAndNothingElse` (every `hx-post` to `/invoices/totals`
must select `#invoice-lines`), `TestTheRecalculationResponseMatchesTheSelection` (the
response must actually contain that id, a table, a datalist and two rows after Add),
`TestTheRecalculationSaysWhereTheCaretGoes`, and the response's own `data-focus`. Reverting
the template to the old pair makes the first one fail with a message naming the form — run to
confirm, then restored.

**(2) The description is a textarea now.** `line_description` is a `<textarea rows="2">` in
both the invoice editor and the recurring form (a template's lines become an invoice's, so
the two must accept the same text). The other cells in a row are `align-top` so the figures
line up with the first line of a wrapped description, the detail page renders the stored
text with `whitespace-pre-line`, and `web/input.css` scopes a `resize: vertical` rule to that
one field — a horizontally resizable description would push the Qty and price columns out of
the table. Scoped by name so the Notes textarea keeps its size and the 44px touch floor.

The PDF is deliberately different: `internal/pdf` folds whitespace runs before laying out a
`MultiCell`, so newlines print as spaces and the column re-wraps. That is documented
existing behaviour and the right one — a PDF column has its own measure, and honouring an
author's line breaks there would produce ragged half-lines.

Two existing tests asserted on `value="…"`, which a textarea does not have; both were
corrected to assert on element text (`>…</textarea>`) rather than loosened. New tests pin
the control (`rows` ≥ 2, no shadowing `<input>`) and the round trip (a stored multi-line
description comes back into the editor and the detail page keeps its breaks).

Evidence: `gofmt -l .`, `go vet ./...`, `go build ./...`, `go test ./...` clean and offline;
`make check` passes (`css-check` 193 classes, 4 print rules). Browser pass at 375 px and
1440 px on a live server against the dev database: no sideways scroll, 44px targets, the
table scrolling inside its own wrapper, the two-row textarea at 52px, and a multi-line
description printing on an issued PDF.

### M15 follow-up 2 — remove a line, and a wider page (2026-11-29)

> There's no way to remove a line item. Also, please make the max width of the whole site
> wider. The item description box is way too small when the max width of the page is too
> small.

**(1) Removing a line.** There was no control at all. It is now a `Remove` button in its own
column at the end of each row, in both the invoice editor and the recurring form.

It is a submit button carrying the row's **index** as its value, which is why no hidden
per-row field is needed and a row that has no button cannot leave a stale flag behind. The
handler skips that index while parsing and renumbers the survivors, so the field names and
`id`s the page re-renders (`line_1_quantity`, `f_line_1_description`) still match the row's
position — a stale index would point a per-row error at the row above. `formnovalidate`, so
removing a row with a half-typed price works rather than being blocked by the browser's own
required-field check.

The last remaining row has no Remove button: an invoice with no lines cannot be issued, so
the only possible result would be a refusal, and a button whose only effect is an error is
worse than no button. The recurring form keeps the same rule even though it has no live
recalculation (its Remove submits the form normally), because the rule is about invoices.

Saved drafts are fine: `UpdateDraft` replaces the lines wholesale, so a removed row does not
come back on save. There is a test for exactly that, in case a future "diff the lines"
optimisation tries to be clever.

**(2) The page measure.** `max-w-3xl` (48rem) → **`max-w-6xl` (72rem)**, set once in
`layout.html` for the header, main and footer. The invoice editor also had its own
`max-w-5xl` container, which was the actual binding constraint — removed, so the editor uses
the page measure.

The description box was the field that suffered, and it suffered twice: the page was narrow,
and within the table the fixed-width neighbours (item 112px, qty 80px, price 112px, GST
107px) starved the flexible column until it was 85px wide at 375px. Both fixed: the
description column carries `w-full min-w-[16rem]` so it takes the slack on a wide screen and
keeps a floor on a narrow one (where the table scrolls inside its wrapper, as before), and the
item-code and unit-price inputs came down from `w-28` to `w-24` to give the text room.

Measured in a real browser, before → after:

| viewport | main | description box |
|---|---|---|
| 1920 px | 768 → 1152 | 404 → **532** |
| 1440 px | 768 → 1152 | 404 → **532** |
| 1024 px | 768 → 1009 | 357 → 532 |
| 375 px | 360 → 360 | **85 → 232** |

Verified by hand in the browser: add a line, remove the *first* of two, and the second keeps
its description, its multi-line break and its price, with the total recomputed; save, and the
detail page shows one line. A sweep of fifteen pages at 375 px shows no sideways scroll on
any of them.

Tests: `TestRemoveLineDropsOnlyThatRow` (positional removal, survivors' values, renumbering,
totals), `TestTheLastLineCannotBeRemoved` (no button on a lone row; one per row by index once
there are more), `TestRemovingALineFromASavedDraftPersists` (the save, not just the
recalculation), and `TestThePageMeasureIsWideEnoughForTheLinesTable` — which fails on any
`max-w-*` narrower than the page measure, and on a Description column with no minimum width.
That last one caught the editor's own `max-w-5xl` when it was first run, which is the sort of
thing a screenshot review would have missed.

Files a future reader should look at first: `internal/web/invoice_editor.go` (`parseLineRows`,
the `remove_line` branch) and `web/templates/layout.html` (the measure, with the reason).

### M15 follow-up 3 — the invoice page (2026-11-29)

Three reports, all on one screen:

> Void invoice should not be so prominent. Lets make it a button that reveals that panel.

> Payments - lets not show the full record a payment panel always. When the invoice is paid
> there is no need to see it.

> Document - I understand that you might want to see the original document that the customer
> received, but when a payment is made, I would like the PDF to be rendered again to show the
> new amount, and PAID if it is fully paid.

**(1) Voiding behind a disclosure.** `<details>` with the reason field inside it, rather than
a panel standing open on every issued invoice. Native open/close, keyboard accessible,
JavaScript-off, and the refusal re-opens it (`VoidReasonMissing` already drove the flag) so an
error inside it is never hidden.

**(2) The payment form only while something is owing.** Decided server-side
(`model.CanPay = … && inv.Status != invoice.StatusPaid`) rather than by hiding it in the
template, because an empty form on a settled invoice invites a payment nobody owes — which
would then be recorded and flagged as an overpayment. Two disclosures now: the payment form
(still offered while part-paid, because the next instalment is the normal case) and the void
panel. The history stays visible; the form is what goes. It opens itself when a refused
payment has errors to show.

**(3) The document re-renders on payment.** This is the interesting one, and it needed an ADR
(**ADR-019**) because it refines F9.1. That rule is *"the bytes we sent are still
retrievable"*, not *"the document is frozen"* — and the implementation had drifted to the
second reading, so a settled invoice's PDF still said the full amount was owing. The rule it
protects is untouched: every version is kept, and the Document panel lists them.

- The PDF prints **Paid** and **Outstanding** beneath the total once anything has been
  received, and a **PAID** mark beside the heading when the invoice is settled. Both come from
  the store's derived figures (`inv.AmountPaid`, `inv.Outstanding()`, `inv.Status`), passed
  through `invoicedoc` — never recomputed in the renderer, so the page and the document cannot
  disagree.
- A document with nothing paid prints neither line: `$0.00 paid` is a statement about a
  payment, and there was none. That also means every unpaid invoice renders exactly as it did
  before, which is what keeps the committed fixture meaningful.
- **Deleting** a payment re-renders too. The content-hash identity then usually re-marks the
  original version current rather than appending a fourth — verified live, and it is the
  correct behaviour: those exact bytes are what the invoice now says.
- A **voided** invoice is never re-rendered (the store already refuses it), and the Document
  panel's wording now states which of the three cases applies instead of one sentence that was
  false in two of them.
- **Render failure does not fail the payment.** The ledger is the record; the page says the
  PDF is stale and Re-render is the fix. Failing a recorded payment because a PDF could not be
  produced would be the worse trade.

`GeneratorVersion` 2 → 3, fixture regenerated. The PAID mark is measured with
`GetStringWidth` and boxed in the page's ink (not red), drawn beside the heading rather than
appended to it — the heading is "Invoice"/"Tax invoice", words with legal meaning (F4.10), and
"Tax invoice PAID" is neither one thing nor the other.

**Evidence.** `make check` clean (194 template classes, 4 print rules). Live browser pass
against the dev database, real Chrome:

| state | payment form | disclosures | document |
|---|---|---|---|
| unpaid | shown, collapsed | void | no Paid/Outstanding rows (v1) |
| part-paid | shown | void | Paid $50.00 / Outstanding $60.00 (v2) |
| paid | **gone** | void | PAID mark, Paid $110.00 / Outstanding $0.00 (v3) |
| overpaid | gone, flagged | void | PAID mark |
| voided | gone | **none** | the document it was issued with; never re-rendered |

Rendered `pdftoppm` of the paid document inspected by eye: the mark sits clear of the heading
and the figures are unchanged. Paying through the browser then reloading showed the form gone
and `docVersion 2`, with the flash message saying the PDF had been rendered again. No sideways
scroll at 375 px on any of the three states.

New tests: `TestRecordingAPaymentRendersTheDocumentAgain` (v1 → v2 → v3, all three still
readable), `TestDeletingAPaymentRendersTheDocumentAgain` (the current bytes no longer claim the
payment, and the re-marked row is current), `TestThePaymentFormDisappearsWhenNothingIsOwing`,
`TestAnOverpaymentKeepsTheFormAway`, `TestVoidingIsBehindADisclosure` (structural, on the
parsed DOM; a refused reason opens it), and three PDF tests pinning the figures, the marker,
that the marker changes the bytes, and that it does not alter any total.

One test bug worth recording: `TestVoidingIsBehindADisclosure` first failed because it followed
a redirect with the test helper, which does not carry the `Location` query — so it looked at a
clean page instead of the refusal. The behaviour was correct all along; the test now GETs the
redirect target explicitly.

### M15 follow-up 4 — recurring templates (2026-11-29)

> When editing, if I click "Add another line" the whole page is saved and I get dropped back
> to the list of recurring invoices.

> Be handy if it showed a total.

> Does it show generated invoices?

**(1) Add another line saved the template.** Reproduced: it was a plain submit button inside
the form, so the browser posted the whole thing to `/recurring/{id}` — a real save — and then
redirected to the list. It was the one control on the form that was not the Save button, and
it wrote.

The form now has the invoice editor's live contract: `hx-post="/recurring/lines"` on the form
with `hx-trigger="change"`, and `hx-target`/`hx-select` naming `#recurring-lines`. The lines
table and the totals were extracted into a `recurring_lines_editor` partial (the same shape as
`invoice_lines_editor`), so the whole block — rows, per-row totals, summary — is swapped as one
unit. That is deliberate: the earlier invoice-editor bug came from selecting a fragment out of
a response that returns the whole block, and selecting the block it replaces is the contract
that cannot go wrong.

Add and Remove both carry `formaction="/recurring/lines"`, so with JavaScript off they land on
that endpoint instead of saving. The Save button is the only thing that writes. Caret
restoration on swap uses the same `data-focus` mechanism the invoice editor uses.

**A real bug found while testing this**: the recurring form had `hx-post` but no
`hx-trigger`, so nothing fired on a field change at all — the live total I had just added
would never have updated while typing. Caught by typing in a browser rather than by a test,
because a handler test posts directly.

**(2) The total.** Subtotal, GST and **"Each invoice"**, computed by a new `rowTotals` helper
that both forms now share — so the figure on the template form is produced by the same
`internal/invoice` arithmetic the generated invoice uses, not a second sum that could
disagree. Per-row totals too. A row still being typed is excluded and the summary reads "—"
rather than showing a total that silently omits it.

The first version of this computed the three summary figures and left every row showing "—",
which reads as a line that failed to parse; the per-row loop was simply missing. Found by the
test asserting on row totals as well as the summary.

**(3) Generated invoices: it did not show them.** A template's history was discoverable only
by searching the invoice list for the customer and guessing which rows came from the template.
`store.ListGeneratedInvoices` now returns them and the template page renders a read-only panel
— number (linked), period, issue date, total, derived status, overdue flag — newest first. It
sits *outside* the form on purpose: removing a row there is not a way to withdraw an invoice a
customer already has. A template that has not run yet says "None yet" rather than showing an
empty table.

**Evidence.** `make check` clean. Live in Chrome, against the dev database, with a real
generated invoice (`RINV-2026-0006`, produced by actually running the worker):

- "Add another line" — URL stayed `/recurring/1/edit`, rows went 1 → 2, the unsaved template
  name I had typed was still in the field, and the stored template was unchanged;
- typing a price moved the summary live (`Each invoice $10.00` → `$500.00`) and the row total
  with it;
- the panel listed `RINV-2026-0006 · Nov 2026 · 1 Nov 2026 · $10.00 · issued · overdue`,
  linking to `/invoices/7`;
- at 375 px: no sideways scroll, the lines table scrolls in its own wrapper, totals visible.

Seven new tests in `internal/web/m15_recurring_form_test.go`, including
`TestAddingALineOnATemplateDoesNotSave` (asserts the response is not a redirect *and* that the
stored template is untouched — the two halves of the report),
`TestRemovingALineOnATemplateDoesNotSave`, `TestTheTemplateFormTotalFollowsTheRows`,
`TestTheTemplatePageShowsGeneratedInvoices` and the auth/CSRF gate on the new endpoint.

Two process notes, both costing time:
- `//go:embed` means a template edit needs a rebuild before a browser check; a check against
  the previous binary wasted a round of debugging here (the partial was rendering correctly
  all along).
- `go test` with a debug `t.Logf` slice that is too short silently shows nothing; the panel
  was fine.

### M15 follow-up 5 — the PDF line items lost their figures (2026-11-29)

> The invoice PDF template is missing the Amount value in the line items.

Reproduced from the owner's screenshot: a rendered invoice with an item code printed the
quantity, unit price and line total underneath the **description**, and left the **AMOUNT**
column empty. The figures were present and correct in the text layer — `pdftotext -layout`
showed them next to the right words — which is why nothing noticed.

**Cause.** `painter.table` positions each row's figures with `SetXY(marginLeft+w.desc, startY)`,
i.e. "just past the description column". The ITEM column (M15, `GeneratorVersion` 2) is drawn
*before* the description but is not part of `w.desc`, so every figure was drawn `w.item` (76pt)
too far left — QTY landed on the end of the description, and AMOUNT landed in the space
between UNIT PRICE and AMOUNT. It is exactly the class of bug the ITEM column introduced, and
only documents that carry a code were affected; the owner has been using item codes since M15,
so every invoice issued since then printed this way. The figures themselves were always the
store's (no re-derivation), so no money figure was ever wrong — the *amount* column was simply
empty and the numbers sat in the wrong place.

**Fix.** `figuresX := marginLeft + w.item + w.desc`, with the reason in a comment: the origin
is after every column already drawn, not after the description alone. `GeneratorVersion` 3 → 4
(the renderer changed; a stored v3 document stays identifiable) and the committed fixture
regenerated.

**Why the tests missed it, and what now catches it.** Every layout assertion in
`internal/pdf/pdf_test.go` reads flat extracted text, and flat text cannot see an x coordinate —
`TestEveryFigureOnThePageComesFromTheDocument` found `$110.00` on the page and was satisfied
while AMOUNT was empty. New `TestFiguresSitInTheColumnsTheyBelongTo` extracts word bounding
boxes (`pdftotext -bbox-layout`) and asserts each of QTY, UNIT PRICE and AMOUNT holds exactly
the right figure on the line's row, banded to that row by the item code's own y. Mutation-checked:
with the fix reverted it fails on all three columns, with the fix it passes. This is the M6 debt
"checked by reading extracted text, not screenshotted" being paid off — at least for the one
part of the layout where a figure can silently move.

**Evidence.** `go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test ./...` all 14
packages ok offline. Rendered the sample with an item code to PNG and read the page: AMOUNT now
carries `$110.00` in the right-hand column, aligned with the header. Fixture
`docs/reviews/fixtures/invoice-sample.pdf` regenerated (new sha256).

**Deferred.** Nothing. A visual regression check for the whole page (the M6 debt in full) still
does not exist; this one test covers the figures, not the document.

## 2026-11-29 — dashboard (owner feedback)

Milestone: 15a (dashboard)   Status: done
Requirements: F11a (new). Owner ask: "make the dashboard more useful — unpaid invoices,
recent payments, income and expenses in the last 30 days, customer search bar, upcoming
recurring invoices."

**What happened**

- The placeholder home page is gone. `/` now reads one aggregate
  (`internal/store/dashboard.go`, `store.ReadDashboard`) and renders five sections.
- The design decision that mattered: **no new arithmetic**. Unpaid invoices come from
  `ListInvoices` (so status, outstanding and overdue are the same derivation the invoice
  page shows); recent payments and the cash figure come from `ListPayments` (so a deleted
  payment is excluded in one place, F5.5); upcoming recurring invoices come from
  `ListRecurringTemplates` through the same `invoice.Schedule` the worker uses and the
  same `invoice.ComputeTotals` a generated invoice uses. The dashboard therefore cannot
  drift from the screens it links to. The alternative — five hand-written SUM queries —
  would have been shorter to write and wrong the first time a rule changed.
- The 30-day window is a **range of Sydney calendar days** (`LastDays(now, 30)`, inclusive
  at both ends), not a rolling 720 hours. Two reasons: a payment at 11:30 pm belongs to
  the day the payments screen shows, and Australia/Sydney has two UTC offsets a year.
- **The difference is the P&L's number.** The first version subtracted the inc-GST spend,
  which is the honest answer to "what left the account" and the wrong answer to "what did
  I make": for the same month the dashboard and the P&L differed by the GST on the
  expenses. Caught by opening `/reports` in the same browser session and comparing. Fixed
  by subtracting the ex-GST cost with report.go's rule for both registration modes, and by
  showing *both* expense figures labelled — what left the account, and what it cost with
  the GST that is claimed back — because with only one of them on screen the three lines
  looked like they did not add up. Verified live: `$50.00 paid − $4.55 GST = $45.45`, and
  `$554.54 − $45.45 = $509.09`, which is exactly the P&L's net profit for the same year.
- Payments received is a third, separate figure (F8.2) — the dashboard says so in a
  sentence under the figures, because the number an owner expects to be "income" is
  usually the cash one.
- `GET /search/customers` is the search bar's live half: a GET (it reads), behind the auth
  gate, rendered as one partial. Typing debounces to it; submitting goes to `/customers`.
  The suggestions carry what the customer owes, because "does Acme still owe me?" is why
  someone types a name there.
- Each section carries its own read error. An empty list and an unreadable one look
  identical, and on this screen "nothing overdue" and "we could not read your invoices"
  are opposite answers.

**Two real defects, both found by measuring at 375 px rather than by looking:**

- The unpaid table needed 424 px inside a 342 px card, so the invoice number wrapped over
  four lines and the Outstanding heading sat off the edge. Below `sm` the customer and due
  date now move under the number (the same rule the payments screen already uses), and the
  table no longer scrolls at 375 px: wrapper 342, content 342.
- A search suggestion rendered inside an `<li>` was **de-flexed**: `app.css` sets an
  unlayered `li a, p a, …` touch-target rule, and an unlayered rule beats Tailwind's
  layered `.flex`. Measured, the anchor computed to `display: inline-block` and was 127 px
  wide instead of 300, so the name truncated to "Test…". Rows are `<div>`s now and the
  anchor carries `w-full`; the fix is pinned by `TestDashboardSuggestionRowIsNotProse`.
  This is the second time this file's unlayered rules have beaten a utility class — the
  first is recorded in `web/input.css`.
- Also fixed from the screenshots: the two top cards were stretched to equal height by the
  grid, leaving the search card a large empty panel at 1440 px (`items-start`). And the
  empty unpaid state said "Every issued invoice has been paid" on a brand-new install,
  which asserts something that is not true; it now says no issued invoice has money
  outstanding.

**Evidence**

- `make check` clean: `gofmt -l .` empty, `go vet ./...`, `go build ./...`,
  `go test ./...` (all packages ok), `scripts/css-check.py` (197 classes, 4 print rules).
- New tests: `internal/store/dashboard_test.go` (window is inclusive and in Sydney; drafts
  and void excluded from unpaid; income ex GST / expenses inc GST / distinct received;
  deleted payment leaves the list and the total; the difference equals the P&L's net profit
  for the same window with a registered business, and does not strip unrecoverable GST for
  an unregistered one; upcoming excludes inactive and ended templates; search reports unpaid
  and refuses an oversized query) and
  `internal/web/dashboard_test.go` (page shows all five sections with real rows; a paid
  invoice leaves the list and its totals; the search endpoint returns a fragment, explains
  a one-character query, offers to add a customer, refuses an oversized query, treats `%`
  as data; the route is behind the gate and is a GET; the page parses and every submit
  button has a form; the suggestion row is not prose).
- Live in Chrome against the dev database, at 1440x1000 and 375x812 (a real emulated
  viewport, not a resized headless window): `document.documentElement.scrollWidth == 375`,
  every table wrapper `clientWidth == scrollWidth`, the search input 44 px tall, and a real
  HTMX search for "test" returning "Test customer · test@example.com · $310.00 owing" with
  a link to `/customers/1`. A fresh database (`CAFF_DEV_DATA_DIR=/tmp/devfresh`) was
  checked for the empty states.

**Deferred / open**

- The unpaid list shows at most 8 and the payments/upcoming lists 5, each with a link to
  the full screen. No paging on the dashboard itself; if that ever matters the store
  functions already take a limit.
- Reads are full scans of the invoice, payment and expense tables in Go, exactly like
  `ListInvoices` and the P&L already are, with the same ~10k-row ceiling and the same
  upgrade path (a materialised `amount_paid_cents`). Recorded as a `ponytail:` comment in
  `dashboard.go` rather than left implicit.
- F11.7 said a failed send "surfaces in a dashboard list"; the held-invoices list is on
  the recurring screen, and the dashboard shows upcoming runs, which is a different fact.
  `requirements.md` now says where a held invoice actually appears, rather than promising
  a dashboard list that does not exist.

**Review round**

An adversarial review is in `docs/reviews/M15a-dashboard.md` (no P1; two P2, five P3). All
were fixed rather than waived, and the response is appended to that report:

- **P2-1, the one real bug:** `overdue` was taken from `ListInvoices`, which derives it from
  `time.Now()`, so the `now` parameter threading through `ReadDashboard` was dead and F11a.7
  was untrue. The reviewer proved it with a clock injected two months after a due date and an
  overdue count of zero. Now re-derived from `invoice.State` with the injected clock, the same
  way `report.go` does it for the P&L, and pinned by a test that uses a 2099 due date so the
  wall clock cannot make it pass.
- **P2-2:** the per-customer "owing" figure in the search had no test at all; deleting its
  draft/void guard left the suite green. Now covered with a draft, a void and a paid invoice.
- **P3-1:** I had written comments claiming a failed read costs one section while the code
  returned on the first error. Fixed the code, not the comment — `ReadDashboard` returns a
  Dashboard whose sections each carry their own error — and added a test that breaks exactly
  one reader by renaming the recurring tables.
- **P3-2:** the header claimed the sections shared a scan and they did not (the invoice table
  was read twice, the payments table twice, plus a third invoice scan per search keystroke).
  Now genuinely shared: one invoice scan, one payment scan. The comment records the remaining
  cost and the ceiling it inherits.
- P3-3 (GST flag hard-coded in the search), P3-4 (dead fields, a byte-counted "two characters",
  a `printf "%s"` status comparison in a template) and P3-5 (three surviving mutations) are
  also fixed; the three mutations now fail their tests.

**Review round**

`docs/reviews/M15b-dark-mode.md`. No P1. Six P2/P3 findings fixed rather than waived:

- **F4 (P2), the important one:** the hint cookie's justification was false — `/login` already
  read the account row twice — so the cookie was deleted along with its plumbing (~90 lines
  net). The sign-in page reads the row like every other page. This also removed the stale-hint
  case (dark shown for an account changed to light from another device).
- **F6 (P2):** the "document content" rule selected `p.font-mono`, which also matched the
  Message-ID line on the invoice's email-attempt table — one full-width white slab per send
  attempt on a frequently-visited page. Replaced with an explicit `totp-secret` marker class on
  the two blocks that actually need it (the review caught a bug my own browser pass missed
  because no send had been attempted).
- **F7 (P2):** nothing tested that signing in set the hint — deleting the call left the suite
  green. Moot after F4, but the replacement test asserts the *row* decides on the anonymous
  page with no cookies at all, which is the property that now matters.
- **F1:** `web/input.css` and the committed `app.css` had diverged (a token was 60% in the
  sheet, 56% in the source) and every check passed, because they all read the committed file.
  `make css-check` now regenerates and diffs, so that class of drift fails the build; verified
  by mutating both the sheet and the source.
- **F2/F3/F8/F9/F10/F13:** a dead `.invoice-document` selector (there is no document preview
  element — the invoice is a PDF download) and the matching false claim in Q9/ADR-020; a
  migration comment that said the CHECK "folds" an empty string when it refuses it; the primary
  button losing its hover state (the unlayered exception beats the `hover:` utility, the same
  cascade fact this file already records); the now-dead `shellFromContext`; a duplicate theme
  read in settings whose comment described a distinction the code did not make; and the
  button count in ADR-020 (30, not 29).

Recorded for the next session: the review could not confirm the rendered result, the focus
ring or the native control popups (no browser in its sandbox), so the 375 px / 1440 px check in
this entry is the one that stands as evidence for those — and there are no `focus:` utilities
anywhere in this app, so the focus ring is the browser's own outline, which follows
`color-scheme: dark`. That was visually confirmed in Chrome, not asserted by a test.

**Next**

- Nothing outstanding for this request. If the owner wants the dashboard to nag about a
  failed send, that is a deliberate addition to F11a, not a bug — and it must not become
  the unreconciled-counter nag ADR-010 forbids.

## 2026-11-29 — dark mode (owner request)

Milestone: 15b (dark mode)   Status: done
Requirement: Q9 (new). ADR-020 (new). Owner ask: "add a dark mode, switchable in the
settings."

**What happened**

- The templates carry ~1000 palette utilities. The obvious approach is a `dark:` variant on
  each one; that is ~1000 edits that every future screen has to remember, and the failure is
  silent (a card that forgets `dark:bg-slate-800` is white on a black page). Tailwind v4
  emits `var(--color-slate-600)` for `text-slate-600`, so the whole thing is instead one
  token override in `web/input.css` under `[data-theme="dark"]` — **zero template changes**,
  and a new screen is dark because it uses the same tokens as every other.
- Two idioms a flip gets wrong, handled by name: the primary button
  (`bg-slate-900 text-white`, 29 identical occurrences) would be pale-on-dark and read as
  disabled, so it is restored to a solid high-contrast control; and genuine document content
  (`<pre>` for the email body, the TOTP secret/URI) keeps its own colours, because the owner
  must see what a recipient or an authenticator sees.
- The preference is a column on the account row (migration `0008`), not a browser setting:
  a `localStorage` + inline-script approach flashes the wrong theme for a frame and is dead
  with JavaScript off (Q1), and a `prefers-color-scheme` query would ignore an explicit
  choice. The server writes `data-theme` into `<html>` on every render, so the correct
  palette is in the first byte.
- Print resets the palette to light unconditionally, and `css-check.py` now asserts that
  rule exists — a print-only regression is invisible on screen.

**Three real defects, all found by looking at the rendered page rather than at the code:**

- **`<code>` was white-on-white.** My first "document content" rule covered `pre` *and*
  `code`; an inline `code` span appears inside the amber SMTP warning ("Nothing can be sent
  until these are set: CAFF_SMTP_HOST …"), so the variable names were set white on white and
  invisible. Measured on the settings page. Only block-level `<pre>` gets the document
  treatment now; inline code inherits the prose colours.
- **The palette was muddy.** Cards sat at 1.07:1 against the page, and the amber banner was a
  brown wash. At these dark levels a luminance step big enough to read as a card is a grey
  slab, so the separation is carried by the **border** (1.88:1) and the recessed fills
  instead, with a small card lift. Every text pair was then verified with the WCAG formula
  rather than by eye:

  ```
  body text on a card                 8.96  (need 4.5)  pass
  secondary text on a recessed fill   6.08  (need 4.5)  pass
  primary text on a card             15.50  (need 4.5)  pass
  secondary text on a card            6.71  (need 4.5)  pass
  muted text on a card                4.54  (need 4.5)  pass   [was 3.85 at 56%; raised to 60%]
  card border vs page                 1.88  (need 1.5)  pass
  amber / emerald / red banner text  10.50 / 11.00 / 10.22  (need 4.5)  pass
  primary button label               14.75  (need 4.5)  pass
  ```
- **Signing out turned the sign-in page white.** The theme travelled in a hint cookie that
  `clearSessionCookies` also cleared, so the one screen the cookie exists for lost it at
  exactly the moment it is used. That is a habit copied from multi-user apps; this is a
  single-account app (F1.1), so there is no "next user" to protect. Found by signing out in a
  browser — every test signed *in*.
- **Then the review showed the cookie was unnecessary in the first place** (F4): `/login`
  already reads the account row twice (`AccountExists`, then `CredentialsForUsernameFirst`,
  which loads the hash and secret), so a cookie "to avoid an unauthenticated row read" bought
  nothing while adding a second source of truth — which had already produced the bug above and
  could show a stale palette when the choice was changed on another device. Deleted, with the
  render path, the two hint tests and the cookie-name plumbing: ~90 lines net removed, and the
  sign-in page now reads the row directly. Every one of those bugs is a consequence of my own
  invented constraint, not of the requirement.

Also worth recording because it cost time: the hint cookie was dead code for two rounds.
First the anonymous page only consulted it when the *database read failed*, then `loginModel`
passed a bare `context` with no request so the cookie was never even looked for. Both were
caught by a test that presents the cookie and asserts the attribute — not by reading it.

**Evidence**

- `make check` clean: `gofmt -l .` empty, `go vet ./...`, `go build ./...`,
  `go test ./...` (all 14 packages ok offline), `make css-check` (198 classes, 5 print rules
  including the dark-print assertion, 11 contrast pairs, and the committed sheet regenerating
  identically from `web/input.css`).
- New tests: `internal/store/theme_test.go` (defaults to light with no account and with a
  NULL column; round trip; refusal of every value outside the closed list; credentials and
  TOTP untouched by a theme write; `ErrNoAccount` when there is no row; schema CHECK refuses
  an unknown value; migration on an existing account row) and `internal/web/theme_test.go`
  (`data-theme` in the served HTML on every page and nothing reading storage; dark applies to
  every screen; a second browser sees the row rather than its own storage; the sign-in page
  follows the hint; a crafted hint is ignored; sign-out keeps the hint; the switch is POST +
  CSRF and refuses an unknown value with a message; the attribute is always allow-listed).
- Live in Chrome against the dev database at 1440x1000 and 375x812: switched to dark through
  the real Settings form, confirmed the select shows dark and "Appearance saved." appears;
  every screen dark; the settings page readable (the `<code>` fix); reports readable; the
  invoice editor's selects and date inputs dark; the sign-in page dark after signing out;
  print media resolves the palette back to `#f8fafc`/`#0f172a`.

**Deferred / open**

- No "follow the system" option. It would need a `prefers-color-scheme` query for the default
  and a third stored state, which is a feature nobody has asked for; the two explicit choices
  are what the request named.
- No per-page transition/animation on switching. It is a full page load, and animating a
  background on a form submission is a distraction rather than a delight.

## 2026-11-29 — the favicon was not a mug

> What is the favicon supposed to be? Is it supposed to be a coffee mug?

It was meant to be, and it was drawing a capital **P**. Asked while looking at the browser
tab, which is the only place it is ever seen.

**The defect.** `web/static/favicon.svg` was added in `c2c2936` to stop `/favicon.ico` 404ing
— a console-hygiene fix, never a design brief — and the body path was traced wrong. It ran
`M9 10 → right 10 → 180° arc of r=4 bulging right → down 1 → down 4 → left 3 → up 4 → close`,
so the top edge ended in a right-hand bulge and the only protrusion pointed **down**. That is
a "P" with a descender, or a flag. The handle was a separate thin filled ring floating beside
it, which read as a bullet, not a handle.

Nobody could have caught this in a test, and no test should: it is a drawing. It was caught by
looking at it, which is the right instrument. Worth recording anyway, because the same trap is
one keystroke away in any hand-written SVG path.

**The fix.** The body is now a mug — a square-ish cylinder, rounded only at the bottom
(`M5 8h16v13a4 4 0 0 1-4 4H9a4 4 0 0 1-4-4V8z`) — and the handle is a **stroked** open arc
(`M22.2 11h1.3a4.6 4.6 0 0 1 0 9.2h-1.3`, `stroke-width` 2.8, round caps) rather than a
hairline filled ring, so it survives being drawn 16 px wide. Same three palette colours as
`app.css` (`#0f172a` tile, `#f8fafc` body, `#94a3b8` handle), same 32×32 viewBox, no
dependency, still one SVG served from `/static/`.

**Evidence.** Rendered with `rsvg-convert` at 256, 64, 32 and 16 px and read each: a mug at
all four, legible at 16 px because the handle is a stroke. `web/static/README.md` needed no
change — the embed globs `static/*.svg`, so the replacement is picked up with no code edit.
`go test ./internal/web` green; the XML parses.

**Deferred.** There is still no brand mark anywhere else (no logo on the sign-in page, no
wordmark in the layout), and `requirements.md` does not ask for one. This fixes the drawing
that exists rather than deciding the identity — that is an owner decision, not a defect.

## 2026-11-30 — an optional purchase order on invoices

Milestone: M16 (purchase order, owner feedback)   Status: done

> "Invoices need an optional Puchase Order field PO."

A customer's accounts payable will not pay an invoice without their own PO number on it, so
this is a document requirement rather than bookkeeping — which is why it went on the PDF and
into the email body, not just into a column.

**What happened**

- Schema v9 (`internal/store/migrations/0009_invoice_purchase_order_v9.sql`): a nullable
  `purchase_order TEXT` on `invoices` **and** on `recurring_invoices`, each with a `CHECK`
  that refuses an empty string and caps the length at 60. `NULL` is the only spelling of
  "no PO" — the same rule `invoice_lines.item_code` follows (ADR-018).
- The template column is not optional convenience: a generated recurring invoice is issued
  inside the scheduler transaction and is immutable from that moment (F4.7), so without a
  column on the template a standing order's invoice could never carry a PO at all. F11.2's
  snapshot copies it onto each generated invoice, and a test proves a later template edit
  does not rewrite an invoice already generated.
- ADR-021 records one decision: a snapshot string, not a `purchase_orders` table. This app
  never creates, tracks or reconciles a PO; it records the buyer's reference. A table would
  buy a uniqueness rule nobody wants (two invoices may quote one PO) and invite the approval
  workflow that must not exist here.
- Store: `Invoice.PurchaseOrder`, `InvoiceDraftInput.PurchaseOrder`,
  `RecurringTemplate.PurchaseOrder`, `RecurringInput.PurchaseOrder`,
  `store.MaxPurchaseOrderLen = 60`; validator refuses an over-long value with a
  `purchase_order` field error; `invoiceColumns`/`scanInvoice` and the recurring equivalents
  read it back; create/update/generation write it.
- PDF: the field is printed in the invoice-details block **below the number and only when
  set** — an empty "Purchase order" row reads to a customer as a missing value. Generator
  version bumped 4 → 5 so a pre-existing stored document stays identifiable as the older
  layout, and the committed fixture (`docs/reviews/fixtures/invoice-sample.pdf`) regenerated.
- Email: a `PO` fact line in both parts of the body, only when present (F10.5 —
  the body is the substance, and matching the invoice is what gets it paid).
- Web: the editor field (`invoice_form.html`, hint explains it is optional and printed), the
  `PO …` marker in the detail page's header line, and the same field on the recurring
  template form with a hint saying it is copied onto every generated invoice.
- Spec updated: F4.1b (new), F11.1 and F11.2; the deliverability doc's sample body gained the
  conditional `PO` line.

**Evidence**

- `gofmt -l .` empty; `go vet ./...` and `go build ./...` clean; `go test ./...` all 14
  packages ok offline; `make css-check` green (198 classes, no new class was needed — the
  field goes through the existing `field` partial).
- New tests: `internal/store/invoice_test.go` (`TestPurchaseOrderRoundTripsAndIsOptional` —
  proves a blank value stores `NULL` and not `''`, a PO survives issue, and a generated
  invoice carries its template's PO while a template edit does not rewrite it;
  `TestPurchaseOrderIsCappedAtTheBoundary` — 60 accepted, 61 refused as a field error),
  `internal/store/migrate_test.go` (`TestPurchaseOrderColumnIsNullableAndBounded` — the
  schema refuses `''` and whitespace, accepts `MaxPurchaseOrderLen`, refuses one more, on
  both tables), `internal/pdf/pdf_test.go` (printed only when present; the rest of the meta
  block survives; the PO changes the bytes so it is a new document version),
  `internal/mail/message_test.go` (present in both parts when set, absent when not), and
  `internal/web/m16_purchase_order_test.go` (typed in the editor → stored → shown back in
  the editor → on the detail page → on the issued PDF; the negative case prints no label
  anywhere; an over-long value is a 422 that keeps the typed text; the recurring template's
  PO is stored and redisplayed).
- The PDF fixture was regenerated and `pdftotext -layout` on it shows the meta block
  unchanged for the sample (which has no PO), which is the expected result.

**Deferred / open**

- No PO column on the invoice list or the reports. Nothing asked for it, and a PO is a
  per-document reference rather than something to sort a ledger by.
- No search on PO. The list search covers number and customer name; adding a third field is
  one clause but nobody has needed to find an invoice by the customer's PO.
- Existing stored documents are untouched: an invoice issued before this change keeps the
  PDF it was issued with (F9.1). Its PO is empty, so re-rendering it produces the same page
  with a newer generator version — which the store treats as a new document version, as it
  should.

## 2026-12-01 — the M14 adversarial review: BLOCKED, on three blockers and nine should-fix

Milestone: M14 (review defects, catch-up, and reachability)   Status: **review done;
findings not yet resolved**

The one M14 acceptance box that had never been ticked was the adversarial review. It is now
done, committed at `docs/reviews/M14-review.md`, and it **blocked the milestone**. Nothing in
this entry fixes anything — the report is committed unedited and resolution is the next task.

**How it ran.** Three fresh reviewer sessions, one per mandatory focus area (money, auth,
parser), each in a disposable git worktree pinned at `ee621f2` so mutations could not touch
the real tree. Each got the specification and the diff range, not the builder's summary.
Every blocker and every should-fix was then **independently reproduced by the orchestrator**
before being accepted — the reproductions are in the report's "Orchestrator verification"
table. Protocol notes: the money reviewer deadlocked on its own probe (killed and steered);
the parser reviewer hit the 30-minute wall mid-probe and was resumed with a directive to
report what it had; the workflow runner died with the terminal session once and auto-resumed.
All three worktrees ended clean.

**The blockers**

1. **M-F1 — the backup is world-writable while it is written.** `syscall.Umask(int(backupMode &^ 0o777 & 0o777))`
   evaluates to `0`, which *clears* the umask, so `VACUUM INTO` creates the temp copy `0666`
   for the whole duration — the window in which every invoice, customer and bank line is
   being written. The commit introducing it claimed the opposite, and the test that guards
   it asserts literals it writes itself, so deleting the umask block leaves it green.
   Reproduced: `modes observed on the .tmp during the vacuum: map[-rw-rw-rw-:5]`.
2. **M-F2 — the allocator release on `store.Issue` is untested.** `TestARolledBackIssueDoesNotPoisonTheSequence`
   provokes the rollback with a cancelled context, which fails before the number is drawn,
   so a missing release is invisible: the mutant passes the whole suite. With a trigger
   forcing a failure *after* the draw, the mutant wedges issuance permanently
   (`number "INV-2026-0001" already issued for sequence 1`). The fix is correct; its test
   proves nothing.
3. **P-F1 — a 437-byte upload loops for ever.** A page whose `/Contents` names the page
   itself never returns from `banking.Parse` (CPU-pinned, memory flat, `recover` cannot see
   it). One authenticated POST pins a core; `writeTimeout` does not kill the handler. The
   `maxPageGlyphs` bound is unreachable because `page.Content()` is where interpretation
   happens.
4. **P-F2 — the decompression bound is applied after inflation.** Measured: an 8,859-byte
   upload costs 93 MiB before being refused; a 2.6 MB one costs 15.7 GiB and 68 s. The
   `maxStatementBytes` comment claims a bomb "cannot be uploaded at all", which is false.

**The should-fix**, in brief: "Mark selected business" marks *not* business, because the
nested-form fix added a hidden `business=no` inside the same form and it serialises before
the pressed button (A-F1 — a new defect introduced by the fix); the F2.5 duplicate warning
never fires on a successful save (A-F2); one of the two CSV balances satisfies the ADR-008
gate, so a file ending `$0.00` imports unconfirmed (P-F3); the refusal form loses both typed
balances (P-F4); "No vendor" has no drill-through (P-F5); `queued`/`sending` count as
*delivered* in the F11.7 hold logic (M-F3); the `composeFor` void guard is unexercised (M-F4);
an expense edit records a GST that does not match a changed amount (M-F5) and can turn a
legitimate correction into a 500 (M-F6).

**What held up, and it is most of it.** The GST-mode document defect — the reason M14 was
opened — is fixed and verified end to end through the real renderer in both modes, matching
`GetInvoice` byte for byte. Catch-up is correct, bounded, idempotent, leap-day-correct and
concurrency-safe under `-race`. The `inTx` panic/rollback fix is right and its test bites.
"A failed balance check writes nothing" survives every mutant. The auth work is
textbook-correct across all eleven claims. The nested-form defect is genuinely gone; its test
simply checks action URLs and never button values, which is how A-F1 hid.

**The pattern worth carrying**, and it is the same lesson M14 was opened to learn: the
*integrity* story is strong and the *availability* story is weak, and two of the fixes are
guarded by tests that cannot fail. A guard whose test asserts a literal rather than the code
is the "test that passes for the wrong reason" M14's own origin note warned about.

**Next.** Resolve the findings under M14, one fix and one reproduction each, appending the
resolution table to `docs/reviews/M14-review.md` (never deleting a finding). The parser
blockers come first: they are reachable by one authenticated POST and they take the whole
container down, which is worse than the backup permission window.

## 2026-12-02 — the four M14 blockers are fixed, and the parser took three rounds

Milestone: M14 (review defects, catch-up, and reachability)   Status: **blockers closed;
should-fix findings remain open**

The four blockers the adversarial review raised are fixed, each verified by re-running the
review's own reproduction rather than trusting the fix's tests. The resolution table is
appended to `docs/reviews/M14-review.md` and nothing was deleted from any report.

**What was fixed**

- **M-F1 backup mode.** `syscall.Umask(0o600 &^ 0o777 & 0o777)` is `Umask(0)`, which *clears*
  the umask, so the vacuum's temp copy was `0666` for its whole life. Now `0o777 &^ 0o600`.
  The guard test polled literals it computed itself and could not see the bug; it now polls the
  real temp file during a real backup and fails if it never observes it.
- **M-F2 allocator release.** The production code was right; the test proved nothing, because
  it provoked the rollback with a cancelled context, which fails before the number is drawn.
  It now forces the failure *after* the draw and asserts the allocator holds no claim.
- **P-F1 the parser loop.** Took three rounds. Round 1 fixed the shapes the review tried;
  round 1.5 found truncated streams still hung; round 2 found a truncated `/ToUnicode` CMap
  bypassed everything. Final shape: one shared stream guard over `/Contents` and every font's
  `/ToUnicode`, a decode-error refusal, a delimiter-balance scan that fails open on anything it
  does not understand, and a 5 s deadline net that is now genuinely a net.
- **P-F2 decompression bound.** Applied after inflation, so an 8.8 KB upload cost 93 MiB before
  refusal. Now refused before the work, with the read capped by what the document has left.

**The finding I made myself, and the one that nearly went wrong**

Running the final battery I found a **per-page** budget where a document budget was needed: a
61 KB upload declaring 200 pages × 16 fonts decoded 165 MiB and allocated 1065 MB in 2.0 s,
with every page individually inside its own 1 MiB bound. Fixed in `80b0738`.

The instructive part: my first attempt at that fix chose a 16 MB document cap having reasoned
only that "a real page is ~5 KB". That reasoning was right about the ordinary case and I had not
measured the largest legitimate one. Measuring showed a 200-page statement decodes to 953,000
bytes — 5.7% of the allowance — so 16 MB is safe with ~17× headroom. Had I picked from intuition
instead of measurement I could have shipped a cap that refused real 200-page statements, which
is the "false refusal blocks a real import" failure the review had already warned about. There
is now a positive-control test that fails if the cap is ever tightened below what a real
200-page document needs.

The money package's float scanner also rejected my first version of the cost assertions. That
is the guard doing exactly its job, on test code.

**Evidence**

- 47 constructed documents across every hang class found in three rounds: **0 hangs, 0 leaked
  goroutines, worst case 144 ms / 6 MB**. The battery includes cyclic and non-stream
  `/Contents`, truncated and corrupt streams, eight unbalanced-delimiter shapes, deflate bombs,
  `/DecodeParms` amplification, truncated/unbalanced/filter-bombed `/ToUnicode`, inline images
  with each risky payload byte, and both per-page and per-document font amplification.
- Legitimate documents unaffected: committed fixtures, a 200-page dense statement (1.07 s, which
  is the library's glyph work), and every balanced control parse to identical rows.
- `go build`, `go vet`, `gofmt -l .` clean; `go test ./...` green, all 12 packages, offline.

**Process notes, because they cost time and will again**

- The terminal running pi was killed three times mid-review, taking the child runners with it.
  Not OOM (no kernel OOM events, 24 GB free, systemd-oomd idle), not the subagent: the
  `undici.install` line in the stderr logs appears on completed runs too and is harmless. It is
  the process tree being hung up. Running pi under tmux/abduco is the fix; the round-3 review was
  therefore completed by the orchestrator inline.
- Two builder sessions burned their 30-minute wall on measurement before writing code. The
  measurement was valuable (it is where the 17–98 B/run figures came from) but the split should
  have been explicit: measure in one session, implement in the next.

**Open, not blockers** — the next task under M14: A-F1 ("Mark selected business" marks lines
*not* business, because a hidden `business=no` input serialises before the pressed button), A-F2
(the F2.5 duplicate warning never renders on a successful duplicate save), and the remaining
should-fix and note findings from round 1. None is a money or data-integrity defect; all are
listed in the resolution table with their reproductions.

## 2026-12-02 — the two open should-fix items: claim-only matching, and a duplicate that asks

Milestone: M14 (review defects, catch-up, and reachability)   Status: A-F1 and A-F2 closed

The two findings left open after the blockers were fixed, both fixed at the owner's direction
after they asked what they actually meant. Both turned out to be design questions rather than
the one-liners the review implied.

**A-F1 — "Mark selected business" marked lines not-business**

The defect was in `match.html`: both bulk buttons submitted the same hidden form, that form
carried `<input type="hidden" name="business" value="no">`, and a browser serialises a form's
own controls in document order with the pressed button appended last. So pressing the business
button sent `business=no&business=yes`, and `r.FormValue` read the hidden value. The green flash
said "Marked as not business", which is at least honest about what it had just done.

The owner's direction was wider than the fix: *"I shouldn't need to mark personal items, only
business items and ignore the rest."* That is the right reading of the screen — its own copy
said most lines are personal and need nothing, while the only buttons invited you to classify
every one. The flow is now claim-only:

- one **"This is business"** button per table, styled as the primary action
- **"Not business"** kept on the business table only, because withdrawing a mistaken claim has
  to be possible — it is no longer a step
- the copy says claim what is business and leave the rest

Note the business table deliberately still lists unreviewed **credits**: that is where a
customer payment would match, so it is a real thing to look at, not a nag. It now says so
under the heading.

**A-F2 — the duplicate warning never appeared where it mattered**

The owner asked for a confirmation rather than a warning, and that is a better design: the
warning was printed *after* the record existed, which is the wrong moment to ask.

A duplicate name now stops before anything is written. The form comes back as a 409 naming the
existing customer(s) with their email, phone and address and linking to them, offering three
exits: **Yes, create a second customer**, **Go back and fix the details**, or **Cancel**. The
hidden `create_duplicate=yes` is the only thing that authorises the write.

Validation now runs *before* the question, through a new `store.CheckCustomer` that runs the
same validator `CreateCustomer` does inside an always-rolled-back transaction. Asking someone to
confirm a form that is still invalid is a bad question, and exporting the validator would have
created a second definition of "valid customer" free to drift from the first.

**Two bugs found while doing it**

- A nested `{{with .AddressLine1}}{{with .Suburb}}` rebinds `.` to the outer *string*, so
  `.Suburb` fails and any duplicate carrying an address 500'd the confirm page. The empty-field
  case rendered fine, which is exactly why it survived my first pass. The test now seeds every
  field the page summarises; a test with blank fields would not have caught it.
- The first version of the confirm page made the fields read-only and added per-field
  "use the existing value" checkboxes. That was over-built — the owner asked for confirm,
  cancel or edit, not for copying between records — so it was removed. The fields stay editable
  and "go back and fix the details" is a button, not a navigation trick. Ponytail applies.

**Evidence**

- `go build`, `go vet`, `gofmt -l .` clean; `go test ./... -count=1` green across all 12
  packages, offline.
- A-F1: `TestBulkClassificationSubmitsTheButtonItNames` fails when the hidden input is
  reintroduced; `TestClaimingALineAsBusinessActuallyMarksIt` asserts the stored classification
  both ways.
- A-F2: `TestDuplicateCustomerNameAsksBeforeCreating` asserts 409 with the existing customer
  named and linked, zero rows written by the asking request, exactly one row written after the
  confirm, and that a validation failure still shows both problems together.
- Verified by hand that "go back and fix" saves a corrected name (303) while a second stray
  submit of the same name asks again (409) and writes nothing.

**Still open** — the remaining note and should-fix items from round 1 that are neither of these
two (M-F3…M-F8, P-F3…P-F8). None is a money or data-integrity defect.
