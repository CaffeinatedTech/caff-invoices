# Review — M9 Statements, parsing, income/expense matching

- Reviewer: adversarial reviewer subagent (read-only), commit `1fe9517`
- Date: 2026-11-29
- Scope: `internal/banking/` (parsers, geometry, integrity checks, fixtures),
  `internal/store/bank.go`, `internal/web/statements.go`, `internal/web/quarantine.go`,
  `internal/web/bank_accounts.go`, `web/templates/pages/{statements,match,bank_accounts}.html`,
  the `bank_*` tables in `internal/store/migrations/0001_schema_v1.sql`,
  `cmd/caff-invoices/serve.go` (startup sweep).
  Requirements: F7.1–F7.10, F7.1a/F7.1b/F7.3a, F6.3/F6.4, F12.8; ADR-008, ADR-010,
  ADR-011, ADR-015.
- Verdict: **BLOCKED** — F1 (unbounded PDF page loop) and F4 (the match/expense half of
  the milestone has no route) are each enough on their own.

## Claims I verified independently

Baseline: `go build ./... && go vet ./... && gofmt -l . && go test ./...` all clean,
run by me in the repo (not quoted from anyone's summary).

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F7.3 | A parse that fails its checks writes nothing | Sabotaged PDF and truncated CSV through the real HTTP handler both return 422 and leave `count(*) FROM bank_transactions = 0` (`TestFailedPDFImportWritesNothing`, `TestCSVTruncatedExportIsRefused`; re-run by me) | PASS |
| F7.3 | The store re-verifies independently of the handler | `checkStatementArithmetic` (`bank.go:315`) sums the rows it is handed and refuses a mismatch; killing it (mutant M12) fails `TestFailedArithmeticWritesNothing` | PASS |
| F7.3 | Nothing from a refused document reaches the ledger | The whole insert is one `inTx`; I could not construct a partial commit (see attacks) | PASS |
| F7.3 | A failed parse is *refused*, not crashed | A PDF whose stream declares `/Filter /LZWDecode` **panics** out of `banking.Parse` (F2) | FAILED — F2 |
| F7.3 (bounds) | — (PLAN review focus: huge page count) | `Pages /Count 1000000` in 621 bytes hangs the parser ≥300 s (F1) | FAILED — F1 |
| F7.1a | Statement records format and printed-vs-confirmed balances, screen shows which | `bank_statements.source_format`/`balances_source` CHECK-constrained; `balancesSourceLabel` renders "Printed on the statement" / "Confirmed by you" | PASS |
| F7.1b / ADR-010 | No unreconciled counter, progress, percentage, zero-variance, adjustment record | Rendered HTML scan and schema scan both clean; `TestMatchingScreenHasNoReconciliationCounter` and `TestNoReconciliationCompletenessColumn` re-run by me and pass (mutants M21/M22 below show they bite) | PASS |
| F7.2 | Parser selected by fingerprint of the layout, never a column offset | `ubankCSV.Matches` reads the header row; `westpacPDF.Matches` is the magic bytes; columns are learned from the printed header (`moneyColumnsFromRow`), proven by the offset fixture | PASS |
| F7.3a/ADR-008 | CSV requires user-confirmed opening *and* closing; refuses on mismatch | `verifyConfirmed` checks both; both checks are load-bearing (mutants M05, M06 caught) | PASS |
| F7.4 | Re-import idempotent; same-day repeats get an occurrence counter | `NumberOccurrences` per file + the UNIQUE index; killing the counter (M10) fails two tests | PASS |
| F7.5 | Overlapping statements merge without duplicates | `TestOverlappingStatementsMergeWithoutDuplicates`: 1 inserted, 1 skipped, 3 total | PASS |
| F7.4 (share) | Dedupe key distinguishes two genuinely different same-day lines | `normaliseDescription` keeps digits and invents no missing field, so `INV 2210` ≠ `INV 2211` (I mutated it to strip digits, M13: **survives**, see below — the property holds but nothing proves it) | PASS (untested) |
| F7.6.1 | Link a credit to an invoice payment, split across several | The store function exists (`MatchToPayment`) but **no route and no handler reach it**; `match.html` has no match form at all (F4) | FAILED — F4 |
| F7.6.2 | Create an expense from a debit in one action | `MatchToExpense` exists, unreachable; also deferred in PLAN to M10 | FAILED — F4 |
| F7.6.3 | Mark business/not-business in bulk, one keystroke | `SetBusiness` in one `inTx`; `TestBulkNotBusinessIsOneAction` green | PASS |
| F7.7 | Suggestions ranked by amount then date, no reference required | `PaymentMatchCandidates` implements it and `TestPaymentSuggestionsRankByAmountThenDate` proves the SQL, but `suggestedRow` is never populated and the template never renders it (F4) | FAILED — F4 |
| F7.8 | Matching is confirmation, not discovery | No code invents a payment; a credit with no payment simply has none | PASS |
| F7.9 / F12.8 | File gone after successful import, kept after refusal, swept, discard works | Successful import leaves nothing on disk; refusal keeps a file; discard removes it. But the sweep only queries `bank_statements`, and a refused import writes **no** `bank_statements` row, so quarantined files are **never swept** (F3) | FAILED — F3 |
| F7.9 | The quarantine key is never the attacker-controlled filename | Key is 16 random bytes hex; the upload name is stored only in the `.json` sidecar and rendered via `html/template` | PASS |
| ADR-006 | Money is `int64` cents end to end, no float | `money.Cents` throughout; `internal/money`'s float test scans only `.` and `../invoice`, so `internal/banking`/`internal/store` are not covered by it — but I read the money paths and found no float (the `float64` values in `pdfwrite.go`/`fixture_pdf.go` are glyph geometry, not money) | PASS (weaker than claimed) |
| ADR-011 | `statement_files` metadata persists so provenance survives the file | There is no `statement_files` table; provenance lives on `bank_statements`. Equivalent in effect, but the ADR names a table that does not exist (note) | NOTE |
| S6/auth | Every new route behind auth except the allow-list | All eight `/statements*` routes go through `authMiddleware`; `publicRoutes` unchanged; `TestStatementScreensAreBehindAuth` green | PASS |
| S6/CSRF | CSRF on every mutating route including HTMX | Checked in the middleware for every non-safe method, not per route; all four new POSTs are genuinely mutating; a CSRF-less POST is refused | PASS |
| AGENTS.md 10 | Fixtures synthetic, no real name/BSB/account/address | `internal/banking/fixture_pdf.go` prints `1 EXAMPLE STREET`, `BSB 032-0001 ACCOUNT NUMBER 123456`, `ACME PTY LTD`, `MS J SAMPLE`; the CSV fixture uses `Sampletown`, `EXAMPLE CUSTOMER`. No committed real fixture; the real ones stay gitignored | PASS |
| Redirection | No open redirect from `next`/`return` | `redirectMatch` rebuilds the query from the current request's own query and only ever prefixes the literal `/statements/match` | PASS |
| Path traversal | No traversal via an opaque key | `validQuarantineKey` is `^[0-9a-f]{32}$`, and the discard handler validates before joining. Removing that regex (M18) lets `../victim` delete a file outside the directory — proving the guard is the only thing there | PASS (guard is load-bearing, tested only by mutation) |
| Migration | `bank_*` tables match ADR-010's "light link" | `bank_matches` has `payment_id XOR expense_id`, positive `amount_cents`, **no** adjustment/variance/closed columns, two partial uniques | PASS |

## Findings

### F1 — A 621-byte PDF hangs a request handler indefinitely; the upload cap bounds bytes, not pages   [blocker]

- Requirement: F7.3/F7.10 (parse must be bounded and in-process), PLAN M9 review focus
  ("PDF upload hazards (zip bomb, huge page count)"), AGENTS.md non-negotiable 5 (a parse
  failure must be a refusal, not a hang).
- Reproduction (scratch copy at `/tmp/m9scratch`; a 621-byte hand-built PDF with a valid
  xref, **one** real `/Page` kid, and `Pages /Count 1000000`):

```go
// internal/banking/zz_review_count_test.go (scratch only, deleted after the run)
p := rawPDF(1000000)          // 621 bytes, /Type /Pages /Kids [4 0 R] /Count 1000000
t.Logf("upload is %d bytes", len(p))
Parse(p)
```

```
$ go test ./internal/banking -run TestZzPageCountBlowup -v -timeout 20s
goroutine 7 [runnable]:
...
github.com/CaffeinatedTech/caff-invoices/internal/banking.(*pdfDocument).pages(0x...)
	/tmp/m9scratch/internal/banking/westpac_pdf.go:475
...
panic: test timed out after 20s
```

  The same document under `-timeout 300s` was still inside the same loop when the test
  binary was killed at **300 s**. `westpac_pdf.go:475` is

```go
out := make([]pdfPage, 0, d.r.NumPage())          // capacity = 1,000,000
for n := 1; n <= d.r.NumPage(); n++ {              // NumPage() re-reads /Count every iteration
        page := d.r.Page(n)                        // walks the kids tree each time
```

  and `pdf.NumPage()` returns `int(Trailer().Key("Root").Key("Pages").Key("Count").Int64())`
  (dslipak pdf v0.0.2 `page.go:58`) — a number the uploader writes, with no cross-check
  against `/Kids`.
- Observed: unauthorised work grows linearly in an attacker-chosen integer, and
  `out` is preallocated at `NumPage()` elements. One authenticated POST to
  `/statements/upload` occupies a goroutine for as long as the uploader wants; repeat it
  and the process stops serving. `maxStatementBytes = 8 << 20` does not constrain this,
  because the bound is on bytes read from the multipart part, not on the work the parsed
  document asks for.
- Expected: the parse should be bounded by the document's actual structure — cap
  `NumPage()` against `len(Kids)` (or simply a hard statement-plausible ceiling such as
  200 pages) and refuse with an `IntegrityError`/error rather than looping. The
  `ponytail:` comment at `internal/web/statements.go:44-49` argues the 8 MiB cap makes a
  page-count check unnecessary; that reasoning is the defect, and this review is the
  counter-example the comment asks for ("If the library's page walk ever proves costly
  on a pathological file, add an explicit NumPage() check"). It has.
- Suggested direction: check `NumPage()` against a constant ceiling **and** against the
  declared kids count inside `banking.Parse` (the package that owns "is this a statement
  I understand"), returning a normal error. Do not rely on `maxStatementBytes`, and do not
  rely on a request timeout: the hang happens before any timeout that would leave the
  ledger consistent has a chance to matter.

### F2 — Any unsupported PDF filter panics the request (recovered to a 500, but it is a panic)   [should-fix]

- Requirement: F7.3 (a document that cannot be read must be *refused* with problems
  shown, not crash), F7.10.
- Reproduction: `github.com/dslipak/pdf` v0.0.2 `read.go:853` is
  `panic(fmt.Errorf("unsupported filter %v", filter))`, and `applyFilter`'s `default`
  is `panic("unknown filter " + name)`. A PDF whose page content stream carries, e.g.,
  `/Filter /LZWDecode` reaches that panic through `page.Content()` inside
  `glyphRows`. The web layer's `recoverPanic` middleware converts it into a 500.
- Observed: a 500 with no user-facing explanation, instead of the 422 "this statement's
  completeness cannot be proven" the design promises. Nothing is written, so the money
  invariant survives; the failure *mode* is wrong.
- Expected: a parse error. `banking.Parse` already returns errors for every other
  unreadable-document case; a `recover()` around the page walk in `pdfDocument.pages()`
  would turn the library's panics into one more refusal.
- Note: this is the same class as F1 — untrusted input reaching a library that panics or
  loops. Fixing F1 alone leaves this one.

## Attacks I attempted and could NOT land

(in progress)
