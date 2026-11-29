# M13 — final adversarial review (whole surface)

**Reviewer:** adversarial subagent (read-only; nothing fixed). **Tree as reviewed:** `8983318`.
**Note on the tree moving:** mid-review the orchestrator committed `03a090f`
(`build(vuln): run govulncheck through go run`), whose only non-report change is the
`vuln` Makefile target — a tool invocation, not application code. Every finding below is
against `8983318` and is unaffected by that commit. I did not mutate either tree; all
mutation work was in `/tmp/review-m13`.

**Scope:** whole surface at M13. `docs/reviews/M11-reports.md` and `M12-recurring.md`
resolution tables were read first; nothing already closed there is re-reported, except
where a resolution *claim* is now shown to overstate its coverage (F2).

---

## Review

### Verified — what I executed and what it showed

| Command | Result |
|---|---|
| `make check` (= `fmt-check css-check vet build test`) | `EXIT=0`. `css-check: all 189 template classes have a rule in web/static/app.css`; `go vet` clean; `CGO_ENABLED=0 go build` clean; `go test ./...` — every package `ok`, offline. |
| `make log-redaction` | `EXIT=0`: `log lines: 17`, `debug lines present: 1`, `PASS: no secret found in the log`. |
| `make at-rest` | `EXIT=0`: `app.db: marker absent`, `app.db-wal: absent`, `app.db-shm: absent`, and the ciphertext scan shows `'CREATE TABLE' absent`, `'customers' absent`, `'invoice_sequences' absent`. Script also prints what it does *not* prove (S11 blobs, F12.8 statements) — matches the M13 "state it honestly" requirement. |
| `make restore-drill` | `EXIT=0`: seeded `customers = 3, invoices = 1, invoice_documents = 1, payments = 1, invoice_sequences = 1`; `healthcheck exit=0`; wrong-key restore → `unhealthy: sqlite3: file is not a database`, `wrong-key healthcheck exit=1`, `size before/after: 323584/323584` (fails closed, creates nothing). |
| `govulncheck` | **Not run.** The target needs network for a cold cache (the new `GOVULNCHECK` comment says so); this review is offline. The claim in `docs/dependencies.md` is therefore unverified by me, not contradicted. |
| 19 mutations in `/tmp/review-m13` | 17 killed with a named failing test; **2 survived** (F2, F3). Full table under "Attacks attempted". |
| Live server probe, ports 8090/8091/8092 | See "Attacks attempted". All processes killed (`pkill -f 'caff-invoices serve'`). |

### Correct — evidence, not assertion

- **Money.** `TestNoFloatInTheMoneyAndInvoicePackages` scans `.`, `../invoice`, `../banking`,
  `../store`, `../web` for `float32|float64|ParseFloat|math.Round`, skipping only four
  named geometry files. I followed every non-test float hit in the tree: `internal/pdf`
  (page/point sizes), `internal/banking/pdfdoc.go|pdfwrite.go|fixture_pdf.go` (glyph
  coordinates), `internal/web/invoice_document.go` (`humanBytes`). None touches an amount.
  Every money column in all five migrations is `INTEGER … cents` and the tables are
  `STRICT`, so SQLite itself refuses a REAL. Mutation **M1** (GST rounding → truncation)
  fails 7 tests; **M2/M3/M4** (number padding, `R` prefix, allocator dedupe) each fail
  4–8 tests.
- **Invoice numbering.** `NextSeq` is one statement, `UPDATE … RETURNING next_seq - 1`
  (`internal/store/invoice_sequencer.go:85-95`) — no read-then-write window. The allocator
  refuses a repeated rendered string, and the M5 concurrency test plus schema
  `UNIQUE(number)` are the second and third lines. `padSeq` is a *minimum* width, so
  sequence 10000 does not collide with 0100. I could not construct a duplicate-number path.
- **ORDER BY / SQL.** Every `ORDER BY` in the tree is a literal (26 sites, none built from
  input). The only dynamic SQL is appending literal clause strings plus bound `?`
  (`strings.Join(clauses, " AND ")` in customer/vendor/invoice/expense/bank/payment).
  Status filters are `switch` on closed enums (`bank.go:600-607`), not raw strings. Every
  `LIKE` uses `ESCAPE '\'` with `escapeLike` escaping `\ % _`. Mutation **M5**
  (`escapeLike` → identity) is caught by `TestCustomerSearchIsParameterisedAndEscaped`.
  Live probe: `?q=%25` matched only the customer literally named `Beta 100% Co`;
  `?q=_` matched only `Zeta_a Ltd`.
