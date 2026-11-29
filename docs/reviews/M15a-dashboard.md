# M15a — dashboard: adversarial review

Reviewed: `internal/store/dashboard.go`, `internal/store/dashboard_test.go`,
`internal/web/dashboard.go`, `internal/web/dashboard_test.go`,
`web/templates/pages/home.html`, `web/templates/partials/customer_suggestions.html`,
`internal/web/server.go` (route), `internal/web/settings.go` (removed placeholder).
Against the spec in `docs/requirements.md` F11a and `AGENTS.md`.

State reviewed (the working tree was being edited while this review ran; two reads of
`internal/store/dashboard.go` caught it mid-change at 20:49:32, and the file moved again at
20:49:52 / 20:50:18 — the review below is against the 20:50:18 tree):

```
e966a397415b973164751b73a80f7b5b  internal/store/dashboard.go      (21909 bytes, 20:49:52)
17939cd9f22d31efb3cb77561c7d2f24  internal/store/dashboard_test.go (16513 bytes, 20:50:18)
90241eade4a86e376996c82d889d6f3d  internal/web/dashboard.go
2d72cbb64f01107d494dfc00bfae3a19  web/templates/pages/home.html
```

At 20:47 the tree was red: `go test ./internal/store/ -run TestDashboard` failed with
`difference = $54.55, want $50.00` because `DashboardMoney.Difference` still subtracted
inc-GST spend. That was fixed at 20:49 by the owner (new `ExpensesExGST`/`ExpensesGST`
fields, `DifferenceUsesExGST`, both expense figures labelled on the page) and is **not**
reported as a finding here; it is verified as correct below.

Verdict up front: **no P1.** Six findings, two of them P2 — one requirement
(F11a.7, the injected clock) is not met by the code, and one money path in the customer
search is completely untested. Neither shows a wrong figure to the owner today.

---

## Findings, worst first

### P2-1 — `overdue` is not derived from the injected clock; the `now` parameter is dead
`internal/store/dashboard.go:288` (`readOutstanding`), used at `:312`; `now` also unused at
`:387` (`readWindowMoney`).

`readOutstanding` classifies overdue from `inv.Overdue`, which `ListInvoices` fills in with
`time.Now()` (`internal/store/invoice.go:759,817,687`), not with the `now` the caller
passed. The `now` argument on `readOutstanding` is therefore never read — the same is true
of `readWindowMoney`. `ReadDashboard`'s own doc comment ("`now` is injected … because
'overdue' and 'the last 30 days' are both functions of it") and **F11a.7** ("The clock is
injected, not read in the query layer: the window and `overdue` are both functions of now")
both say the opposite of what the code does.

Evidence — a throwaway probe in a scratch copy, invoice issued 2026-12-01 / due 2026-12-15,
clock injected at 2027-01-15:

```
injected now=2027-01-15: unpaid=$100.00 overdueCount=0 overdueTotal=$0.00
BUG: with the clock injected at 2027-01-15, an invoice due 2026-12-15 is not overdue
```

Why it matters: today `handleHome` passes `time.Now()`, so the owner sees the right answer —
which is exactly why this will stay broken. There is no test that can catch an off-by-one in
"today is the due date" or a DST-adjacent overdue boundary, and any future caller with a
different clock (a scheduled digest, a "as at" view) silently gets a dashboard whose overdue
totals disagree with its own window. `report.go:262-274` already does this correctly for the
P&L with the identical `invoice.State` struct.

Smallest fix, in `readOutstanding`, mirroring `report.go:262`:

```go
state := invoice.State{IsDraft: inv.IsDraft(), IsVoid: inv.IsVoid(),
    IssueDate: inv.IssueDate, DueDate: inv.DueDate,
    Total: inv.Totals.Total, AmountPaid: inv.AmountPaid}
if state.Overdue(now) { out.Total.OverdueCount++; … }
inv.Overdue = state.Overdue(now)   // the row badge in home.html:130 uses this too
```

(do it before `unpaid = append(...)` so the `overdue` badge and the header agree), and either
drop the unused `now` from `readWindowMoney` or use it. Then add the boundary test: `now` ==
due date → not overdue; `now` == due date + 1 day → overdue.

