# M5 adversarial review — invoices

**Reviewer:** fresh adversarial session, shell, read-only.
**Tree:** `caff-invoices` at `61f71a7`, working tree clean except `PROGRESS.md` (uncommitted, read only).
**Scope:** `internal/store/invoice.go`, `internal/store/invoice_sequencer.go`,
`internal/web/invoices.go`, `internal/web/invoice_editor.go`, the three new templates,
the M5 acceptance tests, `docs/requirements.md` § F4 / § F5a / § F2.4, ADR-006/007,
PLAN M5.
**Verdict: M6 (PDF) must not start.** Two money-correctness defects are open
(one blocker, one should-fix), and both are on the path that produces the document M6
will render.

Everything below was run against the repo or against a `/tmp` copy of it. No mutation
was applied to the repository; no file other than this report was written.

---

## 1. Claims verified

| Acceptance criterion | How verified | Result |
|---|---|---|
| A draft has no number; issuing allocates exactly one | `go test -run TestDraftHasNoNumberAndIssueAllocatesExactlyOne ./internal/store/`; my scratch `TestRV_ThePeek` (draft row: `number` NULL, `issued_at` NULL) | **pass** |
| Two concurrent issues can never receive the same number | `go test -race -count=5 -run TestAllocatorConcurrentGaplessAgainstSQL ./internal/store/` → `ok 2.964s`; 50 goroutines, 50 distinct, gapless | **pass** (but see note N1 and the surviving mutation M2) |
| A refused or failed issue allocates nothing | Mutation "number drawn before the transaction" was **caught** by `TestIssueWithNoLinesIsRefusedInline` (`counter = 2, want 1`) | **pass** |
| A number once used is never reused; a void keeps it | `TestRV_VoidWithPayments`: `voided number "INV-2026-0001"`, next issue → `"INV-2026-0002"`; re-issue of the voided row → `?err=not-draft`, number unchanged | **pass** |
| An issued invoice cannot be edited or deleted via any route | `TestRV_EveryInvoiceRouteIsBehindAuthAndCSRF` (all 10 routes); a POST to `/invoices/{id}` on an issued row → `?err=not-draft` and totals unchanged (builder's `TestEditingAnIssuedInvoiceIsRefusedAtEveryRoute` also passes) | **pass** at the app layer (see F2 for the store/schema layers) |
| Totals computed from stored lines on every read; no posted amount trusted | `TestClientSubmittedTotalsAreIgnored` passes; mutation "handler trusts posted `total`" **caught** (`total = $0.01, want $110.00`) | **pass** |
| `subtotal + gst == total` on every invoice | `TestRV9_GSTModes` prints the identity for all three modes, `identity=true`; `invoice.Totals.Check()` is in `ComputeTotals` | **pass** |
| `overdue`, `part-paid`, `paid` derived, never stored | Schema has no `overdue` column; `TestOverdueIsDerivedAndNeverStored` passes; mutation "Overdue forced false" **caught** | **pass** |
| Negative price / zero quantity / unknown treatment refused with a field-named message | Mutation "drop the 4 checks" **caught** by `TestNegativeLinesAreRefusedAtTheBoundary` (four sub-cases) **and** by the SQLite CHECK constraints. See F1 for what is *not* refused. | **partial — see F1** |
| A per-line total above `$10,000,000,000` is refused **at the boundary** | `TestRV4_CapAtTheStoreBoundary`: `CreateDraft` returns `id 1, err <nil>` for a `$999,998,999,000,001.00` line | **FAIL — F3** |
| Every new route behind auth + CSRF, no allow-list entry | `TestRV_EveryInvoiceRouteIsBehindAuthAndCSRF`: 10/10 POSTs → 403 without a token, 303 to `/login` unauthenticated; `/invoices/totals` included | **pass** |
| Both GST modes: heading, 1/11, zero-GST line, $1,000 buyer rule | `TestRV9_GSTModes` — registered `$1,000.00` → `Tax invoice`, `gst=$90.91`, `buyerRequired=true`; `$999.99` → `buyerRequired=false`; unregistered `$1,000.00` → `Invoice`, `gst=$0.00`, `GST not collected`, `buyerRequired=false` | **pass** |
| Every rendered page is escaped (`html/template`) | `TestRV_XSSOnDraftScreens` with customer `<script>alert(1)</script>`, description `"><img src=x onerror=alert(1)>`, notes `<svg onload=alert(1)>` on `/invoices`, `/invoices/{id}`, `/invoices/{id}/edit`, `/customers/{id}` — no raw occurrence on any page | **pass** |
| `overdue` / status filter / search do not reach SQL as syntax | `escapeLike` mutation **caught**; status allow-list mutation **caught**; `?q=%`, `?q=_`, `?q=' OR 1=1 --`, `?q=100%`, `?status=bogus`, `?fy=bogus` all behave (note N4 is a separate, real 500) | **pass** on injection; **note N4** on size |
| Storefront/suite health | `go build ./...`, `go vet ./...`, `gofmt -l .` clean; `go test ./...` all ok; `go test -race ./...` all ok (26.1 s for `internal/web`) | **pass** |
| A refusal is not a silent no-op | `TestInvoiceStoreRefusalIsNotASilentNoOp` passes; mutation "UpdateDraft writes then refuses" **caught** by 5 tests; my `TestRV_RefusalDoesNotClearLines` shows a refused update leaves lines and totals identical | **pass** |

Suite commands, verbatim:

```
$ go build ./... && go vet ./... && gofmt -l .
(nothing)
$ go test ./...            → ok cmd, auth, config, health, invoice, money, store, web
$ go test -race ./...       → ok  cmd 1.21s, auth 10.20s, config 1.04s, health 1.03s,
                              invoice 1.07s, money 1.11s, store 6.09s, web 26.12s
$ go test -race -count=5 -run TestAllocatorConcurrentGaplessAgainstSQL ./internal/store/
ok  github.com/CaffeinatedTech/caff-invoices/internal/store  2.964s
```

---

## 2. Findings

### F1 — `blocker` — an unparseable unit price is silently stored as `$0.00`

`internal/web/invoice_editor.go:230-241` records the parse error **and then appends the
untouched zero value** to the input list, so `store.validateInvoiceInput` sees a legal
`UnitPrice == 0` line and accepts it. `$0.00` is a valid price, so nothing downstream can
tell the difference between "the owner quoted nothing" and "the owner's digits did not
parse".

Repro (`internal/web`, pristine copy of the tree at `/tmp/pristine-m5`):

```go
for _, price := range []string{"$-5.00", "1,50", "110.0.0", "1 100.00", "11O.00", "", "abc"} {
    rec := env.postC("/invoices", url.Values{ ..., "line_quantity": {"1"},
                                             "line_unit_price": {price}, ... }, cookies)
    ...
}
```

Observed:

```
"$-5.00"   -> 303 ACCEPTED, stored as $0.00
"1,50"     -> 303 ACCEPTED, stored as $0.00
"110.0.0"  -> 303 ACCEPTED, stored as $0.00
"1 100.00" -> 303 ACCEPTED, stored as $0.00
"11O.00"   -> 303 ACCEPTED, stored as $0.00
""         -> 303 ACCEPTED, stored as $0.00
"abc"      -> 303 ACCEPTED, stored as $0.00
"-110.00"  -> 422 REFUSED   (the only one the current code refuses)
"1,234.56" -> 303 ACCEPTED, stored as $1234.56   (correct)
```

End to end, with a plausible typo (`1,50` meaning `150.00`):

```
create with a typo'd price -> 303 Location="/invoices/1"
detail page 200: shows an error message? false
issue -> 303 /invoices/1?msg=issued&number=INV-2026-0001
ISSUED INVOICE INV-2026-0001 total=$0.00 status=paid
```

So an invoice worth `$150` (or `$1,500`) is created as `$0.00`, the editor shows no
error (the `?err` round trip on the detail page never mentions it), and it can be
issued — permanently, with a number, `status=paid` because nothing is owed. That is the
worst failure mode in this app: **a wrong invoice in front of a customer**, and it
inverts F4.7's immutability (the only correction now is a void, which leaves a gap the
owner has to explain).

