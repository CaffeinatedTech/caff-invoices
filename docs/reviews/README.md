# Adversarial review protocol

A review that agrees with the builder is worthless. This file defines how reviews run
so they produce findings instead of compliments.

## Rules of engagement

- **Read-only.** The reviewer never edits code, never "fixes" a finding, never commits
  to the implementation. The orchestrator fixes.
- **Fresh session.** The reviewer has no memory of building the thing and does not
  read the builder's summary of what it did. It reads the spec and the diff, and
  derives intent independently.
- **Spec first.** For each requirement touched, the reviewer decides from
  `docs/requirements.md` what the code *should* do, then tries to make it fail.
- **An empty attack list is a finding.** A reviewer that could not think of anything
  to try reports that as a deficiency, not as a clean bill of health.
- **No finding without a reproduction.** A command, a URL, a request, a test, with the
  observed output. "This could be a problem" is a note, not a finding.
- **Severity, honestly.** `blocker` stops the milestone. `should-fix` is a debt item
  with a tracking note. `note` is information. Do not inflate, do not deflate.
- **Findings are resolved in writing.** The report is committed and never rewritten to
  remove a finding. Resolution is either "fixed in <commit>" or "accepted because
  <reason>", appended to the report.

## Scope by milestone

| Milestone | Mandatory review focus |
|---|---|
| M1 | Wrong-key behaviour; any unencrypted code path; backups actually restorable; key never in a URI/log/error |
| M2 | Session fixation; CSRF bypass incl. HTMX; rate-limit bypass via proxy headers; timing attacks; TOTP replay; allow-list bypass (trailing slash, path traversal) |
| M3 | Rounding direction; double-rounding; float contamination; allocator race; `R`-prefix collision; voided-number reuse |
| M5 | Client-supplied money trusted?; immutability bypass; allocator failure/retry; total computed client-side |
| M7 | Header injection; double-send after crash; forged bounce; plain-text part dropped; tracking pixel reintroduced |
| M8 | Payment on a voided invoice; double match of one bank line; negative/zero payments; deletion corrupting derived status |
| M9 | Partial commit on failed parse; PDF upload hazards (zip bomb, huge page count); dedupe key on genuine repeats; many-to-one payment mapping guessed rather than explicit |
| M11 | Accrual/cash double counting; GST in income; voided/draft leaking; FY boundary timezone |
| M12 | Double generation on worker restart; DST/month boundary; disabled template firing; catch-up flood |
| M13 | The full claim set from `requirements.md` §6, with at-rest and restore evidence |

## Report template

Save as `docs/reviews/M<n>-<topic>.md`.

```markdown
# Review — M<n> <name>

- Reviewer: <agent/session id>
- Date: YYYY-MM-DD
- Scope: <files/packages, and the requirements sections covered>
- Verdict: PASS / PASS WITH FIXES / BLOCKED

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F4.7 | Issued invoices immutable | POSTed an edit to an issued invoice via ... | FAILED — see F1 |

## Findings

### F1 — <one-line summary>   [blocker]
- Requirement: F4.7
- Reproduction: `curl -X POST ... -d 'total_cents=1'` → 200, invoice total changed
- Observed: ...
- Expected: 4xx and no change
- Suggested direction: enforce in store, not handler

### F2 — ...   [should-fix]
...

## Attacks I attempted and could NOT land

Listing these is required. An empty list means the review was not adversarial.

- Path traversal on the upload endpoint (`../../etc/passwd`) → rejected at key
  generation, 400.
- CSRF-less HTMX POST → 403.

## Notes / observations (not defects)

- ...

## Resolution (appended by the orchestrator)

| Finding | Resolution |
|---|---|
| F1 | Fixed in commit abc1234; test `TestIssuedInvoiceImmutable` added |
| F2 | Accepted: ... reason ... ; tracked in PROGRESS.md |
```

## Review prompts worth keeping

Short, reusable prompts that produced real findings rather than agreement:

- **"Find the input you trust."** Trace every value from the request to the database
  and name the one place it is trusted without validation. Then exploit it.
- **"Find the money bug."** Every path where a currency amount is parsed, rounded,
  multiplied, or summed. State the rounding rule each one uses. Any inconsistency is a
  finding.
- **"Find the second write."** Every handler that writes to two tables. Kill the process
  between the writes and describe the resulting state. Is it recoverable?
- **"Find the stale field."** Every column that stores something derivable. Argue why
  it cannot go stale. If you cannot, it is a finding.
- **"Break the scheduler."** Set the clock to a DST change, a leap day, and a month
  boundary; run the job twice; restart mid-run.
- **"Deliver this to spam."** You are a spam filter with no knowledge of the sender.
  Which signals in this message would you score, and what would you do about it?
- **"Make the customer call."** The invoice that went out is wrong. Describe exactly
  what the business has to do to correct it, using only this UI.
