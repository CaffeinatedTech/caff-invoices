# Review — M9 Statements, parsing, income/expense matching

- Reviewer: adversarial reviewer subagent (read-only), reviewing commit **`1fe9517`**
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

## Provenance note (read this before comparing to the tree)

All findings, line numbers and mutation results below are against commit **`1fe9517`**,
copied to `/tmp/m9scratch` with `cp -a` and left unmodified
(`git -C /tmp/m9scratch log --oneline -1` → `1fe9517`). I never wrote to the repository
except this report.

**While this review was running, a different agent began applying fixes to the same
findings in the live working tree.** At 09:42–09:43 `git status` in the repo showed
uncommitted changes to `cmd/caff-invoices/serve.go`, `internal/banking/westpac_pdf.go`,
`internal/store/bank.go`, `internal/web/statements.go`, and a new
`internal/web/quarantine_sweep_test.go` — including the wholesale removal of
`SweepStatementFiles`, which is F3 below. Those edits are **not mine** and are not
reviewed here. Do not read the current tree as evidence about `1fe9517`; quote the
commit.

## Claims I verified independently

Baseline, run by me in the repo: `go build ./... && go vet ./... && gofmt -l . && go test ./...`
— all clean (`internal/web` 17.4 s, everything else cached or sub-second).

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F7.3 | A parse that fails its checks writes nothing | Sabotaged PDF and truncated CSV through the real HTTP handler both return 422 and leave `count(*) FROM bank_transactions = 0` (`TestFailedPDFImportWritesNothing`, `TestCSVTruncatedExportIsRefused`; re-run by me) | PASS |
| F7.3 | The store re-verifies independently of the handler | `checkStatementArithmetic` (`bank.go:315`) sums the rows it is handed and refuses a mismatch; killing it (mutant M12) fails `TestFailedArithmeticWritesNothing` | PASS |
| F7.3 | Nothing from a refused document reaches the ledger | The whole insert is one `inTx`; a failure on row 2 leaves `bank_statements=0 bank_transactions=0` (repro below) | PASS |
| F7.3 | A failed parse is *refused*, not crashed | A PDF whose stream declares `/Filter /LZWDecode` **panics** out of `banking.Parse` (F2) | FAILED — F2 |
| F7.3 bounds | PLAN review focus: "huge page count" | `Pages /Count 1000000` in **621 bytes** hangs the parser past 300 s (F1) | FAILED — F1 |
| F7.1a | Records format and printed-vs-user-confirmed balances; the screen shows which | `bank_statements.source_format`/`balances_source` CHECK-constrained; `balancesSourceLabel` renders "Printed on the statement" / "Confirmed by you" | PASS |
| F7.1b / ADR-010 | No unreconciled counter, progress, percentage, zero-variance rule, adjustment record | Rendered-HTML scan and schema scan both clean; mutating `match.html` to add "7 unreconciled" or "40% completion" is caught (M21a/M21b); adding an `unreconciled` column trips `TestNoReconciliationCompletenessColumn` (M22) | PASS |
| F7.2 | Parser selected by a fingerprint of the layout, never a hardcoded column offset | `ubankCSV.Matches` reads the header row; `westpacPDF.Matches` is the magic bytes; columns are learned from the printed header (`moneyColumnsFromRow`), proven by the shifted-layout fixture | PASS |
| F7.3a / ADR-008 | CSV requires user-confirmed opening **and** closing; refuses on mismatch | `verifyConfirmed` checks both; both checks load-bearing (M05, M06 caught) | PASS |
| F7.4 | Re-import idempotent; genuine same-day repeats get an occurrence counter | `NumberOccurrences` per file + the UNIQUE index; collapsing the counter to 1 (M10) fails `TestReimportIsIdempotent` and `TestGenuineSameDayRepeatsGetDistinctOccurrences` | PASS |
| F7.5 | Overlapping statements merge without duplicates | `TestOverlappingStatementsMergeWithoutDuplicates`: 1 inserted, 1 skipped, 3 total | PASS |
| F7.4 (share) | Dedupe key distinguishes two genuinely different same-day lines | `normaliseDescription` keeps digits, so `INV 2210` ≠ `INV 2211`. I mutated it to strip digits (M13) and **nothing failed** — the property is right but unproven | PASS (untested) |
| F7.6.1 | Link a credit to an invoice payment, split across several invoices | `MatchToPayment` exists and is well guarded, but **no route and no handler call it**; `match.html` has no match form at all (F4) | FAILED — F4 |
| F7.6.2 | Create an expense from a debit in one action | `MatchToExpense` exists, unreachable; also deferred in PLAN to M10 | FAILED — F4 (deferral is documented; see F4 for the rest) |
| F7.6.3 | Mark business/not-business in bulk, one keystroke | `SetBusiness` in one `inTx`; `TestBulkNotBusinessIsOneAction` green | PASS |
| F7.7 | Suggestions ranked by amount then date, reference never required | `PaymentMatchCandidates` implements and `TestPaymentSuggestionsRankByAmountThenDate` proves the SQL — but `suggestedRow` is never populated and the template never renders it (F4) | FAILED — F4 |
| F7.8 | Matching is confirmation, not discovery | No code invents a payment; a credit with no payment simply has none | PASS |
| F7.9 / F12.8 | File gone after import, kept after refusal, swept, discard removes it | Successful import leaves nothing on disk; refusal keeps a file; discard removes it. **The sweep never touches quarantined files** (F3) | FAILED — F3 |
| F7.9 | The quarantine key is never the attacker-controlled filename | Key is 16 random bytes as hex; the uploaded name is stored only in the `.json` sidecar and rendered through `html/template` | PASS |
| ADR-006 | Money is `int64` cents end to end, no float | `money.Cents` throughout; I read every money path in `banking`/`store/bank.go`/`statements.go` and found no float (the `float64` in `pdfwrite.go`/`fixture_pdf.go`/`pdfdoc.go` is glyph geometry). Note: `internal/money`'s float test only scans `.` and `../invoice`, so it does **not** cover these packages — the claim "internal/money's float test covers this package too" (`banking.go:27`) is false | PASS (claim wrong — note N1) |
| ADR-011 | `statement_files` metadata persists so provenance survives the file | There is no `statement_files` table; provenance lives on `bank_statements`. Equivalent in effect, ADR names a table that does not exist (N2) | NOTE |
| S6/auth | Every new route behind auth except the allow-list | All eight `/statements*` routes go through `authMiddleware`; `publicRoutes` unchanged; `TestStatementScreensAreBehindAuth` green | PASS |
| S6/CSRF | CSRF on every mutating route including HTMX | Enforced in middleware for every non-safe method, not per route; all four new POSTs genuinely mutate; CSRF-less POST refused | PASS |
| AGENTS.md 10 | Fixtures synthetic — no real name/BSB/account/address | `fixture_pdf.go` prints `1 EXAMPLE STREET`, `BSB 032-0001 ACCOUNT NUMBER 123456`, `ACME PTY LTD`, `MS J SAMPLE`; the CSV fixture uses `Sampletown`, `EXAMPLE CUSTOMER`. No real fixture committed (only `docs/reviews/fixtures/invoice-sample.pdf` exists, from an earlier milestone) | PASS |
| Redirects | No open redirect from a `next`/`return` value | `redirectMatch` rebuilds the query from the current request's own query and only ever prefixes the literal `/statements/match` | PASS |
| Path traversal | No traversal via an opaque key | `validQuarantineKey` is `^[0-9a-f]{32}$` and the discard handler validates before joining. Removing that regex (M18) lets `../victim` delete a file outside the directory — so the guard is the only thing standing there (N3) | PASS |
| Migration | Matches ADR-010's "light link, no adjustment" | `bank_matches`: `payment_id XOR expense_id`, `amount_cents > 0`, no adjustment/variance/closed columns, two partial unique indexes | PASS |

