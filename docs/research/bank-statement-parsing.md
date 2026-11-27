# Fetching Westpac Transactions (read-only) — Research

Date: 2026-XX (verify before acting). Scope: read-only transaction + balance access for
reconciling invoices in a self-hosted invoicing system.

## TL;DR

You cannot log in to Westpac Online Banking programmatically, and you cannot read your own
transactions from Westpac's public open-banking API directly. Realistic options, cheapest first:

1. **Use an intermediary (aggregator) that is already accredited** — fastest path, days not months.
2. **Sponsored affiliate** (AU) / **accredited requestor** (NZ) — only worth it if the invoicing
   product will be sold to other businesses.
3. **Scheduled file export/import** (CSV / OFX / QIF / BAI2 / CAMT053) — zero compliance burden,
   works today, good enough for a small business reconciling weekly.

The country matters — Australia (CDR) and New Zealand (Customer and Product Data Act) have
different regulators, different intermediaries, and different accreditation costs.

---

## 1. Australia — Consumer Data Right (CDR)

### What Westpac actually exposes

| API | Data | Access |
|---|---|---|
| Product Reference Data (PRD) | Product/pricing catalogue (fees, rates, features) | Public, unauthenticated, no signup |
| CDR data sharing (accounts, balances, transactions) | Your actual account data | Only to an **accredited** party, with your consent |

Westpac's public "Open Banking Product API" is PRD only — it tells you what products Westpac
sells, not what is in your account. Transaction data (accounts, balances, transactions, direct
debits, scheduled payments, payees) is behind the accredited-recipient regime.

### Getting accredited (if you go direct)

- Application is via the **ACCC CDR Participant Portal**; the ACCC is the Accreditor.
- Requirements: information-security controls per CDR Rules Schedule 2 (ASD-aligned),
  biannual reporting to ACCC + OAIC, consent dashboard where consumers view/withdraw consent,
  conformance testing, then onboarding to the CDR Register.
- Fees, insurance and security requirements are non-trivial — designed for organisations, not
  one-person side projects. See the current *CDR Accreditation Guidelines* on cdr.gov.au for the
  authoritative list and fee schedule.

### Sponsored affiliate (cheaper/faster route)

An unrestricted ADR "sponsors" you; you get the same data access with a lower compliance burden.
Reported lead time is roughly 1–3 months, and it still requires ACCC approval. Sponsors to talk to:
Basiq, Fiskil, Adatree, Frollo (Frollo only works with entities that are already ADRs).

### Realistic route: intermediary API

Accredited data recipients that resell the plumbing behind one normalised API:

| Provider | Notes | Indicative cost |
|---|---|---|
| **Basiq** (Cuscal-owned) | `/users`, `/accounts`, `/transactions`, webhooks, sandbox free | Negotiated; sandbox free |
| **Fiskil** | AU + NZ in one API, 200+ institutions | Negotiated |
| **Adatree** | CDR-native, good docs for business accounts | Negotiated |
| **BankSync** | Consumer-grade, aimed at "my own accounts"; REST + MCP, Google Sheets/Notion/Actual Budget | US$4–16/mo; API access from the Standard (US$6/mo) tier |

Note on pricing: BankSync Starter (US$4/mo) has **no API access** — you need Standard or above.

### Business accounts specifically

- Westpac business accounts: a **Nominated Representative** grants/manages data-sharing consents.
  For organisations registered before 1 Nov 2021 an administrator must nominate a user in
  Westpac Online Banking (Administration → User Administration → Business network profile);
  approval can take 1–2 days. Accounts opened after 1 Nov 2021 usually skip this.
- Consent typically lasts **12 months** and then needs re-authorisation — your system must handle
  re-consent, not just a one-time connect.

---

## 2. New Zealand — Customer and Product Data Act 2025

- The five largest banks (ANZ, ASB, BNZ, Westpac, Kiwibank) must provide standardised APIs
  (Payments NZ API Centre standards) to **accredited requestors**.
- Becoming accredited yourself means: initial + annual accreditation fees (MBIE publishes these),
  annual levies, per-bank certificates, insurance and security requirements, ongoing API version
  maintenance, consent UI, records retention, complaints process. Not sensible for one business.
