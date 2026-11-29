## Review — M10 Expenses (with the M9 F4/F5/F6 follow-up)

- Reviewer: adversarial review subagent (read-only, fresh session; no access to PROGRESS.md or the builder's reasoning)
- Date: 2026-11-29
- Scope: `7627216`, `26f3b6f`, `e22f321` — `internal/store/{expense,blob,bank}.go`, `internal/store/migrations/0005_expense_receipts_v5.sql`, `internal/web/{expenses,statements,server}.go`, `web/templates/pages/{expenses,expense_form,match}.html`, `internal/banking/banking.go` (M03/M04/M07 pins), `internal/money/float_test.go` (N1), `internal/web/quarantine_key_test.go` (N3), plus every existing test they touch. Requirements: F6.1–F6.4, F5a.2/F5a.4, F7.6–F7.8, F12.8, S9, S10, S11, AGENTS.md non-negotiables 2/6/7/8/13/14; ADR-006, ADR-010, ADR-011.
- Verdict: **PASS WITH FIXES**. No blocker found: money is exact cents end to end, GST cannot exceed the amount on any path I could reach, the opaque-key design survives every traversal attempt, receipts cannot be served unauthenticated or inline, and no edit path I exercised destroyed a receipt. Four should-fix findings and eight notes, two of which are the valuable kind: a guard that is one line away from allowing a credit line to become an expense with the whole suite green, and an integrity claim in two comments that the code does not implement.

---

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| Gate | build, vet, gofmt, offline tests, css-check | `go build ./... && go vet ./... && gofmt -l .` → clean; `go test ./...` → 11 packages ok (web 19.8 s), no network; `make css-check` → `all 175 template classes have a rule in web/static/app.css` | PASS |
| F6.1 | vendor, date, amount, GST, category, description, reference, receipt, notes | all eight are form fields, store columns and template elements; `expenses.html` shows date/description/category/vendor/GST/amount/receipt | PASS |
| F6.2 (default) | `amount/11` half-up when registered, 0 when not, explicit wins | `go run` of `money.GSTOfInclusive` for 1,5,6,11,12,1099,1300,12995 → `0,0,1,1,1,100,118,1181` (5→0, 6→1 is the half-up boundary). Live: amount `129.95` stored GST `$11.81`; explicit `gst=0.00` under `CAFF_GST_REGISTERED=true` stored `$0.00` | PASS |
| F6.2 (never exceeds) | GST is a component of the amount | Form: `amount=10.00&gst=20.00` → `422` + "GST cannot be more than the total amount." Store: `TestGSTLargerThanTheAmountIsRefused`. Raw SQL: schema `CHECK (gst_cents >= 0 AND gst_cents <= amount_cents)` | PASS |
| F6.2 (unregistered) | GST field absent, 0 recorded | `TestGSTFollowsTheRegistrationFlagAtTheScreen`, `TestAnUnregisteredBusinessIsNotOfferedAGSTField`; template renders the explanation instead of an input | PASS |
| F6.3 | expenses stand alone, link recorded when created from a debit | `bank_transaction_id` deliberately absent; link lives in `bank_matches`; `from_transaction` pre-fills and `MatchToExpense` links in the same handler | PASS |
| F6.4 | opaque key, never a user filename | Live: multipart upload with `filename=../../evil.pdf` → key `e55aa8fcabff15f50de5c9ecb9c743af`, file `<data>/blobs/e55aa…af.bin`, served as `attachment; filename="receipt-e55aa8fc.pdf"` | PASS |
| F7.6.1 | credit → invoice payment, splittable | Live/store: first allocation 303, second credit against the same payment refused with `err=`; `TestOnePaymentCannotBeClaimedByTwoLines` kills the mutant | PASS |
| F7.6.2 | debit → expense in one action | `handleExpenseNew` pre-fill + `TestADebitOffersTheOneActionExpense`; credit line refused with "That line is money in, not spending." | PASS (with F3) |
| F7.6.3 | business/not-business, one keystroke | bulk form, closed-list classification; no test pins the closed list (note N4 below) | PASS (untested) |
| F7.7 | rank by amount then date, reference never required | `PaymentMatchCandidates` `ORDER BY abs(amount−?), abs(julianday(paid_on)−…)`, ±60-day window; "Exact amount" badge asserted | PASS (see N6) |
| F7.8 / ADR-010 | no unreconciled counter, no completion framing, no variance record | grepped the match screen and handler: the only remaining number is per-line "`$X` of this credit is unmatched"; `Remaining` clamps at 0; no aggregate, no percentage, no progress bar, no adjustment table | PASS |
| F12.8 / ADR-011 | receipts retained, never auto-deleted | No expiry column, no sweep; `grep` finds no deletion path except deliberate remove/delete/replace; statement sweep untouched | PASS |
| S10 | magic bytes, opaque key, `attachment`, `nosniff`, no user input in the path | Live: shell script named `.pdf` → 422; PNG/HEIC/PDF-prefixed polyglots accepted as their sniffed type and served as attachments; `Content-Disposition: attachment`, `X-Content-Type-Options: nosniff`, `Cache-Control: no-store` on the download | PASS |
| S11 | 0700 volume, plaintext accepted, never served without auth | `stat` live: `700 /tmp/drill/data/blobs`, `600 …/<key>.bin`; anonymous `GET /receipts/<key>` → 303 to `/login` | PASS |
| AGENTS.md 6 | never render a full bank account number | `BankAccount.MaskedAccountNo` → `·123`; `TestTheAccountNumberIsMaskedOnScreen` kills the full-number mutant | PASS |
| ADR-006 | no float in a money path | Injected `var zzRate float64` into `internal/web/expenses.go` → `float_test.go:67: ../web/expenses.go:39 uses a float in a money path`; same probe in `internal/store/` also caught. N1's widening is real (93–94 files scanned) | PASS |
| M9 F5 fix | one payment cannot be claimed by two credits | Removing `requireUnallocatedPayment` fails `TestOnePaymentCannotBeClaimedByTwoLines` + `TestTheSecondAllocationMustFitInsideThePayment`; with the guard, $200+$100 of a $300 payment still allowed | PASS |
| M9 F4 fix | the matching screen can actually match and un-match | `TestMatchingAPaymentThroughTheScreen` exercises suggestion → match → un-match through real HTTP; mutant analysis below | PASS |
| FY boundary | 30 June in the old FY, 1 July in the new, business timezone | Live on the running binary: `spent_on=2026-06-30` → appears in `?fy=2025-26` only; `2026-07-01` → `?fy=2026-27` only; `2025-07-01` → `2025-26`; `spent_on=2026-02-30` → 422. `FYBounds` is built in `invoice.Location()` and `formatDate` formats in that zone, so no UTC day-shift | PASS |
| N3 pin | weakening the quarantine key regex must fail | `validQuarantineKey` → `key != ""` fails `TestAQuarantineKeyMustBeOpaqueHex` with 13 keys named; the handler-level weakening also fails (`caused a 500 instead of a refusal`) | PASS |
| M13 pin | dedupe keeps digits; case-only reissue merges | Strip digits from `normaliseDescription` → `imported 1 rows, want 2` / `re-import inserted 1 rows, want 0` | PASS |
| M03/M04 pins | the per-column totals catch what movements cannot | Deleting both column-total checks → `Verify() accepted a document whose per-column totals disagree with the printed ones` | PASS |
| M07 pin | the no-balances guard is what fires | Deleting the guard → `problems = [{movements …}], want "no-balances"` | PASS |
| N1 | the float scan covers the packages its comment claims | probe in store and web both fail the test by file:line; 93–94 files scanned | PASS |
| N2 | ADR-011 no longer names a table that never existed | ADR text now describes provenance on `bank_statements` and why the sweep walks the quarantine directory | PASS |

---

## Mutation testing

Method: `cp -a` the tree to `/tmp/review-m10` (repo never touched), one `git checkout -- .` per mutant, `go test ./...` or the two relevant packages. 36 mutants attempted; 4 discarded as invalid (would not compile, so they prove nothing). 32 valid results:

| # | Mutation | Result |
|---|---|---|
| 1 | `ValidBlobKey` → `return true` | **SURVIVED** |
| 2 | `handleExpenseReceipt` loses its `ValidBlobKey` guard | **SURVIVED** |
| 3 | `BlobStore.Read` loses its key check | **SURVIVED** |
| 4 | `BlobStore.Put` loses the 10 MiB cap | **SURVIVED** |
| 5 | `receiptFromMultipart` loses the 10 MiB cap | **SURVIVED** |
| 6 | `sniffReceiptType`: PDF-prefix branch → `case true` | CAUGHT — `TestANonPDFReceiptIsRefusedByItsBytes` |
| 7 | download drops `Content-Disposition` | CAUGHT — `TestAReceiptIsStoredAndServedAsAnAttachment` |
| 8 | download drops `nosniff` | **SURVIVED** (the `securityHeaders` middleware sets it) |
| 9 | `resolveGST` ignores `GST_REGISTERED` | CAUGHT — `TestGSTIsZeroWhenNotRegistered` |
| 10 | `resolveGST` ignores an explicit value | CAUGHT — `TestAnExplicitGSTAlwaysWins` |
| 11 | GST default `amount/11` (truncating) instead of `GSTOfInclusive` | CAUGHT — `TestGSTDefaultsToEleventhWhenRegistered` |
| 12 | `validateExpense` drops GST ≤ amount | **SURVIVED** (schema CHECK catches it) |
| 13 | update drops the receipt when no file is uploaded | CAUGHT — `TestEditingWithoutAnUploadKeepsTheReceipt` |
| 14 | `RemoveReceipt` branch can never fire | CAUGHT — `TestRemovingAReceiptIsDeliberate` |
| 15 | replacement keeps the superseded blob on disk | CAUGHT — `TestAReplacedReceiptDropsTheOldFile` |
| 16 | `DeleteExpense` drops the `bank_matches` guard | **SURVIVED** (FK `ON DELETE RESTRICT` catches it) |
| 17 | delete leaves the receipt file behind | CAUGHT — `TestDeleteRemovesAnUnmatchedExpenseAndItsReceipt` |
| 18 | `requireUnallocatedPayment` removed | CAUGHT — M9 F5 pins |
| 19 | `requireUnallocatedExpense` removed | CAUGHT — `TestOneExpenseCannotBeClaimedByTwoDebits` |
| 20 | `requireDebitLine` removed (credit line may become an expense) | **SURVIVED — whole suite green** |
| 21 | `requireCreditLine` removed (debit may pay an invoice) | CAUGHT — `TestDebitCannotBeMatchedToAPayment` |
| 22 | `from_transaction` pre-fill accepts a credit | CAUGHT — `TestACreditCannotBecomeAnExpense` |
| 23 | FY `BETWEEN` → half-open (`>= start AND < end`) | CAUGHT — `TestExpensesFilterAcrossTheFYBoundary` |
| 24 | `MaskedAccountNo` returns the full number | CAUGHT — `TestTheAccountNumberIsMaskedOnScreen` |
| 25 | bulk classify: absent `business` defaults to not-business | **SURVIVED** |
| 26 | dedupe normalisation strips digits (M13) | CAUGHT — `TestTheDedupeKeyKeepsDigits` |
| 27 | `validQuarantineKey` → `key != ""` (N3) | CAUGHT — `TestAQuarantineKeyMustBeOpaqueHex` |
| 28 | `MatchToPayment` drops the line-cap check | CAUGHT |
| 29 | `MatchToPayment` drops the zero/negative guard | **SURVIVED** (schema `CHECK (amount_cents > 0)` catches it) |
| 30 | `validateExpense` drops the zero/negative amount guard | CAUGHT — `TestZeroAndNegativeAmountsAreRefused` |
| 31 | no-balances guard deleted (M07) | CAUGHT |
| 32 | both per-column total checks deleted (M03/M04) | CAUGHT |
| 33 | `Content-Disposition` filename → `meta.OriginalName` | **SURVIVED** |
| 34 | float probes injected into `internal/{store,web}` | CAUGHT (N1 verified) |

12 survivors. Four of them (12, 16, 29, and part of 8) are honest belt-and-braces — a schema constraint or the global middleware catches the same case, so the guard is about error quality, not correctness — but the tests cannot tell the guard from the constraint, so a message regression would ship silently. Four survivors are real gaps and become findings F4/F5/F6/N4.

---

## Findings

### F1 — The receipt upload has no request-body cap: the whole body is read and spooled to a temp file before the 10 MiB check fires  [should-fix]
- Requirement: S10/F12.6 (read-only root, state on `/data`); AGENTS.md "input validation at trust boundaries".
- Reproduction (scratch copy, real handler through the full middleware chain):
  ```go
  req.ContentLength = int64(body.Len())   // 41,943,823-byte multipart body
  env.Handler().ServeHTTP(rec, req)
  ```
  Observed:
  ```
  zz_review_test.go:61: body=41943823 bytes, handler read 41943823 bytes from the socket, status=422
  zz_review_test.go:63: the whole 40 MB body was read (and spilled to a temp file) before the size cap fired
  zz_review_test.go:66: expenses created: 0
  ```
- Why: `parseExpenseForm` calls only `r.ParseMultipartForm(maxReceiptUpload)` (`internal/web/expenses.go:315-320`). `ParseMultipartForm`'s argument is *memory*, not total bytes — anything larger is written to `$TMPDIR`. `receiptFromMultipart` then reads at most `maxReceiptUpload+1` (`expenses.go:493`), so the refusal is correct but only after the disk write. `grep -rn MaxBytesReader internal/ cmd/` finds it on `/login` and three settings routes and nowhere else — `POST /expenses`, `POST /expenses/{id}` and `POST /statements/upload` are uncapped.
- Impact: a single authenticated request can fill the container's temp filesystem (read-only root image, `/data` the only volume) and take the process down. Single-user app with CSRF, so this is a self-inflicted/corrupt-client risk rather than a remote attack — hence should-fix, not blocker.
- Smallest fix: one line at the top of `handleExpenseCreate`, `handleExpenseUpdate` and `handleStatementUpload`: `r.Body = http.MaxBytesReader(w, r.Body, maxReceiptUpload+(1<<20))`. Add a test that asserts the handler stops reading early.

### F2 — A receipt's recorded SHA-256 is never verified on read; a tampered or truncated receipt downloads byte-for-byte, and two comments claim otherwise  [should-fix]
- Requirement: F12.8/ADR-011 (a receipt *is* the five-year record); `0005_expense_receipts_v5.sql:22` states "`content_hash` is the integrity check on read"; `blob.go:184-187` states "Read returns a stored receipt's bytes, **verifying the checksum recorded when it was written**. A mismatch is a hard error".
- Reproduction (live server, throwaway encrypted DB, synthetic data):
  ```
  $ curl -s -b cookies.txt -o before.bin http://localhost:9099/receipts/142aded2… -w "before %{http_code} len=%{size_download}\n"
  before 200 len=27
  $ printf 'TAMPERED-CONTENT' >> data/blobs/142aded2….bin
  $ curl -s -b cookies.txt -o after.bin http://localhost:9099/receipts/142aded2… -w "after  %{http_code} len=%{size_download}\n"
  after  200 len=43
  $ cmp before.bin after.bin || echo "downloaded bytes changed"
  downloaded bytes changed: no integrity check on read
  ```
- Observed: `BlobStore.Read` (`internal/store/blob.go:189-203`) is `os.ReadFile` and return; nothing compares against `receipt_blobs.content_hash`. `recordBlobMeta` (`blob.go:224`) also re-reads the file from disk to compute the hash it stores, so the recorded value is "whatever was on disk a moment after the write", never the uploaded bytes.
- Expected: a mismatch is the hard error the comment describes (this is the `invoice_documents` idiom, which *does* verify: `invoice_document.go:289`).
- Smallest fix: either implement the comparison in `Read` (it already has the key; fetch `content_hash` via `ReceiptFor` and compare) or delete the claim from both comments and the migration. Implementing it is ~6 lines and makes the ATO record checkable for five years, which is the whole point of the column.

### F3 — The create-and-match flow silently loses the bank-line link on every error path  [should-fix]
- Requirement: F7.6.2 ("create an expense directly from a bank debit in **a single action**").
- Reproduction (scratch test: import one $120 debit, GET the pre-filled form, then submit it with a receipt that is refused):
  ```
  zz_review3_test.go:62: status=422, form still carries match_transaction: false, button says 'Record and match': false
  zz_review3_test.go:65: the bank-line link was dropped: a retry will record an UNMATCHED expense with no warning
  ```
- Why: `renderExpenseFormError` (`internal/web/expenses.go:614`) and `renderExpenseStoreError` build `expenseFormPage` without `MatchTransactionID`, and `expense_form.html` emits `<input type="hidden" name="match_transaction">` only `{{if .MatchTransactionID}}` and labels the button "Record and match" only in that case. So after any refusal (a bad receipt, a GST>amount, a malformed amount) the second save looks identical to the first, succeeds, and records an expense that is *not* matched to the line the owner came from. The store path itself is correct.
- Expected: the error page keeps the link (and the "Record and match" label), as it keeps the description and amount.
- Smallest fix: thread `MatchTransactionID` (and `MatchDescription`/`MatchDate`/`MatchAmount`) into both render helpers — they already have `in`/`form` in hand at both call sites.

### F4 — `requireDebitLine` is the only thing stopping a credit line becoming an expense, and no test covers it  [should-fix]
- Requirement: F7.6.1 vs F7.6.2 ("a credit is not an expense"); M9 review's F5 discipline.
- Reproduction (mutation in a scratch copy; full suite, both packages):
  ```go
  // internal/store/bank.go, MatchToExpense
  -  if err := requireDebitLine(ctx, ex, transactionID); err != nil { return err }
  +  _ = requireDebitLine
  ```
  ```
  $ go test ./internal/store/ ./internal/web/
  ok  	internal/store	1.935s
  ok  	internal/web	20.651s
  ```
  With the same mutant, a forged form POST links a credit line to an expense for real:
  ```
  zz_review2_test.go:53: POST /expenses with match_transaction=<credit line> = 303 -> /expenses?msg=matched
  zz_review2_test.go:56: matches on the credit line: 1
  ```
  Unmutated, the same request is refused: `303 … err=The expense was saved, but it could not be matched … That line is a credit, so it cannot become an expense.`
- Why it matters: the screen only *offers* the expense link for a debit (`CanExpense` is set only when `line.Amount.IsNegative()`), so the store guard is the whole defence for a forged `match_transaction`, and it is one deleted line away from being gone with the suite green. `TestACreditCannotBecomeAnExpense` only tests the pre-fill redirect in `handleExpenseNew`, not `MatchToExpense`.
- Smallest fix: a store test — import one credit, create an expense, `MatchToExpense(creditID, expenseID, amount)` must return a `ValidationError` on field `line`. Two minutes, and it kills mutant 20.

### F5 — `ValidBlobKey` is the sole path-traversal guard for receipts, and nothing asserts it rejects anything; the endpoint test passes for the wrong reason  [should-fix]
- Requirement: S10 ("never served from a path containing user input"), F6.4.
- Reproduction (scratch): `ValidBlobKey` → `return true`, then
  ```
  Read("../../victim") = "SECRET", err=<nil>
  zz_review_test.go:92: a traversal key read "SECRET" — ValidBlobKey is the only guard
  ```
  (a file one directory above `blobs/` read through `BlobStore.Read`). Unmutated, the same call returns `receipt: That is not a receipt.`
- And the mutant survives the whole suite (`go test ./internal/store/ ./internal/web/` → both ok), because `TestATraversalKeyIsNotAReceipt` only asserts the response is not `200` — and it is a 404 from `ReceiptFor`'s DB lookup (`expenses.go:549-560`), which happens *before* the key is ever used as a path. `grep ValidBlobKey **/*_test.go` finds only the positive assertion in `expense_test.go:197` and a positive one in `m10_acceptance_test.go:195`.
- Smallest fix: a table in `internal/store` mirroring the N3 one (`quarantine_key_test.go`) — `""`, `".."`, `"../victim"`, `"/etc/passwd"`, 31/33 chars, uppercase, non-hex, `"…\x00"` — asserting `ValidBlobKey` is false; and have the web test assert the traversal response is the *guard's* 404 by checking that a hostile key never reaches a 500 and that a valid-shaped key for a nonexistent receipt also 404s (i.e. distinguish the two).

### F6 — The served receipt filename (S10/F6.4: "never by a user-supplied filename") is not asserted anywhere  [should-fix]
- Reproduction (mutant, scratch): `contentDispositionFor(receiptDownloadName(key, meta.ContentType))` → `contentDispositionFor(meta.OriginalName)`.
  ```
  $ go test ./internal/web/ -run Receipt
  ok  	github.com/CaffeinatedTech/caff-invoices/internal/web	0.592s
  ```
- Observed: the regression ships the attacker's upload name to the browser (`attachment; filename="../../evil.pdf"`) and no test notices — `m10_acceptance_test.go:207` asserts only `strings.HasPrefix(cd, "attachment;")`, and `grep '"receipt-' **/*_test.go` returns nothing. The correct behaviour today is right (live: `filename="receipt-e55aa8fc.pdf"` for an upload named `../../evil.pdf`); it is simply unpinned.
- Smallest fix: in `TestAReceiptIsStoredAndServedAsAnAttachment`, assert the whole header against `receipt-<first 8 of key>.pdf` — the test already has the key.

---

## Notes (not defects, but worth recording)

- **N-1 The 10 MiB cap is untested at both layers.** Mutants 4 and 5 both survive; the two caps (handler and store) are each other's backstop and neither is verified. A one-case test at 10 MiB ± 1 byte would close it. Related: `Put`'s `ValidationError` for an oversized file is unreachable from the screen (the handler refuses first), so its message is dead code by construction.
- **N-2 `receipt_blobs` rows are never deleted.** `grep` for `DELETE FROM receipt_blobs` finds nothing; `DeleteExpense` removes the file and the expense row, `UpdateExpense` discards the superseded file, and in both cases the metadata row (with `original_name`, which is a supplier's filename) stays forever. Harmless to correctness — `Read` 404s and the handler 404s — but the table grows and S11's "minimisation" story is only true of the bytes. Live: after deleting an expense whose receipt was `e55a…`, `ls data/blobs` showed the file gone; the row cannot be seen from outside because both cases 404.
- **N-3 N4's fix is in the code but has no pin.** `handleMarkBusiness` now refuses an absent `business` value (`statements.go:670-684`), and the mutant that restores the old `= false` default survives the suite; `grep "match/business" internal/web/*_test.go` shows the only two callers always send a value. The commit message for `e22f321` is careful to say "N4 was a defect, not just a gap" rather than claiming a pin, so this is a gap, not a false claim — but it is the same class of gap N3 was raised for.
- **N-4 `DeleteExpense` is a hard delete with no audit row, and it deletes the receipt.** F5.5 requires a soft delete + audit row for payments "because it changes the invoice's outstanding balance"; expenses get none, and the ATO evidence goes with the row. The design is deliberate (`expense.go:479-520`, "the app's one deliberate receipt deletion") and F12.8 only forbids *automatic* deletion, so this is not a spec violation — but a single misclick on `confirm_form` destroys a five-year record irrecoverably, and the confirm text is the only guard. Worth a decision, not a fix.
- **N-5 The free-form match fallback needs an internal numeric payment id.** `match.html`'s "Against payment" field is a text input labelled "payment id"; `/payments` shows invoice number, never the payment id, and suggestions show invoice number too. So the only reachable use of that form is a payment the owner cannot identify — F7.7's "keyboard-operable (type amount, Enter, advance)" is only half met (amount is pre-filled; the payment is not selectable by anything the owner knows). Mine, not M10's, but it is the screen F4 just finished wiring.
- **N-6 A fully-allocated payment is still offered as a suggestion.** `PaymentMatchCandidates` does not subtract existing `bank_matches`, so a payment already split across other lines reappears as "Exact amount"; clicking it yields "That is more than the $0.00 still unmatched on that payment." Honest, but a dead suggestion on the most-used screen.
- **N-7 A 0-byte receipt is silently treated as "no attachment".** `receiptFromMultipart` returns `nil, nil` for `len(data) == 0` (`expenses.go:496-498`), so the expense is created without a receipt and with no message. Live: `-F "receipt=@zerobyte.pdf"` → `303 /expenses?msg=created`, no receipt on the row. The store's own empty-file refusal (`blob.go:128`) never fires. A user who believes they attached the receipt has lost it.
- **N-8 Two doc comments are now wrong about the same column.** `blob.go:184-187` (verified on read) and the `0005` migration header (line 22) both describe a check that does not exist — see F2. `recordBlobMeta`'s "a row can never point at an unrecorded file" is true; the converse (a file's row being pruned when the file goes) is not, see N-2.
- **N-9 Guards caught by the schema, not by the tests.** Mutants 12, 16 and 29 survive because `CHECK (gst_cents <= amount_cents)`, `REFERENCES … ON DELETE RESTRICT` and `CHECK (amount_cents > 0)` fire instead. That is good defence in depth, but the error becomes a wrapped constraint error → `500` from `renderExpenseStoreError` instead of a field message, so the "message quality" half of those guards is unpinned. This is exactly the M07 shape the M9 review named: a test whose name claims one guard, passing for another's reason.
- **N-10 Minor perf/shape.** `SumExpenses` and `ExpenseTotalsByCategory` each re-run `ListExpenses` with no limit, so an unfiltered `/expenses` does three full scans and holds every row in memory; `fillExpenseForm` uses `context.Background()` (`expenses.go:~ancestor`), ignoring request cancellation; `receiptDownloadName` is duplicated in `internal/store/blob.go:271` and `internal/web/expenses.go:~590` with a slightly different default extension (`.bin` both, but two switch statements that can drift).
- **N-11 `receipt_blobs.content_type` is trusted at the response.** The handler sets `Content-Type: meta.ContentType` from the DB without re-checking it against the closed allow-list; the CHECK only requires non-empty. Not reachable from the app (the store refuses a type outside `receiptContentTypes`), and `attachment` + `nosniff` means a bad value is inert — but a one-line `receiptContentTypes[meta.ContentType]` check would remove the question.
- **N-12 Expense totals and the GST card.** Checked: the header totals come from the same filter as the rows (`TestCategoryAndTotalsAgreeWithTheRows`), GST is summed in cents, and the unregistered copy reads "GST not collected", consistent with F5a.5. No finding.

---

## Attacks I attempted and could NOT land

Listed because the protocol requires it. All against the running binary (throwaway encrypted DB in `/tmp`, synthetic data only, port 9099) unless noted.

**Upload path (real bytes, real multipart, real handler)**
- `#!/bin/sh\nrm -rf /` named `invoice.pdf`, `Content-Type: text/plain` → **422**, "A receipt must be a PDF or an image (JPEG, PNG, HEIC or WebP)."; no expense row created.
- `not a pdf` → **422**; 0 bytes → 303 but no attachment stored (see N-7).
- PNG-prefixed HTML polyglot (`\x89PNG\r\n\x1a\n<html><script>…`) → accepted as `image/png`, stored under a generated key, served `attachment; filename="receipt-….png"` + `nosniff` + `default-src 'self'` CSP. No script surface on the app's origin.
- `%PDF-1.4\n<html><script>alert(document.cookie)</script>` → accepted as `application/pdf`, served as an attachment. A PDF viewer is the only consumer.
- `…ftypheic<html>` brand spoof → accepted as `image/heic`, served as an attachment with `.heic`.
- 11 MiB PNG → **422**, "A receipt must be 10 MB or smaller." (but see F1: the body was fully read first).
- Filename traversal on the upload: `filename=../../evil.pdf` → key `e55aa8fc…`; nothing in the path came from the name.

**Path traversal against the live server**
- `GET /receipts/../app.db`, `..%2fapp.db`, `..%252fapp.db`, `%2e%2e/app.db`, `/etc/passwd` (307 → cleaned path), 31-char, 33-char, uppercase-hex `E55AA8FC…`, 3000-char `aaaa…` → every one **404** (the `/etc/passwd` case 307s to a cleaned path first). No file ever left `blobs/`.
- Anonymous `GET /receipts/<valid key>` → **303 `/login`**; anonymous `GET /expenses` → 303; `POST /expenses` with a session but no CSRF token → **403**.

**Money**
- `amount=10.00&gst=20.00` → 422, "GST cannot be more than the total amount."; `amount=-50.00` → 422, "Enter an amount greater than zero."; `gst=0.00` with `GST_REGISTERED=true` → stored `$0.00` (explicit wins).
- `spent_on=2026-02-30` → 422 (date parse refuses a normalised overlong day).
- `?q=%` and `?q=`+300 chars → LIKE metacharacter escaped (0 rows, not "everything"), over-long search refused with a message instead of a 500.
- Debit→payment, credit→expense, one payment across two credits, one expense across two debits: all refused at the store (mutants 18, 19, 21 caught; 20 is F4).

**Screens**
- `/expenses?fy=bogus` → 200 with "That is not a financial year." and the unfiltered list, no 500.
- Matched-expense delete: refused (guard), and with the guard deleted the FK refuses it anyway (note N-9).
- Matching screen: no unreconciled count, no percentage, no progress bar, no variance/adjustment affordance; `Remaining` clamps at 0 when over-allocated rather than showing a negative.

---

## Limits of this review

- I did not read `PROGRESS.md` (biased account), and I did not read `.dev/`, any `*.db`, or `prototype/fixtures/*` (real personal data). Every live test used a fresh encrypted DB in `/tmp` with `Acme Welding` / `customer@example.com` / BSB `000-000`.
- No statement PDF was parsed end to end for this review — M9's parser is not in scope, and the M03/M04/M07 pins were verified by mutating `verifyPrinted` directly rather than by building documents. `banking.FixturePDFForTest` generated whatever the refresh tests needed.
- I did not exercise true concurrency (two simultaneous `POST /statements/match/payment` against one payment). The read-then-write in `requireUnallocatedPayment` runs inside `BEGIN IMMEDIATE` (`migrate.go:208`), which serialises writers, so I could not construct a lost-update; I also could not prove there isn't one, and no test asserts it.
- No browser pass: 375 px/1440 px layout, keyboard operation of the matching screen and the HTMX wiring were reviewed by reading templates only. `make css-check` (175/175) is the only style evidence I have.
- The repo was not modified. All mutation and probe work happened in `/tmp/review-m10` (deleted). `git status --porcelain` in the working tree is empty; the only new artefacts anywhere are gitignored (`scripts/__pycache__/`, the `caff-invoices` binary in the repo root — both already excluded by `.gitignore`).

**Verdict: PASS WITH FIXES.** M10's money arithmetic, GST rules, immutability of receipts across edits, and the opaque-key/attachment design all hold under everything I could throw at them. The four should-fix findings are: an uncapped upload body (F1), an integrity claim that is not implemented (F2), a silently dropped bank-line link on the create-and-match error path (F3), and two load-bearing guards whose tests pass for the wrong reason (F4, F5) plus one unpinned S10 property (F6). None of them corrupts money or loses a record on the happy path, so none blocks M11 — but F1–F3 should land before this ships, and F4–F6 are the tests this review exists to demand.
---

## Resolution (appended by the orchestrator)

Every finding was fixed, none accepted silently. Each fix was checked against the mutant
it exists for, in a `/tmp` copy; the CAUGHT/SURVIVED column is that measurement, not an
intention.

| Finding | Severity | Resolution |
|---|---|---|
| F1 uncapped upload body | should-fix | **Fixed** in `a61daff`, then **fixed properly** in `b316688`. The handler-level cap this report prescribed did not work and a test proved it: the handler read all 25 MB before its own `MaxBytesReader` existed, because `authMiddleware` validates CSRF with `r.FormValue` and reading a form parses (and spools) the whole body first. The cap now lives in `authMiddleware` immediately before the CSRF check, as one constant (`maxRequestBody`, 12 MiB) for every route. Pinned by `TestAnOversizedUploadBodyIsRefusedBeforeItIsRead`, which counts bytes **actually read** — the first version asserted only the refusal and passed with no cap at all, which is the same "passes for the wrong reason" shape this review exists to catch. Mutant CAUGHT. |
| F2 checksum never verified, and claimed twice | should-fix | **Fixed** in `a61daff`. `BlobStore.ReadVerified` compares the on-disk bytes to the hash recorded at upload; the download path uses it and a mismatch is a 500 with both hashes logged, never a served file. `recordBlobMeta` now takes the `StoredBlob` `Put` returned rather than re-reading the file, so the row attests to the **upload**. The comment that lied is corrected, not deleted, and keeps the honest `Read` for paths that only need existence. Pinned by `TestATamperedReceiptIsNotServed` and `TestATamperedBlobFailsVerification`. Two mutants CAUGHT (the comparison, and the handler bypassing it). |
| F3 create-and-match loses the link on every error path | should-fix | **Fixed** in `a61daff`. `restoreMatchContext` re-attaches `match_transaction` and the three display fields to a re-shown form, and the hidden fields travel through the POST so a retry still links. Pinned by `TestARefusedCreateKeepsTheBankLineLink`, which submits an oversized GST and asserts the link and the "Record and match" label survive. Mutant CAUGHT. |
| F4 `requireDebitLine` unpinned | should-fix | **Fixed** in `a61daff` — `TestACreditLineCannotBecomeAnExpense` asserts the store refusal, the `line` field, and that no `bank_matches` row is written. Mutant CAUGHT. |
| F5 `ValidBlobKey` unpinned | should-fix | **Fixed** in `a61daff`: a 13-key table (`TestValidBlobKeyIsTheOnlyPathGuard`) and `TestReadRefusesATraversalKey` at the function that opens the file. Both mutants CAUGHT — the second after a correction: the first version of that test accepted any error, so deleting `Read`'s own guard still "refused" via a not-found from the joined path. It now asserts the guard's `ValidationError`, so the guard is load-bearing. |
| F6 served filename unpinned | should-fix | **Fixed** in `a61daff` — the whole `Content-Disposition` is asserted against `receipt-<key[:8]>.pdf`, and the test uploads a file named `../../evil.pdf`. Mutant CAUGHT. |
| N-1 the 10 MiB cap untested at both layers | note | **Fixed** — `TestAnOversizedReceiptIsRefusedByTheStore` at cap+1 and exactly at cap, so an off-by-one cannot pass. Mutant CAUGHT. |
| N-2 `receipt_blobs` rows never deleted | note | **Accepted, and named here as a decision.** The bytes go; the metadata row stays with the supplier's filename in it. It is invisible from outside (both paths 404) and harmless to correctness, but S11's minimisation story is only true of the bytes. Pruning it would mean deciding when a row with no referencing expense is still worth keeping as evidence that a receipt once existed — a decision, not a bug, and it belongs with M13's hardening pass rather than here. |
| N-3 N4's fix has no pin | note | **Accepted as debt, stated plainly.** `handleMarkBusiness` refuses an absent `business` value; no test sends one without it, so the mutant survives. Recorded here rather than claimed as fixed. |
| N-4 `DeleteExpense` is a hard delete that takes the receipt | note | **Accepted, with the reasoning recorded.** F5.5's soft-delete-plus-audit rule is about payments because they change an outstanding balance; an expense changes no derived figure. F12.8 forbids *automatic* receipt deletion, not deliberate deletion. But the reviewer is right that a single misclick destroys a five-year record and the confirm text is the only guard — so this is flagged for M13 (an audit row at minimum). Not changed here, because adding an audit trail to expenses is a design decision that belongs with the P&L's provenance story. |
| N-5 free-form match needs an internal payment id | note | **Accepted.** The suggestion list is the primary path (exact amount, one click); the fallback exists so a split can be recorded at all. Showing payment ids on `/payments` is a small UI change that belongs with the matching-screen keyboard work, not with this fix set. |
| N-6 a fully-allocated payment is still suggested | note | **Accepted.** The refusal is correct and honest ("$0.00 still unmatched"). Filtering the suggestion list by remaining allocation is a query change better made together with N-5. |
| N-7 a 0-byte receipt is silently "no attachment" | note | **Fixed** in `c0b6f6a` after being written as the next thing to do, because it is silent data loss: a chosen-but-empty file now refuses with "That receipt file is empty." instead of saving an expense without the receipt it looked like it had. A request with no file at all still means "no attachment", which is why the distinction is made at the file, not at the form. Pinned by `TestAnEmptyReceiptIsReportedNotSilentlyDropped`. |
| N-8 two comments wrong about the same column | note | **Fixed** with F2 — `blob.go` and the `0005` migration header now describe what the code does. |
| N-9 guards caught by the schema, not the tests | note | **Accepted.** `CHECK` constraints and `ON DELETE RESTRICT` are the right final word; the store guard above them exists for the field-level message. That the message half is unpinned is true and is a smaller version of the M07 shape. |
| N-10 perf/shape | note | **Partly fixed.** The duplicated `receiptDownloadName` is still duplicated (the handler needs it for the header, the store for its own test); `SumExpenses` still runs the list query three times. Neither is a correctness risk and both are better done with the P&L, which will want one aggregate query anyway. |
| N-11 `receipt_blobs.content_type` trusted at the response | note | **Accepted.** Unreachable (the store refuses a type outside the closed set) and inert behind `attachment` + `nosniff`. A one-line re-check is cheap and will ride along with the next touch of that handler. |
| N-12 totals consistent | note | no action |

**Verdict after fixes: PASS.** No blocker was raised; all six should-fix findings are
closed with a test that fails without the fix, verified by re-running the mutant. The
report's own most useful contribution is recorded above: F1's prescribed fix did not
work, and the test that was meant to pin it passed for the wrong reason — the same class
of defect the review was written to find, found in the fix rather than in the feature.

Of the remaining notes, two are stated as debt rather than accepted-as-fine (N-2, N-3);
N-7 was fixed rather than deferred, because it was silent data loss. None of them affects a money figure or
a record on the happy path, which is why M11 is not blocked.