Requirement broken: F4.2 ("A unit price may not be negative…" — the spec's intent is that
a price is what the owner typed), F4.3 (the stored document must show the amounts that
were quoted), AGENTS.md non-negotiable 3 (an issued invoice is immutable, so a wrong
amount cannot be corrected by editing).

Root cause is a lost error, and the fix is one line: `continue` (or return the
validation error) instead of `in.Lines = append(in.Lines, line)` when `qerr != nil ||
perr != nil`. The reasons this is a finding and not a nitpick: (a) `TestRV8` shows the
error is *also* discarded by `renderEditorError`, which looks the message up under
`line_%d_unit_price` — that works — but the redirect on success means the user never sees
it; (b) no test posts a non-numeric or mis-grouped price through the HTTP form. The only
malformed-value test (`TestStaleDraftAfterAFailedValidationKeepsTheValues`) uses a bad
*quantity*, which `store` does reject, so the price path is untested.

### F2 — `should-fix` — `Issue` discards the `parseDate` error and can number a document `INV-1-0001`

`internal/store/invoice.go:381`:

```go
date, err := parseDate(storeIssueDate)
```

`err` is never checked; the next use of `err` is the `:=` at the allocator call, which
shadows it. A corrupt `issue_date` therefore becomes `time.Time{}` and the year segment of
the number is `1`. Verified on the pristine tree:

```
Issue() with a corrupt issue_date = "INV-1-0001", err <nil>
```

This is only reachable via a corrupt database (the write path validates the date), so it
is not a user-reachable defect today — but F4.8 pins the year to the *issue date*, and
`internal/store/invoice.go:381` is the one place that promise is made. The error is
discarded for no reason; `TestIssueNumberYearIsTheIssueDateYear` passes only because the
happy path works. Also: my `TestRV_RefusalDoesNotClearLines` accidentally proved the
inverse of this class — a `GetInvoice` on a row whose lines exceeded the cap fails with a
totals error, which is correct — so the codebase does check errors elsewhere.