- **Akahu** is the pragmatic intermediary, and Westpac NZ has a direct partnership with it:
  - **Personal app**: instant API access to *your own* accounts, **free** ("we don't charge fees
    for accessing your own data"). Developer terms + MFA required, tokens from my.akahu.nz.
  - Commercial/ongoing connectivity: typically $0.50–$2.50 per user per month; one-off data
    $5/application; payments $0.15 each.
  - Westpac NZ makes standard API calls free for accredited third parties (at least initially).
- Fiskil also covers NZ (ANZ, ASB, BNZ, Westpac NZ, Kiwibank) with the same API as AU — one
  integration for both countries.

---

## 3. Fallback that needs no approval at all

Westpac Online Banking (desktop) exports a chosen account + date range as:

- **CSV** (enhanced format available), **OFX**, **QBO**, **QIF**
- Corporate Online additionally does **BAI2**, **CAMT053**, SAP Multicash, Service U — these are
  the formats accounting platforms ingest for daily reconciliation, but Corporate Online is an
  enterprise product; check whether your account tier has it.
- Statements can also be emailed as PDF, parsed locally (fragile — layout changes).

A weekly "download CSV → drop in folder → import" flow is boring, has zero compliance overhead,
and is probably enough until reconciliation becomes the bottleneck.

---

## 4. Design notes for the invoicing system (whichever feed wins)

- **Idempotency**: key transactions on `(institutionId, accountId, transactionId)`; aggregators
  do re-deliver. Never trust row order or index.
- **Overlap windows**: always re-fetch a few days of history and upsert on the key — this absorbs
  pending→posted transitions and late-arriving transactions.
- **Store raw + normalised**: keep the provider payload verbatim (JSON column) next to your
  normalised row. You will need it when a mapping bug appears.
- **Amounts**: integer minor units, never floats. Sign convention differs per provider (Basiq
  uses positive for credit; some feeds sign differently) — normalise once at ingest.
- **Consent lifecycle**: model consent as an entity with `expiresAt`, status, and a re-auth
  prompt in the UI. Silent feed death at month 12 is the classic reconciliation bug.
- **Balances as a check**: reconcile closing balance = opening + sum(transactions) per statement
  period; a mismatch means missing or duplicated rows, not a rounding error.
- **Refresh cadence**: daily is plenty for invoicing; hourly costs more and gains nothing unless
  you want same-day payment detection.

---

## 5. PDF statements instead of an API — assessment

**Verdict: for a single business reconciling its own account, this is a better idea than the
API route.** It is cheaper, legally trivial, and — unexpectedly — *more* verifiable.

### Why it wins

- **Statements have a real text layer.** `pdftotext -layout` (already installed, poppler) returns
  clean fixed-width text. No OCR, no vision model, no per-page cost. Check before anything else:
  if `pdftotext` returns garbage or nothing, *then* it's a scan and you need `tesseract` — but
  Westpac's electronically-delivered statements are text-based.
- **Every statement is self-validating.** Opening balance + Σ(transactions) = closing balance is
  printed *on the document*. That is a machine-checkable proof that you extracted every row and
  read every digit correctly. An API feed gives you no such guarantee — a dropped webhook is
  invisible.
- **Self-validating per row**, too: each row prints a running balance, so
  `balance[i] - balance[i-1]` must equal the row's amount. This catches a single misread digit
  and tells you exactly which row.
- **No compliance surface.** No CDR accreditation, no sponsored affiliate, no Akahu app, no
  12-month consent expiry, no third-party data processor to notify. You are parsing documents the
  bank sent you.
- **No rate limits, no SLA, no vendor lock-in, no monthly fee, no re-auth bug at month 12.**

### The five things that actually break, in order of pain

1. **Layout drift.** Westpac redesigns statements. This is the only risk that can't be
   eliminated, only contained.
2. **Rows wrapped across line/page breaks** (long merchant names). Must be handled explicitly or
   you lose rows at every page boundary — historically the #1 source of duplicate/missing rows.
3. **Sign ambiguity.** Deciding debit vs credit from column position is unreliable: money columns
   are right-aligned, so a credit often starts *left* of its header. Derive the sign from the
   balance delta instead (see prototype).
4. **Repeated table headers** every page, and summary blocks/disclaimers mixed into the text flow.
5. **Overlaps and reissues.** Compare the *statement* (period + opening/closing balance) with the
   *transaction history* export: history dumps often have **no balances at all**, which destroys
   the verification property. **Prefer the statement over the transaction history.** Take the
   history only as a supplement, and never as the source of truth.

### Containment strategy

- **Template per layout, fingerprinted.** Hash the header line + a normalised first page; store
  the template keyed on that fingerprint. A new fingerprint = a new template, written by a human,
  once.
- **Fail loudly, never guess.** If the balance check fails, do not "best-effort" the rows into the
  ledger. Quarantine the document, show the failing rows, refuse to reconcile. A silently wrong
  reconcile is worse than no reconcile.
- **One balance check per document, not per merged set.** Each PDF validates against its own
  printed opening and closing. Only then merge.
- **Tiered fallback:** deterministic parse → on failure, LLM/vision pass on *only the failing
  page* → re-run the same checks on its output. LLM output that doesn't pass the balance check is
  rejected like any other. Never bypass the checks.
- **Store the PDF bytes** (or an immutable hash + local path) alongside the parse. You will need
  to re-derive when a template bug is found.
- **Sign convention:** infer once from the balance delta, store signed minor units, and keep the
  printed running balance on the row so drift can be re-detected later.

### Matching to invoices (the other half)

- Match window: ±3 business days around expected payment date; widen only with a reason.
- Match on amount + reference extracted from the description (`INVOICE 2026-041` is often in
  there) before falling back to fuzzy payer-name matching.
- One bank credit may cover several invoices (bulk payment) — support many-to-many allocation,
  and partial payments.
- Treat unmatched *debits* as first-class: bank fees, ATO, payroll are expected regulars and
  should be classified by rule so the unmatched list stays short and readable.

### Prototype evidence

`prototype/parse_statement.py` (+ synthetic `sample_statement.txt`) demonstrates the whole
approach: geometry-free parsing, sign derivation from balances, wrapped-row continuation,
page-break handling, overlap-safe upsert, and both checks. Results from deliberately sabotaging
clean input:

| Sabotage | Detected? |
|---|---|
| One digit corrupted in an amount | Yes — balance check + per-row drift + exact row named |
| One digit corrupted in amount *and* its balance | Yes — caught at the next row's drift |
| A transaction row deleted entirely | Yes — delta equals the missing amount |
| A row duplicated verbatim | **No** — indistinguishable from a genuine repeat transaction |
| December→January year rollover | Handled (year taken from statement text) |

The duplicate case is the honest limitation: if the bank prints the same date, description and
amount twice, no parser can know whether that's a duplicate or a real second charge. Mitigate
with an "unusual repeat" review flag, not with cleverness.

## 6. Built and verified against a real statement

A working parser exists in `prototype/` and has been run against a **genuine Westpac AU
"Westpac Business One" eStatement** (Oct 2026), not just synthetic data.

    prototype/
      westpac_parser.py          parser: glyph coordinates -> transactions + 3 integrity checks
      make_fixture.py            generates a synthetic statement PDF that models the hard cases
      test_westpac_parser.py     15 tests: layout robustness + sabotage detection
      fixtures/README.md         what the real statement taught us (gitignored: contains PII)

Run: `python3 westpac_parser.py <statement.pdf>` and `python3 test_westpac_parser.py`

### Real Westpac AU layout facts (from the actual document)

These differ from the marketing samples, and each one breaks a naive parser:

1. **Summary is above the table, on page 1**, printed with decorations:
   `Opening Balance $0.00`, `Total Credits + $100.00`, `Total Debits - $0.00`,
   `Closing Balance + $100.00`. Match on the label, take the last money token, strip `$`/`+`/`-`.
2. **The table header is printed once**, on page 1. Pages 2-3 are pure boilerplate.
3. **Opening/closing balances also appear as dated rows inside the table**
   (`01/10/26  STATEMENT OPENING BALANCE  0.00`). They must be skipped or the
   balance check fails by exactly the opening balance.
4. **An interest-rate table appears before the header** containing `0.00 %` figures.
   Any money-token handling must be gated on having seen a table header.
5. **Page is 594x840pt and the font is not monospace**, so slicing `pdftotext -layout`
   by character offset is unreliable. Glyph x/y coordinates are the only stable anchor.
6. Entries are multi-line with the money on the **last** line, may span a page break,
   and foreign-card descriptions contain decoy amounts (`Usd 9.99`, `Aud $0.39`).

### How the parser handles layout change

Columns are **learned from the header row on every page**, not hardcoded. Money is
matched to the column whose right edge it sits on (money is right-aligned exactly),
which is scale-invariant. Measured results:

| Change to the document | Result |
|---|---|
| All columns shifted +10/+15/+25/+40pt | Reconciles, no code change |
| Redesigned geometry (different column set) | Reconciles, no code change |
| Leading 9.5pt / 11pt / 13pt, different top margin | Reconciles, no code change |
| Different page size (594x840 vs 612x792) | Reconciles (real statement) |

### How it behaves when the document is wrong

Sabotage tests assert the checks **reject** a bad parse:

| Sabotage | Detected |
|---|---|
| Debit/credit sign flipped | Yes - movement total mismatch |
| One row dropped | Yes - delta equals the missing row |
| One row duplicated | Yes - movement total mismatch |
| A single amount wrong by $0.01 | Yes - delta 0.01 |

Three independent checks: `credits - debits == closing - opening`, per-column totals
vs the printed summary, and running-balance agreement on **every** row.

### The honest limits

- **A verbatim duplicated row that the bank itself printed** is indistinguishable from
  a genuine repeat. Mitigate with a review flag, not with cleverness.
- **Layout is learned per page from the header.** If Westpac moves to unruled columns
  or prints the header without the words DEBIT/CREDIT/BALANCE, `Columns.from_header`
  returns None and the table is skipped - loudly, via the summary check failing, not
  silently. That is the signal to write a new template.
- **Tested on one real statement with one transaction.** The synthetic fixture covers
  the hard shapes, but the next real-world proof is a statement with many rows,
  multiple pages of real entries, and a negative closing balance.

## 5. Recommendation

1. Decide the jurisdiction. If AU: start with **BankSync (US$6/mo)** to validate the whole
   reconciliation flow in a weekend, then move to **Basiq/Fiskil** if you need SLAs, webhooks,
   or want to onboard other businesses later.
2. If NZ: **Akahu personal app** — free for your own data, and Westpac NZ is natively connected.
3. Only pursue accreditation (or sponsorship) if the invoicing product will be sold to third
   parties, which legally requires you to hold accreditation.
4. Build the CSV-import path anyway. It's ~100 lines, it's the fallback when a consent lapses,
   and it lets you test reconciliation logic without touching an API.

## Sources

- Westpac AU Open Banking: westpac.com.au/about-westpac/innovation/open-banking/
- Westpac AU business data sharing / Nominated Representative: westpac.com.au/business-banking/online-banking/support-faqs/data-sharing/
- Westpac AU export formats: westpac.com.au/business-banking/online-banking/support-faqs/export-detailed-transaction-history/
- Westpac AU BAI2/CAMT053 formats: westpac.com.au/content/dam/public/wbc/documents/pdf/col/accountsexportformatscsvenhanced.pdf
- CDR accreditation: cdr.gov.au/for-providers/become-accredited-data-recipient + Accreditation Guidelines (v6, Aug 2025)
- Access models (affiliate/representative): basiq.io/resources/open-banking-access-models.html, rsm.global/australia/insights/definitive-guide-cdr-access
- Akahu pricing + personal apps: akahu.nz/pricing, developers.akahu.nz/docs/personal-apps
- Westpac NZ / Akahu partnership: westpac.co.nz (media release), westpac.co.nz business open banking page
- NZ API Centre standards: apicentre.paymentsnz.co.nz
- BankSync pricing: banksync.io/pricing

---

## 7. Ubank CSV (verified against the real export)

Supplied sample: `prototype/fixtures/ubank-statement.csv`, 32 rows, Oct 2026.
*(Gitignored — contains real names, a BSB and spending. It is the only copy in the
repo; do not commit it.)*

### Format

```
"Date","Description","Debit","Credit","Balance"
"01 Oct 2026","Railway Railway.com Us","$7.90","","+$264.23"
"03 Oct 2026","Payment from PARKER ADAM MATHEW","","$395.00","+$630.23"
```

- Quoted CSV, header row present.
- Date `01 Oct 2026` (day-first, abbreviated month, 4-digit year) — **not** `DD/MM/YY`
  like the Westpac PDF. Two date formats to support.
- Money carries `$` and `,` and the balance carries a leading `+`. Strip, then parse.
- Debit/Credit are **separate unsigned columns**, same convention as the Westpac PDF:
  the same "derive the sign from the balance delta, then cross-check" rule applies and
  needs no second implementation.
- `Transfer` appears as a description with no counterparty, both directions. These are
  internal moves; the reconciliation UI must let them be classified as transfers so they
  are not chased as payments.

### Integrity — measured, not assumed

| Check | Result |
|---|---|
| Every row carries a running balance | Yes |
| Row deltas reproduce the next balance | **0 drift across all 32 rows** |
| Opening derivable | `balance − amount` of row 1 = **$272.13** |
| Closing | last row's balance = **$804.44** |
| `opening + credits − debits` | 272.13 + 3865.00 − 3332.69 = **$804.44** ✓ |
| Printed opening/closing summary block | **Absent** |
| Statement header / period | **Absent** |

### The consequence, stated plainly

The CSV is a **row range, not a statement**. It has no header, no period and no summary,
so:

- a **missing interior row** is caught (the balance stops reconciling, at a named row),
- a **missing first or last row is invisible** — a truncated export is internally
  consistent and passes every check available in the file.

That directly weakens the property that justified choosing parsing over an API in
ADR-004. Resolution in **ADR-008**: the importer requires the user to confirm the
opening and closing balances the bank shows for that period, and refuses the import if
the file's last balance disagrees. Two typed numbers per statement converts an
undetectable truncation into a detected one.

### Parser notes for M9

- Empty strings in the debit/credit columns mean "no amount", not zero — distinguish
  them so a zero-value transaction is not silently dropped.
- Overlapping date ranges between consecutive exports are normal and must merge
  idempotently; the running-balance check runs **per file**, so overlap does not
  confuse it.
- Reconcile against the confirmed closing, not against the last row, or a truncation
  passes.
