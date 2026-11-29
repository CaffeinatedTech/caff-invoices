# M12 — Recurring invoices: adversarial review

**Commits:** `313cf91` (store + schedule), `4e421ec` (screens + worker).
**Spec:** `docs/requirements.md` § F11 (F11.1–F11.7); `PLAN.md` § Milestone 12.
**Reviewer:** adversarial, read-only. All experiments ran in `/tmp/review-m12` (a copy) and
against a throwaway data directory `/tmp/review-m12-data` on port 8096.

> Note on the tree: while this review was running the repository moved from `4e421ec` to
> `908e918` (commits `056e70e`, `908e918` — PLAN/PROGRESS/ADR-016 and the log-redaction
> drill). `git diff --stat 4e421ec HEAD` shows **no change to any file under review**, so
> the findings below apply to HEAD as well as to the two commits named.

## Review

### Verified

| What | Command | Result |
|---|---|---|
| Full gate | `make check` | **EXIT=0** — `fmt-check` clean, `css-check` 189 classes + 4 print rules, `vet` clean, `CGO_ENABLED=0 go build`, `go test ./...` all `ok` |
| Non-cached suite | `go test ./internal/invoice ./internal/store ./internal/web ./internal/worker ./internal/mail -count=1` | all `ok` (web 24.8s) |
| Live drill | `/tmp/review-caff serve` + `worker --once` on :8096 | see below |
| Float sweep | `grep -n "float32\|float64\|ParseFloat\|math.Round"` over every changed file | no matches |

**Live drill results** (server + worker, synthetic data, `CAFF_GST_REGISTERED=true`):

- Monthly template (anchor 1) → `RINV-2026-0001`, period `2026-11-01`, held with
  `Email is not configured on this server…`; second `worker --once` generated **nothing**.
- Cursor rewound to `2020-01-01` (SQL, via a probe binary using the same encrypted
  `store.Open` path): **one** invoice for `2026-11-01`, `skipped=82`. No back-fill.
- Yearly, anchor 29, cursor `2024-02-01`: invoice issue date **2026-02-28**, period
  `2026-02-01`, cursor `2027-02-01` — no drift to 1 March.
- End date in the middle: monthly from `2020-01-01` with `end_date=2024-06-01` → one invoice
  for `2024-06-01` (`RINV-2024-0003`, `skipped=53`), cursor `2024-07-01`, then silent.
- Numbering interleave: after four `R…` draws a **manual** invoice issued as
  `INV-2026-0005`, `next_seq=6`. No gap, no reuse, `R` on the whole rendered number.
- Held list rendered `RINV-2026-0001 · $1,100.00 · Acme Welding · issued 1 Nov 2026` with
  the reason — i.e. the "held list prints $0.00" defect really is fixed.
- Inserting an `email_log` row for invoice 1 (simulating a manual send) removed it from the
  held list **and** cleared the invoice-page banner, with no second write.

### Correct

- **F11.4 / F11.5 arithmetic.** `Settle` returns the *last* due period and `stepsFrom` is a
  subtraction on month/year indices — measured above at 82 skipped months and 53 months to
  an end date, both producing exactly one invoice. The flood has no code path: the only
  loop over `DueTemplates` generates one period per template per tick.
- **Anchor clamp.** `IssueDateFor` clamps to `daysIn` and never builds a day via
  `AddDate`; the yearly-on-29 drift the spec calls out (F11.6) does not occur (live receipt
  above).
- **Snapshot.** `insertGeneratedInvoice` copies the template's lines into `invoice_lines`
  inside the transaction; mutation 10 (drop the copy) is caught.
- **The deadlock reasoning is sound.** Every read on the generation path goes through the
  caller's seam: `getTemplateInTx`, `loadTemplateLines`, `insertGeneratedInvoice`,
  `alloc.Allocate(withTxSequencer(ctx, ex), …)`, and `Decide` → `ReadinessIn` →
  `IsSuppressedIn`/`HardBouncesIn` (all `ex`). No `*sql.DB` is reachable from inside
  `GenerateDueTemplate`; `inTx` is `BEGIN IMMEDIATE` on a single pinned `*sql.Conn`, so a
  pool read there would have hung. Eight concurrent generators plus real worker runs
  completed with no hang.
- **Auth/CSRF.** `/recurring*` routes are registered behind the authenticated mux and every
  mutation is a POST with a CSRF field; nothing issues or emails on a GET. Covered by
  `TestRecurringScreensRequireAuthAndCSRF`.
- **Money.** No float anywhere on the path; `validateRecurring` calls the invoice's own
  `validateLines`, so a template line hits the same per-line cap as an invoice line, and a
  mis-typed price is a refusal (mutation-tested and covered by
  `TestRecurringTemplateRefusesAMisTypedPrice`).