Requirement broken: F4.8 (year segment is the issue date's calendar year; it is currently
whichever year zero-time falls in if the date is unreadable).

### F3 — `blocker` — the `$10,000,000,000` per-line cap is not enforced at the write boundary, and the resulting invoice is unreadable and unrecoverable

F4.2: *"A single line total is capped at `$10,000,000,000` so an absurd price is refused at
the boundary rather than wrapping a sum later."* The cap is enforced only in
`invoice.computeTotals` (the read path, `internal/invoice/totals.go:56` via
`l.checkAmounts()`), never in `store.validateInvoiceInput`. Line 194-196 of
`internal/store/invoice.go` calls `invoice.Line.Total()`, which checks only for an
`int64`/128-bit overflow — a $999 trillion line is well inside that.

Pristine tree, three reproductions:

```
1. Line.Total() for $999,999,999.00 x 999999
   = 99999899900000100 cents ($999,998,999,000,001.00), err=<nil>
   MaxLineTotalCents = 1000000000000 ($10,000,000,000.00); over cap? true
   CreateDraft(over-cap line) = id 1, err <nil>          ← the boundary accepted it
   GetInvoice(the draft just written) error = money: $999,998,999,000,001.00 is beyond
                                             the $10,000,000,000.00 limit for one line
   Issue() = "INV-2026-0001", err <nil>                  ← numbered and permanent
   GetInvoice(after issue) error = ... beyond the ... limit

2. qty 1 x 10000000000.01  -> create 303, detail 500     ← 11 digits: the smallest breach
   qty 1 x 10000000000.00  -> create 303, detail 200     ← exactly the cap: allowed (correct)
   qty 1000000 x 10000.01  -> create 303, detail 500

3. created draft 1 -> GET /invoices/1 = 500
   GET /invoices/1/edit -> 500
   POST issue -> 303 /invoices/1?msg=issued&number=INV-2026-0001
   POST void  -> 303 /invoices/1?msg=voided
   GET the voided over-cap invoice -> 500
   POST delete -> 303 /invoices/1?err=not-draft            ← the only delete route refuses
   GET /invoices                     -> 500
   GET /customers/1                  -> 500
   GET /invoices?status=void         -> 500
   GET /invoices?q=Absurd            -> 200               ← the only screen that still works
```

Three consequences, in escalating order:

1. **A typo creates a document the app cannot render.** `$10,000,000,000.01` at quantity
   `1` is eleven digits — one fat-fingered `0`.
2. **The unreadable row bricks every screen that lists invoices.** `ListInvoices`
   calls `derive` per row and returns the first error, so one bad row 500s `/invoices`,
   `/customers/{id}`, and any status filter. The owner cannot see or fix it from the UI.
   `handleCustomerDetail` (`internal/web/customers.go:281`) has the same failure.
3. **The only way out is `sqlite3`.** `DeleteDraft` refuses an issued invoice, `Void` does
   not stop the page from 500ing, and the editor 500s. Recovering requires direct SQL.
   Note `POST /invoices/{id}/delete` returned `?err=not-draft`, i.e. the app *told the
   user it would not clean up*, while `/invoices` stayed broken.

This is also a spec-vs-code disagreement of the kind AGENTS.md asks to be named: the M5
PROGRESS entry is headed *"Money cap, closing M3's F1 properly"* and claims the cap is
"enforced per line in `ComputeTotals`" — that is true and it is the read path only, so the
claim overstates what is guaranteed. The M5 PROGRESS mutation table row
`Line cap removed from ComputeTotals → Yes — TestOverflowIsAnErrorNotAWrap` is honest
about what it mutates, but it hides that the *boundary* was never covered.

Requirements broken: F4.2 (refused *at the boundary*), F4.7 (an unreadable invoice cannot
be corrected by void-and-reissue because the reissue can never be created either), and
PLAN M5's "an absurd price is refused at the boundary rather than wrapping a sum later".

Suggested fix: call `total.CheckLineTotal()` in `validateInvoiceInput` (line ~194, where
`.Total()` is already called) and surface it as `line_N_unit_price`. Do **not** fix this
by making `derive` tolerate an over-cap row — silently rendering a truncated total on a
legal document is worse than a refusal, and it would also make the cap unenforceable.

### F4 — `should-fix` — `void` is unreachable from the UI: the reason field does not exist

`web/templates/pages/invoice_detail.html:35` renders the void form with
`"confirm" ""` — no reason input. `store.Void` requires one. So the only Void button in
the app always fails:

```
issued detail page contains a void form: true
issued detail page contains a void_reason input: false
clicking Void (no reason field exists to fill) -> 303 /invoices/1?err=noreason
invoice status after clicking Void = issued, voided=false
landing page has a void_reason field: false
landing page error: "Give a reason for voiding it, so the gap in the numbering is explainable later."
```

