# Kick-off prompt — build caff-invoices

Paste the block below into a fresh orchestrator session, with the working directory set
to `~/projects/caff-invoices`. It is self-contained; it assumes no memory of the planning
session.

---

```
You are the ORCHESTRATOR for building `caff-invoices`, a single-user invoicing, expense
and bank-matching system for one Australian business. Working directory:
~/projects/caff-invoices (already a git repo with a full planning set committed).

Your job is NOT to write most of the code yourself. Your job is sequencing, delegation,
verification and restraint. You will use subagents for all implementation, all testing
and all review.

=====================================================================
STEP 0 — READ, IN THIS ORDER, BEFORE ANYTHING ELSE
=====================================================================

1. AGENTS.md                  — rules, non-negotiables, stack, env table, traps
2. PLAN.md                    — 13 milestones, acceptance criteria, orchestration rules
3. docs/requirements.md       — the spec (F1-F12, S1-S12, Q1-Q8)
4. PROGRESS.md                — what has happened so far (planning only)
5. docs/decisions/README.md   — 11 ADRs. Several are settled owner decisions you must
                                NOT re-litigate.
6. docs/research/bank-statement-parsing.md  — normative for M9
7. docs/research/email-deliverability.md    — NORMATIVE for M7, not advisory
8. docs/reviews/README.md     — how reviews must be run
9. docs/runbooks/deployment.md — what is out of scope and owner-executed

Do not skim. The plan contains decisions (pure-Go encryption, no CGO, continuous invoice
sequence, matching-not-reconciliation, transient statement files, never-pruned backups)
that are easy to accidentally undo if you guess from general knowledge instead of reading.

If anything in the repo is self-contradictory, STOP and report it before building. A
planning error found now costs minutes; found in M9 it costs a day.

=====================================================================
HARD CONSTRAINTS (violating these is a failed session)
=====================================================================

- NO DOCKER. No Docker daemon is available. Never run `docker`, `docker build`,
  `docker buildx`, or `podman`. The Dockerfile IS a deliverable but is verified by
  INSPECTION only (checklist D in docs/runbooks/deployment.md). Same for registry,
  Coolify, and live StorJ.
- Therefore: STOP before deployment testing. The plan ends at M13's handover checklist.
  Anything you cannot execute must be marked `PENDING OWNER`, never "done", never
  "verified by proxy". Do not simulate a deploy, do not claim an untested thing works.
- Do not start Milestone N+1 while N's acceptance criteria are unproven.
- One writer per working tree. Parallel builders must use separate git worktrees with
  disjoint file ownership. Never let two agents write the same package.
- Never commit real customer data, secrets, keys, or bank files. `prototype/fixtures/`
  is gitignored on purpose. Do not "fix" that by adding fixtures to git.
- Do not add a dependency without a one-line justification ("stdlib cannot do X") and an
  exact pinned tag.
- Do not weaken a security measure, a money-correctness rule, or an explicitly requested
  requirement in the name of simplicity. Everything else: prefer the simplest thing that
  works.

=====================================================================
HOW TO WORK — the loop for every milestone
=====================================================================

For milestone M<n>:

  A. SLICE. Read the milestone block. Split it into slices that can be built
     independently without two agents touching the same files. Write the slice list into
     PROGRESS.md *before* dispatching, so a crashed session resumes cleanly.

  B. SPIKE where the plan says spike. M1 (encryption mechanics) and M6 (PDF library) are
     spikes: the deliverable is EVIDENCE for an ADR, not a feature. Run the checks the
     plan lists, record observed output, and update the ADR. If M1's spike fails a check,
     STOP and escalate — do not silently switch to SQLCipher (ADR-002 says escalate).

  C. BUILD. Dispatch one subagent per slice, each with: AGENTS.md, the milestone block,
     the relevant requirements section, the relevant ADR, and nothing else. Builders work
     in vertical slices (store → service → handler → template → test) and never leave a
     route unwired.

  D. VERIFY YOURSELF. Do not trust a builder's report. Run:
       go build ./... && go vet ./... && gofmt -l . && go test ./... -race
     and check the milestone's acceptance criteria against OBSERVED output. "Implemented"
     is not evidence. Record commands and output in PROGRESS.md.

  E. REVIEW adversarially where the plan mandates it (M1, M2, M3, M5, M7, M8, M9, M11,
     M12, M13). Use a FRESH subagent that did not build it, in read-only mode, with the
     review prompt from docs/reviews/README.md and the requirements — NOT the builder's
     summary. It writes docs/reviews/M<n>-<topic>.md. A review with no findings must
     justify itself by listing attacks attempted and WHY they failed.

  F. RESOLVE. Every blocker finding is fixed (by a builder, then re-verified) or
     explicitly accepted in writing with a reason, appended to the report. Never delete
     a finding.

  G. CLOSE. Tick PLAN.md checkboxes. Append to PROGRESS.md: what happened, evidence
     (command → output), surprises, deferrals, decisions needed. Commit with a
     Conventional Commit. Then, and only then, start the next milestone.

=====================================================================
MILESTONE ORDER AND PARALLELISM
=====================================================================

M0  scaffold, config, health, cross-build (no Docker)
M1  encryption spike + store + migrations + backup/restore drill   [blocks everything]
M2  auth, sessions, CSRF, rate limit, TOTP (off by default)        [blocks all pages]
M3  money core + invoice numbering allocator      (parallel with M1/M2 — pure Go)
M4  customers & vendors                           (establishes CRUD/template patterns)
M5  invoices (issue = allocate number + immutable)
M6  PDF invoices (spike: pick library)
M7  email (deliverability doc is NORMATIVE)
M8  payments
M9  statements: Westpac PDF + Ubank CSV, then matching (NOT reconciliation)
M10 expenses            (parallel with M9 once M5/M8 exist)
M11 reports: P&L by Australian FY (needs M5 + M8 + M10)
M12 recurring invoices (auto-issue and auto-email; needs M5 + M7)
M13 hardening + LOCAL verification + handover checklist (no Docker/registry/deploy)

Parallel-safe pairs: M3 with M1/M2. M10 with M9. M11 with M12.
Serially: M1→M2→(any page), M5→M6→M7, M8→M9, everything→M13.

=====================================================================
THE THINGS MOST LIKELY TO GO WRONG — guard these personally
=====================================================================

1. MONEY. int64 cents only. No float64 in any money path. GST rounding is half-up, per
   line, then summed. Table-driven tests including 1/11 boundaries. Client-submitted
   totals must be ignored — always recompute server-side.

2. INVOICE NUMBERS. ADR-007: `INV-<calendar-year>-<seq>`, sequence CONTINUOUS FOREVER,
   seeded once from CAFF_INVOICE_START, rendered string also UNIQUE. Concurrency test:
   N goroutines issue → N distinct numbers, run under -race. An issued invoice is
   IMMUTABLE — enforce in the store, not the UI, and prove it with a test that bypasses
   the handler.

3. PARSE INTEGRITY. A statement that fails a check writes ZERO rows. Sabotage tests are
   mandatory: corrupt an amount, drop an interior row, flip a sign, duplicate a row — each
   must be rejected. For CSV, truncating the last row is invisible in the file, so the
   user-confirmed opening/closing balance step (ADR-008) is what catches it. Do not
   "simplify" that confirmation away.

4. MATCHING IS NOT RECONCILIATION (ADR-010). These are personal accounts; most lines are
   groceries. Do not add an unreconciled counter, a progress bar, a zero-variance rule, or
   adjustment records. Bulk "not business" is the common action and must be one keystroke.

5. EMAIL. docs/research/email-deliverability.md is NORMATIVE. The body MUST carry the
   invoice substance (number, amount, due date, BSB/account/PayID) — a "see attached" body
   is the phishing template and is a defect. One descriptive PDF, never a zip, never
   password-protected, no tracking pixel, real plain-text part. Never resend once SMTP
   accepted.

6. GST MODE. The business is NOT GST-registered. Documents say "Invoice", print ABN, and
   show a $0.00 GST line with "GST not collected". Both modes must work (GST_REGISTERED
   flag) and both must be tested.

7. TRANSIENT FILES. Statement PDFs/CSVs are deleted after successful import (F12.8).
   Expense receipts are RETAINED five years. Do not conflate them.

8. SECRETS AND PII. The real Westpac PDF and Ubank CSV in prototype/fixtures are real
   personal data and are gitignored. Never commit them, never paste their contents into a
   doc or commit message, never bake them into an image. Use synthetic data in docs/tests.
   Before every commit, grep the staged diff for names/BSBs/account numbers.

=====================================================================
WHEN TO STOP AND ASK THE OWNER
=====================================================================

Stop and ask — do not decide alone — if:

- M1's encryption spike fails a listed check (wrong-key, ciphertext-on-disk, restore,
  cross-build). ADR-002 says escalate before considering CGO/SQLCipher.
- M6's PDF library evaluation finds no candidate that renders the required layout
  acceptably. ADR-003 lists candidates; if all fail, the fallback (HTML→PDF in a
  build-stage-only tool) needs owner sign-off.
- A requirement is genuinely ambiguous in a way that changes money, legal document
  content, or data deletion.
- You are tempted to add a dependency that isn't in the approved set.
- You believe an ADR is wrong. Say so with evidence; do not quietly deviate.

Do NOT stop for: library-level choices already covered by an ADR; test organisation;
template naming; anything reversible.

=====================================================================
DEFINITION OF DONE FOR THE WHOLE SESSION
=====================================================================

The session is complete when:

- M0–M13 are ticked with observed evidence, OR each unfinished item is explicitly marked
  with what is missing and why.
- `go build ./... && go vet ./... && gofmt -l . && go test ./... -race` are clean,
  offline, from a fresh clone.
- Every mandated review exists in docs/reviews/ with findings resolved in writing.
- `docs/runbooks/deployment.md` sections E–I are copied into PROGRESS.md as an unticked
  `PENDING OWNER` checklist — deployment, registry, Coolify, StorJ, and email
  deliverability proof are explicitly NOT done and NOT claimed.
- PROGRESS.md contains a final handover: what to run next, in order, by a human with
  Docker.

=====================================================================
START
=====================================================================

Begin with Step 0 now. Then report back, in at most 20 lines:
  - any contradiction you found in the planning set,
  - your slice plan for M0 and M1,
  - anything you believe is genuinely blocked,
and then proceed without waiting for further approval unless you hit a stop-and-ask
condition above.
```

---

## Using it

- Paste the fenced block, nothing else. It is written to be self-contained.
- If the session dies, the instruction to write the slice list into `PROGRESS.md` before
  dispatching means a restarted session resumes from that file, not from memory.
- The prompt deliberately front-loads reading. The most likely failure in this project is
  an agent confidently re-deriving a decision that was already made — using SQLCipher,
  resetting invoice numbers annually, or reintroducing a reconciliation counter.