### P2-2 — the customer search's per-customer "owing" has no test at all, and a draft would count
`internal/store/dashboard.go:536-546`, tests at `internal/store/dashboard_test.go:351`
(`TestCustomerSearchSaysWhatIsOwed`).

The search sums `Invoice.Outstanding()` per customer with the draft/void guard at `:542` and
the `IsPositive()` guard at `:543`. Deleting either guard leaves the whole suite green —
mutation test, applied to a scratch copy and run against `./internal/store/` and
`./internal/web/`:

```
M8-search-drafts  | store: ok | web: ok       (if false { continue } replacing the draft/void guard)
M9-search-fullypaid | store: ok | web: ok     (IsPositive() -> true; equivalent mutant, adds zero)
```

`TestCustomerSearchSaysWhatIsOwed` seeds one issued invoice and nothing else: no draft, no
voided invoice, no fully-paid invoice, no second customer. So the one figure that appears in
a search suggestion ("$220.00 owing", F11a.5) is only proven for the happy case, and the
failure mode — a draft counted as a debt on a search result, which contradicts the page's own
"Why isn't my draft here?" copy and `readOutstanding`'s rule — is unguarded.

Why it matters: this is the only place in the feature where a number is attached to a
*customer* rather than an invoice, so "does Acme still owe me?" is answered from a code path
no test exercises, and it is a money figure on a screen that has no drill-through to check it
against.

Smallest fix: extend `TestCustomerSearchSaysWhatIsOwed` with a draft on Acme and a voided
invoice on Acme (both must not move the figure) and a fully-paid invoice (must not appear as
owing); that kills M8 by construction.

### P3-1 — one failed read blanks every section, which is not what two comments promise
`internal/web/dashboard.go:93-103`, `internal/store/dashboard.go:248-285`.

`ReadDashboard` returns `Dashboard{}` and an error on the first failing read, so a fault in
the recurring-templates query (cheapest, least important read) also wipes the unpaid list and
the 30-day money panel from the page. The handler comment at `:95` ("On failure the sections
that did load are still shown") and the `dashboardPage` comment ("one failed read costs one
section rather than the page") both describe behaviour the code does not have.

It is not a misleading-zero bug — each section's warning branch hides its figures rather than
printing `$0.00`, which I verified by rendering with the store closed. And F11a.6's literal
wording ("each section carries its own warning and the rest of the page still renders") is
met. So: comments overstate, behaviour is acceptable.

Smallest fix: either return the partially-filled `Dashboard` alongside the error and let the
handler keep `dash.Unpaid`/`dash.Money` while setting only the failed section's `*Err`, or
correct the two comments to say "all four warnings, no figures".

### P3-2 — the invoice table is read twice per dashboard render and a third time per keystroke
`internal/store/dashboard.go:293` and `:393` (two `ListInvoices`), `:356` and `:433` (two
`ListPayments`), `:536` (a third `ListInvoices` on every search keystroke).

The file header claims the opposite: "the five questions share a cost: the unpaid list is a
scan of the invoice table anyway … A per-widget query would read the same data twice and let
the widgets disagree about 'now'." The code does read the same rows twice (and each
`ListInvoices` issues a `loadLines` query per invoice plus a `GetCustomer` per distinct
customer — `internal/store/invoice.go:817,826` — so "twice" is twice *N* round trips).

Measured in a scratch copy (500 issued invoices, 25 customers, one connection pool):

```
ListInvoices once          = 42.1 ms
ReadDashboard              = 67.2 ms  (1.6x)
one customer search        = 42.8 ms  (1.0x, i.e. a full invoice scan per debounced keystroke)
```