- **Auth gate.** Deny-by-default in `internal/web/authmw.go`; the allow-list is 8 entries
  (`/healthz` GET/HEAD, `/login` GET/HEAD/POST, `/static/` GET/HEAD prefix,
  `/favicon.ico`). `isPublic` matches on `r.URL.Path` after `isCleanPath`, which rejects a
  backslash, a doubled slash and any `.`/`..` segment. Live probe: anonymous
  `GET / /customers /reports /settings/sessions /receipts/<key>` → **303 → /login** for
  all five. Mutation **M10** (widen the public prefix to `/`) fails 17 tests; **M11b**
  (allow dot segments) fails 2.
- **CSRF.** `checkCSRF` is called by the middleware for every non-safe method with a
  session; there is no per-route opt-in or opt-out. Live probe: CSRF-less POSTs to
  `/customers/1`, `/invoices/1/issue`, `/settings/password`, `/logout`,
  `/expenses/1/delete`, `/recurring/1/toggle` all → **403**. Mutation **M8** (never check)
  fails 9 tests. Cross-site login (`Sec-Fetch-Site: cross-site` + foreign `Origin`) →
  **403**; mutation **M9** fails `TestCrossOriginLoginIsRefused`.
- **Uploads and paths.** `ValidBlobKey` (32 lowercase hex) is the only thing that turns a
  submitted value into a path; `handleExpenseReceipt` checks it first, serves
  `Content-Disposition: attachment` + `nosniff` + `no-store`, and reads through
  `ReadVerified` (checksum mismatch is a 500, never served). Live probe: four traversal
  shapes at `/receipts/` all → **404**. Statement quarantine uses the same shape
  (`^[0-9a-f]{32}$`). Receipt type comes from magic bytes (`sniffReceiptType`, PDF/JPEG/
  PNG/HEIC/WebP), never from the browser's Content-Type or the filename. Mutations
  **M14** (key guard), **M18** (magic bytes), **M20** (inline), **M22** (size cap) all
  killed.
- **Secrets.** `git log --all -p` grepped for `CAFF_DB_KEY=<hex>`, `BEGIN RSA/OPENSSH`,
  `AKIA`, key-shaped assignments: nothing. The only `password` literals are the synthetic
  xkcd passphrase in scripts/tests and `testPassword`. Debug-level log after a login, an
  issue, a wrong-password attempt and hostile input: `password hits: 0`, `key hits: 0`.
  The only "csrf" strings in the log are the message text `"CSRF token rejected"` — no
  token value. No `CAFF_DB_KEY` value can reach a rendered page: config errors name the
  *variable*.
- **Email.** `sanitiseHeaderText` strips `\r \n \0` from every string that enters the
  Subject; the attachment is the stored PDF bytes and `message.go:303` refuses to build a
  message whose attachment does not start `%PDF-`. Mutation **M15** (drop the text/plain
  part) fails 5 tests including the alternative-parts ordering assertion.
- **Derived state.** `amount paid`, `outstanding`, `status` and `overdue` are computed at
  read time (`internal/invoice/status.go`, `internal/store/invoice.go` `derive`); no such
  column exists in any migration. `invoice_documents.is_current` is a stored flag, but it
  is under a partial `UNIQUE … WHERE is_current = 1` and records *which bytes were sent*,
  which is a fact, not a derivation.
- **ADR-010 (no reconciliation).** `TestMatchingScreenHasNoReconciliationCounter` asserts
  the rendered match page contains no `<progress`, no `role="progressbar"`, and none of
  `unreconciled`, `completion`, `percent matched`, `all matched`, `statement closed`,
  `zero variance`. No handler outside `/statements/match` grows such a figure.
- **Security headers, live:** `Content-Security-Policy: default-src 'self'; script-src
  'self'; …; frame-ancestors 'none'`, `X-Frame-Options: DENY`,
  `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`. No HSTS on an http
  base URL, which is what S7 says.
- **XSS, live.** A customer created with `<script>alert(1)</script>"onmouseover="x`:
  rendered page contains `&lt;script&gt;alert(1)` (1 occurrence) and zero raw
  `<script>alert(1)` and zero `onmouseover="x` — attribute context is escaped too.