The message tells the owner to give a reason and offers nowhere to type one. The customer
who was invoiced in error cannot be cancelled from the app; the owner's only options are
`curl` with a CSRF token or direct SQL — which, given F1/F3, is exactly the situation
M5 exists to avoid. F4.7/F5's correction workflow is documented and tested at the store
and handler layers (`TestVoidThroughTheFormKeepsTheNumber` POSTs the field directly) but
not at the screen, so the acceptance test proves a route the UI never calls with the
parameters it actually sends.

Requirement broken: F4.7 ("Corrections are made by voiding and reissuing"), F4.8 (the void
reason is "the only explanation a future reader has" — there is no way to record it).

Also missing from the same template: the `confirm_form` on the void form has an empty
confirm string, so `data-confirm` is omitted (`{{with .confirm}}`), meaning Void is the one
destructive button that does not ask. That is consistent with it being an unfinished
control rather than a design choice.

### F5 — `note` — the "no inline handler" guard only checks one rendered page, and the M5 bug it exists to catch survives

`TestNoInlineEventHandlersAnywhere` (`internal/web/security_unit_test.go:284`) greps
`/customers/{id}` only. Mutating `invoice_detail.html` to reintroduce exactly the M5
blocker — `onsubmit="return confirm('Issue this invoice?')"` on the Issue form — leaves the
whole suite green:

```
$ go test ./internal/web/ -count=1
ok  github.com/CaffeinatedTech/caff-invoices/internal/web  8.571s
```

and the attribute is really rendered:

```
invoice detail renders onsubmit= : true
... "oices/1/issue\" class=\"inline\"\n          onsubmit=\"return confirm('Issue this invoice?')\">\n"
customer detail renders onsubmit= : false  ← the only page the test checks
```

CSP `script-src 'self'` blocks that attribute, so the confirmation silently does not run —
the same class of dead control the builder found in a browser. This is the single most
load-bearing regression test M5 added, and it does not cover M5's own page. Suggested fix:
iterate the pages (or walk `web/templates/**.html` for `on[a-z]+=` as well as rendering
`/invoices/{id}` and `/invoices/new`), because a per-page test will be forgotten again.

Not a blocker by itself (the templates are clean today — I grepped every `web/templates`
file for `on(click|submit|change|input|load|error|keyup|blur)` and found none outside a
comment), but it is a test gap on the exact defect class the milestone shipped.

### F6 — `note` — a 100 KB `?q=` is a 500, not a 400

```
GET /invoices?q=<100 KB of "a">  -> 500 "internal server error"
log: level=ERROR msg="list invoices" err="sqlite3: SQL logic error: LIKE or GLOB pattern too complex"
```

`escapeLike` doubles backslashes, so the pattern SQLite evaluates is ~200 KB, beyond its
internal limit. Nothing is written and the query is parameterised (no injection), so this is
availability-only and only for a hand-crafted URL. The handler does the right thing for
`ValidationError` (re-runs unfiltered) but this is a driver error, so it becomes a 500
with a stack-shaped log line. A length cap on `q` (say 200) at the boundary would turn it
into a field error; F4 does not name a maximum, so this is a note rather than a finding.

### F7 — `note` — an unknown `?status=` silently falls back to *everything*

```
/invoices?status=bogus  -> 200 rows=3, showsAnError=false, showsEmpty=false
/invoices             -> 200 rows=3
/invoices?status=paid  -> 200 rows=1, showsEmpty=true
```

`handleInvoicesList` catches `ValidationError` and re-runs with `Status = ""`, so a
misspelled or hostile status shows the whole ledger with no message. The store is correct
(`TestListFiltersByFinancialYearAndStatus` proves it errors), and the brief asks
specifically whether an unknown status silently returns everything — at the store, no; at
the screen, yes. It is a defensive fallback (a hand-edited URL should not 500), so it is
recorded rather than tagged. The same applies to `?fy=bogus` (→ all dates).

---

## 3. Attacks that did not land

Each of these was executed, not reasoned about. Synthetic data only (`Acme Welding`,
`customer@example.com`).

**Money forgery.**
- Posted `total`, `subtotal`, `gst`, `amount`, `line_total` all = `0.01` alongside real
  lines → stored total still `$110.00`, GST `$10.00`. No form field for a total exists on
  the server side (`editorInput` reads only `line_description/quantity/unit_price/treatment`,
  `customer_id`, `issue_date`, `due_date`, `notes`, `add_line`), so there is nothing to
  forge. Mutation "handler trusts a posted `total`" was **caught**.
- Posted `issued_at`, `voided_at`, `number`, `id`, `status`, `amount_paid` → row still has
  `number = NULL`, `issued_at = NULL`, no payment row, id unchanged
  (`TestIssuedAndVoidFlagsCannotBeForged`).
- Posted `line_quantity` with four decimals (`1.5001`) → 422, not silently rounded.
- Posted negative quantity (`-1`) and zero (`0`, `0.000`) → 422 with a field message.
- Posted a negative price (`-110.00`) → 422. **Broke it with a mis-typed price instead —
  see F1.**
- Posted `-110.00` with currency noise (`$-5.00`) → **landed** (F1).

**Immutability.**
- POST `/invoices/{id}` on an issued invoice with `line_unit_price = 9999.00`, qty 9 →
  303 `?err=not-draft`, `after.Totals == issued.Totals`, `after.Number == issued.Number`.
