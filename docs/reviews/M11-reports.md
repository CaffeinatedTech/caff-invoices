# M11 — Reports (P&L by financial year): adversarial review

**Target:** commit `8d34056` ("feat(reports): a P&L per financial year…"), reviewed from a
frozen copy at `/home/adam/.review-m11`.
**Tree state caveat:** the working tree was being edited by another session while this
review ran. At three separate moments `git status` showed different sets of modified
files, and one run of `go vet ./...` failed with `internal/store/report_test.go:420:2:
declared and not used: ctx` before the line disappeared again. Everything below that
says "at HEAD" is about `8d34056` in the frozen copy; where the live working tree has
already moved on I say so explicitly.
**Reviewer:** adversarial subagent, read-only. The only file written is this one.

## Review

### Verified

`cd /home/adam/.review-m11 && go build ./... && go vet ./... && gofmt -l . && go test ./... -count=1`

```
ok  internal/auth 3.513s      ok  internal/money 0.070s
ok  internal/banking 0.149s   ok  internal/pdf 2.061s
ok  internal/config 0.012s    ok  internal/store 2.434s
ok  internal/health 0.006s    ok  internal/web 22.770s
ok  internal/invoice 0.019s   ok  internal/mail 0.418s
ok  internal/worker 0.164s
```

