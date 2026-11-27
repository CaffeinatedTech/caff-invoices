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