- POST `/invoices/{id}/delete` on an issued invoice → refused, row survives.
- POST `/invoices/{id}/void` twice → second is refused, `void_reason` unchanged.
- POST `/invoices/{id}/issue` on a voided invoice → `?err=not-draft`, number unchanged.
- GET `/invoices/{id}/edit` on an issued invoice → 303 to the detail page, not a form.
- `store.UpdateDraft`, `store.DeleteDraft`, `store.Issue` called directly on an issued row
  → `ErrInvoiceNotDraft`, no write. Mutation "UpdateDraft writes then refuses" was
  **caught** by 5 tests, so a store refusal cannot be a silent no-op.
- A refused `UpdateDraft` (bad `customer_id`, 404) → lines and totals identical before and
  after.
- Direct SQL as a last line of defence (`store` level, pristine copy): `UPDATE
  invoice_lines SET unit_price_cents = 1` and `DELETE FROM invoice_lines` on an **issued**
  invoice both succeed (`err = <nil>`), and `UPDATE invoices SET number = 'INV-2026-9999'`
  also succeeds. There is **no database-level immutability trigger** — F4.7 says "enforced
  by the database access path", and it is: the guarantee is the `WHERE issued_at IS NULL`
  in every statement the app issues, not a trigger. That matches the spec's wording
  exactly, so it is recorded here rather than as a finding. A duplicate rendered number is
  still impossible (`UNIQUE constraint failed: invoices.number` when forced).

**Numbering.**
- N goroutines issuing concurrently through `store.Issue` → 50 distinct, gapless numbers,
  `-race -count=5` clean.
- Number drawn outside the issue transaction → **caught**
  (`counter = 2 after a refused issue`, four tests).
- Mutating `issue_date` so the year segment would come from `time.Now()` → **caught** by
  `TestIssueNumberYearIsTheIssueDateYear`.
- An empty counter row (`DELETE FROM invoice_sequences`) → `TestIssueFromAnEmptyCounterRow`
  expects a named error, not an invented number.