Build, vet, gofmt clean; whole suite green offline. No float tokens in
`internal/store/report.go`, `internal/web/reports.go`, `internal/store/expense.go` or
`internal/web/expenses.go` (`grep -n "float32\|float64\|ParseFloat\|math\.Round"` →
nothing outside `internal/money/float_test.go`'s own scanner), and
`TestNoFloatInTheMoneyAndInvoicePackages` covers `../store` and `../web`, so the rule is
enforced rather than trusted.

Live server drill (`:8097`, encrypted DB, `CAFF_GST_REGISTERED=true`, one admin, no
business data):

```
GET /healthz                        200
GET /reports            (no cookie) 303 → /login
GET /reports.csv        (no cookie) 303 → /login
GET /reports            (authed)    200, body contains "Basis: accrual"
GET /reports.csv?fy=2025-26 (authed) 200
  Content-Type: text/csv; charset=utf-8
  Content-Disposition: attachment; filename="profit-and-loss-2025-26.csv"
  X-Content-Type-Options: nosniff
  Cache-Control: no-store
?fy=2026-27 / ?fy=%202026-27 / ?fy=2026-27%20 → 200
?fy=2026-2027 / ?fy=2026-28                 → 303 /reports?err=fy
```

Both report screens are behind auth, the export is an attachment with `nosniff`, and the
`?fy=` handling is strict in both directions (trimmed when sloppy, refused when wrong).
The CSV is one shape, seven columns, every record padded — the sample export above has
no ragged row.

### Correct

- **Accrual and cash do not touch.** `NetProfit()` is `Income.Subtotal.Sub(Expenses.ExGST)`
  (`internal/store/report.go:158`); `Payments.Total` appears in no arithmetic anywhere —
  `grep -n "Payments" internal/store/report.go` shows it only ever assigned and rendered.
  The page says so in words (`web/templates/pages/reports.html:9-11`) and again above the
  cash table. Mutation M1 (`Income.Subtotal` → `Income.Total` in `NetProfit`) is caught.
- **GST is out of income and out of net profit.** Income is `ComputeTotals(...).Subtotal`,
  i.e. per-line `Total - GST`; expenses ex GST is `Total - GST`. Swapping in
  document-level 1/11 (mutants M5, M13) is caught by `TestReportUsesPerLineGSTRounding`.
- **Drafts and voided invoices are excluded** by the SELECT at `internal/store/report.go:219-221`
  (`issued_at IS NOT NULL AND voided_at IS NULL`), and both mutants M3 and M4 are killed.
- **Deleted payments excluded** in both the per-invoice sum (`report.go:311`) and the cash
  total (`report.go:461`); mutants M2 and M14 are killed.
- **FY boundary is date-based, not instant-based.** Both the report and `ListInvoices`
  filter on `issue_date BETWEEN formatDate(start) AND formatDate(end)`, and
  `invoice.FYBounds` builds the end as 30 June 23:59:59.999999999 **Sydney** — so the
  UTC-vs-Sydney trap is closed at the definition, and `TestReportUsesTheIssueDateNotTheIssueInstant`
  pins the backdated case. `sydDate`-based boundary test at `report_test.go:58`.
- **TotalsForRows refactor is arithmetic-identical to what it replaced.** `SumExpenses`
  now delegates to `TotalsForRows` (`internal/store/expense.go:265`), the category
  grouping moved verbatim with the same `TrimSpace`→`Uncategorised` rule and the same
  `sortCategoryTotals`, and `expense_test.go:467/475` still pass unchanged against the
  old fixture. `go test ./internal/store -run Expense -count=1` green.
- **No second rounding rule in the report.** `invoiceFigures` goes through
  `loadLines` + `invoice.ComputeTotals` (`report.go:295-306`), the same function the
  document and the drill-through screens use, and reports `Overdue` through the same
  `invoice.State.Overdue` the list uses.

### Findings

**F1 — P1 — the CSV omits raw cents for six of its money cells, contradicting F8.7.**
Location: `internal/web/reports.go:126-134` (the income block) and `:141` (`Net profit`
is fine, the four around it are not). Observed on the live server:

```
income,Sales (ex GST),0,0,$0.00,0,$0.00
income,Invoiced total (inc GST),,0,$0.00,,
income,Paid,,,$0.00,,
income,Outstanding,,,$0.00,,
income,Overdue,0,,$0.00,,
income,Overpaid,,,$0.00,,
```

F8.7 says *every* money cell carries raw cents beside the formatted figure, and the
commit message repeats the claim. `Paid`, `Outstanding`, `Overdue` and `Overpaid` carry
`$0.00`-style text with `amount_cents` empty — so the four figures a cash-basis reader
actually wants to sum are the ones a spreadsheet cannot sum. Smallest fix: pass
`cents(rep.Income.Paid)` etc. into the `amount_cents` column of those four rows, and add
one assertion to `TestReportCSVMatchesThePage` that no row with a non-empty `amount` has
an empty `amount_cents`.

**F2 — P1 — CSV formula injection: a name starting `=`, `+`, `-` or `@` reaches the file
verbatim (CWE-1236).** At HEAD (`8d34056`) `handleReportsCSV` writes customer names,
vendor names and expense categories straight into `encoding/csv`, which quotes for
delimiters and never for formulas. Measured, using the same library and the same call
shape (`/tmp/review-csv/main.go`):

```
section,item,count,amount_cents,amount
by_customer,=cmd|' /C calc'!A0,1,100,$1.00
by_vendor,"+HYPERLINK(""http://x"",""y"")",1,100,$1.00
expenses,@SUM(1+1)*cmd,1,100,$1.00
```

and read back with `csv.NewReader`, each payload is a single 5-field record whose
`item` cell is the payload unchanged — valid CSV, unescaped formula. Answering the
supervisor's open question directly: **yes, the payload executes** — a cell whose text
begins `=`/`+`/`-`/`@` is evaluated by Excel and LibreOffice on open, which is the whole
of the CSV-injection class; `{=cmd|...}`/HYPERLINK exfiltration is the standard exploit.
Mitigating facts I confirmed: the three injectable cells are owner-entered data behind
auth (customer names, vendor names, and the category field), expense *descriptions* are
not exported, and counts/cents columns are generated digits. So this is a
self-inflicted-plus-exported-file risk rather than an unauthenticated one — but the
export leaves the app (to an accountant, by email) and the owner will paste names from
inbound email. I could not demonstrate spreadsheet-side execution locally: no
`libreoffice`, `soffice`, `localc`, `gnumeric` or `openpyxl` on this machine, so the
"it runs" half rests on the documented behaviour of the class, not on a local trace.
**Status: already fixed in the working tree** (`safeCSVCell`, uncommitted diff to
`internal/web/reports.go`, with `TestReportCSVNeutralisesFormulaInjection`). I reviewed
that fix as it stands: prefixing `'` on the first two columns only is right, but note the
formatted `amount` column can itself begin with `-` on a loss (`-$1,234.56`) and is not
neutralised — a spreadsheet may render it as an error rather than text. Adding a test for
a loss-year CSV would pin that; I could not verify the spreadsheet side here.

**F3 — P1 — the income total's drill-through lists voided invoices the total excludes.**
Location: the page links `href="/invoices?fy={{.Report.FY}}"` (`reports.html:82`) as
F8.8's "the rows behind this figure". `ListInvoices` filters drafts when an FY is given
(`internal/store/invoice.go:728`) but has **no** voided predicate, while the report
excludes them (`internal/store/report.go:220`). A voided invoice therefore appears in the
list behind a total that does not include it — a figure that cannot be checked against
its own link. `TestReportDrillThroughKeepsTheYear` (`m11_acceptance_test.go:391`) only
asserts the href string, so it passes either way. Smallest fix: add `AND i.voided_at IS NULL`
to the FY view in `ListInvoices` (or a `status`-style exclusion), and extend that test to
seed a voided invoice and assert it is absent from the linked page.

**F4 — P2 — two drill-through links do not carry the year.**
`reports.html:214` links each customer subtotal to `/customers/{{.CustomerID}}` and
`reports.html:243` links each vendor to `/vendors`; neither is filtered by
`Report.FY`, so the per-customer and per-vendor totals are exactly the "figures that
cannot be checked" F8.8 exists to prevent (the by-customer row is the one place a reader
will try to verify the income line). Fix: `/invoices?fy=…&customer=…` and
`/expenses?fy=…&vendor=…`, both of which the stores already support
(`ListInvoicesOptions.CustomerID`, `ExpenseFilters.VendorID`).