### Finding

**P0 — a recurring invoice's email can never be sent: no PDF is rendered for a generated
invoice, so the first drain fails permanently.**
`internal/store/recurring.go:EnqueueInvoiceEmail` inserts `email_log` with `document_id
NULL` on the documented assumption that "the send path resolves the current document when
the pin is absent". But generation never renders a document — `StoreDocument` is reachable
only from `internal/web` (`renderAndStoreDocument`, `internal/web/invoice_document.go:117`),
and the worker's `scheduleOnce` has no render step. `internal/mail/sender.go:441
documentBytes` → `store.CurrentDocument` therefore returns not-found and
`sendOne` (`internal/mail/sender.go:~316`) treats a compose failure as **permanent**.

Evidence (live, SMTP configured with a reachable-looking config, port 1):

```
{"msg":"recurring invoice generated", "invoice":7, "number":"RINV-2026-0007", "queued_email":2, "held":""}
queue rows before this pass: 2
sent=0 retried=0 failed=2 recovered=0
```
```
[id invoice_id document_id state   attempts last_error]
2   7         <nil>       failed  1        store: not found
QUERY: SELECT count(*) FROM invoice_documents  ->  1     (the one manual issue, nothing else)
```

Two consequences, the second worse than the first:
1. F11.7's auto-email — the whole point of the milestone — delivers nothing.
2. It **defeats the compensating control**. `UnsentInvoices` and `UnsentReason`
   (`internal/store/email.go`) both key on `NOT EXISTS (SELECT 1 FROM email_log …)`. The
   queued-then-failed row makes the invoice vanish from the recurring screen's "Issued but
   not emailed" list (verified: `grep -c RINV-2026-0007` on `/recurring` → `0`) and from the
   invoice-page banner; all that is left is a small `failed · store: not found` attempt row
   in the email-history block of the invoice page. An invoice that exists and was never
   delivered is now one the dashboard explicitly says is fine.

Smallest fix: after `GenerateDueTemplate` commits — or inside the transaction if the bytes
can be produced without a pool read — render and store the document with
`s.renderAndStoreDocument`'s code moved somewhere the worker can call, and pin its id on the
`email_log` row; if rendering fails, record the `recurring-unsent` hold instead of leaving a
queued row. That is the same invariant `Sender.QueueSend` already enforces
(`internal/mail/sender.go:149`: "this invoice has no stored PDF; render it first") — the
recurring path is the one caller that skips it.

**P1 — `auto_send` off issues a numbered invoice that nothing ever sends or flags.**
`GenerateDueTemplate` calls `stampIssued` before branching on `tmpl.AutoSend`, so the
"draft-only" template produces an **issued, numbered, immutable** invoice (AGENTS.md 3) with
no email row and no hold note. Live: template "Draft only" → invoice 6, `RINV-2026-0006`,
`issued_at` set, `held:""`, no `recurring-unsent` audit row, absent from the held list, page
renders `<span>issued</span>`. The screen's own words (`sendPolicySentence`,
`internal/web/recurring.go:212`) are "Draft only — you issue and send it yourself", but
there is nothing to issue: it is already issued and cannot be edited. This is the same
"exists but was not delivered looks delivered" failure F11.7 forbids, in the one branch the
hold logic does not cover.
Smallest fix: when `!tmpl.AutoSend`, do not stamp — leave the invoice a draft (`issued_at`
NULL, no number), which is what "draft-only" and the list's sentence both promise.

**P1 (test gap) — the held list's "clears when sent" property is untested.**
Mutation: replace `AND NOT EXISTS (SELECT 1 FROM email_log e WHERE e.invoice_id = i.id)` with
`AND 1=1` in `UnsentInvoices` → **SURVIVED** (whole suite green). The behaviour is right (I
verified it by inserting an `email_log` row live), but nothing asserts it, and it is the
sentence the commit message leans on ("sending it by hand clears it without a second write").
Smallest fix: extend `TestHeldInvoiceIsVisibleOnTheInvoicePageAndTheList` to queue a send and
assert the invoice leaves both the list and the banner.

**P2 — the `issued_at IS NULL` guard on `stampIssued` has no test.**
Mutation: drop `AND issued_at IS NULL` from `stampIssued` → **SURVIVED**. Currently
unreachable (the row was inserted as a draft in the same transaction), so this is a coverage
gap rather than a live defect — but it is the guard that would stop a double-numbered
invoice if the insert ever moved.

**P2 — `SenderConfigured` is inverted for the nil-sender case.**
`internal/web/recurring.go:125`: `SenderConfigured: s.sender == nil || s.sender.SMTPConfigured()`
makes the value `true` when there is no sender at all, and the template shows the warning
only on `{{if not .SenderConfigured}}` (`web/templates/pages/recurring.html:22`). So the
"Email is not configured on this server" banner is suppressed in exactly the configuration
where it is most true. (`internal/web/settings.go:59` dereferences `s.sender` without the
nil check, so the two files disagree about whether nil is possible — one of them is wrong.)
Smallest fix: `s.sender != nil && s.sender.SMTPConfigured()`.

**P2 — an ended template is a due template for ever.**
After the end-date drill the cursor sat at `2024-07-01` with `end_date=2024-06-01`;
`DueTemplates`'s loose SQL bound still returns it every tick forever and
`GenerateDueTemplate` returns "nothing to do". Harmless, but it is a permanently wasted query
per ended template per minute. Cheapest fix: add `AND (end_date IS NULL OR next_issue_date <=
end_date)` to the `DueTemplates` predicate — it is not a second implementation of the
anchor-day rule, only of the end-date rule.

**P2 — the generated invoice's `issued_at` uses the wall clock.**
`insertGeneratedInvoice` and `stampIssued` call `formatTime(time.Now())` while the period
arithmetic takes `now` as a parameter (AGENTS.md: "time is injected"). Practically the two
are the same instant; it does mean a generated invoice's audit timestamps cannot be pinned by
a test. Smallest fix: thread `now` through the three call sites.

### Attacks attempted

**Mutations** (12, in `/tmp/review-m12`, whole affected suite run per mutant): 10 caught,
2 survivors (the two P2/P1 test gaps above).

| # | Mutation | Result |
|---|---|---|
| 1 | drop `issued_at IS NULL` from `stampIssued` | **SURVIVED** |
| 2 | `Settle` returns the first due period (flood) | caught |
| 3 | remove the anchor-day clamp in `IssueDateFor` | caught |
| 4 | swap `stepsFrom`'s yearly/monthly branch | caught |
| 5 | stop recording the hold (`AuditedIn` skipped) | caught |
| 6 | `UnsentInvoices` includes invoices that have an email row | **SURVIVED** |
| 7 | `UnsentReason` ignores the queued check | caught |
| 8 | let a paused template generate | caught |
| 9 | allocate with `recurring=false` (no `R` prefix) | caught |
| 10 | drop the template's line snapshot | caught |
| 11 | never advance the cursor | caught |
| 12 | `DueTemplates` ignores `active` | caught |

**Tried and could not break:**
- Double generation by re-running `worker --once` (one invoice), by rewinding the cursor onto
  an already-generated period (cursor advanced to the next period, no second invoice, no
  error surfaced), and by 8 concurrent `GenerateDueTemplate` calls (the test covers it; the
  live worker never deadlocked).
- The flood: 82 skipped months, 53 skipped to an end date, a yearly schedule years behind —
  one invoice each time, with a correct `skipped` count and no loop.
- Leap-year drift: yearly anchor 29 through 2024 → 2026 issues 28 Feb, cursor lands on
  `2027-02-01` rather than 1 March.
- Wrong number: manual invoice between recurring ones got `INV-2026-0005` with `next_seq=6`;
  no `R`-less recurring number, no gap.
- The hold: no-SMTP produces an issued invoice with a visible reason in both places, and the
  reason disappears when an email row exists.
- Deadlock from inside the generation transaction: traced every read to `ex`; no pool read
  is reachable.
- Money: grep for float paths over the changed files and their callees found nothing.

**Not exercised:** a real SMTP delivery (no server), a real hard bounce or suppression record
driven through the live UI (covered only by the store-level fakes), DST transitions across a
month boundary (the schedule compares midnight-Sydney dates, which is DST-safe by
construction, but I did not run a clock around a transition), and the 375/1440 px pass.

## Merge verdict

**BLOCK.** The P0 is not a nit: with the milestone's own worker, every automatically
generated invoice is queued with no PDF, the send fails permanently on the first drain, and
the invoice then drops out of the very list that exists to say "this was never delivered".
F11.7's compensating control is the milestone's stated safety net and it does not hold as
shipped. The P1 (`auto_send` off issues instead of drafting) is a second path to the same
failure, and it is cheap to fix in the same change.

---

## Resolution (orchestrator, after the review)

**Verdict stands: the review was right, and the P0 was as bad as described.** Every finding was
reproduced, fixed, and mutation-verified. Nothing is accepted as a known gap.

| # | Sev | Resolution | How it is pinned now |
|---|---|---|---|
| P0 | P0 | **Fixed.** The document is rendered and stored **inside the generation transaction**, before the email is queued, through a `store.DocumentRenderer` seam that receives the invoice generation just wrote. My first attempt at the fix failed in exactly the way the reviewer warned about: the renderer called `store.GetInvoice` on the pool from inside `BEGIN IMMEDIATE`, which cannot see the uncommitted row — measured, the drill produced `held="The invoice's PDF could not be prepared (store: not found)"`. It now takes the invoice value rather than an id. | `TestGeneratedInvoiceHasItsDocumentAndAQueuedEmailIsSendable` asserts `CurrentDocument` returns bytes after generation **and** that the renderer was handed a populated invoice (number, non-zero total, customer name) — so a stub invoice cannot pass. Mutations: skipping the render, and rendering-but-not-storing, both fail it. |
| P0b | P0 | **Fixed.** If the render fails, the invoice is issued and **held with the reason**, and **no email row is written** — so it stays on the "issued but not emailed" list rather than vanishing. | `TestAFailedRenderHoldsTheInvoiceAndRecordsWhy` asserts: issued, a hold reason mentioning the document, no queue row, the send seam never called, and the invoice present on `UnsentInvoices` with a derived reason. Mutation (queue anyway): fails. |
| P1 | P1 | **Fixed.** `auto_send` off now generates a **draft** — not stamped, no number, editable — which is what "Draft only — you issue and send it yourself" promises and the only reading consistent with AGENTS.md 3. | `TestDraftOnlyTemplateGeneratesADraft` asserts no number, not issued, no email queued, and that `UpdateDraft` succeeds. Mutation (stamp anyway): fails with "the generated draft cannot be edited". |
| P1 | P1 | **Fixed (test gap).** The reviewer's surviving mutation — the held list ignoring the email row — is now caught. | `TestHeldInvoiceIsVisibleOnTheInvoicePageAndTheList` asserts the invoice leaves **both** the banner and the list once an email row exists. Mutation: fails. |
| P2 | P2 | **Fixed (test gap).** The `issued_at IS NULL` guard on `stampIssued` had no test. | `TestStampIssuedRefusesAnAlreadyIssuedInvoice` stamps an issued row and asserts `ErrInvoiceNotDraft` and an unchanged number. Mutation (drop the guard): the number is overwritten and the test fails. |
| P2 | P2 | **Fixed.** `SenderConfigured` was inverted (`== nil ||`), suppressing the "email is not configured" banner exactly when there is no sender at all. `settings.go` and `recurring.go` now agree that nil means unconfigured. | `TestRecurringListWarnsWhenThereIsNoSenderAtAll`. Mutation (restore the inversion): the banner disappears and the test fails. |
| P2 | P2 | **Fixed.** `DueTemplates` gains `AND (end_date IS NULL OR next_issue_date <= end_date)`, so an ended template is not fetched every minute for ever. | `TestEndedTemplateIsNotADueTemplate` runs a template past its end date and asserts `DueTemplates` returns nothing. Mutation (drop the clause): fails. |
| P2 | P2 | **Fixed.** `now` is threaded through `insertGeneratedInvoice` and `stampIssued`, so a generated invoice's timestamps are injectable (AGENTS.md: time is injected). | `TestGeneratedInvoiceTimestampsUseTheInjectedClock` generates at a distinctive instant and asserts `issued_at` equals it. Mutation (wall clock): fails. |

### The lesson, stated plainly

This is the seventh milestone running where the tests were green and the feature was wrong, and
this one is the sharpest case: the store tests used a fake delivery seam that "queued" without
the document ever being needed, so the whole suite proved that generation and queueing worked
while the one thing the queue exists for — sending — was impossible. A fake at the seam hid the
seam's contract. The new tests assert the contract on the real store table
(`CurrentDocument` returns bytes), which is where the failure actually lived.

The live drill is what the review's evidence and my fix now agree on:

```
# before: generation queued an email for an invoice with no PDF
{"msg":"recurring invoice generated","queued_email":2,"held":""}
sent=0 retried=0 failed=2          # store: not found, permanent
invoice_documents = 1              # only the manual invoice had one

# after: the document is rendered in the same transaction
{"msg":"recurring invoice generated","queued_email":1,"held":""}
{"msg":"invoice email failed","permanent":false,"err":"dial tcp 127.0.0.1:1: connect: connection refused"}
sent=0 retried=1 failed=0
invoice_documents = 1              # the generated invoice's own PDF
```

The second failure mode is the fix working: the message was **composed** (it reached the SMTP
dial, which means the attachment was found and built) and failed on an unreachable host, which
is retriable — instead of failing permanently because the attachment did not exist.