**The peek.**
- Viewing a draft does not draw: `counter before previews: 1`, `after: 1`.
- Two drafts previewed, then both issued: `[INV-2026-0001 INV-2026-0001]` then
  `actually allocated INV-2026-0001` / `INV-2026-0002`. The preview is stale for the
  second, which is exactly the behaviour F4.8 mandates ("the correct behaviour is to report
  the number that was actually allocated") — the handler redirects with the real number
  from `Issue`, never the preview. Documented, tested, and correct.

**Void with payments.**
- Inserted a `$110.00` payment, then voided: `status=void`, `overdue=false`,
  `outstanding=$0.00`, number kept (`INV-2026-0001`), next issue `INV-2026-0002`. A voided
  invoice is not payable and does not nag. Number not reused. `void_reason` immutable after
  void.

**The list.**
- `?q=%`, `?q=_`, `?q=100%`, `?q=' OR 1=1 --`, `?q=\`, `?q=%' OR '1'='1`,
  `?q='; DROP TABLE invoices; --`, `?status=paid' OR 1=1`, `?status=ISSUED`,
  `?fy=2026-27' OR 1=1`, `?fy=-1`, `?fy=9999-00` → no error body, no injection, and the
  `invoices` table still has the expected row count afterwards (the query writes nothing).
  `?q=100%` matches only the literal name `100% Welding` (that is the `escapeLike` mutation
  being caught).
- Search wildcard escaping removed → **caught**. Status allow-list removed → **caught**.
- Negative / absurd `Offset` and `Limit` passed straight to `ListInvoices` → no panic,
  no rows, `err = <nil>`.
- 100 KB `?q=` → 500 (F6), 200 for every smaller hostile value.

**CSRF and auth.**
- All 10 `/invoices` routes: unauthenticated → 303 `/login`; authenticated, CSRF-less
  POST → 403. `/invoices/totals` is included (it writes nothing but is still checked, and
  a CSRF-less POST to it draws nothing from the counter: `before == after`).
- `isPublic` does not know any `/invoices` path; `/static/../settings`, `/login/../settings`
  and `/LOGIN` are not public.
- A GET that changes state: none. Every `/invoices` GET is a read; the peek is a `SELECT`.

**Escaping.**
- `<script>alert(1)</script>` as a customer name and `"><img src=x onerror=alert(1)>` as a
  line description, plus `<svg onload=alert(1)>` in notes, on `/invoices`,
  `/invoices?q=script`, `/invoices/{id}`, `/invoices/{id}/edit`, `/customers/{id}` → the
  raw forms appear on **no** page, and the escaped forms do appear where the data is shown.

**GST modes.** See the table above. Also: the unregistered page never says "Tax invoice",
never computes 1/11 (`gst=$0.00`, `subtotal == total == $1,000.00`), always shows the zero
GST line with `GST not collected`, and still prints the ABN. The registered mode flips at
exactly `$1,000.00` and not at `$999.99`. Payment details (BSB / account) are hidden on a
draft and shown on an issued invoice (F4.10).

**The 200-line invoice.**
- 201 lines → 422 `lines: An invoice can have at most 200 lines.` (store and screen).
- 200 lines → 303, detail page 200 (69 543 bytes), `subtotal=$2.00 gst=$0.00 total=$2.00`,
  `Totals.Check()` passes. The sum is exact (per-line rounding of 0.09c → 0c, summed).
- Mutation "line cap removed" **survived** the whole suite — see N2.

**Miscellaneous.**
- Whitespace-only description → 422. 501-char description → 422. `due_date` before
  `issue_date` → 422. Missing customer (`customer_id=999999`) → 422 with a field message.
- Issue with no lines / no customer → inline refusal at the screen and a store error.
- A draft for an archived customer is accepted on purpose (F2.4, documented at
  `store.requireCustomer`) and the picker omits archived customers.
- A `$0.00` one-line invoice is accepted and issued (`total=$0.00`, `status=paid`) — no
  spec clause forbids it, and a goodwill/credit line is a real thing; noted as N5 only
  because `status=paid` for an unsent invoice is a slightly odd label.
- `internal/money`: no `float64` anywhere in `internal/money`, `internal/invoice` or
  `internal/store/invoice.go`; the parse path accumulates integer digits with overflow
  checks; `MulQty` is a 128-bit integer product rounded once. AGENTS.md #2 holds.

---

## 4. Mutation audit — caught vs survived

Copy of the tree at `/tmp/mut-m5`, never the repo. Every mutation reverted afterwards
(`diff -r internal /home/adam/projects/caff-invoices/internal` → identical).

| # | Mutation | Caught by | Verdict |
|---|---|---|---|
| M1 | `UpdateDraft` drops `AND issued_at IS NULL` | `TestIssuedInvoiceIsImmutableThroughEveryRoute` | caught |
| M2 | Issue's stamp drops `AND issued_at IS NULL` but the in-transaction check stays | nothing — **survives** | **deliberate** (builder documented it; the in-tx check is the guarantee, the WHERE is defence in depth). I agree: the surviving mutant cannot change behaviour, because the check and the write are in one `BEGIN IMMEDIATE` transaction. |
| M3 | `UpdateDraft` keeps the guard but reports success on 0 rows | `TestIssuedInvoiceIsImmutableThroughEveryRoute` | caught |
| M4 | `DeleteDraft` no longer refuses an issued invoice | `TestIssuedInvoiceIsImmutableThroughEveryRoute` + `TestEditingAnIssuedInvoiceIsRefusedAtEveryRoute` (`totals {$110.00} → {$0.00}`) | caught |
| M5 | `UpdateDraft` writes the new lines and *then* returns `ErrInvoiceNotDraft` | `TestDraftEditorReplacesLines`, `TestIssueNumberYearIsTheIssueDateYear`, 3 web tests | caught |
| M6 | Sequencer becomes read-then-write (`SELECT next_seq`, then `UPDATE`) | nothing — **survives**, `-race -count=20`: `ok 8.650s` | **test gap, honestly documented** (N1) |
| M6b | M6 **plus** `BEGIN IMMEDIATE` → `BEGIN` | `TestAllocatorConcurrentGaplessAgainstSQL` fails 3/3 runs (`sqlite3: database is locked`) | the transaction mode is load-bearing; also caught by `migrate_test.go` |
| M7 | Validation drops the negative-price / zero-quantity / unknown-treatment checks | `TestNegativeLinesAreRefusedAtTheBoundary` (all 4 sub-cases) **and** the SQLite CHECK constraints (`CHECK constraint failed: unit_price_cents >= 0`) | caught twice |
| M8 | `maxInvoiceLines` (200) removed | nothing — **survives** | **test gap** (N2). Please keep the cap; the render is fine at 200, but nothing would stop 10 000 lines and `derive()` runs `loadLines` per row. |
| M9 | `escapeLike` removed from the search | `TestInvoiceSearchIsParameterisedAndEscaped` | caught |
| M10 | Status allow-list check removed | `TestListFiltersByFinancialYearAndStatus` | caught |
| M11 | Handler trusts a posted `total` as the first line's unit price | `TestClientSubmittedTotalsAreIgnored` (`total = $0.01, want $110.00`) | caught |
| M12 | `Overdue` forced to `false` | `TestOverdueIsDerivedAndNeverStored` | caught |
| M13 | `amount_paid` counts soft-deleted payments | `TestAmountPaidIsDerivedFromPayments` | caught |
| M14 | `attachCustomers` dropped from `ListInvoices` | `TestInvoiceSearchIsParameterisedAndEscaped` | caught |
| M15 | Number drawn outside the issue transaction (burned on refusal) | 4 store tests + `TestIssueWithNoLinesIsRefusedInline` | caught |
| M16 | The per-line cap check removed from `ComputeTotals` | `TestOverflowIsAnErrorNotAWrap` | caught (read path) — but the **write** path never had it: F3 |
| M17 | Buyer-detail boundary `>=` → `>` | `TestDocumentHeadings` (`$1,000.00 registered`) | caught |
| M18 | GST dropped from the total (`Total = Subtotal`) | 7 money tests, `TestIssueRefusesAVoidedInvoice` | caught hard |
| M19 | `Totals.Check()` identity guard removed | nothing — **survives** | **note, not a gap**: the identity holds by construction (`Subtotal = Total - GST` per line), and `addChecked` catches overflow first. The removed guard is a belt on braces; the *mutant* that would matter (M18) is caught by 7 table-driven tests. |
| M20 | Inline `onsubmit=` reintroduced on the *Issue* form | nothing — **survives** | F5 |
| M21 | `invoice_lines` deleted on an issued invoice via direct SQL | schema allows it (no trigger) | by design per F4.7's wording; noted |

**On M6 specifically** — the brief asks me to decide whether the builder's claim is an
honest documented limit or a real gap. It is **both, and the documentation is accurate**:
`PLAN.md` ("Known gaps") and `PROGRESS.md` ("Surprises worth keeping") both say the test
proves gaplessness, not atomicity, and `invoice_sequencer.go`'s own comment explains
exactly why it is still `UPDATE … RETURNING`. My M6b run confirms the mechanism: with
`BEGIN IMMEDIATE` the writers are serialised, so the window cannot be observed; the moment
the mode is relaxed the read-then-write produces `database is locked` and not duplicates —
i.e. the read-then-write is unsafe *and* the suite would notice, but only via the mode, not
via a duplicate number. Recording it as a gap is correct; claiming `UPDATE … RETURNING` is
what makes it safe is also correct. The **one thing I would change** is the comment's
implied promise that a future reader can relax the mode safely — the mutant says they
cannot, and a test that asserted "no duplicates under `BEGIN` deferred" would pin that.

---

## 5. Notes (no reproduction met the bar for a finding)

- **N1** — The sequencer's atomicity claim is untestable by concurrency alone (M6). See above.
- **N2** — `maxInvoiceLines` has no test. Add a 201-line case at both the store and the
  screen; it is two lines of test and the cap is the only bound on `derive()`'s per-row work.
- **N3** — `store.Issue` never validates that the totals it is about to make permanent are
  computable. F3 routes through this: `derive` (which calls `ComputeTotals`, the only
  `CheckLineTotal` caller) is a *read* path, so `Issue` happily numbered a document whose
  totals cannot be computed. If `Issue` refused a row whose `ComputeTotals` errors, F3's
  damage would be "a draft you cannot read" rather than "a permanent document and a bricked
  list". Worth doing even after the boundary fix, as defence in depth.
- **N4** — `?q` has no length bound; a 100 KB value is a 500 (F6).
- **N5** — A `$0.00` invoice reports `status=paid`, because `Outstanding() <= 0`. Defensible
  (nothing is owed) but the label will read oddly for a goodwill credit. F4.5 does not
  settle it; raising it so the owner decides, not so it gets "fixed".
- **N6** — The list's derived-status filter is a full scan (`ponytail:` comment at
  `internal/store/invoice.go` says so, ceiling ~10k invoices). Fine now; the comment is
  honest.