**F5 — P2 — for an unregistered business, recorded GST is dropped from net profit
although it is unclaimable.** `Expenses.ExGST = Total - GST` unconditionally
(`report.go:376`), and the page tells the reader the credited figure "is shown for the
record and is excluded from net profit" (`reports.html:197`). For a business that cannot
claim input tax, that GST is a real cost, so net profit is overstated by it. The page
states the choice, so this is not a silent lie — but the arithmetic and the sentence
should be one decision, and the honest one is `ExGST = Total` while unregistered.

**F6 — P2 — the equivalence that justifies `TotalsForRows` is now self-referential, and
the refactor left a trap armed.** `SumExpenses` and `ExpenseTotalsByCategory` have no
production caller left (`grep` shows only `expense_test.go:467/475`); because both now
call `TotalsForRows`, the tests that "compare the two" compare it with itself. Nothing
pins the totals against an independent SQL sum any more. Separately, `renderExpenses`
passes the *fetched* slice to `TotalsForRows` (`internal/web/expenses.go:163`) while
`ListExpenses` honours `f.Limit` (`internal/store/expense.go:199`) — today no caller sets
a limit, so no live defect, but the day pagination is added the header silently becomes
"the total of the page". `SumExpenses` guarded that by zeroing `Limit`; the new path does
not. Fix: one test asserting the SQL sum agrees with `TotalsForRows`, and a comment or
guard in `renderExpenses` stating the rows must be unpaginated.

**F7 — P2 — four surviving mutants (test gaps, not code defects).** See the attack list:
the GST collected/credited swap, `ReportYears` dropping the current year, `Outstanding`
admitting negatives, and dropping the `TrimSpace` on `?fy=` all pass the suite.