At the ~10k-invoice ceiling `ListInvoices` names, that is roughly a second per dashboard
render and per keystroke. At the owner's real size (hundreds) it is milliseconds, so this is
report-only; but the header comment should not claim a sharing the code does not do, and the
search is the read worth fixing first (`ListInvoicesOptions{}` restricted to the suggested
customers' ids, or a documented `ponytail:` ceiling the way `ListInvoices` has one).

### P3-3 — `gstRegistered` is hard-coded `false` in the search's invoice read
`internal/store/dashboard.go:536` — `ListInvoices(ctx, db, ListInvoicesOptions{}, false)`.

Harmless *today*, and I verified it: `invoice.Line.Amounts` (`internal/invoice/line.go:95-99`)
keeps `Total` invariant to the flag, and `Outstanding()` is `Total - AmountPaid`, so a
registered business's customer still shows $110.00 rather than $100.00:

```
search unpaid=$110.00 dashboard unpaid=$110.00
```

But the function takes no `gstRegistered` parameter and silently picks the unregistered
arithmetic, so the day anything in `Outstanding` starts using `Subtotal` the search quietly
switches basis with no test to notice. Fix: thread `s.cfg.GSTRegistered` through
`SearchCustomersForDashboard`, one line in the handler.

### P3-4 — dead model fields and a byte-length minimum
* `RecentPayment.Method` (`:166`) is set from `Method.Label()` and never rendered in
  `home.html`; `UpcomingRecurring.Frequency` (`:181`) likewise. Either render them (the
  payments screen shows the method) or delete the fields.
* `internal/web/dashboard.go:146` — `len(query) < minQueryLen` counts bytes, so a single
  two-byte character (`é`) passes a "two characters or more" gate and a name of 67 emoji hits
  `MaxSearchLen` first. Cosmetic, both directions.
* `web/templates/pages/home.html:131` compares statuses with
  `eq (printf "%s" .Status) "part-paid"` while the rest of the file compares typed values; a
  status rename would break this badge silently.

### P3-5 — test-quality notes
* `internal/web/dashboard_test.go:189-194` creates a *second* "Acme Welding" customer with
  `customer@example.com` and comments that it is "here to give the search an email to show",
  but no assertion checks that the email is rendered — `seedCustomer` takes only a name, so
  the duplicate is doing nothing a test verifies.
* The 8-row unpaid limit and its "Showing the 8 soonest due of N" line are untested: replacing
  `unpaid[:dashboardUnpaidLimit]` with `unpaid[:1]` (`dashboard.go:326`) leaves both suites
  green (mutation `M7-unpaid-limit1: store: ok | web: ok`). The brief for this page is "the
  eight most urgent of many"; nothing proves the cut or the count.
* The recent-payments window filter at `:357` is untested: removing it survives
  (`M5-recent-nowindow: store: ok | web: ok`). A payment older than 30 days would then appear
  under "Recent payments" while being excluded from the "$X received" total beside it.
* `TestDashboardWindowSplitsIncomeExpensesAndPayments` uses `now.AddDate(0,0,-40)` for the
  overdue invoice, so it passes with any clock later than 2026-11-04 and cannot detect
  P2-1 — the overdue assertions in `TestDashboardExcludesDraftsAndVoidedFromUnpaid` are
  accidentally satisfied by the wall clock, not by the injected one.

---

## What is correct, and the evidence

**Money.** The 20:49 fix is right and I verified it end to end. `Difference()` is
`Income.Sub(ExpensesExGST)` (`dashboard.go:135`) and `ExpensesExGST` follows `report.go`'s
rule exactly (`dashboard.go:423-431` vs `report.go:391-401`): GST comes out only when
registered, and stays in the cost when not. Both registration modes are pinned by tests
(`TestDashboardWindowSplitsIncomeExpensesAndPayments`,
`TestDashboardDifferenceForAnUnregisteredBusiness`) and both pass. A browser-level probe with
$1,100 income and a $110 expense renders `$1,100 → $1,000 income / $110 paid / $100 cost ex
GST / +$900.00 difference`, and asserts the old `$890.00` is gone. Income is `Subtotal` ex GST
by issue date (F8.2 accrual), expenses by spend date, payments received a third separate
figure — no double count, no GST folded into income, no float anywhere in the file (`money.Cents`
throughout; `go vet` clean).

**Date window.** `LastDays` is inclusive at both ends and made of Sydney days; probe over four
shapes:

```
crosses DST start (4 Oct 2026)   start=2026-09-21 00:00 AEST end=2026-10-20 00:00 AEDT days=30
crosses DST end   (5 Apr 2026)   start=2026-03-22 00:00 AEDT end=2026-04-20 00:00 AEST days=30
13:30 UTC on 29 Nov              start=2026-11-01 00:00 AEDT end=2026-11-30 00:00 AEDT days=30
00:00:01 Sydney on 30 Nov        start=2026-11-01 00:00 AEDT end=2026-11-30 00:00 AEDT days=30
```

30 days every time, both endpoints inside, the day either side outside (`M10-window-lastday`
— dropping the last day — is caught). Dates are stored and parsed as midnight Sydney
(`invoice.go:905`), so a payment at 11:30 pm is on the day the payments screen shows.

**Data selection.** Drafts and voided invoices are excluded from unpaid and from income
(`M2-drafts-counted` caught); a paid invoice drops out of both the list and the total
(`TestDashboardStopsShowingAPaidInvoice`); deleted payments are excluded from the list and the
received total (`TestDashboardRecentPaymentsExcludeDeleted`, and `invoiceColumns`'
`amount_paid` subquery says `deleted_at IS NULL`); inactive and ended recurring templates are
excluded (`M6-upcoming-ended` caught); archived customers cannot be found by the search
(`ListCustomers` filters `archived_at IS NULL` at `customer.go:281-283`). Ordering is
"chase-first" by due date (`M12-sort-reversed` caught) and recent payments are genuinely the
newest five in the window, verified with eight dated payments.

**Security of `GET /search/customers`.** Behind the gate: not in `publicRoutes`
(`authmw.go:34-49`), and unauthenticated → 303 to `/login` with no customer name in the body
(`TestDashboardSearchIsBehindTheGate`). POST is not routed. `q` goes through
`ListCustomers → CheckSearchLen(MaxSearchLen) → escapeLike` (no second copy of the escaping,
as the comment claims), `%`/`_` are literals (`TestDashboardCustomerSearchEdgeCases`), an
oversized `q` is a 200 with a field message rather than the `LIKE pattern too complex` 500,
and `ORDER BY` is fixed. Reflection is escaped — probe with a customer named
`<script>alert("x")</script> & Co` and a query of `<img src=x onerror=alert(1)>`:

```
<span class="block truncate font-medium">&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; &amp; Co</span>
<p class="text-sm text-slate-600">No customer matches “&lt;img src=x onerror=alert(1)&gt;”.
```

`' OR 1=1--` → `No customer matches “&#39; OR 1=1--”`. Illegal errors are logged and replaced
with a generic message; nothing internal reaches the page.

**Error handling.** `renderPage`/`renderPartial` render into a buffer before writing, so a
template error is a clean 500, never half a page. At the store level a read failure is an
error, not an empty dashboard — probe with a closed `*sql.DB`:
`err=store: read invoices for the dashboard: store: list invoices: sql: database is closed`,
and the handler then renders all four sections as warnings (no `$0.00`). An empty database
returns zeros and empty slices with no error, and the template says "Nothing is owed".

**Scale.** The queries issued while a result set is open (inherited from `ListInvoices`) do not
deadlock — the pool opens a second connection — and the full suite, including every list
screen, passes. Cost numbers are in P3-2; nothing here is a correctness problem.

**Tests that do prove things.** Twelve mutations were applied one at a time to a scratch copy
and the two relevant suites re-run:

```
M1-window-offbyone      store FAIL  web ok
M2-drafts-counted       store FAIL  web ok
M3-income-incgst        store FAIL  web FAIL
M4-expenses-nowindow    store FAIL  web ok
M5-recent-nowindow      store ok    web ok      <-- survives (P3-5)
M6-upcoming-ended       store FAIL  web ok
M7-unpaid-limit1        store ok    web ok      <-- survives (P3-5)
M8-search-drafts        store ok    web ok      <-- survives (P2-2)
M9-search-fullypaid     store ok    web ok      (equivalent mutant: adds zero)
M10-window-lastday      store FAIL  web FAIL
M11-difference-incgst   store FAIL  web ok      (the bug that was fixed at 20:49)
M12-sort-reversed       store FAIL  web ok
```

---

## Checks run

| Command | Result |
|---|---|
| `go build ./...` | clean |
| `go vet ./...` / `gofmt -l .` | clean / no output |
| `go test ./internal/store/ -run TestDashboard -count=1` | `ok` (0.09 s) — was `FAIL: difference = $54.55, want $50.00` at 20:47, before the fix landed |
| `go test ./internal/web/ -run 'TestDashboard|TestLastDays|TestCustomerSearch' -count=1` | `ok` (1.07 s) |
| `go test ./... -count=1` | all 14 packages `ok`, offline, no network |
| Probes (scratch copy `/tmp/review-m15a/snap2`, never the reviewed tree) | injected clock vs overdue (**fails**, P2-1); closed DB → error not empty; empty DB → zeros, no error; search vs dashboard unpaid both $110.00; DST/boundary window table (30 days, all four shapes); 8 dated payments → newest 5, newest-first; XSS and SQL-metachar reflection; money panel arithmetic in registered mode; scale timings |
| 12 mutations against `./internal/store/` and `./internal/web/` | 8 caught, 3 survive, 1 equivalent (table above) |

Not verified, and out of a read-only reviewer's reach: the 375 px / 1440 px browser pass
claimed in `PLAN.md` and `PROGRESS.md`; I reviewed that markup only by reading it (the
`sm:`-below layout in the unpaid row and the `div`-not-`li` reason for the suggestion row both
look right, and `TestDashboardSuggestionRowIsNotProse` pins the latter).

No file in the reviewed tree was modified; the throwaway tests, mutations and diffs all ran in
`/tmp/review-m15a/`. `git status` after the review shows only the author's own changes plus
this report.

## Merge verdict

**OK with notes.** No P1. The two P2s should be fixed or explicitly accepted in writing before
release, per `AGENTS.md` § Definition of done 5 — P2-1 is cheap (10 lines plus a boundary test)
and P2-2 is a test, not a rewrite.

---

## Author's response (post-review)

All findings fixed; nothing accepted-and-waived.

- **P2-1 — fixed.** `ReadDashboard` now re-derives `Status`/`Overdue`/`Overpaid` from
  `invoice.State` with the injected `now` in `outstandingFrom` (`dashboard.go:311-330`), which
  is what `report.go:262-274` already did for the P&L. Both `now` parameters that were dead are
  gone with the restructure. Pinned by
  `TestDashboardUsesTheInjectedClockForOverdue`, which uses an invoice due in 2099 so the wall
  clock cannot satisfy the assertion; reverting the fix fails it with
  `overdue count = 0 with the clock injected at 15 Mar 2099`. The due-date boundary is asserted
  too (midday on the due date is not overdue; the next day is).
- **P2-2 — fixed.** `TestCustomerSearchSaysWhatIsOwed` now adds a draft, a voided invoice and a
  fully paid invoice on the searched customer and asserts the figure is unmoved. Dropping the
  guard now fails with `unpaid = $1,719.00 … want $220.00`.
- **P3-1 — fixed properly rather than by correcting the comments.** `ReadDashboard` no longer
  returns `(Dashboard, error)`: it returns a `Dashboard` whose four sections each carry their
  own error, so one failed read costs one panel. `TestOneFailedReadCostsOneSection` renames the
  recurring tables away and asserts the unpaid list, income and payments all survive with only
  `UpcomingErr` set.
- **P3-2 — fixed, and the real duplication removed.** The invoice scan is now read once and
  feeds both the unpaid list and the window's income; the payment scan once for both the
  recent list and "received". The header comment no longer claims a sharing the code lacked and
  records the search's per-keystroke cost and the ceiling it inherits from `ListInvoices`.
- **P3-3 — fixed.** `SearchCustomersForDashboard` takes `gstRegistered`; the handler passes
  `s.cfg.GSTRegistered`.
- **P3-4 — fixed.** Both "dead" fields keep a comment saying why they are carried. The
  two-character minimum counts runes, not bytes. The `part-paid` badge is decided by a new
  `Invoice.IsPartPaid()` rather than `printf "%s"` in a template; the redundant `issued` badge
  is gone (that column of every row read as noise).
- **P3-5 — fixed.** The duplicate-customer setup in `TestDashboardCustomerSearch` is now one
  customer with an email that the test asserts is rendered. Two new tests close the surviving
  mutations: `TestDashboardCapsTheUnpaidList` (cut to 8, total still 12, order by due date) and
  `TestDashboardRecentPaymentsAreWindowed` (an out-of-window payment is neither listed nor
  counted). Both mutations the review found surviving now fail.

Re-verified after the changes: `gofmt -l .` empty, `go vet ./...`, `go build ./...`,
`go test ./...` all packages ok, `scripts/css-check.py` clean. Mutation checks re-run by hand:
cut-to-one and out-of-window-payment and search-drafts all now fail their tests. Browser pass
repeated at 1440x1000 and 375x812 after the template changes.