- **N7** — `internal/web/invoice_editor.go:277` `finishEditor` silently `continue`s on a
  row that failed to parse, which is why F1's error only renders if a *later* error makes
  the page re-render. Same root cause as F1; listed separately because the fix in
  `editorInput` alone would still leave the totals block showing a number computed from the
  rows that did parse.

---

## 6. Verdict

**M6 (PDF) must not start yet.** Two money-path defects are open and both are upstream of
the document M6 renders:

- **F3 (blocker)** — a single fat-fingered price is accepted, numbered, made immutable,
  and then makes `/invoices`, `/customers/{id}` and every status filter return 500, with no
  route in the app to remove or correct it. F4.2 says the cap is enforced *at the boundary*;
  it is not.
- **F1 (blocker)** — an unparseable price becomes `$0.00` with no error shown, so a real
  invoice for `$150.00` can be issued as `$0.00`. Both findings are "a wrong amount on a
  legal document", which is the one thing this project's AGENTS.md says is worse than a
  missing feature.

Both fixes are small and local: `total.CheckLineTotal()` in
`validateInvoiceInput` (F3) and `continue` on a parse error in `editorInput` (F1). F2 and
F4 are `should-fix` and can land in the same pass — F4 is a template field, F2 is a checked
error.

Once F1 and F3 are fixed and the two new tests exist (a mis-typed price through the HTTP
form, and a 201-line / exactly-at-cap boundary case), M6 may start. Everything else the M5
brief asked for is genuinely solid: numbering is atomic and gapless, immutability is
enforced in the store rather than the UI, no posted money field is trusted, the totals
identity and the GST modes are correct at the boundary, escaping is complete, and all ten
routes are behind auth + CSRF. I could not break the sequencer, the immutability guards,
the escaping, or the GST arithmetic with anything short of editing the source.

---

## 7. Resolution (appended by the orchestrator, 2026-11-27)

Every finding was reproduced before anything changed; the reproductions below are mine,
run against the tree before the fix. Each fix is mutation-verified: I re-broke the code
in a `/tmp` copy and confirmed the *new* test fails.