### Findings

**F1 — P1 — an oversized `q` on `/customers` and `/vendors` is an unhandled 500, while the
three sibling screens validate it.**
`internal/store/customer.go:280-285` and `internal/store/vendor.go:150-156` build the LIKE
pattern with no length check. `internal/store/invoice.go:150` defines `MaxSearchLen = 200`
precisely for this ("SQLite refuses a LIKE pattern over the limit"), and
`invoice.go:756`, `payment.go:348`, `expense.go:183` all enforce it. Customers and vendors
do not, and `internal/web/customers.go` has no web-layer bound either.

Evidence (live, port 8092, authenticated, 3 customers seeded):

```
q=2000   -> 200  <!DOCTYPE html>…
q=5000   -> 200  <!DOCTYPE html>…
q=100000 -> 500  internal server error
log: {"level":"ERROR","msg":"list customers","err":"sqlite3: SQL logic error: LIKE or GLOB pattern too complex"}
```

With zero customers seeded the same 100 KB query returns 200, so it is the query that
fails, not the request line. `/vendors` shares the code path verbatim. Not a security
hole — the value is a bound parameter and the route is behind auth — but it is an
unhandled error at a trust boundary, it logs at ERROR level for user input, and
`docs/requirements.md` §6 plus AGENTS.md "input validation at trust boundaries" is the
rule the other three screens already follow.

*Smallest fix:* move the two `if len(s) > MaxSearchLen { return … &ValidationError{…} }`
blocks from `invoice.go` into `ListCustomers` and `ListVendors` (or better, hoist
`MaxSearchLen` + the check into one helper in `internal/store/validation.go` so a new list
screen cannot forget), and let the existing `ValidationError` → flash mapping render the
message. Two call sites, no new concept.

**F2 — P2 — `TestReportCSVCarriesCentsForEveryMoneyRow` is not generic in practice: the
`by_vendor` and per-category `expenses` rows never appear in its fixture.**
`internal/web/reports.go:170` and `:194-195` write the four cells `cents(…), …Format()`;
`internal/web/m11_acceptance_test.go:588-639` seeds one customer and one invoice and **no
expense and no vendor**, so the `for` loops over `rep.Expenses.ByCategory` and
`rep.Expenses.ByVendor` write nothing. M11's resolution says of F1: *"Mutation: emptying
one cents cell fails it."* That is true only of the rows its fixture produces.

Evidence — mutation **M19** in the scratch copy:

```
internal/web/reports.go:195  cents(v.GST), v.GST.Format()
                          ->  v.GST.Format(), v.GST.Format()
M19 reports CSV: no cents column :: SURVIVED   (go test ./internal/web/ passes)
```

A `by_vendor` row whose `amount_cents` is `"$20.00"` instead of `2000` is exactly the F8.7
defect the test exists to prevent, and it is invisible.

*Smallest fix:* add `env.seedExpense("2026-09-02", money.FromDollars(220), "Materials",
"Steel", vendorID)` (the identical one-line call already used at
`m11_acceptance_test.go:658`) to `TestReportCSVCarriesCentsForEveryMoneyRow`, and raise the
`checked < 8` floor. The test then covers the rows it claims to.

**F3 — P2 — the static-asset handler's path guard has no test; half of it can be deleted
silently.**
`internal/web/server.go:317`: `if name == "" || name == "." || name == ".." ||
strings.ContainsAny(name, `/\`)`. Mutation **M12b** deletes everything except `name == ""`
and `go test ./internal/web/` still passes. `m2_acceptance_test.go:92-97` and
`security_unit_test.go:263` test `/static/../settings` and `/static\..\settings`, but those
are rejected by `isCleanPath` in the *auth middleware* before the handler runs, so they
exercise the other guard. The handler's own guard is unreachable-by-exploit today (Go's
mux `{name}` never matches `/`, and `..` is path-cleaned into a 307 first), so this is a
coverage gap, not a hole — but the comment on that function is the argument for why the
guard exists, and nothing proves it.

*Smallest fix:* a table test calling `staticHandler` directly (not through the mux) with
`".."`, `"."`, `""`, `"../app.css"`, `"a\\b"` and asserting 404, plus `"app.css"` → 200.