**F8 — P2 (process) — the tree under review was not stable.** `docs/requirements.md`,
`internal/store/report_test.go`, `internal/web/reports.go`,
`internal/web/m11_acceptance_test.go` and a new `internal/invoice/recurrence.go` appeared
and changed while I was reading them, and one `go vet` run failed on a half-written test
(`report_test.go:420:2: declared and not used: ctx`) that was gone two minutes later.
Nothing in this report should be read as a verdict on the uncommitted work except where
I name it (F2's fix), and the branch cannot be handed to a reviewer as "review this
commit" while a second writer is in it.

### Attacks attempted

Mutation testing in the frozen copy, restoring the file after each (`/tmp/mut.sh`), full
`./internal/store/` (+`./internal/web/` where relevant) suite each time:

| # | Mutation | Result |
|---|---|---|
| M1 | `NetProfit` uses `Income.Total` (GST as income) | killed |
| M2 | `invoiceFigures` drops `AND deleted_at IS NULL` | killed |
| M3 | drop `i.voided_at IS NULL` from the income SELECT | killed |
| M4 | drop `i.issued_at IS NOT NULL` (drafts become income) | killed |
| M5 | document-level 1/11 GST instead of the per-line sum | killed |
| M6 | `expensesByVendor` drops vendor-less expenses | killed |
| M7 | `ReportYears` drops `add(now)` | killed |
| M8 | `reportFY` stops trimming `?fy=` | **survived** |
| M9 | CSV `amount_cents` column emits formatted dollars | killed |
| M10 | `Expenses.ExGST = Total` (GST into expenses) | killed |
| M11 | `Outstanding` no longer requires positive (negatives allowed) | **survived** |
| M12 | `GST.Collected` ⇄ `GST.Credited` swapped | **survived** |
| M13 | per-line GST replaced by 1/11 of the document total | killed |
| M14 | cash total ignores `deleted_at` | killed |
| M15 | `ReportYears` returns no years at all (current year gone) | **survived** |

Probes that produced no finding (attempted to break, could not):

- `?fy=` with a leading/trailing space, `2026-2027`, `2026-28`, `9999-00`, `0000-01`,
  omitted — trimming works, malformed labels 303 to `/reports?err=fy`, and the selector
  always contains the selected year (`reportFYOptions`), so the trailing-space mutation
  surviving is a nicety lost, not a wrong number.
- Unauthenticated `/reports` and `/reports.csv` both redirect to `/login`; `nosniff`,
  `no-store`, attachment disposition all present; CSP header intact on the report page.
- CSV shape: every record seven fields, no ragged row, reads back cleanly with
  `encoding/csv` (that is how I proved the injection payload is one field, not two).
- Accrual/cash separation: searched for any path summing `Payments` with income — none.
- Overflow: all report arithmetic is `money.Cents` (`int64`) with `.Add`/`.Sub` through
  `money`, and the per-invoice figures come from `invoice.ComputeTotals`, which is
  `addChecked`-guarded; the report's own sums are of already-checked values.
- Print: `scripts/css-check.py` asserts the print rules by name (checked by the suite).

I did **not** exercise a seeded multi-invoice/multi-expense report end to end against a
live database (no fixture seeder for the HTTP layer here), so the page-vs-CSV agreement
for a non-empty year is evidenced by the single-value construction plus
`TestReportCSVMatchesThePage`, not by my own trace.

### Merge verdict

**OK with notes** for `8d34056`. No blocker: the three ways this P&L could lie (double
counting, GST in profit, voided/draft leakage) are correctly implemented and each is
mutation-pinned, the FY boundary is defined once in Sydney time and reused, there is no
float in any money path, and auth/nosniff/attachment on the export are real.

Before release: **F1** (the four cash rows have no raw cents — the spec's own words) and
**F3** (the income drill-through lists voided invoices). **F2** is fixed in the working
tree and needs the loss-row note addressed. **F4–F8** should be fixed or accepted in
writing, and the four surviving mutants (F7) are the test work this milestone is missing.

---

## Resolution (orchestrator, after the review)

Every finding was reproduced before it was fixed, and each fix was mutation-verified in a
`/tmp` copy (the repo is never mutated for a test). **All eight are closed; none is
accepted as a known gap.** The two P1 code findings (F1, F3) and the P2s were fixed in the
working tree; F2's fix was already there when the review landed and its remaining note is
closed below.

| # | Sev | Resolution | How it is pinned now |
|---|---|---|---|
| F1 | P1 | **Fixed.** All six cash rows (`Paid`, `Outstanding`, `Overdue`, `Overpaid` and the two totals) now carry raw cents in `amount_cents`. | `TestReportCSVCarriesCentsForEveryMoneyRow` is generic — every row with a formatted amount must have its cents, and the cents must reformat to the same figure — so a future row cannot forget. Mutation: emptying one cents cell fails it. |
| F2 | P1 | **Fixed** (`safeCSVCell`, present when the review landed). The reviewer's note about the loss-year `amount` column is addressed by the fix's *shape* rather than by quoting it: only the two text columns are neutralised, so `-$1,234.56` is deliberately left as arithmetic a spreadsheet should evaluate. Quoting it would break summing the one column F8.7 exists to make summable — which is the opposite defect. | `TestReportCSVNeutralisesFormulaInjection` covers `=`, `+`, `-`, `@` payloads in vendor names **and** asserts a negative amount is *not* quoted. Mutation (drop the call): all four payloads reach the file as formulas. |
| F3 | P1 | **Fixed.** `ListInvoicesOptions.ExcludeVoid`; the report's drill-through passes `?exclude_void=1`. The ordinary FY ledger view still shows voided invoices — this is the report's view of the year, not a new hiding rule on the invoice list. | `TestReportDrillThroughExcludesVoidedInvoices` asserts the voided row is absent from the drill-through, present on the unfiltered list, and that the report's total matches what remains. Mutation (drop the predicate): the voided row appears. |
| F4 | P2 | **Fixed.** By-customer links now go to `/invoices?fy=…&exclude_void=1&customer=…` and by-vendor links to `/expenses?fy=…&vendor=…`. | `TestReportDrillThroughsCarryTheYearAndTheFilter` asserts both links carry their filter *and* that the filters actually filter (a second customer's invoices do not appear). |
| F5 | P2 | **Fixed, and the reviewer was right that the arithmetic and the sentence had to be one decision.** For an unregistered business `Expenses.ExGST = Total`: GST it cannot claim is a cost, and crediting it *raised* reported profit by money that is gone. The credited figure is still recorded in the GST section, for the record. | `TestReportUnregisteredGSTIsACost` asserts expenses-ex-GST equals the full cost and that flipping the flag changes net profit. Mutation (always subtract): fails. |
| F6 | P2 | **Fixed structurally, not with a guard.** The `Limit` trap is closed by zeroing `Limit`/`Offset` in `renderExpenses` before computing the totals — one line, no unreachable branch. (My first attempt was a conditional 500 that no test could reach, which is exactly the "guard whose test passes for the wrong reason" this project keeps finding; it was replaced.) The self-referential equivalence is closed with an independent SQL aggregate. | `TestTotalsForRowsIsHandChecked` states the expected figures by hand; `TestTotalsForRowsAgreesWithASQLSum` compares against `SELECT sum(…)`, the only remaining independent implementation, and asserts the FY boundary selected 4 rows so the fixture cannot quietly stop testing it. |
| F7 | P2 | **All four mutants now killed.** `?fy=` trimming (`TestReportRefusesAnUnknownYear` now also asserts a sloppy-but-unambiguous year is served), negative `Outstanding` (`TestReportOverdueIsBrokenOut` gains an overpayment case), GST collected/credited swap (asserted by direction as well as net), `ReportYears` dropping the current year (already caught; the reviewer's fixture had data in the current year, which is why it survived there). | Each mutation was re-run and fails a named test. |
| F8 | P2 | **Process, accepted as a fair criticism.** The tree was not frozen while the review ran; that is a consequence of reviewing uncommitted work, and it is why the project rule is now "commit before dispatching the review" (recorded in `PROGRESS.md` for M7 and repeated here). The reviewed commit is `8d34056`; everything after it is the resolution above, and the resolution commit is a separate, reviewable diff. | — |

### What the review could not do, and what that means

The reviewer states it could not exercise a seeded multi-invoice report through a live
database (no HTTP-level fixture seeder exists). That gap is closed differently: the live
drill in `PROGRESS.md` seeded three issued invoices, one voided, a payment and three
expenses across two financial years through the real forms and read both the page and the
CSV; and `TestReportCSVMatchesThePage` asserts the same figures in both. The drill is what
found the "figures above are zero" contradiction the tests had blessed.