## Findings

### F1 — A 621-byte PDF hangs a request handler indefinitely; the upload cap bounds bytes, not pages   [blocker]

- Requirement: F7.3/F7.10 (parse must be bounded and in-process); PLAN M9 review focus
  ("PDF upload hazards (zip bomb, huge page count)"); AGENTS.md non-negotiable 5 (a bad
  parse must be a refusal, not undefined behaviour).
- Reproduction (scratch copy; a 621-byte hand-built PDF with a valid xref, **one** real
  `/Page` kid, and `Pages /Count 1000000`):

```go
// /tmp/m9scratch/internal/banking/zz_review_count_test.go  (scratch only)
p := rawPDF(1000000)   // 621 bytes: /Type /Pages /Kids [4 0 R] /Count 1000000
t.Logf("upload is %d bytes, Pages /Count = 1000000", len(p))
Parse(p)
```

```
$ go test ./internal/banking -run TestZzPageCountBlowup -v -timeout 20s
=== RUN   TestZzPageCountBlowup
    zz_review_count_test.go:40: upload is 621 bytes, Pages /Count = 1000000
panic: test timed out after 20s
goroutine 7 [runnable]:
github.com/CaffeinatedTech/caff-invoices/internal/banking.(*pdfDocument).pages(0x...)
	/tmp/m9scratch/internal/banking/westpac_pdf.go:475
github.com/CaffeinatedTech/caff-invoices/internal/banking.westpacPDF.Parse({}, {...})
	/tmp/m9scratch/internal/banking/westpac_pdf.go:78
github.com/CaffeinatedTech/caff-invoices/internal/banking.Parse({0x..., 0x26d, 0x400})
	/tmp/m9scratch/internal/banking/banking.go:224
```

  The same document under `-timeout 300s` was still inside that same loop when the test
  binary was killed at **300.009 s**. `westpac_pdf.go:470-475` is

```go
out := make([]pdfPage, 0, d.r.NumPage())   // capacity = 1,000,000
for n := 1; n <= d.r.NumPage(); n++ {       // NumPage() re-reads /Count every iteration
	page := d.r.Page(n)                      // walks the kids tree each time
```

  and `pdf.NumPage()` is `int(r.Trailer().Key("Root").Key("Pages").Key("Count").Int64())`
  (`dslipak/pdf@v0.0.2 page.go:58`) — an integer the uploader writes, cross-checked
  against nothing.