**F4 — P2 — two comments describe the invoice sequence's failure mode in opposite terms.**
`internal/invoice/allocator.go:118-121`: *"The sequence is drawn once per call and never
rolled back … a caller that fails after this returns leaves a gap."*
`internal/store/invoice_sequencer.go:14-17`: *"a failed issue rolls the counter back and
leaves a gap-free sequence."* Both are individually true in their own layer (the SQL runs
inside `IssueInvoice`'s transaction, so a rollback un-draws it; a post-commit failure
leaves a gap), but a reader of either file alone gets the wrong rule. *Smallest fix:*
one sentence in `allocator.go` naming the transaction, e.g. "drawn on the caller's
transaction: a rollback un-draws it, a failure after commit leaves a gap."

### Attacks attempted — including what I could not break

Nineteen mutations, `go test` after each, reverted from a backup copy, in
`/tmp/review-m13` (never the reviewed tree):

| # | Mutation | Outcome |
|---|---|---|
| M1 | `money/round.go`: `roundDivHalfUp` never rounds up | killed by 7 tests |
| M2 | `invoice/number.go`: `seqMinWidth` 4 → 3 | killed by 8 (incl. `TestRecurringNumberCannotCollideWithAManualOne`) |
| M3 | `invoice/number.go`: `RecurringPrefix` → `""` | killed by 4 |
| M4 | `invoice/allocator.go`: `record()` never rejects a repeat | killed by `TestAllocatorRefusesARepeatedNumber` |
| M5 | `store/customer.go`: `escapeLike` → identity | killed by 2 |
| M6 | `store/invoice.go`: drop `i.issued_at IS NOT NULL` from the FY filter | killed by `TestListFiltersByFinancialYearAndStatus` |
| M8 | `web/authmw.go`: CSRF never checked | killed by 9 |
| M9 | `web/csrf.go`: login origin check always true | killed by `TestCrossOriginLoginIsRefused` |
| M10 | `web/authmw.go`: public prefix `/static/` → `/` | killed by 17 |
| M11b | `web/authmw.go`: `isCleanPath` allows `.`/`..` | killed by 2 |
| **M12b** | `web/server.go`: static handler guard removed | **SURVIVED → F3** |
| M14 | `store/blob.go`: `ValidBlobKey` accepts anything | killed by `TestValidBlobKeyIsTheOnlyPathGuard` |
| M15 | `internal/mail/message.go`: drop `text/plain` part | killed by 5 |
| M16 | `banking/banking.go`: integrity problems ignored | killed by 9 (incl. `TestUbankTruncatedLastRowIsCaughtByConfirmation`) |
| M18 | `web/expenses.go`: receipt type not sniffed | killed by `TestANonPDFReceiptIsRefusedByItsBytes` |
| **M19** | `web/reports.go`: `by_vendor` cents cell replaced by the formatted string | **SURVIVED → F2** |
| M20 | `web/expenses.go`: receipt served `inline` | killed by 2 |
| M22 | `store/blob.go`: receipt size cap removed | killed by `TestAnOversizedReceiptIsRefusedByTheStore` |

Three further attempted mutations (`reports.go` GST-in-expenses, `store/bank.go`
statement-file deletion, `store/email.go` claim atomicity) were **no-ops** — my patterns
did not match — so they prove nothing and are not counted; `store/report.go` has no single
line to flip for the GST question, which is itself why M11 had to pin it behaviourally.

Live probe, authenticated, ports 8090–8092 (`/tmp/probe.sh`, `/tmp/probe2.sh`,
`/tmp/probe4.sh`; all servers killed afterwards):

- **XSS** in a customer name → escaped in text *and* attribute context. Not broken.
- **`%` and `_` in a search** → escaped; only literal matches returned. Not broken. (An
  early "failure" of mine was `?q=%`, a *malformed* URL escape that Go discards — it is
  not a finding; `?q=%25` behaves correctly.)
- **100 KB `?q=`** → 500 on `/customers` and `/vendors` (**F1**); 200 with a validation
  message on `/invoices`, `/payments`, `/expenses`.
- **`?status=bogus`, `?fy=bogus`, `?business=maybe`, `?vendor=abc`** → 200 with the
  fallback; `?fy=' OR 1=1--` → 303 (rejected, no injection). Not broken.
- **Amounts `-1.00`, `0.00`, `99999999999999999999.99`, `1e9`** on an invoice line →
  **422** every time. Not broken.