| Finding | Resolution |
|---|---|
| F1 — an unparseable price is stored as `$0.00` (blocker) | **Confirmed exactly, and fixed.** Reproduced all seven accepted-bad values: `1,50`, `abc`, ``, `11O.00`, `110.0.0`, `1 100.00`, `$-5.00` → `303` and a stored `$0.00`. Worse than the report says: my probe showed the resulting draft could be issued as `INV-2026-0001 total=$0.00 status=paid`. Cause was `in.Lines = append(in.Lines, line)` running *after* the parse error was recorded, so the zero value went in as a legal price. Now `continue` without appending, `model.Invalid` set, and `editorInput`'s caller refuses before any store call. Six new sub-cases assert `422`, the message, the preserved value, and that **zero invoices were written**. Mutation-verified: restoring append-but-refuse passes — correctly, since `unsaveable()` still blocks; restoring append-**and**-save (the actual bug) fails all six. |
| F2 — `Issue` discards the `parseDate` error (should-fix) | **Confirmed and fixed.** `time.Time{}` rendered `INV-1-0001`. The error is now returned, and `TestIssueRefusesACorruptIssueDate` asserts both the error and that no number was written. Mutation-verified. |
| F3 — the cap is not enforced at the write boundary (blocker) | **Confirmed, and worse than reported in one respect.** Reproduced: `10000000000.01` → `303`, then `/invoices` → `500`. `validateInvoiceInput` now calls `total.CheckLineTotal()` and refuses with a message naming the figure and the limit. **The test that matters is at the store**, not the screen: `TestCreateDraftRefusesALineOverTheCap`. My first attempt was a web-level test and it **survived the mutation**, because the web layer also calls `ComputeTotals` while rendering — so a screen test proves nothing about the boundary. Recorded because that is the exact trap the reviewer's repro avoided. Also added the N3 guard: `Issue` refuses a row whose totals cannot be computed (`ErrInvoiceNotComputable`), so a pre-fix row can never become permanent. |
| F4 — `void` is unreachable: no reason field (should-fix) | **Confirmed exactly.** The only Void button always failed with "give a reason" and offered nowhere to type one; cancelling an invoice needed `curl`. The detail page now renders a real `void_reason` field (with `data-confirm`, which the old form also lacked), the refusal round-trips the typed value, and the field is `aria-invalid` on a blank submission. `TestVoidIsReachableFromThePage` asserts the field exists, the confirm attribute exists, and the round trip actually voids. Mutation-verified by renaming the input. Verified live through the running server. |
| F5 — the inline-handler guard checks one page (note) | **Confirmed and fixed properly.** The guard now scans every template *source* for `on\w+=` rather than rendering one page, and a second test asserts each destructive form still carries `data-confirm` on its own page. Mutation-verified: reintroducing `onsubmit=` on the Issue form now fails with the file and line. |
| F6 — a 100 KB `?q=` is a 500 (note) | **Confirmed and fixed** as a boundary check: `store.MaxSearchLen` = 200, refused as a `ValidationError`. `TestTheSearchLengthIsCapped`. Mutation-verified. |
| F7 — an unknown `?status=` silently shows everything (note) | **Confirmed and fixed.** The list now reports "… The filters were cleared, so this is the unfiltered list." A typo must not look like a complete ledger. |
| N1 — sequencer atomicity untestable by concurrency | **Accepted unchanged.** The reviewer independently reached the builder's conclusion and added a fact worth keeping: relaxing `BEGIN IMMEDIATE` to `BEGIN` makes the read-then-write fail with `database is locked` rather than duplicate numbers. The doc comment's implied "you could relax the mode" is now known to be false; the comment stands as written because it says the transaction mode is load-bearing. |
| N2 — `maxInvoiceLines` untested | **Confirmed (mutation survived) and fixed.** `TestTheLineCountIsCapped`: exactly 200 allowed, 201 refused. Mutation-verified. |
| N4 | Duplicate of F6. |
| N5 — a `$0.00` invoice reports `paid` | **Not changed; raised for the owner.** Nothing is owed, so the label is defensible, and F4.5 does not settle it. Recorded rather than decided unilaterally. |
| N7 — `finishEditor` silently skips a row that failed to parse | **Accepted, with a fix on the adjacency:** the totals block is now marked unshowable (`LinesError`) rather than displaying a figure computed from only the rows that parsed, so the dashes cannot be mistaken for a total. |

Two things I chose differently from the report's suggestion, both deliberate:

- The report suggested surfacing the cap as `line_N_unit_price`; I did, but the *live*
  recalculation's message is generic ("One of these lines is too large to total") and the
  store's precise sentence appears on the field on save. Showing
  `money: $10,000,000,000.01 is beyond the …` to someone mid-typing is a worse sentence
  than a refusal that names the limit after they submit.
- I did not make `derive` tolerate an over-cap row, for the reason the report gives:
  rendering a truncated total on a legal document is worse than a refusal.

**Verdict after resolution:** both blockers are closed with tests that fail when the fix
is reverted, and all seven findings are fixed or explicitly accepted. M6 may start.