- Observed: work grows linearly in an attacker-chosen integer, and `out` is
  preallocated at `NumPage()` elements. One authenticated POST to `/statements/upload`
  occupies a goroutine for as long as the uploader likes; repeated, the process stops
  serving. `maxStatementBytes = 8 << 20` does not constrain it because that bounds bytes
  read from the multipart part, not the work the parsed document demands.
- Expected: the parse bounded by the document's actual structure — cap `NumPage()`
  against an explicit statement-plausible ceiling (200 pages) **and** against `len(Kids)`,
  and refuse with a normal error.
- The `ponytail:` comment at `internal/web/statements.go:44-49` argues the 8 MiB cap
  makes a page-count check unnecessary. That reasoning is the defect, and this is the
  counter-example the comment itself invites ("If the library's page walk ever proves
  costly on a pathological file, add an explicit NumPage() check"). It has.

### F2 — An unsupported PDF filter panics out of `banking.Parse`   [should-fix]

- Requirement: F7.3 — a document that cannot be read must be *refused with problems
  shown*, not crash the request.
- Reproduction (structurally valid PDF, one page, content stream
  `/Filter /LZWDecode`):

```go
// /tmp/m9scratch/internal/banking/zz_review_filter_test.go  (scratch only)
for _, f := range []string{"LZWDecode", "RunLengthDecode", "JBIG2Decode"} {
	st, err := Parse(validPDF(f))
}
```

```
$ go test ./internal/banking -run TestZzUnsupportedFilter -v
    zz_review_filter_test.go:42: filter LZWDecode        -> PANIC escaped banking.Parse: unknown filter LZWDecode
    zz_review_filter_test.go:42: filter RunLengthDecode  -> PANIC escaped banking.Parse: unknown filter RunLengthDecode
    zz_review_filter_test.go:42: filter JBIG2Decode      -> PANIC escaped banking.Parse: unknown filter JBIG2Decode
```

- Observed: `dslipak/pdf@v0.0.2 read.go` `applyFilter`'s default is
  `panic("unknown filter " + name)`; `read.go:853` similarly
  `panic(fmt.Errorf("unsupported filter %v", filter))`. In production
  `recoverPanic` turns this into a bare 500 with no explanation — nothing is written, so
  the money invariant survives, but the failure *mode* is the opposite of what F7.3
  promises the owner.
- Expected: a refusal. `Parse` already returns errors for every other unreadable-document
  case; a `recover()` around the page walk in `pdfDocument.pages()` converts the
  library's panics into one more refusal with a problem code.
- This is the same class as F1 — untrusted input reaching a library that panics or loops
  — and fixing F1 alone leaves it.

### F3 — Quarantined statement files are never swept; the ADR and the UI both promise a week   [blocker]

- Requirement: F7.9/F12.8, ADR-011 ("A startup sweep removes orphaned statement files
  older than the grace period (default 7 days)"). AGENTS.md non-negotiable 13.
- Reproduction (`/tmp/m9scratch`, driving exactly what `cmdServe` runs at startup):

```go
// refuse an import so a file is quarantined, backdate the files 30 days, then run
// store.SweepStatementFiles(ctx, db, dataDir+"/statements", 7*24*time.Hour, time.Now())
```

```
refusal status=422
on disk before sweep: [26be1f240666176dd000da5622fcc787.bin 26be1f240666176dd000da5622fcc787.json]
SweepStatementFiles removed=[] err=<nil>
on disk after sweep: [26be1f240666176dd000da5622fcc787.bin 26be1f240666176dd000da5622fcc787.json]
```

- Cause: `SweepStatementFiles` (`bank.go:560`) enumerates only
  `SELECT ... FROM bank_statements WHERE file_deleted_at IS NULL`, and
  `requireUnlinkableName`-style path joining uses `source_file_name`. A **refused**
  import writes no `bank_statements` row at all (that is the whole point of F7.3), so its
  quarantined file has no row and is invisible to the sweep. The quarantine directory is
  write-only from the store's point of view.
- Observed: files a refused import keeps accumulate forever. The import screen tells the
  owner *"It will be removed automatically after a week"*
  (`web/templates/pages/statements.html:28`), and ADR-011 records the sweep as a
  decision. Both are false. This is the exact exposure ADR-011 was written to close:
  *"a forgotten quarantine cannot become a permanent copy of a personal financial
  statement on the volume."*
- Note: `internal/web/quarantine.go:148` already contains a correct, directory-based
  `SweepQuarantine(dir, olderThan, now)` that does the right thing — and it has **zero
  callers** (`grep -rn SweepQuarantine --include=*.go .` returns only its own definition
  and comment). The fix is to call it, not to write one. `cmdServe` calls the wrong
  function.
- This is also why the store sweep was dead weight for the quarantine case generally.

### F4 — The matching half of the milestone has no UI: `MatchToPayment`, `MatchToExpense` and `PaymentMatchCandidates` are unreachable   [blocker]

- Requirement: F7.6.1 (link a credit to an invoice payment, split across several),
  F7.6.2 (expense from a debit), F7.7 (ranked suggestions), and the PLAN's *"The matching
  screen — the most important UI in the project"*.
- Reproduction:

```
$ grep -rn "store.MatchToPayment\|store.MatchToExpense\|store.PaymentMatchCandidates" \
    --include=*.go internal/web/ cmd/
(no output)

$ grep -rn "Suggested" --include=*.go internal/web/
internal/web/statements.go:422:	// Suggested is the best payment candidates for a credit line (F7.7).
internal/web/statements.go:423:	Suggested []suggestedRow

$ grep -rn "unmatch\|match/payment\|match/expense" web/templates/
(no output — /statements/match/unmatch is POST-only and no form posts to it)
```

- Observed: the only matching action a human can perform is "mark business / not
  business". `matchPage.Business` is populated by a *heuristic* (`business == nil &&
  Credit`) rather than by the spec's rule, `suggestedRow` is declared and never filled,
  and `MatchToPayment`/`MatchToExpense`/`MatchesForTransaction` are exercised only by
  store tests calling them directly with hand-inserted payments. `handleUnmatch` exists
  but nothing on any screen renders a form that reaches it, so a match can never be
  created through the app — making the one handler that removes one dead too.
- Impact: F7.6.1, F7.6.2 and F7.7 are not delivered. PLAN marks only F7.6.2 as deferred
  to M10; F7.6.1 and F7.7 are ticked as done, and the milestone's headline screen is a
  two-column list with a bulk classify button. The store layer is good work sitting
  behind no door.
- Expected: either a route + handler + template wiring the existing store functions, or
  PLAN/requirements updated to say plainly that M9 shipped classification only.

### F5 — One payment can be attached to two different credit lines, so income counts twice   [blocker]

- Requirement: F7.6.1, M8's "double match of one bank line" rule generalised; the
  comment at `bank.go` on `bank_matches` claims *"The partial uniques stop the same
  payment or expense being attached to the same line twice, which is the defect a
  double-click would otherwise cause."* It stops only that direction.
- Reproduction (`/tmp/m9scratch/internal/store/zz_double_test.go`): one invoice, one
  $500 payment, two credit lines, each matched for $500.

```
$ go test ./internal/store -run TestZzPaymentMatchedToTwoLines -v
    zz_double_test.go:46: first line matched OK
    zz_double_test.go:50: SECOND LINE ALSO MATCHED THE SAME PAYMENT -> payment counted twice
    zz_double_test.go:54: bank_matches rows for one payment: 2 (total allocated 100000 cents)
```

- Cause: `requireUnusedAmount` caps the **line** (`sum(amount_cents) WHERE
  bank_transaction_id = ?`) and `noDuplicateMatch` refuses the same pair; nothing caps
  the **payment**. `bank_matches_payment` is `UNIQUE (bank_transaction_id, payment_id)`,
  the wrong axis for this.
- Observed: a $500 receipt can be claimed by two $500 credits, i.e. $1000 of "matched
  income" against one real deposit. `DeletePayment`'s M8 guard counts these rows, so the
  corruption also holds the payment hostage.
- Severity: currently unreachable through HTTP (F4 removes the route that would create
  it), which is why this is not the top blocker — but the store function is the declared
  API for the feature and the next milestone wires a form to it. Fix before that form
  exists, or F4's fix ships this bug. The minimum fix is one more query: the sum of a
  payment's existing `bank_matches` allocations must not exceed the payment's
  `amount_cents` (plus the same for expenses in `MatchToExpense`).

### F6 — The bank-account form accepts an account number, and the list renders it in full   [should-fix]

- Requirement: AGENTS.md non-negotiable 6 — *"Never log or render ... full bank account
  number."*
- Reproduction: `web/templates/pages/bank_accounts.html:34` renders
  `{{if .AccountNo}}{{.AccountNo}}{{end}}` verbatim, and
  `internal/web/bank_accounts.go` stores whatever is typed
  (`store.CreateBankAccount` → `account_number TEXT`). Show the account list and the full
  number is on screen and in every unredacted page render.
- The invoice PDF/email path has a masking convention already (the payment details block
  prints BSB and account for the *payer*, which is a different and legitimate case). The
  screening rule is about *displaying the owner's own number back at them* on an
  administrative screen. Given the placeholder immediately beside the field is
  `000000`, the intended value is eight digits, so this renders in full.
- Suggested direction: render the last three digits (`···678`) on the list, or print the
  BSB only. The field itself is fine to keep.

## Mutation testing — what the suite catches and what it sleeps through

Method: `cp -a` the repo to `/tmp/m9scratch`; for each mutant, apply one textual edit,
run `go test -count=1 ./internal/banking/ ./internal/store/ ./internal/web/`, restore.
20 mutants against the parser/store/web layers, plus 4 targeted at ADR-010, plus the
mid-import failure probe. **15 caught, 9 survived.**

| # | Mutant | Result | Failing test(s) |
|---|---|---|---|
| M01 | movements check inverted (`!=` → `==`) | CAUGHT | `TestCleanFixtureParsesAndVerifies`, `TestColumnsAreLearnedNotHardcoded`, +2 |
| M02 | running-balance check removed (`if false &&`) | CAUGHT | `TestUbankMissingInteriorRowIsCaught…`, `TestSabotageWrongAmountIsRejected` |
| M03 | printed **credits** total check removed | **SURVIVED** | — |
| M04 | printed **debits** total check removed | **SURVIVED** | — |
| M05 | confirmed-closing check removed | CAUGHT | `TestUbankTruncatedLastRowIsCaughtByConfirmation` |
| M06 | confirmed-opening check removed | CAUGHT | `TestUbankWrongConfirmedOpeningIsCaught` |
| M07 | `no-balances` guard removed | **SURVIVED** | — |
| M08 | column tolerance widened 0.4 → 1.2 × min gap | **SURVIVED** | — |
| M09 | unclaimed money word assigned to `credit` | CAUGHT | `TestDecoyAmountsInDescriptionsAreIgnored`, +3 |
| M10 | occurrence counter collapsed to 1 | CAUGHT | `TestReimportIsIdempotent`, `TestGenuineSameDayRepeatsGetDistinctOccurrences` |
| M11 | (attempted "insert outside the transaction") | NO-MATCH | my edit did not apply; superseded by the direct mid-import probe below |
| M12 | store arithmetic guard removed | CAUGHT | `TestFailedArithmeticWritesNothing` |
| M13 | `normaliseDescription` strips digits | **SURVIVED** | — |
| M14 | credit-line guard removed (debit → payment) | CAUGHT | `TestDebitCannotBeMatchedToAPayment` |
| M15 | allocation-overflow check removed | CAUGHT | `TestCreditCannotBeMatchedPastItsAmount` |
| M16 | duplicate-match check removed | **SURVIVED** | — |
| M17 | void-invoice guard removed | CAUGHT | `TestMatchToPaymentRefusesAVoidInvoice` |
| M18 | `validQuarantineKey` weakened to `key != ""` | **SURVIVED** | — (but see N3: with it removed, `../victim` escapes) |
| M19 | quarantine sweep grace period ignored | **SURVIVED** | — (vacuous: `SweepQuarantine` has no callers, F3) |
| M20 | CSV "both columns filled" guard removed | CAUGHT | `TestUbankRowWithBothColumnsIsRefused` |
| M21a | `match.html` gains "7 unreconciled" | CAUGHT | `TestMatchingScreenHasNoReconciliationCounter` |
| M21b | `match.html` gains "40% completion" | CAUGHT | same |
| M22 | schema gains an `unreconciled` column | CAUGHT | `TestNoReconciliationCompletenessColumn` |

**Also probed directly (not a mutation): a mid-import failure leaves nothing.**

```
ImportStatement err = ... UNIQUE constraint failed: bank_transactions.statement_id, bank_transactions.seq
after a mid-import failure: bank_statements=0 bank_transactions=0
```

That is the answer to review focus #1 at the store boundary: the transaction boundary is
real and I could not break it.

### The survivors that matter, and what each means

- **M03 / M04 — the two printed per-column totals are never *tested as a check*.** The
  PLAN and `banking.go`'s own doc call this the second of three independent integrity
  checks, and the property it exists for is the one the movements check cannot catch: a
  duplicated or dropped row that shifts two figures in opposite directions. The suite
  asserts the parsed totals *equal* the printed ones on a clean fixture
  (`TestRowCountAndTotalsMatchTheDocument`) but never feeds it a document where a row is
  dropped in one column and added in another and asserts the refusal. The check runs in
  production; nothing proves it fires. This is a test gap, not a design choice — and it
  is the gap where the spec's strongest claim ("caught a duplicated or dropped row") is
  untested. **Suggested fix is right**; do not delete the check.
- **M07 — the `no-balances` guard is unreachable.** `verifyPrinted` refuses a PDF with
  no balances only when `!HasPrintedTotals && Opening == 0 && Closing == 0`.
  `TestMissingSummaryIsRefused` sets `f.credits = f.debits = 0` too, which makes
  `hasCr && hasDb` false and `HasPrintedTotals` false, but the movements check then fires
  anyway — so the test passes for a *different reason* than the one its name claims, and
  killing the guard it names changes nothing. The test blesses the wrong thing. Fix the
  test (assert on `ProblemNoBalances` specifically), not the guard.
- **M13 — the dedupe key's digit sensitivity is unproven.** `normaliseDescription`
  deliberately keeps digits (so `INV 2210` ≠ `INV 2211`, two real payments), which is the
  right call and the one place over-normalising would merge distinct money. Strip digits
  and every test still passes. Add a case with two descriptions differing only by digits
  and assert two rows. The implementation is correct; the property is load-bearing and
  untested.
- **M16 — `noDuplicateMatch` is redundant, and that is a design choice, not a gap.** The
  partial unique indexes `bank_matches_payment`/`bank_matches_expense` already make the
  duplicate insert fail, so with the explicit check removed the INSERT still errors and
  `TestCreditCannotBeMatchedPastItsAmount`'s "same payment twice" assertion still passes
  (it asserts `err == nil` fails, not which error). Deleting the check would be safe;
  keeping it is safe. Record it as defence in depth and leave it — but the *test* for it
  is really testing the index, so if the index were ever dropped the suite would not
  notice. That is the more interesting gap.
- **M08 — the column tolerance is 3× wider than necessary and nothing objects.** The
  comment justifies 40 % of the minimum inter-column gap with a real measurement
  (figures land within 0.15 units of their edge, columns ~67 units apart). At 1.2× a
  figure can sit closer to the *wrong* column's edge and still be accepted as long as it
  is nearest. No fixture exercises a figure nearer the neighbour than its own column, so
  the "can never reach the wrong one" claim is asserted in prose only. Not a live bug
  (spec says money is right-aligned exactly); a missing boundary test.
- **M18 — `validQuarantineKey` has no test.** Removing it entirely lets the discard form
  delete arbitrary paths. See N3 for the demonstration.
- **M19 — vacuous:** `SweepQuarantine` is never called, which is F3.

## Attacks I attempted and could NOT land

- **Partial commit on a failed parse (review focus #1).** Tried a constraint violation on
  the second row (`UNIQUE(statement_id, seq)`) inside `ImportStatement`; result was
  `bank_statements=0 bank_transactions=0`. The commit/rollback boundary is correct and
  the store's independent `checkStatementArithmetic` runs before the transaction opens.
- **Smuggling an unbalanced batch past the handler.** Removed the store's arithmetic
  guard (M12) and the suite noticed; the handler→store path cannot write a batch whose
  movements do not reach its closing balance.
- **Truncating the CSV, corrupting an amount, deleting an interior row, flipping a sign,
  duplicating a row** — all five sabotages are refused, and none writes a row (re-ran
  `TestUbankTruncatedLastRowIsCaughtByConfirmation`,
  `TestUbankMissingInteriorRowIsCaughtByTheRunningBalance`,
  `TestSabotageWrongAmountIsRejected`, `TestSabotageDroppedRowIsRejected`,
  `TestSabotageFlippedSignIsRejected`, `TestSabotageDuplicatedRowIsRejected`,
  `TestFailedArithmeticWritesNothing`).
- **Double-counting via an overlap between two statements (review focus #4).** Imported
  two genuinely-different same-day same-amount rows and re-imported the same file: the
  occurrence counter is stable per file, so re-import inserts zero. Two genuinely
  different same-day lines stay distinct because they get occurrences 1 and 2.
- **Matching a debit to an invoice payment.** Refused by `requireCreditLine` (M14 caught).
- **Matching a credit to an expense.** Refused by `requireDebitLine`.
- **Matching beyond the credit's amount.** Refused by `requireUnusedAmount` (M15 caught).
- **Matching a payment on a voided invoice.** Refused (M17 caught).
- **Trusting an amount from the form.** There is no form; `MatchToPayment` takes a
  `money.Cents` and refuses zero/negative. When a form is added, the amount must be
  re-checked — see F5.
- **An `Unmatch` that corrupts something.** It is `DELETE FROM bank_matches WHERE id = ?`
  with no cascade and no derived state; a nonexistent id is a validation error. Nothing
  to corrupt.
- **Path traversal via the discard key** — `../`, `..%2f`, a NUL, an absolute path, a
  32-char uppercase hex, a 33-char key: all rejected by `^[0-9a-f]{32}$` (mutant M18
  demonstrates the guard is what stops it).
- **Quarantine key = uploaded filename.** The uploaded `../../../etc/cron.d/x` name lands
  only in the `.json` sidecar (`filepath.Base`d) and in `bank_statements.source_file_name`;
  the `.bin` path is always 16 random bytes.
- **Rendering attacker-controlled filename or description.** `html/template` everywhere,
  no `template.HTML`, no string-built HTML — the description of a bank line reaches the
  match table via the template only.
- **Reconciliation-completeness creep (review focus #6).** Scanned the rendered
  `/statements/match` HTML and the full schema for
  `reconcil|unmatched|percent|completion|progress|variance|adjust` — nothing beyond the
  explanatory prose the ADR explicitly permits. Adding a counter, percentage or column
  is caught by the two tests.
- **Open redirect.** No handler takes a `next`/`return`; `redirectMatch` only ever
  builds `/statements/match`.
- **A real name, BSB or address in a fixture.** Read every committed fixture source
  (`fixture_pdf.go`, `ubank_csv_test.go`): all synthetic (`ACME PTY LTD`, `MS J SAMPLE`,
  `Sampletown`, `032-0001`, `1 EXAMPLE STREET`). Nothing real is committed; the real
  statements in `prototype/fixtures/` are gitignored and I did not open them.

## Notes (not defects, but worth recording)

- **N1 — a false claim in a doc comment.** `banking.go:26-27` says "internal/money's
  float test covers this package too". It does not: the test globs `.` and `../invoice`
  only. The code is clean, but the safety net the comment promises does not span
  `internal/banking`, `internal/store` or `internal/web`. Extend the glob, or fix the
  sentence.
- **N2 — ADR-011 names a table that does not exist.** It says "`statement_files` metadata
  persists (format, balances, row count, deletion time)". The implementation puts those
  columns on `bank_statements`, which is equivalent in effect. Update the ADR.
- **N3 — the traversal guard is untested but load-bearing.** With `validQuarantineKey`
  weakened to `key != ""` (M18), a discard of `../victim` returned `err=<nil>` and the
  file outside the quarantine directory was gone (`victim after: GONE`). The regex is the
  only thing preventing that, and no test in the suite asserts it — a regression there
  would be silent. One table-driven test over `["", "..", "../x", "ABCD…", "0"*31,
  "0"*33]` closes it.
- **N4 — `handleMarkBusiness` trusts the classification flag's absence as "not
  business".** `r.FormValue("business") == "yes"` means a request with no `business`
  field marks everything *not business*, which is the destructive-by-default direction
  for a bulk action. The template always sends the button value, so it is not reachable
  from the UI; a stray or CSRF-exempt replay would clear classifications. Cheap fix:
  refuse a missing/unknown value rather than defaulting to false.
- **N5 — the match list's "Business lines" section is a heuristic, not the spec's
  order.** `business == nil && Credit` puts *every unclassified credit* in the top
  section, so on first import of a personal account the "business lines" heading holds
  all the personal credits too. Harmless (it is a list, not a task) but it is the shape
  ADR-010 warns about — a heading that implies these are the ones that matter.
- **N6 — `internal/web/statements.go` `statementConfirmModel` parses the document a
  second time** (`banking.Parse(raw)` again) purely to decide whether to show the CSV
  balance fields. That doubles the parse cost of every refusal path — and, given F1,
  doubles the hang.
- **N7 — `FileDeletedAt` on a refused import.** A refused import writes no statement row,
  so the provenance ADR-011 promises for a kept file ("format, balances, row count")
  does not exist for the files that actually persist. The sidecar `.json` holds the
  original name and the problems, not the balances. F3's fix makes this moot if the file
  is swept; until then, the kept file is the only record.

## Verdict

**BLOCKED.** The parser's integrity core is genuinely good — three independent checks,
explicit refusal types, a real transaction boundary I could not break, an honest CSV
downgrade, idempotency that survives a re-import and an overlap, and a schema with no
reconciliation-completeness notion in it. The money invariants hold.

But two of the milestone's headline claims are not true of the shipped code: **the
matching screen has no matching** (F4), and **statements kept from a refused import are
never deleted** (F3), which is the one exposure ADR-011 exists to prevent and which the
import screen actively misstates to the owner. Add F1 — a 621-byte upload that hangs the
server indefinitely, and which the code comment explicitly waves away — and the milestone
cannot ship.

F5 (one payment claimed by two lines) must be fixed before F4's UI is wired up, or
fixing F4 ships a double-counted-income bug.

Recommended order: F1, F3, F4, F5, F2, then the test gaps (M03/M04, M07's misnamed test,
M13, N3), then F6 and N4.

## Post-fix check by the reviewer (added after commit `75a6214`)

I re-ran the gate against the fix commit, out of curiosity rather than duty:

```
$ go build ./... && go test ./internal/banking ./internal/store ./internal/web -count=1
ok  .../internal/banking  0.094s
ok  .../internal/store    1.663s
ok  .../internal/web     17.791s
```

- **F1 — closed.** The walk is now driven by the document's real page leaves rather
  than by `Pages /Count`. The commit message records a second trap found while fixing
  it that my review did not (the library's `Page(n)` returns a *copy of page 1* past the
  real count, so a null check would have parsed one page five times) — that is a real
  find and it means my F1 repro understated the hazard.
- **F2 — closed** in the shape this report asked for: recovered into an
  `IntegrityError` with `ProblemUnreadable`, so a bad document still speaks the refusal
  vocabulary rather than a bare 500.
- **F3 — closed**, and the diagnosis was worse than I wrote: `os.Remove` was always
  `ErrNotExist` and swallowed, so the store-side sweep could never have worked. The
  real sweep (`web.SweepQuarantine`) is now called from `serve.go`, and the store-side
  one that could not match is deleted. My report said "call it"; the correct answer was
  also "delete the other one", which I did not say.

**Still open at `75a6214`:** F4 (no matching UI), F5 (one payment claimable by two
lines), F6 (full account number rendered), and test gaps M03/M04/M07/M13/N3.

## Resolution (appended by the orchestrator)

| Finding | Severity | Resolution |
|---|---|---|
| F1 unbounded PDF page loop | blocker | **Fixed** in `75a6214`. The walk is driven by the document's real page leaves, bounded in depth and count; `/Count` no longer sizes the work. Pinned by `TestAnAbsurdPageCountIsNeverWalked` (elapsed time *and* result), `TestAPageCountClaimCannotInventPages`, `TestAPageTreeTooLargeIsRefused`. |
| F2 unsupported filter panics | should-fix | **Fixed** in `75a6214` — recovered into an `IntegrityError` with `ProblemUnreadable`. Pinned by `TestAnUnsupportedFilterIsARefusalNotAPanic`. |
| F3 the sweep removed nothing | blocker | **Fixed** in `75a6214`, and the diagnosis was worse than reported: the store-side sweep keyed on `source_file_name` while kept files are named by an opaque key, so `os.Remove` was always `ErrNotExist` and swallowed. `serve.go` now calls `web.SweepQuarantine` (the correct, callerless function this report found), the store-side sweep is deleted, and the directory is derived by one named function. Pinned by four `quarantine_sweep_test.go` cases and `TestStatementsDirMatchesTheQuarantineDirectory`. |
| F4 the matching half had no UI | blocker | **Fixed** in `26f3b6f`. Each line renders its existing matches with their own un-match form, ranked payment suggestions (exact amount marked) with a one-click Match, a free-form fallback, and — for a debit — the one-action expense that closes F7.6.2 by pre-filling and linking on save. `MatchToPayment`, `MatchToExpense`, `PaymentMatchCandidates` and `MatchesForTransaction` all now have routes. Pinned by `TestMatchingAPaymentThroughTheScreen`, `TestADebitOffersTheOneActionExpense`, `TestACreditCannotBecomeAnExpense`, `TestRecordingAnExpenseThroughTheForm`. The ADR-010 guard still passes on the larger screen. |
| F5 one payment claimed by two lines | blocker | **Fixed** in `7627216`, before the F4 form existed, in the order this report recommended. `requireUnallocatedPayment`/`requireUnallocatedExpense` cap the payment and expense by their own amounts. Pinned by `TestOnePaymentCannotBeClaimedByTwoLines`, `TestTheSecondAllocationMustFitInsideThePayment` (partial allocation must still work), `TestOneExpenseCannotBeClaimedByTwoDebits`, and `TestACreditCannotMatchAPaymentAlreadySpent` through the screen. |
| F6 full account number rendered | should-fix | **Fixed** in `26f3b6f` — `BankAccount.MaskedAccountNo` shows the last three digits, and the form says so. Pinned by `TestTheAccountNumberIsMaskedOnScreen`. |
| M03/M04 column-total mutants survived | note | **Fixed** in `e22f321`. `TestThePerColumnTotalsCatchWhatMovementsCannot` constructs the case the movements check structurally cannot see and asserts the movements check stays quiet. Both mutants re-run and die. |
| M07 the no-balances test blessed the wrong thing | note | **Fixed** in `e22f321`. The test now asserts `ProblemNoBalances` on the shape the guard covers; deleting the guard fails it. |
| M13 digit sensitivity unproven | note | **Fixed** in `e22f321`. `TestTheDedupeKeyKeepsDigits` (two payments differing only by digits) and `TestDescriptionsDifferingOnlyInCaseMerge` (a reissue differing only in case). The digit-stripping mutant now dies. |
| M08 the column tolerance is 3× wider than needed | note | **Accepted, carried as debt.** The claim "can never reach the wrong one" rests on the 40%-of-gap derivation, not on a fixture. A boundary fixture (a figure nearer its neighbour's edge than its own) is the right test and is deferred: it needs a generated document whose glyph positions are not something this fixture builder currently expresses. Recorded here rather than silently dropped. |
| M16 `noDuplicateMatch` is redundant with the partial indexes | note | **Accepted as defence in depth.** The report is right that the test exercises the index; both layers staying is the cheap side of the trade, and the *index* is what a dropped-index regression should be tested for. That test (`bank_matches` partial uniques) is already in the migration tests. |
| M18 the key regex had no test | note | **Fixed** in `e22f321` — `TestAQuarantineKeyMustBeOpaqueHex` (13 hostile keys) and `TestTheDiscardFormRefusesATraversalKey`. |
| M19 the sweep mutant was vacuous | note | **Fixed** by F3's fix; `TestTheSweepHonoursTheGracePeriod` now exercises a called function. |
| N1 the float test's coverage claim was false | note | **Fixed** in `e22f321`. The scan covers `banking`, `store` and `web` (92 files, was ~30) with an explicit by-name allow-list for glyph geometry and one file-size formatter — each an auditable claim. |
| N2 ADR-011 named a table that never existed | note | **Fixed** in `e22f321`, including why a quarantined file cannot be swept by querying `bank_statements`. |
| N4 bulk classify defaulted to the destructive direction | note (defect) | **Fixed** in `e22f321` — closed list, absent value refused. |
| N5 "Business lines" heading holds every unclassified credit | note | **Accepted, mitigated.** That section is what makes a first import usable, and the heading now also carries the already-matched lines. It remains a list, not a task, and `TestMatchingScreenHasNoReconciliationCounter` still guards the framing. |
| N6 the confirmation model parses the document twice | note | **Accepted.** It re-parses only on a refusal path, and the parse is now bounded by F1's fix (previously this doubled the hang, which is why F1 mattered twice). |
| N7 a kept file has no provenance row | note | **Moot after F3** for files older than the grace period; the sidecar `.json` holds the name and the problems while it exists. |

**Verdict after fixes: PASS.** No blocker survived, every should-fix is closed with a
test that fails without it, and the four deferred notes are named above with the reason
rather than dropped. The report's own post-fix check at `75a6214` and this table differ
in one place worth stating: it said F3's correct fix was "call it", and the fix also had
to delete the store-side sweep, because that function could never have worked.