- **Traversal receipt keys** `../../../etc/passwd`, `..%2f..%2f…`, `%2e%2e%2f…`,
  `000…0/../x` → 404. `/static/../data`, `/static/%2e%2e/…`, `/static/.` → 404;
  `/static//etc/passwd` → 307 to `/static/etc/passwd`, which 404s (the mux's clean-path
  redirect, not a leak; an unauthenticated request to the same path is refused by
  `isCleanPath` first, 303 to /login).
- **CSRF-less POSTs** to six mutating routes → 403 each.
- **Cross-site login** → 403.
- **Anonymous GETs** to `/`, `/customers`, `/reports`, `/settings/sessions`,
  `/receipts/<valid-shape key>` → 303 to /login each.

What I could **not** break, stated plainly: no SQL injection through any filter, sort or
search I could reach; no duplicate or reused invoice number on any path I could construct;
no float in a money path; no secret in the log or in git history; no traversal through the
receipt or static handlers; no XSS in the text or attribute contexts I tried; no
unauthenticated route beyond the 8 allow-listed entries; no CSRF bypass; no email header
injection (Subject is sanitised before it is built).

What I did **not** do: run `govulncheck` (offline); exercise the IMAP/DSN poller or a live
SMTP send (no network, no mailbox); drive a real browser (no a11y/responsive pass — M13's
own runbook claims one, mine does not reproduce it); upload a real 8 MB statement PDF
(end-to-end parser behaviour was covered by M9 and is only re-asserted here through
mutation M16); test with `CAFF_TRUST_PROXY=true` and a forged `X-Forwarded-For` header.
Those four are unverified by me, not found-clean.

### Merge verdict

**OK with notes.** No P0. One P1 (F1, a two-line fix modelled on three existing call
sites) and three P2s. The security surface — auth gate, CSRF, uploads, secrets, SQL,
money — survived everything I threw at it, and the parts that are weakest are the parts
this project already knows how to pin: a missing length guard and two test fixtures that
do not seed the rows they claim to check. F1 and F2 should land before release; F3 and F4
are report-only.

---

## Resolution (orchestrator, after the review)

**Verdict accepted: OK with notes, and all four are closed.** None accepted as a known gap.

| # | Sev | Resolution | How it is pinned now |
|---|---|---|---|
| F1 | P1 | **Fixed, and hoisted so it cannot recur.** `MaxSearchLen` and its check now live in one `store.CheckSearchLen`; all five list screens call it (`/invoices`, `/payments`, `/expenses` already did; `/customers` and `/vendors` now do). Both handlers map a `ValidationError` to a flash and the full list, the way the invoice list already did — the 500 was reached because the handler had no `errors.As` mapping, not only because the store had no bound. | `TestAnOversizedSearchIsRefusedOnEveryListScreen` covers both previously-missing screens and the exact-limit boundary (so it cannot be off by one). |
| F2 | P2 | **Fixed.** The test's fixture now seeds an expense with a vendor, and the loop checks **both** money pairs (amount and GST) instead of only the amount pair — the reviewer's survivor was a GST cents cell, which the old loop never read. | Mutation re-run: putting a formatted figure in the vendor `gst_cents` cell now fails with `has GST_cents "$20.00" that is not an integer`. |
| F3 | P2 | **Fixed as a test, and the finding corrected in the code's own comment.** The direct-handler test exists and passes — but re-running the reviewer's mutation showed it **still survives**, because `fs.Sub` + `Open` refuse `..` on their own. So the guard is genuinely redundant today, and the comment now says so rather than claiming it is what stops traversal. It is kept because it makes the function safe to read alone and because a future `fs.FS` might not share the property; the test will notice if the behaviour changes. | `TestStaticHandlerRefusesHostileNamesDirectly` calls `staticHandler` directly with nine names. |
| F4 | P2 | **Fixed.** `allocator.go` now says "drawn on the caller's transaction: a rollback un-draws it, a failure after commit leaves a gap", which agrees with `invoice_sequencer.go` instead of contradicting it. | A comment; no test can pin prose, but the two files no longer disagree. |

### What I could not fix, and why it is honest to say so

F3's mutation surviving is the interesting result: my first fix was a test that I expected to
kill it, and it did not, because the code I was "protecting" is not what does the work. Rather
than delete the guard or the test, the comment now tells the truth about which layer refuses
the traversal — which is more useful to the next reader than a test that appears to prove the
guard matters when it does not.
