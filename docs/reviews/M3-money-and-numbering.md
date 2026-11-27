## Review

- **Method note (matters for severity):** this session has no shell, so nothing below was executed. Every finding is from reading the M3 sources plus hand arithmetic in `int64`/`uint64`, with the numbers spelled out. The command a supervisor must run to confirm each finding is given with it.

- **Correct:** the two things M3 exists for are right. GST is derived once (`internal/money/gst.go`), the complement is by subtraction so `Subtotal + GST == Total` holds per line and therefore per document (`internal/invoice/totals.go`, `line.go`), the unregistered mode short-circuits to exactly zero (`line.go`, `Amounts`), and the allocator's refusal of zero/negative sequences (`number.go` `FormatNumber`) plus rendered-string dedupe (`allocator.go` `record`) close the `INV-2026-0000` and duplicate-number holes.
- **Finding: P1** — line-total sum overflow wraps silently and `Totals.Check()` cannot see it (the package doc's safety claim is false).
- **Finding: P1** — an unknown `Treatment` string is silently treated as GST-free instead of erroring, the mirror of the failure `ParseTreatment` exists to prevent.
- **Finding: P2** — the allocator does not detect a *regressed* sequence, though its doc says it detects a broken contract; a lower number than an earlier invoice renders without error.
- **Finding: P2** — `State.Status()` returns `paid` for a negative total with zero payments.
- **Finding: P2** — zero-value `DueDate` makes an issued invoice instantly overdue.
- **Finding: P2** — `money.FromDollars` is an unchecked ×100.
- **Merge verdict: OK with notes (PASS WITH FIXES)** — nothing blocks M4; M5 must not issue invoices until F1/F2 are closed or explicitly accepted, and M5 must re-run the concurrency test against the SQL sequencer.

Full artifact below.

---

# Review — M3 money core, totals/status, numbering, FY helpers

- Reviewer: adversarial review subagent (read-only session)
- Date: 2026-05-19
- Scope: `internal/money/` and `internal/invoice/` at HEAD `653892e` (working tree clean; `watchdog_diff` reports no delta, so this is a read of the committed M3 tree, not a diff review). Requirements covered: F4.2, F4.3, F4.4, F4.5, F4.8, F4.9, F5a.1–F5a.4, F11.3, ADR-006, ADR-007, PLAN § Milestone 3, AGENTS.md non-negotiable 2.
- Verdict: **PASS WITH FIXES**

> Method: no shell in this session. Findings are derived from source reading plus hand arithmetic on `int64`/`uint64`; each finding states the arithmetic and the command that confirms it. Severity is honest about that: nothing here is claimed to have been executed.

## Claims I verified independently

| Requirement | What the spec says | What I observed (source) | Result |
|---|---|---|---|
| F4.3 / ADR-006 | Rounding half-up to the cent, per line then summed; no float in a money path | `gst.go` `GSTOfInclusive` = one `roundDivHalfUp(total, 11)`; `line.go` `Total` = one `MulQty` per line, then summed in `totals.go` `ComputeTotals`. Hand-checked 1..200 and 1000/9999/10000/100000/1000000 cents against true n/11: every value matches half-up (1c→0, 5c→0, 6c→1, 17c→2, 100c→9, 1000c→91, 9999c→909, 10000c→909, 100000c→9091, 1000000c→90909) | PASS |
| F4.3 | No float | `grep -nE 'float32\|float64\|ParseFloat\|math\.Round' internal/{money,invoice}` → only `money/money.go:4` and `:8`, both comment prose. Enforced mechanically by `money/float_test.go` (scans `../invoice` too) | PASS |
| F4.4 / ADR-006 | `subtotal + gst == total`, asserted | `Line.Amounts` returns `{total - gst, gst, total}` for GST lines and `{total, 0, total}` otherwise, so the identity is per-line-true and survives summation. `Totals.Check` re-asserts it. Could not construct a violation (see attacks) | PASS |
| F5a.2 | Unregistered prints `$0.00` GST, computes no 1/11 | `line.go` `Amounts`: `if !gstRegistered \|\| l.Treatment != TreatmentGST { return Totals{Subtotal: total, GST: 0, Total: total} }` — the mode is honoured, not ignored | PASS |
| F5a.4 | `GST_REGISTERED=true` computes 1/11 and flips the heading; both modes tested | `totals.go` `Heading`, `GSTLabel`; both modes exercised in `totals_test.go` (`TestMixedTreatmentTotals`, `TestThousandLineInvoice`, `TestTotalsPropertyOverRandomInvoices`, `TestDocumentHeadings`) | PASS |
| F4.2 | Fractional quantity stored as integer ×1000, >3 dp rejected not rounded | `quantity.go` `ParseQuantity` → `scaleDecimal(whole, frac, 3)` rejects `len(frac) > 3`; `"1.5001"` and `"0.0001"` error, `"0.001"`→1, `"9000001"` errors on `MaxQuantityMilli` | PASS |
| F4.8 | `INV-<calendar-year-of-issue>-<seq>`, min width 4, widens never truncates | `number.go` `FormatNumber` + `padSeq`; `allocator.go` `Allocate` takes the year from `issueDate.In(sydney).Date()`; `number_test.go` pins 9999 vs 10000 | PASS |
| F4.8 | Never reused; a gap is acceptable | `Allocator` has no release/rewind method at all (`allocator.go`); `TestVoidedNumberIsNotReissued` shows a post-void issue draws `seq+1` | PASS |
| F4.8 | Uniqueness from seq; rendered string also unique | `Allocator.record` refuses a repeated rendered string; `Number.Seq` is exposed explicitly so list sort does not depend on string order | PASS |
| F11.3 | Recurring = `R` + the normally rendered next number, sequence advances normally | `allocator.go` `Allocate` (`rendered = RecurringPrefix + rendered`); `TestRecurringNumberCannotCollideWithAManualOne` pins `RINV-2026-0042` then `INV-2026-0043` | PASS |
| F4.5 | `overdue` is a function of due date + outstanding, computed at read time, never stored | `status.go`: no `StatusOverdue` constant, no `overdue` field; `Overdue(now)` compares Sydney calendar days. `Status` is a pure function of passed facts | PASS |
| F4.5 | `paid` wins over a passed due date | `State.Status` checks `Outstanding() <= 0` before anything date-related; `TestStatusDerivation` "paid in full, due date passed → paid, not overdue" | PASS |
| PLAN M3 | FY 30 June / 1 July Sydney midnight, leap-day safe | `fy.go` `fyStartYear` converts to `sydney` first; `FYBounds` end = `time.Date(startYear+1, June, 31, ...).Add(-1ns)` = 30 Jun 23:59:59.999999999 Sydney (day 31 normalises to 1 July) | PASS |
| ADR-007 | No annual reset anywhere | Nothing in `internal/invoice` keys a sequence on a year; the year is decoration only. Enforcement lives in the M5 sequencer — flagged in notes | PASS (by construction) |

## Findings

### F1 — Summing two legal line totals can wrap silently, and `Totals.Check()` reports success   [should-fix]
- Requirement: F4.3 (money correctness), ADR-006 ("cross-checks asserted, not assumed"), AGENTS.md non-negotiable 2.
- Location: `internal/money/money.go` package doc + `Add`/`Sub` (unchecked); `internal/invoice/totals.go` `ComputeTotals` (unchecked accumulation) and `Check`.
- Evidence (hand arithmetic, integer):
  - `money.Parse` accepts up to `92233720368547758.07` (pinned at `money_test.go:33`), so a *unit price* of `Cents = MaxInt64 = 9223372036854775807` is reachable from a form.
  - `MulQty(MaxInt64, qty=1000)` → `hi = 499 < QuantityScale`, `quo = MaxInt64`, `rem = 0` → returns exactly `MaxInt64` **without error**. So one line may hold a `MaxInt64`-cent total; `MulQty` bounds the *product*, not the *document*.
  - Two such GST lines: `Total = MaxInt64 + MaxInt64` wraps to `-2`. `GST` per line = `roundDivHalfUp(MaxInt64,11) = 838488366986797801`; sum `= 1676976733973595602`. `Subtotal` per line `= 8384883669867978006`; sum wraps to `-1676976733973595604`.
  - `Check()` then evaluates `-1676976733973595604 + 1676976733973595602 = -2`, which **equals** the wrapped `Total`, so it returns `nil`.
  - `money.go`'s claim — "an individual invoice total cannot approach the limit where a sum of two amounts would wrap" — is therefore false: individual *line* totals can be `MaxInt64`, and `Check` is structurally unable to see a wrap because all three fields wrap by the same amount.
- Expected: an out-of-range error, or a documented per-line/per-document cap enforced in `ComputeTotals`.
- Why it matters even though the input is absurd: `Check` is described as the guard that "stops a document with an unaddable page from being issued", and a wrapped document passes it. M5 will call `money.Parse` on form values with no cap (nothing in M3 provides one), so this becomes M5's problem to rediscover.
- Smallest fix: checked accumulation in `ComputeTotals` (accumulate in `int64` with `bits.Add64`-style overflow detection, or collect into `big`-free checked adds and return an error), *or* reject any line whose `Total` magnitude exceeds a named `MaxLineTotal` (e.g. `1e15` cents = $10 trillion, ~7000× the largest plausible invoice) — 5 lines, no type change, and it also documents the ceiling for the store layer. Fix the stale sentence in `money.go` either way.
- Confirm: `go test ./internal/money/ ./internal/invoice/` with a scratch test building two `Line{UnitPrice: money.Cents(math.MaxInt64), Quantity: money.Qty(1), Treatment: TreatmentGST}` and asserting `ComputeTotals(...)` errors today (it returns `Total = -2, err = nil`).

### F2 — An unknown GST `Treatment` silently becomes GST-free   [should-fix]
- Requirement: F4.2 (three treatments), F5a.4; the package's own stated contract.
- Location: `internal/invoice/line.go` `Amounts` (`if !gstRegistered || l.Treatment != TreatmentGST`) vs `ParseTreatment` (line.go, whose doc says "An unknown treatment is an error, never a default, because defaulting to `gst` would silently add 1/11 to a GST-free line").
- Evidence: `Treatment` is a bare `string`. `ComputeTotals`/`Amounts`/`Line.Total` never validate it. `Line{Treatment: Treatment("gst free")}` (hyphen missing) or `Treatment("GST")` computes `{Subtotal: total, GST: 0, Total: total}` with no error in registered mode — the document under-declares 1/11 of the invoice, and it prints `Tax invoice` with a `GST (10%)` line of less than 1/11 of the taxable value.
- Reachability: not reachable inside M3 (all fixtures use the constants). It becomes reachable at the first trust boundary that stores a treatment string — the M5 line table — if the read path does not re-validate. `TestMixedTreatmentTotals` cannot catch it because it only passes valid constants.
- Expected: only the three constants are arithmetic no-ops or taxable; anything else is an error, exactly as `ParseTreatment` promises.
- Smallest fix: `switch l.Treatment { case TreatmentGST: ...; case TreatmentGSTFree, TreatmentInputTaxed: ...; default: return Totals{}, fmt.Errorf(...) }` inside `Amounts`. One test row (`Treatment("gst free")` → error) closes it. Note in the report: the failure is *silently under-charging*, i.e. the same class the `ParseTreatment` comment worries about, so leaving it means the comment documents intent the code does not enforce.

### F3 — The allocator does not detect a regressed sequence, though its doc says it does   [note / should-fix if you want the doc to be true]
- Requirement: ADR-007 ("a lower number is always an older invoice"), F4.8 (never reused).
- Location: `internal/invoice/allocator.go` `Sequencer` doc ("the allocator does detect it (see `Allocator.issued`)") and `record`.
- Evidence: `record` keys the map on the *rendered string*, so it catches repeats only. A `Sequencer` returning `5, 3` (start 5) yields `INV-2026-0005` then `INV-2026-0003` with no error: no duplicate string, so nothing fires — but invoice 0003 is now newer than 0005, breaking the monotonic audibility ADR-007 relies on. `{year}` rollover makes the same defect silent across years (`INV-2026-0040` then `INV-2027-0012` sorts by `Seq`, so it is visible in lists but not refused).
- Not a collision, so not a legal-document defect; the SQL sequencer cannot regress. It is a doc/behaviour mismatch: either the comment is wrong or a 4-line guard is missing.
- Smallest fix: keep `lastSeq int64` beside `issued`; in `record`, `if seq <= a.lastSeq { return fmt.Errorf(...) }` then `a.lastSeq = seq`. Cheap, and it makes the documented contract true.

### F4 — `State.Status()` reports `paid` for a negative total with zero payments   [note]
- Requirement: F4.5 (status derived from state), F5.3 (an overpayment is *flagged*, not absorbed).
- Location: `internal/invoice/status.go` `Status` (`case s.Outstanding().Compare(0) <= 0: return StatusPaid`).
- Evidence: `State{Total: -10000, AmountPaid: 0}.Status(now) == StatusPaid` and `.Overdue(now) == false`. Reachable because negative unit prices (`money.Parse("-1.50")`) and negative quantities (`ParseQuantity("-2.25")`, explicitly supported as "a credit line" in `quantity_test.go`) both flow into `Line.Total` → `Total`. So a credit-style invoice with nothing paid reads as fully paid.
- Spec reading: F4.5/F5.3 say status is derived and an overpayment is flagged — neither says a negative-total document is "paid"; `IsOverpaid()` is `true` for it, which is contradictory labelling for a document the customer has not paid anything against.
- Smallest fix: none needed in M3 if M5 refuses negative line prices/quantities at the boundary (the honest answer for a business not issuing credit notes — F4.7 says corrections are void-and-reissue). Otherwise document the assumption on `State.Total` ("must be ≥ 0; a negative total is a credit note and M<n> owns its status"). This is a note precisely because the correct fix may be a validation in M5 rather than in the derivation.

### F5 — A zero-value `DueDate` makes an issued invoice overdue immediately   [note]
- Location: `internal/invoice/status.go` `Overdue` → `startOfDay(now).After(startOfDay(s.DueDate))`.
- Evidence: with `State{Total: 10000}` (no due date, `IsDraft=false`), `startOfDay(time.Time{})` is year 1, so `Overdue(anyNow) == true`. Nothing in M3 requires `DueDate` to be set before `IsDraft` goes false — F4.1 lists due date as a field, and the enforcement is M5/M6's. A missing due date therefore presents as "overdue", which is the wrong alarm for the one screen that must not nag (AGENTS.md 14 forbids invented urgency).
- Smallest fix: either document `State.DueDate` as "must be set by the caller; zero means unset and is treated as not-overdue" plus one line `if s.DueDate.IsZero() { return false }`, or leave it and make M5's NOT NULL the guarantee, recorded in the M5 review prompt. The one-line guard is the lazier-correct choice.

### F6 — `money.FromDollars` is an unchecked ×100   [note]
- Location: `internal/money/format.go:7`.
- Evidence: `FromDollars(n) = Cents(n * 100)` with no range check, unlike every other constructor in the package (`Parse`, `ParseQuantity`, `Qty`), all of which refuse out-of-range input. The only current call site is the literal `FromDollars(1000)` in `BuyerDetailsRequired` (`totals.go:88`), so it is not exploitable today.
- Smallest fix: one line — `if n > math.MaxInt64/100 || n < math.MinInt64/100 { panic(...) }`, matching `Qty`'s "constant is a programming error" stance; or rename to `mustDollars` to signal it. Note only, because no user data reaches it.

## Attacks I attempted and could NOT land

Required list. Each entry states what I tried and why it failed.

**Rounding direction (attack 1)**
- Truncation vs half-up at every cent 1..200: the divisor's remainder is `n mod 11 ∈ 0..10`, so `r*2 ≥ 11` fires exactly when the true fraction is ≥ 0.5 (remainder ≥ 6). No cent in 1..200, nor `9999`, `10000`, `100000`, `999999`, `1000000`, has a true 1/11 fraction in (0.5, 0.6) that `roundDivHalfUp` mishandles. Truncation differs on remainders 6..10 and the code rounds up there.
- Exact-half input: does not exist for d=11 (remainder is never 5.5). This is the orchestrator's already-documented survivor; re-confirmed by arithmetic and **not** re-reported as a test gap.
- `$1,000.00` / `$9,999.99` / `$10,000.00`: 100000 → 9091 (0.0909… of $1000 → 9090.9 → 9091 ✓), 999999 → 90909 ✓, 1000000 → 90909 ✓. No disagreement with half-up.
- Negative totals: `roundDivHalfUp(-n,11) == -roundDivHalfUp(n,11)` because Go's `%` keeps the sign of the dividend, so only magnitude is compared. Verified on the sign-flip cases 1..1000 by reading and on 6/-6 by hand.

**Double rounding (attack 2)**
- Could not construct `subtotal + gst != total` on any path: `Subtotal` is never an independent rounding — it is `total - gst` per line, then summed. In the registered mode the identity holds line-by-line and therefore document-wide; in the unregistered mode `GST` is the literal `0` and `Subtotal == Total`, so it holds trivially. Wrapped totals still satisfy it (which is finding F1 — the check is decorative there, not wrong).
- Mixed treatments: a `gst-free` line contributes its **full amount to the subtotal** and **exactly zero to GST** (`Amounts` returns `{total, 0, total}`); same for `input-taxed`. So the subtotal is genuinely ex-GST (a GST-free supply has no GST component), and a dominant GST-free line does not inflate GST. `TestGSTFreeLineCarriesNoGST` pins this at $12,345.67.
- A `gst-free` line is *not* excluded from the subtotal, which is correct and is the opposite of what a careless reading of "subtotal (ex GST)" might suggest — worth stating because M11's P&L will consume this: income ex GST = the subtotal as computed.

**GST mode (attack 3)**
- Could not make the unregistered branch compute 1/11: `Amounts`'s first `if` returns before `GSTOfInclusive` is reachable, for every treatment, so `GST = 0` exactly. The mode is not ignored.

**Float contamination / integer overflow (attack 4)**
- `grep -nE 'float32|float64|ParseFloat|math\.Round'` across both packages → 2 hits, both comments (`money/money.go:4`, `:8`). No float arithmetic anywhere; `scaleDecimal` accumulates digits in `int64` with a `(MaxInt64-d)/10` guard.
- `MulQty` overflow: `MaxInt64 × 2`, `MaxInt64 × 1.5`, `5e14 × 9,000,000` all take the `hi >= QuantityScale` path and return an error — no panic, no wrap. The `bits.Div64(hi, lo, 1000)` precondition (quotient must fit `uint64`) is guaranteed by `hi < 1000` being checked *before* the divide; the `quo++` from the rounding step is applied *before* the `quo > MaxInt64` check, so `MaxInt64 + 0.5` style boundary cases error rather than wrap. This ordering is correct as written — a plausible bug that is not present.
- A 1000-line invoice and `TestThousandLineInvoice*` values stay orders of magnitude inside `int64`; I could not wrap a *plausible* invoice. The wrap I did land (F1) needs two lines of $92 quadrillion each.
- `magnitude()` handles `MinInt64` (via `-(n+1)+1`) and `splitCents` does the same, so formatting `MinInt64` is exact (`money_test.go:96`).

**Quantity representation (attack 5)**
- `"1.5001"` → error; `"0.0001"` → error; `"0.001"` → 1; `"9000001"` → error; `"1,000"` → error. Confirmed by `scaleDecimal`'s `len(frac) > places` and the `MaxQuantityMilli` bound.
- Format/Parse inversion: by construction `Format` emits `<sign><whole>[.<1..3 frac digits, no trailing zeros>]`, which `ParseQuantity` reads back for every `q` in `[-9e9, 9e9]`. Spot-verified the awkward ones by hand: `1→"0.001"`, `10→"0.01"`, `100→"0.1"`, `1001→"1.001"`, `-1→"-0.001"`, `MaxQuantityMilli→"9000000"`, `0→"0"` (no `"-0"` because `magnitude` returns `neg=false` for zero). I could not construct an asymmetry. (A `for q := -9e9 .. 9e9` property loop is not in the suite — noted under test quality below rather than as a defect, since the inversion is structural.)
- Negative quantity: **not** rejected — it is a documented feature ("negative quantity is a credit line", `quantity_test.go`). Its consequence is finding F4, not a parse bug.

**Allocator (attack 6)**
- The 50-goroutine test *observes* gaplessness once rather than proving it, and it cannot fail for a gaplessness break: the `memorySequencer` is an `atomic.Int64` increment, so uniqueness and the 1..50 span are guaranteed before the allocator does anything. What the test does prove is that `record` is not racy and that no allocation is lost or duplicated (it would catch a `record` that dropped entries, via `Issued()` and the per-sequence rendered-number sweep). The real gaplessness proof is the M5 SQL test — PLAN and PROGRESS both say so, and `sequencer_test.go`'s header explains why no in-memory production sequencer exists. Not a finding; recorded so the M5 reviewer knows the obligation transferred.
- `Sequencer` returning a duplicate → `record` errors and `Issued()` stays 1 (`TestAllocatorRefusesARepeatedNumber`). Zero and negative → `FormatNumber` errors on `seq < 1`, so `INV-2026-0000` is unreachable, and the sequence is burned (acceptable gap). A *decreasing* value → **not** refused (finding F3).
- `{year}` with a 5-digit sequence: `padSeq` widens (`INV-2026-10000`), never truncates; `TestSequenceWidensWithoutTruncating` pins it.
- **`R` collision:** I could not make one, for any template that `ValidateTemplate` accepts. `render` always emits `<literal prefix>…<digits>…<literal suffix>`; a manual number starts with the literal prefix `p`, an `R` number starts with `"R"+p`. A collision needs `p == "R"+p` (impossible for a finite string) or `p == ""` with the first placeholder rendering as `R` — and neither `{seq}` (digits, `seq ≥ 1`) nor `{year}` (`strconv.Itoa` of 1..9999) can render a leading `R`. Concrete check on the adversarial templates: `"R{seq}"` → manual `R0042`, recurring `RR0042`; `"{year}-{seq}"` → manual `2026-0042`, recurring `R2026-0042`; `"{seq}"` → manual `0042`, recurring `R0042`. No collision.

**FY correctness (attack 7)**
- 30 June 23:59:59 Sydney → `2025-26`; 1 July 00:00:00 Sydney → `2026-27` — `fyStartYear` converts to `sydney` first, so the caller's zone is irrelevant.
- 1 July in Sydney / 30 June in UTC (`2026-06-30T14:30Z` = `2026-07-01T00:30+10:00`) → `2026-27`. Correct, and pinned by `TestFYForUsesSydneyNotTheCallersZone`. This is the trap a `t.Month() >= 7` in UTC falls into; the code does not.
- Leap day *inside* the FY: FY2027-28 = 2027-07-01..2028-06-30 contains 2028-02-29 (366 days); the `time.Date(y, June, 31).Add(-1ns)` construction is independent of February, so no shift. FY2025-26 and FY2026-27 are 365 days. Neither boundary is affected by the leap year.
- End inclusive to the nanosecond: `FYFor(end) == fy` and `FYFor(end + 1ns) == next` (tested). Whether the store compares instants or `TEXT 'YYYY-MM-DD'` dates, the inclusive end is safe.
- Round-trip: `FYFor` (month ≥ July) and `FYBounds` (start = 1 July Sydney) agree by construction; `TestFYBoundsRoundTrip` samples every day of six years including `"2099-00"`, and I could not find a day where they disagree. Century wrap (`(start+1)%100`) is right in both `FYFor` and `parseFY`.
- Label validation: `"2026-2027"`, `"26-27"`, `"FY2026-27"`, `"2026-28"`, `"2026-27x"`, `" 2026-27"` all error. `"2099-00"` accepted. Good for a value that reaches a SQL range.

**Status derivation (attack 8)**
- "Issued, due yesterday, unpaid" → `Status=issued`, `Overdue=true` (both asserted).
- "Paid in full, due passed" → `paid`, not overdue (the `<= 0` check precedes the date check).
- "Part-paid, due passed" → `Status=part-paid`, `Overdue=true`. Spec implication: F4.5 says "plus void and overdue (a function of due date and outstanding amount, **computed at read time**)", which supports overdue being orthogonal to the persisted progression rather than a fifth status value. The code agrees with that reading; the only risk is a UI that renders `Status()` alone and never consults `Overdue()` — then "overdue" never appears on screen at all. That is a **note for M5/M6**, not a code defect: state the requirement that the list/detail views must combine `Status()` and `Overdue(now)`.
- "Draft" → `draft`, not overdue, even with a past due date. "Void" → `void`, not overdue, even unpaid with a past due date. Void precedes Draft which precedes payment state, so `{IsVoid, IsDraft}` both true is also `void`.
- `overdue` is never returned as a status: there is no `StatusOverdue` constant and no `overdue` column anywhere in the package. Grep-confirmed; F4.5 satisfied.

**Voided-number reuse (PLAN review focus)**
- `Allocator` exposes no way to return, free, or reset a number, and `record` only ever grows. Could not reissue.

## Notes / observations (not defects)

- **Test quality.**
  - `TestAllocatorConcurrentGapless` cannot detect a gaplessness break (see attacks). It is the right test for the seam, and PLAN transfers the real proof to M5 — but the M5 reviewer must actually run it under `-race -count=50` against the SQL sequencer; it is not a duplicate of a proof already obtained.
  - `TestThousandLineInvoice` derives `want.gst` with `money.GSTOfInclusive`, i.e. the function under test; the value of that test is the summing/identity assertion, not the GST rule (which `TestGSTRoundingCases`/`gstUnderADollar` pin independently).
  - `TestGSTRoundingCases`/`TestGSTAtEveryCentUnderADollar` additionally assert `(n*2+11)/22`, which is the same formula as the implementation — tautological for that clause, but harmless because the literal table beside it is independently derived.
  - `TestMulQtyIsAntisymmetric` covers cents 0..500 with 5 milli values; a sign error for large magnitudes or other milli values would survive. Widening it is free (`for q := 1; q <= 999; q += 1` on a few hundred cents).
  - There is no exhaustive quantity round-trip property (money has one, over a handful of values). The inversion is structural, so this is a nice-to-have.
  - `float_test.go` skips only lines whose trimmed form starts with `//`, so a `/* float64 */` block comment or a raw-string literal would be reported as a violation. No such line exists today; it fails safe (false positive, not false negative).
- **`Allocator` memory set.** The `ponytail:` ceiling is documented; at ~tens of invoices per process-lifetime the map is the lazier-correct choice, and the DB `UNIQUE` remains the authority.
- **`FormatNumber` accepts a 1–3 digit year** (`year >= 1`), so `INV-999-0042` is renderable. Unreachable from `Allocate` (a Sydney calendar year is always 4 digits via `strconv.Itoa` for any real clock) but the guard could be `year >= 1000` for symmetry with the four-digit intent in the error message.
- **`money.Parse` accepts `"1."`** (empty fractional part → `100`). Lenient, not wrong; `"1.005"` is still rejected, which is the case that matters.
- **ADR-007's seeding rules are not in M3 and cannot be.** `INVOICE_START` seeding, "refuse if any invoice exists", and the `UNIQUE` constraint on rendered numbers are all M5. M3 supplies the seam and the format; the review of F4.8's *transactional* half belongs to M5. Nothing in M3 contradicts it (no year-keyed state, no reset).
- The unregistered document prints `Invoice` + `GST not collected` + `$0.00` and applies no buyer-detail rule (`BuyerDetailsRequired` short-circuits on `gstRegistered`) — F5a.2/F5a.3/F4.10 all covered; the ABN is M6's template concern.

## Commands a supervisor must run

```
go test -race ./internal/money/ ./internal/invoice/
go test -race -count=50 -run TestAllocatorConcurrentGapless ./internal/invoice/
go vet ./... && gofmt -l .
```
plus a scratch test for F1 (two `Line`s at `money.Cents(math.MaxInt64)`, `money.Qty(1)`, `TreatmentGST` → `ComputeTotals` currently returns `Total = -2` with `err = nil`) and one for F2 (`Treatment("GST")` → currently returns `GST = 0` with `err = nil`).

## Blocks?

- **M4 (customers/vendors):** nothing here blocks it.
- **M5 (store, SQL sequencer, invoice CRUD):** not blocked, but M5 must not issue invoices until F1 has a cap and F2 has a validating `switch` (or both are accepted in writing), and M5 owns the obligations this milestone deliberately left: transactional sequencing, `INVOICE_START` seeding, `UNIQUE` on the rendered number, a per-line amount cap at the trust boundary, `ParseTreatment` on read *and* write, `due_date NOT NULL`, and the real `-race -count=50` allocator test.

## Resolution (appended by the orchestrator)

| Finding | Resolution |
|---|---|
| | |
</｜DSML｜ parameter>
</｜DSML｜ invoke>
</｜DSML｜ calls>
## Resolution (appended by the orchestrator, 2026-11-27)

This reviewer had no shell, so its findings were reasoned from source rather than executed.
I reproduced each one before changing anything; the observations below are mine.

| Finding | Resolution |
|---|---|
| F1 — two large line totals wrap silently and `Check()` passes | **Confirmed and fixed.** Reproduced exactly: two `MaxInt64`-cent GST lines gave `{Subtotal:-1676976733973595604 GST:1676976733973595602 Total:-2}` with `err=nil` and `Check()=nil` — the identity holds on the garbage because all three fields wrap by the same amount. `ComputeTotals` now accumulates through `addChecked` and returns an overflow error naming the line. New test `TestOverflowIsAnErrorNotAWrap` also asserts one large line is still *legal*, so the fix does not over-reach. The false claim in `money.go`'s package doc was the reviewer's sharpest catch: it said a total "cannot approach the limit where a sum of two amounts would wrap", and the counterexample is three lines of Go. |
| F2 — an unknown GST treatment is silently treated as GST-free | **Confirmed and fixed.** Reproduced: `Treatment("gst free")`, `"GST"` and `""` all returned `{Subtotal:11000 GST:0 Total:11000}` with no error — i.e. a document headed "Tax invoice" under-declaring 1/11. The gap was that `ParseTreatment` guards the write path only. Added `Treatment.Valid()` and called it from `Amounts`, so the read path refuses too. `TestUnknownTreatmentIsRefusedOnTheReadPath` covers four bad values plus all three real ones in both GST modes (so the guard cannot be over-eager). |
| F3 — allocator does not detect a regressed sequence, though its doc says it does | **Fixed by correcting the claim, not by adding the check — and I tried the check first.** I implemented `lastSeq` monotonicity and it **broke `TestAllocatorConcurrentGapless`**: 23 of 50 allocations were rejected, because under concurrency the goroutine that draws seq 23 can reach `record()` before the one that drew 1. Record order is not draw order. So the check is not just unnecessary, it is wrong. The doc now says the allocator detects the duplicate half of the contract and *cannot* detect the monotonic half, which is proven where it is created: the SQL `UPDATE ... RETURNING` in M5. A finding that is answered by "the suggested fix does not work, here is why" is worth more than one that is obediently applied. |
| F4 — `Status()` returns `paid` for a negative total with zero payments | **Accepted, with the boundary moved to M5 and recorded there.** F4.7 says corrections are void-and-reissue, so a business that is not issuing credit notes should never have a negative line. M5 must refuse a negative unit price or quantity at the boundary; that is where the invariant belongs, and refusing it in the derivation would just hide a bad row. Recorded in the M5 brief. |
| F5 — zero `DueDate` makes an issued invoice instantly overdue | **Confirmed and fixed.** `time.Time{}` is year 1, so `startOfDay(now).After(startOfDay(zero))` is true for every real date. Added the `IsZero()` guard and `TestOverdueRequiresADueDate`, which also verifies a real past due date still reports overdue. This one matters more than its severity suggests: paging the owner about an invoice that has no due date is exactly the invented urgency AGENTS.md non-negotiable 14 forbids. |
| F6 — `FromDollars` is an unchecked ×100 | **Fixed.** It now panics on a value whose ×100 would wrap, with `TestFromDollarsPanicsOnOverflow`. It is a programmer-facing constructor, not a trust boundary, so a panic is the right signal; user input goes through `Parse`, which is separately table-tested. |

Two of these (F1, F2) were real "wrong money on a legal document" defects that would have
reached M5 unnoticed, because M3's own tests only ever passed valid constants and modest
amounts. That is the case for reviewing the boring arithmetic package adversarially.
