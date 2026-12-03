# Requirements — caff-invoices

Single-user invoicing, expense tracking and bank income/expense matching for an
Australian business. Status: **draft for approval**. This document is the spec; if code and this
document disagree, one of them is a bug. Update this file when behaviour changes.

---

## 1. Purpose and problem

Running a small Australian business on invoices issued by hand, with payments recorded
manually and matched against bank statements by eye. The goal is not to build a
general accounting package — it is to remove the copy-paste, guarantee the invoice
numbering is never wrong or duplicated, and make finding the few business transactions
in a personal bank account a two-minute job instead of an evening.

The system is the **system of record for invoices, payments and expenses**. It is *not*
the system of record for the bank: statements arrive as PDFs/CSVs, are used to find the
business transactions among the personal ones, and are then discarded. Most transactions
in these accounts are not business transactions and the system does not pretend
otherwise.

## 2. Target user and operating context

- **Exactly one user.** No teams, roles, permissions, sharing, or multi-tenancy.
- The user is also the business owner and the person who issues and chases invoices.
- Accessed from a laptop and occasionally a phone, over the public internet, behind TLS.
- Runs in one container on a Coolify host, with a private registry for images.
- Australian context: GST, tax invoices, financial year 1 July – 30 June.

## 3. Non-goals (v1)

Recorded so they are not invented later:

- Multi-currency. AUD only. (Store a currency column anyway; hardcode `AUD`.)
- Multi-user, roles, or audit-per-user.
- Payroll, STP, superannuation.
- BAS/IAS preparation or lodgement, ATO integration.
- Bank API feeds. Statements arrive as PDF (or CSV) and are parsed. See
  `research/bank-statement-parsing.md`.
- Payment gateways, card processing, "pay now" links.
- Inventory, stock levels, billable time tracking.
- Quotes/estimates. (If needed later, invoices and quotes share a document core.)
- Customer-facing portal, or anything a customer logs into.
- Public API. The only network surface is the authenticated web UI.
- Open banking / CDR, in any form.

## 4. Glossary

| Term | Meaning here |
|---|---|
| **Tax invoice** | An invoice meeting ATO requirements. Has ABN, GST amount, the words "Tax invoice". |
| **Financial year (FY)** | 1 July to 30 June. `FY2026-27` = 2026-07-01 .. 2027-06-30. |
| **GST** | Australian Goods and Services Tax. Rate 10%, i.e. 1/11 of a GST-inclusive price. |
| **Recurring invoice** | A template that generates a real invoice on a schedule. |
| **Matching** | Linking a bank transaction to a payment or an expense, or marking it as not business. Deliberately *not* reconciliation: most lines are simply not business. |
| **Statement** | A PDF the bank issues. Authoritative, self-validating (opening + movements = closing). |
| **Ledger** | Only this app's own records. Nothing else in this document calls the bank's ledger. |

## 5. Functional requirements

### F1 — Authentication, sessions and access control

- **F1.1** Exactly one account exists. The app must not serve any authenticated route
  until that account exists. First run bootstraps it via a CLI subcommand taking the
  password from stdin/env, never a command-line argument, never a GET screen with a
  default password.
- **F1.2** Passwords are hashed with Argon2id (`golang.org/x/crypto/argon2`), parameters
  recorded in config with sane minimums, and rehash-on-login when parameters change.
  Passwords are never logged, echoed, or returned.
- **F1.3** Sessions are **server-side**: an opaque 256-bit random token
  (`crypto/rand`) sent in a cookie; only its SHA-256 hash is stored in SQLite. A leaked
  database cannot be replayed as a live session.
- **F1.4** Cookie: `HttpOnly`, `Secure` (when the configured base URL is https),
  `SameSite=Lax`, `Path=/`, and a `__Host-` prefix where the host allows it.
- **F1.5** **The user must not be forced to log in on every visit.** Sessions slide on
  use with a long idle lifetime (`CAFF_SESSION_TTL`, default 30 days) and are capped
  absolutely at twice that, so an active user is never logged out and an abandoned or
  stolen session still dies within a bounded period. Both expiries are checked in the
  SQL that resolves a session, so neither can be forgotten by a caller.
- **F1.6** Logout deletes the server-side session row. Logout is a POST with CSRF
  (a GET logout is a session-fixation/CSRF foot-gun).
- **F1.7** Every state-changing request requires a CSRF token bound to the session.
  HTMX requests carry it via `hx-headers`, form posts via a hidden field. The check
  lives in the auth middleware for every non-safe method, so it cannot be omitted per
  route. The login form is the one exception (there is no session to bind a token to);
  it is protected instead by an `Origin`/`Referer` same-origin check, which refuses a
  request with neither header. There is no route-method allow-list to drift: the only
  CSRF-exempt methods are GET/HEAD/OPTIONS, and no GET route in this app changes state.
- **F1.8** Login is rate limited per client IP **and** per username, with exponential
  backoff after repeated failures. Limits are enforced in-process; state may live in
  SQLite so it survives a restart. **A failed attempt counts against its client IP even
  when no username was supplied** — otherwise an attacker has a free channel by omitting
  the field — while the per-username limit naturally has nothing to key on for such an
  attempt.
- **F1.9** Bot mitigation on the login route: a timing check (reject a submission that
  arrives sooner than **400 ms** after the form was rendered, or carries no usable
  render timestamp), a honeypot field (`website`), and optional Cloudflare Turnstile
  when both keys are configured. The floor is measured, not chosen: driving the real
  form in Chrome (fill both fields, click) takes about 720 ms, so a one-second floor
  rejected a physical click. The check only catches a script that fetches and posts
  without waiting; the rate limit is the real control. Turnstile must be **off by default** so the app works
  self-hosted with no third-party dependency; when it is on, a failed or errored
  verification refuses the login (fail closed). Bootstrap has no web route — it is a CLI
  subcommand — so there is no bootstrap form to protect.
- **F1.10** TOTP as an **optional, opt-in** second factor (`crypto/hmac` + `base32`,
  RFC 6238), **off by default** (owner decision). It is enabled from **inside the
  authenticated app**: Settings → Enable two-factor → scan/enter the secret → confirm
  with one code. No env var, no CLI, no bootstrap-time enrollment.
  - Recovery codes are generated at enrollment, shown exactly once, stored as hashes,
    and accepted in place of a code.
  - Disabling TOTP requires the current password (and a current code once enabled).
  - The login page shows the TOTP field only when the account has TOTP enabled, so a
    user who never turns it on never sees it.
  - A `DISABLE_2FA` break-glass env var exists for a lost authenticator and logs a loud
    warning at startup.
  - A code is accepted once. The account row records the 30-second step of the last
    accepted code and the write only moves the guard forward, so two simultaneous
    submissions of the same code cannot both succeed.
- **F1.11** Changing the password or re-enrolling TOTP requires the current password.
- **F1.12** All session/CSRF tokens come from `crypto/rand`. No `math/rand` anywhere.

### F2 — Customers

- **F2.1** Minimum viable customer is a **name**. Everything else optional, editable.
- **F2.2** Fields: name, contact name, email(s), phone, ABN, address lines, suburb,
  state, postcode, country (default AU), default payment terms in days (default 14),
  notes, archived flag.
- **F2.3** Email is validated syntactically at the boundary and stored lowercased for
  comparison, with the original preserved for display.
- **F2.4** Customers are archived, never hard-deleted, while referenced by an invoice.
  Archive hides them from pickers but keeps history and PDF reissue intact.
- **F2.5** Duplicate detection is a **confirmation**, not a block and not a warning printed
  after the fact (owner decision, 2026-12-02). On an exact name match the create form is
  re-rendered **before anything is written**, naming the existing customer(s) with their
  contact details and linking to them, and offering three ways out: confirm and create a
  second record anyway, go back and correct the details, or cancel. The confirm press is the
  only thing that authorises the write.
  - Validation runs **first**, so the owner is never asked to confirm a form that is still
    invalid; a validation failure shows the field error and the duplicate notice together.
  - Two customers may legitimately share a name, which is why this is a decision rather than
    a refusal — but it is a decision, because two records split the invoices and the payment
    history between them.

### F3 — Vendors

- **F3.1** Vendors are the expense-side counterparty. Fields: name, email, phone, ABN,
  notes, archived.
- **F3.2** Same archival and minimum-viable rules as customers. No invoices are issued
  to vendors; vendors only appear on expenses.

### F3a — Items (product codes)

Added 2026-11-29 after the owner tested the product by hand: invoice lines carry a
product code, the way InvoiceNinja calls a line's "item" as well as its description.

- **F3a.1** A catalogue entry is: **code** (required, unique ignoring case, at most 60
  characters, no line breaks or tabs), **description** (required, at most 500
  characters — the same bound as a line's), and a **default unit price** in integer
  cents, which may be zero. Entries are archived, never deleted while a document uses
  the code (F3a.5).
- **F3a.2** **An invoice line may carry an item code.** It is optional: a line with no
  code is complete. The code is stored **on the line**, as the string it was written
  with, and is printed beside the description on the invoice PDF and on the invoice
  detail page. The `ITEM` column appears on a document only when at least one line has a
  code, so a business that does not use codes sees the document it always saw.
- **F3a.3** The code on the line is a **snapshot, not a reference** (ADR-018). The
  catalogue's price is a *default* for a new line, never something a total is computed
  from: the line's own unit price is what is charged (F4.4). Renaming an entry's code
  rewrites the code on the lines and templates that carry it, in the same transaction;
  changing its price does not touch any line.
- **F3a.4** The invoice editor offers the catalogue as a picker (a `datalist`), and
  choosing a code fills the row's description and price **only when those fields are
  empty**, so a description the owner typed is never overwritten. A code posted with no
  description and no price is filled in on the server, so the flow completes with
  JavaScript off. A code that is **not** in the catalogue is kept as typed: a line may
  carry a code from a previous system.
- **F3a.5** An entry can be created **from the invoice editor**, without leaving the
  draft, and it is then filled into a line. It cannot be deleted while any invoice line
  or recurring template carries its code; archiving is the ordinary removal path and
  leaves every document unchanged. A recurring template's lines carry codes too, so a
  generated invoice keeps them (F11.2).
- **F3a.6** Deleting a code, archiving one, or creating one from the editor writes an
  audit row (`entity = item`), like every other record change.

### F4 — Invoices

- **F4.1** Fields: customer, invoice number, issue date, due date, line items, notes,
  status, tax-invoice flag, currency (AUD), created/updated timestamps.
- **F4.1b** An invoice may carry an optional **purchase order** reference — the buyer's own
  identifier for the order. Added 2026-11-30 from the owner's request ("Invoices need an
  optional Purchase Order field PO").
  - It is stored as the owner typed it (a TEXT snapshot, not a foreign key: there is no
    purchase-orders table and this is not the start of one). `NULL` means "no PO" and an
    empty string is **refused**, so the absence of a PO has exactly one stored spelling —
    the same rule an invoice line's `item_code` follows (F4.2b, ADR-018).
  - Capped at 60 characters at the write boundary **and** by a schema `CHECK`, so a second
    write path cannot smuggle a longer one in.
  - It is printed on the document, in the invoice-details block beneath the invoice number,
    **only when present** — an empty "Purchase order" row reads as a missing value. It is
    repeated in the email body as a `PO` fact line, again only when present, because
    matching the invoice to their order is what the customer's accounts payable do before
    they pay it (F10.5).
  - It is header data written while the invoice is a draft and immutable once issued, like
    the amounts (F4.7).
  - A **recurring template carries one too** (F11.1), copied onto each generated invoice at
    generation time (F11.2). A generated invoice is issued the moment it exists, so without
    a column on the template a recurring invoice could never carry a PO at all.
- **F4.1c** An invoice's **notes** are a multi-line field like F4.2c: the owner's line
  breaks survive to the document, and a blank line between paragraphs is a deliberate gap
  that is kept. Trailing blank lines (which a textarea always submits) are dropped so the
  page does not end on an empty row. Added 2026-12-09 with the F4.2c fix.
- **F4.2** Line items: description, quantity, unit price, GST treatment
  (`gst` / `gst-free` / `input-taxed`), and a computed line total. A unit price may not
  be negative, a quantity must be greater than zero, and an unknown treatment is
  refused on the read path as well as the write path. A single line total is capped at
  `$10,000,000,000` so an absurd price is refused at the boundary rather than wrapping
  a sum later. Quantity may be
  fractional (hours), and is stored as an **integer scaled by 1000** (`quantity_milli`:
  `1.5` hours is `1500`), never as a float — a `REAL` quantity times a price is a float in
  a money path, which F4.3 forbids. A quantity needing more than three decimal places is
  rejected at the boundary rather than rounded silently.
- **F4.2b** A line may also carry an **item code** (F3a.2), an optional catalogue
  label. It is a snapshot of what was written, not a foreign key, and the line's own
  unit price remains the authority for the money (F3a.3, ADR-018).
- **F4.2d** A line can be **removed** from the editor while the invoice is a draft. The
  remaining rows keep their own values and are renumbered; the last remaining line cannot
  be removed, because an invoice with no lines cannot be issued. Added 2026-11-29 from the
  same owner session (there was no way to remove a line at all).
- **F4.2c** A line's **description is a multi-line field** in the invoice editor and the
  recurring-template form, and the line breaks the owner types are stored and shown back
  in the editor and on the invoice detail page. The PDF re-wraps the description within
  its column, so it may break in different places there — the text is the same, the
  layout is the document's. Added 2026-11-29 from the same owner testing session as F3a.
  - **A typed line break is kept on the document.** It is not folded into a space: a job
    list is a list, and "heading — item — item" run together reads as one long job. The
    PDF keeps the owner's breaks and additionally wraps any line too wide for the column,
    so a description may break in more places than the owner typed but never in fewer.
    Fixed 2026-12-09 (generator v7): the renderer had been collapsing every break, which
    contradicted the first sentence of this clause; the text guard, not the store, was the
    defect.
  - The **line figures (QTY, UNIT PRICE, AMOUNT) print on the description's first line**,
    not centred in the row. A four-line description with its amount beside the third line
    reads as money for the wrong item. Same fix, same version bump.
- **F4.3** Money is stored as **integer cents** in SQLite, never floats. All arithmetic
  happens in `int64` cents or `shopspring`-style decimal-free code we own. Rounding is
  half-up to the cent, applied at the documented point (per line, then summed) and
  pinned by a table-driven test.
- **F4.4** Totals: subtotal (ex GST), GST total, total (inc GST). Amount paid and amount
  outstanding are derived from payments, never stored as independently editable columns.
- **F4.5** Status is derived from state, not hand-set where derivable:
  `draft` → `issued` → `part-paid` → `paid`; plus `void` and `overdue` (a function of
  due date and outstanding amount, computed at read time). Persisting `overdue` is
  forbidden — it goes stale.
- **F4.6** A `draft` invoice has no number allocated. The number is allocated
  atomically at the moment of issue (see F4.8).
- **F4.7** Once issued, an invoice's amounts are immutable. Corrections are made by
  voiding and reissuing, not by editing. Editing an issued invoice is a bug.
  - This is enforced by the database access path, not the interface: every write that
    touches an invoice's header or lines states `issued_at IS NULL` in its `WHERE`
    clause, so an edit to an issued invoice affects zero rows and is reported as a
    refusal. A hidden button is not the guarantee.
  - A draft may be deleted; an issued invoice may not. Deleting a draft is safe
    precisely because no number was ever allocated for it (F4.6).
- **F4.8** **Numbering.** Format is `INV-<calendar-year>-<seq>`, e.g. `INV-2026-0001`.
  The year is the **calendar year of the issue date**, not the financial year. `seq` is
  zero-padded to at least 4 digits.
  - **The sequence is continuous and never resets** — not annually, not on prefix
    change, never. The year segment is cosmetic and may repeat a value; the sequence
    alone guarantees uniqueness.
  - Allocation is a single transaction that increments the counter and returns the
    value. Two concurrent issues can never receive the same number.
  - **A number is allocated inside the transaction that writes the invoice**, not
    before it. A number burned by a failed issue is indistinguishable from a lost
    invoice, so a failure rolls the counter back with the row and leaves no gap.
  - **The issue confirmation may show the number that *will* be allocated** by reading
    the counter without drawing from it, because reserving a number at confirmation
    would burn one every time the owner changed their mind. The number shown is
    therefore a preview: if something else issues in between (a second session, or the
    scheduling worker in F11), the page is stale, and the correct behaviour is to
    report the number that was actually allocated rather than to issue twice.
  - Numbers are never reused. A gap is acceptable: voided invoices keep their number.
  - **A starting number is configured** (`INVOICE_START`, default 1) so a business can
    cut over from another system without reusing historical numbers. The counter is
    seeded once, at migration, from `INVOICE_START`; it is not re-read on every start.
    Seeding is refused if any invoice already exists.
  - Width: if the sequence outgrows the padding (`INV-2026-10000`), it simply widens;
    it never truncates. Sort order in lists is by issue date and sequence, not by the
    rendered string, because string order breaks when the width changes.
- **F4.9** The prefix template is configurable (`INV-{year}-{seq}`,
  `{year}-{seq}`, `INV-{seq}`), where `{year}` is the calendar year of issue and
  `{seq}` is the continuous sequence. Changing the template affects future allocations
  only and must never renumber history. Two invoices may therefore share a `{year}`
  segment and differ only in `{seq}`, which is why uniqueness is enforced on the
  sequence, not on the rendered string — but the rendered string is also unique-constrained
  so a duplicate is impossible even if the template changes mid-year.
- **F4.10** Document content differs by GST registration status (F5a), and **both modes
  are implemented and tested**:
  - **`GST_REGISTERED=true`** — a tax invoice must show the words **"Tax invoice"**, the
    seller's identity and ABN, the date of issue, a description of what was sold, and the
    GST amount. For totals of **$1,000 or more**, the buyer's identity and address.
  - **`GST_REGISTERED=false`** (the actual current state) — the heading reads
    **"Invoice"**, the ABN is still printed as supplier identification, and a GST line
    shows **`$0.00`** with the note **"GST not collected"**. It does not claim GST, does
    not say "Tax invoice", and does not compute 1/11.
  - Both modes must show the invoice number, issue date, due date and payment terms.
  - **Payment details are printed only on an issued invoice.** A draft has no document
    and has not been sent to anyone, so printing the BSB and account number on it
    invites a payment against a page nobody ever saw.

### F5 — Payments

- **F5.1** A payment records money received *against one invoice*: date, amount, method
  (bank transfer / cash / card / other), reference, notes.
- **F5.2** Partial payments are first class. An invoice may have many payments.
- **F5.3** Overpayment is allowed but flagged, not silently absorbed.
- **F5.4** Payments may exist **without** a bank transaction (the user records them
  from memory or a remittance), which is the current workflow. Reconciliation later
  attaches them to a statement line.
- **F5.5** Deleting a payment is a soft delete with an audit row, because it changes
  the invoice's outstanding balance.

### F5a — GST registration status

- **F5a.1** The business **is not registered for GST** (owner decision). This is a
  configuration flag `GST_REGISTERED`, default `false`, not a hardcoded assumption, so
  it can be switched on later without a code change.
- **F5a.2** While unregistered, every issued document still prints a **GST line showing
  `$0.00`** with the note **"GST not collected"**. It does not print an ABN as a GST
  registration, does not say "Tax invoice", and does not claim GST of 1/11.
- **F5a.3** The document heading reads **"Invoice"**, not "Tax invoice" (F4.10). The
  business ABN **is** still printed on the document, because it identifies the supplier
  and customers expect it — it is simply not presented as a tax-invoice ABN.
- **F5a.4** `GST_REGISTERED=true` flips the document to "Tax invoice", computes GST at
  1/11, and enables the $1,000 buyer-detail rule (F4.10). Both modes are tested.
- **F5a.5** The P&L (F8) prints the same note: a zero GST collected line is shown with
  "GST not collected", never omitted — an absent line reads as an omission, a zero line
  reads as a statement. The note distinguishes **"charged none"** from **"recorded
  none"**: a business that has flipped the flag off on a database whose expenses already
  carry GST has non-zero credited figures, and a page claiming "the figures above are
  zero" beneath a real figure contradicts itself in one paragraph (found by a live
  drill, `internal/web/m11_acceptance_test.go`).

### F6 — Expenses

- **F6.1** Fields: vendor (optional), date, amount (inc GST), GST amount, category,
  description, reference, receipt attachment (optional), notes.
- **F6.2** GST on an expense is stored as an amount in cents, defaulting to `amount / 11`
  rounded half-up **when `GST_REGISTERED` is true**, and to `0` when it is false (an
  unregistered business cannot claim GST credits, so recording them would be
  misleading). Always editable per expense.
- **F6.3** Expenses feed the profit-and-loss report. They do not need to be linked to a
  bank line at all; when an expense is created from a bank debit (F7.6.2) the link is
  recorded automatically.
- **F6.4** Receipt attachments are stored as files on the data volume, referenced by
  an opaque key, never by a user-supplied filename.

### F7 — Bank statements and income/expense matching

- **F7.1** Statements are uploaded as PDF or CSV (see
  `research/bank-statement-parsing.md`). Two institutions are in scope: **Westpac (PDF,
  the primary path)** and **Ubank (CSV — no PDF supplied)**.
- **F7.1a** Each stored statement records its source format and whether its opening and
  closing balances were **printed on the document** (PDF) or **confirmed by the user**
  (CSV). See F7.3a. The screen shows which, so the strength of the assurance behind an
  imported period is visible rather than assumed.
- **F7.1b** **These are personal accounts, not dedicated business accounts.** Most
  transactions are not business transactions at all — groceries, rent, subscriptions,
  personal transfers. The system is **not** an accounting package and must never imply
  that unmatched lines are a problem to be cleared. See F7.6a.
- **F7.2** The parser is per-institution, selected by a fingerprint of the document
  layout, never by a hardcoded column offset. Adding an institution is a new parser
  plus a committed fixture, not a config change.
- **F7.3** **The parse must be proven complete before its rows are usable.** The
  statement's own opening balance, movements and closing balance must reconcile, and
  each row's running balance must agree with its amount. A document that fails any
  check is quarantined: parse errors are shown to the user, and **nothing from it is
  written to the ledger**. There is no "best effort" import.
- **F7.3a** **CSV imports have a weaker guarantee and must say so.** A CSV export has no
  printed opening/closing block, so a truncated first or last row is undetectable from
  the file alone. The importer therefore **requires the user to confirm the opening and
  closing balances** for the period and refuses the import if the file's last balance
  does not match the confirmed closing. Interior rows remain fully checked by the
  running-balance test. See ADR-008.
- **F7.4** Re-importing a statement is idempotent. Transactions are keyed on
  `(institution, account, date, normalised description, signed amount)` plus an
  occurrence counter for genuine same-day repeats.
- **F7.5** Overlapping statements and re-issued statements merge without duplicates.
  An overlap is expected, not an error.

#### F7.6 — Scope: matching, not reconciling

The goal is **easy matching of business income and business expenses**, not a full
reconciliation of the account. Explicitly in scope:

- **F7.6.1** Link a bank **credit** to an existing invoice payment (one credit to one
  invoice, or one credit split across several invoices).
- **F7.6.2** Create an **expense** directly from a bank **debit** in a single action,
  pre-filled with date, amount and description.
- **F7.6.3** Mark any line (credit or debit) as **business** or **not business**, in bulk.
  **The flow is claim-only (owner decision, 2026-12-02): the owner ticks the business lines
  and leaves everything else alone.** Nothing must ever ask them to classify a personal line,
  and no line needs a decision before the screen is "done" — consistent with the no-task
  framing below (ADR-010). "Not business" remains available, because withdrawing a mistaken
  claim has to be possible, but it is the exception, not a step in the workflow.
  - A bulk classification must act on the value of **the button that was pressed**. A hidden
    field of the same name is a defect: a browser serialises a form's own controls in document
    order and appends the pressed button last, so `r.FormValue` would read the hidden value
    and every button in that form would silently submit it (M14 review, A-F1).

Explicitly out of scope, and the UI must not ask for them:

- Reconciling every line until the list is empty. **There is no "unreconciled" count
  presented as a task or a completion percentage** — that framing is wrong for a personal
  account and would nag the owner about their groceries forever.
- Matching a bank credit to a *payment that was never recorded*. If a credit is business
  income, the flow is: create the payment (or the invoice's payment record) from the
  credit, then it is matched. The system does not silently invent payments.
- Account balances, bank-vs-book balance reconciliation, transfers-between-accounts
  reconciliation, statement closure, or any "books balance to the bank" claim. **The app
  does not assert that its figures equal the bank's balance**, and no report does.
- Variance/adjustment records (the old zero-variance rule is deleted). If a credit
  doesn't match an invoice exactly, the correct action is to fix the payment record or
  mark the line as not-business — not to record a fudge.

- **F7.7** Suggestions must be genuinely helpful and cheap to ignore: rank candidate
  matches by amount then date proximity, and never block on the reference, because
  **many payments carry no usable reference** — often just a payer name and an amount.
  The matching list must be keyboard-operable (type amount, Enter, advance) since it is
  the most-used screen.
- **F7.8** Because payments are entered manually as they arrive (the current workflow),
  **matching is confirmation, not discovery.** The system must never assume it is the
  source of truth for what arrived, and must never treat an unmatched credit as missing
  income.
- **F7.9** **Statement files are transient.** The uploaded PDF/CSV is held only long
  enough to parse and be reviewed, then deleted from the filesystem (F12.8). The parsed
  transactions are the durable record. Re-downloading a statement to re-import it is
  cheap; keeping personal financial exports on disk indefinitely is not.
- **F7.10** **PDF parsing is in-process and needs no external binary.** The runtime is
  distroless with no CGO (ADR-002), so there is no `pdftotext`, no poppler, and no
  subprocess: statements are read by a pure-Go library pinned in `go.mod` (ADR-015).
  Glyph widths — which the geometry method depends on — are only available from the
  document's own `/Widths` table; that is why parser fixtures are generated with an
  explicit widths array rather than produced by an external tool.

### F8 — Reports

- **F8.1** **Profit and loss for an Australian financial year**, defaulting to the
  current FY, with an explicit FY selector (`FY2025-26`, `FY2026-27`, …).
- **F8.2** Income is reported from **issued invoices** (accrual-style, by issue date) on
  the primary view, with unpaid and overdue amounts broken out. Payments received is a
  separate subtotal so cash-basis figures are available without changing reports.
  The basis is labelled on the report itself — a P&L that doesn't say accrual or cash
  is a trap.
- **F8.3** Expenses are grouped by category, with GST shown separately.
- **F8.4** Net profit = income (ex GST) − expenses (ex GST). GST collected and GST
  credited are shown as a separate, clearly non-income section.
- **F8.5** Reports must be printable (a print stylesheet, no PDF dependency) and
  exportable as CSV.
- **F8.6** A simple income-by-customer and expenses-by-vendor breakdown for the same
  period.
- **F8.7** **The export is the same figures, not a second calculation.** The CSV and the
  page are rendered from one aggregate, so "matches the on-screen figures" holds by
  construction. Every money cell carries **raw cents** beside the formatted figure: a
  spreadsheet that imports `$1,234.56` as text cannot be summed, and summing it is the
  first thing anyone does with an exported P&L. The export has one column shape (no
  ragged records) and is served as an attachment with `nosniff`.
- **F8.8** **A figure that is not stated cannot be checked.** Each total links to the
  screen listing the rows behind it, filtered by the same financial year, so the link and
  the total come from one definition of "that year". Rows with no category or no vendor
  are reported as `Uncategorised` / `No vendor` rather than dropped, because a breakdown
  that omits them does not add up to the total beside it.
- **F8.9** **An unknown financial year is refused, not rendered empty.** "No income that
  year" and "that is not a year" are different facts; a hand-typed `?fy=` redirects to the
  current year with a sentence saying why.

### F9 — PDF invoices

- **F9.1** Invoices are rendered to a PDF that is stored, not re-rendered on download.
  The stored PDF is what was emailed; reissuing renders a new version and keeps the old.
  - **Identity is the content, not the layout.** A stored document is keyed on
    (invoice, SHA-256 of its bytes), and a render that produces different bytes appends a
    version instead of replacing the current one. This is not pedantry: a configuration
    change (flipping `GST_REGISTERED`) changes every figure and the heading without
    changing the layout, so a layout-version key would refuse the corrected document as a
    duplicate. Found by a live drill.
- **F9.2** Rendering is deterministic: the same invoice renders byte-identical output
  for the same generator version (no timestamps inside the PDF beyond the invoice's own
  dates, no random document IDs re-randomised per render).
  - Pinned by test, including **across processes** and **across a second boundary**,
    because the two ways this breaks are invisible to a naive "render twice and compare"
    check: the chosen library serialises its resource catalog from a Go map (randomised
    iteration order, so identical input differs run to run until `SetCatalogSort` is
    set), and it defaults the Info dates to the wall clock. Both fixes are applied and
    both have a test that fails when reverted. See `research/pdf-library-spike.md`.
- **F9.3** The PDF filename is `2026-0001-<Customer>-INV.pdf` — descriptive and
  customer-identifying. Never `invoice.pdf`.
- **F9.4** The document embeds the business identity, ABN, and payment details: **PayID,
  BSB and account number, and account name** (owner decision). The GST block follows F5a.
  Both a bank transfer and a PayID are shown, because customers pay by whichever they
  already use; the **PayID is printed first** as the primary method. `CAFF_PAYID` is
  optional and format-agnostic — a phone number, an email address or an ABN — so nothing
  may assume an email address.
- **F9.5** PDF generation must not require a browser or a Python runtime in the
  container. See ADR-003.
- **F9.6** A document is **rendered again whenever the amount owing changes**, so the PDF
  reflects what a customer actually owes; a payment (recorded or deleted) appends a new
  version rather than replacing one, so F9.1's "the bytes we sent are still reproducible"
  is preserved.
  - Once anything has been received, the document prints **Paid** and **Outstanding**
    beneath the total. An invoice with nothing paid prints neither line: `$0.00 paid` is a
    statement about a payment, and there was none.
  - A **settled** invoice (paid, or overpaid — F5.3) carries a **PAID** mark beside the
    heading. The mark is the derived status, not a recomputation, so it cannot disagree
    with the badge on the invoice screen. It never alters a figure: an accountant
    reconciling the page must see the same totals as the copy the customer was sent.
  - A **voided** invoice is never re-rendered: it keeps the document it was issued with,
    which is the record of what the customer received (F4.7, AGENTS.md 3).
  - Added 2026-11-29 on owner feedback. It is a deliberate refinement of F9.1's snapshot
    rule, and the two are reconciled by keeping every version rather than by overwriting.
- **F9.7** The invoice screen must not lead with actions that are rare or destructive, and
  must not offer a form for something that cannot happen:
  - **Voiding** is behind a collapsed disclosure, and the reason field is inside it. It is
    still one click to open, and a refused reason re-opens it so the refusal is visible.
  - The **record-a-payment** form is offered only while something is owing. A settled or
    overpaid invoice shows its payment history and no form, because an empty form there
    invites a payment nobody owes and turns it into a flagged overpayment.
  - The **Document** panel states which case applies: what was sent, what has been
    re-rendered since, or why a voided document is the one it is.

### F10 — Email

- **F10.1** Send an invoice PDF to the customer's billing email: first send, re-send on
  demand, and a reminder. Each send is recorded with its outcome, so "did they get it?"
  is answerable.
- **F10.1a** Sending may be triggered automatically by a recurring template (F11.7).
  Automatic sends are subject to every rule in this section; there is no "quiet mode"
  that skips headers, the body content, or bounce handling.
- **F10.2** Email transport is SMTP to a self-hosted Stalwart server. No ESP/API in v1;
  the transport is behind a narrow one-method interface (`mail.Transport`) so one can be
  added. TLS is mandatory and chosen by port (465 implicit, 587 STARTTLS-required); there
  is no code path that authenticates over a plaintext connection. A start-up preflight
  refuses to send when the SMTP block is incomplete, warns loudly at startup, and shows a
  banner on Settings, because Microsoft rejects unauthenticated mail outright
  (`550 5.7.15`) rather than quarantining it.
- **F10.3** Message construction follows `research/email-deliverability.md` in full.
  That document is normative for headers, subject, body, attachment naming and bounce
  handling.
- **F10.4** Every message carries: a proper `Message-ID` we generate and store, `Date`,
  `MIME-Version`, `From` with the business display name, a monitored `Reply-To`, and a
  correct envelope sender so bounces come back somewhere they are read.
- **F10.5** Body is `multipart/alternative` (plain text + HTML) and **contains the
  invoice substance itself** — number, amount, due date, and payment details: PayID,
  BSB, account number, and account name (F9.4), in that order. An email whose body is only
  "please see attached" is prohibited: it is both a deliverability liability and rude.
  - The body **omits the "GST not collected" note** an unregistered business's document
    carries (F5a.2, owner decision). The attached PDF states it, and repeating it beside
    every emailed amount reads as a disclaimer on the figure. When GST *is* collected the
    body still says `incl. GST`, because that is a fact about the charge. The document and
    the P&L are unchanged.
- **F10.6** One PDF attachment per message. Never a zip. Never password protected.
  Attachment size kept well under 5 MB; a message over the configured ceiling fails
  loudly rather than silently sending a truncated file.
- **F10.7** Sending is queued and asynchronous with bounded retries and a persisted
  state (`queued` → `sending` → `sent` / `failed`). A crash mid-send must not
  double-send: once an SMTP acceptance is recorded, the row is never retried.
- **F10.8** Delivery is verified by monitoring the bounce mailbox (DSN), not by
  pretending SMTP acceptance equals inbox placement. Hard bounces mark the customer's
  address as suspect and warn before the next send; soft bounces retry.
  - **The mailbox is polled over IMAP, not via an inbound webhook**, because a webhook URL
    can be POSTed to by anything, which is a way to mark a real invoice undelivered
    (ADR-013). The DSN must quote the `Message-ID` we generated before it is believed.
  - Classification follows RFC 3463: a `5.x.x` is hard, a `4.x.x` is soft, and anything
    unclassifiable is treated as **soft** — preferring "hard" could permanently block a real
    customer, while preferring "soft" costs one extra retry that then fails for real.
  - A repeated DSN is one bounce, not two (deduped on message id, recipient and class), so a
    mailbox read again after a crash does not warn twice about one event.
- **F10.9** No open tracking, no read receipts, no tracking pixels on invoice mail.
  It is a spam signal on transactional mail and it is creepy.
- **F10.10** A suppression list honours explicit "stop emailing me" requests
  immediately, and the UI refuses to send to a suppressed address until it is cleared.
  - **A suppression and a hard bounce are different facts and are stored separately.**
    A suppression is a customer's *instruction* and is absolute: the send path refuses, with
    no override, including for an automatic recurring send. A hard bounce is *evidence*
    about a delivery attempt: it stops the retry of that message, and the next send to the
    address warns with the server's own diagnostic and requires an explicit override.
    Conflating them would let a forged or misdirected DSN silently stop a real customer's
    invoices, and would leave the owner no way to fix a corrected address. See ADR-013.
- **F10.11** **A message is never presented as delivered.** The persisted states are
  `queued → sending → sent | failed`; `sent` means the receiving server accepted the
  message, and every screen says so in those words. Inbox placement is only knowable at test
  time (F10.8).
- **F10.12** **The queued message's identity is its `Message-ID`, recorded before the send**
  (ADR-014). A retry rebuilds the message from the database — same id, same recipient, same
  pinned document — so a receiving server can dedupe it, and a crash mid-send has a defined
  answer: an acceptance recorded means never resend; no acceptance means resend. The
  accepted window between the server's `250` and the local write is documented as the
  chosen failure.
- **F10.13** **The attachment is the pinned stored document**, not a render at send time
  (F9.1). A re-render after a send was queued must not change what is attached.

### F11 — Recurring invoices

- **F11.1** A recurring template holds: customer, line items, notes, an optional purchase
  order (F4.1b), frequency (`monthly` / `yearly`), an anchor day, next issue date, end
  condition (never, or until a date), and an active flag.
- **F11.2** On its due date a real invoice is created from the template, **preserving
  the template's line items and prices at issue time** (later template edits do not
  retroactively change issued invoices). The template's notes and purchase order are
  snapshotted onto the invoice the same way (F4.1b).
- **F11.3** The generated invoice number is the next sequential number rendered normally
  but with **`R` prepended to the whole number** — e.g. next available is
  `INV-2026-0042`, so the recurring invoice is `RINV-2026-0042`. The sequence advances
  normally, so the following manual invoice is `INV-2026-0043`.
- **F11.4** Generation is idempotent per period. Running the scheduler twice for the
  same period must never produce two invoices. The guarantee is enforced on the
  **generated invoice**, not on the template: the invoice row carries the template it came
  from and the period it covers, and `(recurring_template_id, period_start)` is unique.
  (A template has no period, so a unique key on the template table could not express this —
  the earlier wording named the wrong table.)
  - The uniqueness is **not** narrowed to non-void invoices. A voided recurring invoice
    keeps its period, so the scheduler cannot silently regenerate a corrected period; the
    correction is a manual invoice, which carries no template link. Correcting by
    regeneration would reuse nothing but would produce two invoices for one period, which
    is exactly what this rule forbids.
- **F11.5** A missed run (a container down at a period boundary, a worker that was stopped)
  **is caught up in full on the next start**: every period that came due is generated, oldest
  first, each dated its own period so the history is right. **The recipient did nothing wrong
  by not being sent an invoice on time**, so silently skipping a period is not an acceptable
  answer — a customer whose January and February invoices were missed is owed both.
  - Idempotency is unchanged (F11.4): the `(recurring_template_id, period_start)` unique key
    means a second pass over the same periods generates nothing.
  - The work is **bounded**: one pass generates at most `MaxCatchUpPeriods` periods per
    template. A backlog larger than that is generated oldest-first across successive passes
    rather than in one burst, and the remaining count is reported, so a long outage is visible
    instead of either flooding a customer in one minute or being quietly dropped.
  - A catch-up that produced more than one invoice **raises a visible warning on the recurring
    screen** naming the periods, because the owner needs to know that a customer just received
    several months at once. A log line is not a warning (the M14 review's gap).
  - Superseded by the owner's decision recorded in ADR-017: the earlier wording ("one catch-up
    invoice and a count of the periods skipped") protected against a flood by throwing away
    periods the business was owed.
- **F11.6** Yearly recurrence on 29 February issues on 28 February in non-leap years,
  once, and this is tested.
- **F11.7** Recurring templates **auto-issue and auto-email** (owner decision). Rules:
  - A template carries `auto_send` (default **on**) and `send_after` (an optional delay,
    default immediate).
  - A generated invoice is issued (allocating its number) and queued for email in the
    same transaction that records the generation, so a crash cannot leave an issued
    invoice that was never sent or a send with no invoice.
  - **A failed send never silently disappears**: it surfaces as an error badge on the
    invoice and in the held-invoices list on the recurring screen (F11a.4 states what the
    dashboard shows, and a failed *send* is not the same fact as an *upcoming run*), and is
    retried per F10.7.
  - **A generation that cannot be sent — suppressed address, hard bounce on record,
    no customer email — issues the invoice and holds it as `unsent` with a loud flag**
    rather than skipping it or sending to a bad address. An invoice that exists but was
    not delivered must never look delivered.
  - A template can be set to draft-only (auto_send off) for cases where review is
    wanted; this is the exception, not the default.
- **F11.8** The template form **edits without writing**. Adding or removing a line item is a
  live update of the rows and the total, not a save: the Save button is the only control on
  the form that writes, and the button that adds a row must never navigate away. (Owner
  report, 2026-11-29: "Add another line" saved the template and dropped the owner on the
  list.)
- **F11.9** The template form shows **what each invoice will come to** — subtotal, GST and
  the per-invoice total, computed from the lines as typed through the same arithmetic a
  generated invoice uses (F11.2), plus a total per row. A template whose figures cannot be
  computed says so rather than showing a number that omits a row.
- **F11.10** The template page lists **the invoices the template has issued**: number (linking
  to the invoice), the period covered, the issue date, the total and the derived status with
  an overdue flag where it applies, newest first. A template that has not run yet says so.
  This is a read-only panel and deliberately outside the form: removing a row there is not a
  way to withdraw an invoice a customer already has.

### F11a — Dashboard

The home screen answers five questions, in the order they get asked. It is a starting point,
not a second set of books: every figure links to the screen that owns it, and every figure is
that screen's own reader rather than a second sum, so the two cannot disagree.

- **F11a.1** **Unpaid invoices**, soonest due first, with the total owing and the overdue part
  broken out (count and amount). A draft is not a debt and a voided invoice is not payable, so
  neither appears — the list is the invoices `Invoice.Outstanding` makes positive, not a status
  filter that could drift from the invoice page's derivation.
- **F11a.2** **Income and expenses for the last 30 days**, as a range of Sydney calendar days
  ending today, both figures shown plus their difference. Income is issued-invoice value **ex
  GST** by issue date; expenses are shown **inc GST** (what left the account) *and* **ex GST**
  (what it cost), and the difference uses the ex-GST figure. **Payments received is a third,
  separate figure** (F8.2).
  - **The difference is the P&L's number**, not a second formula: for the same period it must
    equal `ProfitAndLoss.NetProfit`, so the dashboard and the report cannot disagree about a
    month. That is why the ex-GST cost is subtracted rather than the cash that left the
    account — a registered business can claim the GST back, so treating it as a cost would
    understate the figure by money it recovers.
  - **"Ex GST" means F8.4's rule, including its second half**: for an **unregistered** business
    the GST recorded on a purchase is part of its cost, so the two expense figures are the
    same number and no claim line is shown. Taking GST out anyway would raise the figure by
    money that cannot be recovered, which is the wrong direction to be wrong in.
  - GST is never added to income or subtracted from it as though it were profit.
- **F11a.3** **Recent payments**, newest first, each with its date, invoice number (linking to
  the invoice) and customer. Deleted payments do not appear (F5.5).
- **F11a.4** **Upcoming recurring invoices**: the next issue date and total for each active
  template, soonest first, computed by the same schedule arithmetic the scheduler uses
  (F11.1) and the same line totals a generated invoice will carry (F11.2). A template marked
  `due` is one the worker has not caught up with yet.
- **F11a.5** **A customer search bar.** A GET — it reads and changes nothing — returning
  suggestions with the customer's unpaid total. It is a full-page submit with JavaScript off
  and live suggestions with it (progressive enhancement, Q1). It is bounded by the same search
  length limit as every other list (an oversized query is a message, not a 500).
- **F11a.6** **A section that fails to load says so.** An empty list and an unreadable one look
  identical, and on this screen "nothing overdue" and "we could not read your invoices" are
  different answers; each section carries its own warning and the rest of the page still
  renders. A dashboard that quietly drops a figure is worse than one that says it could not be
  built.
- **F11a.7** **The clock is injected**, not read in the query layer: the window and `overdue`
  are both functions of now, and a test that cannot move it can only assert the easy half.
- **F11a.8** **Nothing about personal bank lines appears here** (ADR-010). The dashboard is not
  a reconciliation nag and has no unreconciled counter, percentage or adjustment.

### F12 — Operations

- **F12.1** Config is environment variables only, no config file. All are validated at
  startup with a fail-fast error naming the offending variable.
- **F12.2** Structured logging (`log/slog`). Never log passwords, session tokens, TOTP
  secrets, recovery codes, the database key, or full customer bank details.
- **F12.3** `GET /healthz` performs a **decrypting read** against the database and
  returns non-zero if the key is wrong or the file is damaged. This is what the
  container healthcheck and Coolify's zero-downtime deploy rely on.
- **F12.4** One binary, subcommands: `serve`, `worker`, `migrate`, `bootstrap-admin`,
  `healthcheck` (with `-v` for per-table row counts), `backup`, `version`. `worker` runs
  the scheduler (recurring invoices and the email queue) and may run in the same container
  as `serve` under a small supervisor, or as a second Coolify application using the same
  image and volume. **Backups are not the worker's job** (owner decision, M14): they are an
  external scheduled script (F12.5), because a backup that lives inside the process it backs
  up is unavailable exactly when that process is unhealthy.
- **F12.5** Backups run as a separate script, not in-process: **`caff-invoices backup`
  (a `VACUUM INTO` over the live, keyed connection)** to a staging directory — the stock
  `sqlite3 .backup` cannot read an Adiantum-encrypted database, so the copy has to come
  from the binary — then tar+gzip, upload to the StorJ S3 bucket with `aws s3 cp`, and
  ping a monitor. **The script never prunes** — backups are retained indefinitely and cleaned
  up manually (ADR-009). There is no `RETENTION_DAYS` and no `aws s3 rm` in the script.
  Follow `runbooks/backup-restore.md`.
- **F12.6** Deployment: one container image to a private registry, run on Coolify, non-root,
  read-only root filesystem where practical, state on a mounted volume at `/data`.
- **F12.7** Graceful shutdown: stop accepting, let in-flight requests finish, flush the
  email queue state, close the database cleanly.
- **F12.8** **Uploaded statement files are deleted after use** (owner decision, F7.9).
  Concretely:
  - On a successful import, the file is deleted from the filesystem as part of the same
    operation that commits the transactions. A partial or quarantined import keeps the
    file only so the owner can inspect the failure, and offers an explicit "discard".
  - A `statement_files` row records the import (source format, balances, row count,
    when deleted) so the *provenance* survives even though the file does not.
  - A startup sweep deletes any orphaned statement file older than a configurable grace
    period (`CAFF_STATEMENT_GRACE`, default 7 days), so a crash between upload and import
    does not leave personal financial data on disk forever.
  - **This is the mitigation for S11**: statement files are plaintext on the volume, so
    they are short-lived by design rather than encrypted.
  - Receipt attachments for expenses are **not** covered by this rule — they are
    business records kept for the ATO five-year requirement and live in `/data/blobs/`.
    The distinction is deliberate and documented: transient bank exports are deleted,
    business records are retained.
- **F12.9** **No service worker and no offline cache**, ever. Installability and offline
  caching are separate features in every browser, and only the first is wanted. A cache
  here would show a stale invoice figure as current and could replay a POST as a duplicate
  payment — the two failures this app exists to avoid. A test asserts no page registers one
  and no worker script is served, so "finishing" the install work by adding a cache is a
  red build rather than a plausible-looking improvement.
- **F12.10** **The app is installable to a phone's home screen.** It is served over HTTPS
  (which the Tailscale ingress supplies — a `*.ts.net` certificate is an ordinary HTTPS
  origin to every browser, and nothing here is Tailscale-specific), so what is needed is a
  manifest and icons: `GET /manifest.webmanifest` (public, because a browser fetches it
  while deciding whether the page is installable, and it carries only the business name),
  with `name`, `short_name`, `start_url: /`, `scope: /`, `display: standalone`, theme and
  background colours, and **PNG** icons at 192 and 512 (`SVG` is refused by Chrome's
  install icon and ignored by iOS). The shell links the manifest, an `apple-touch-icon`,
  and the `apple-mobile-web-app-*` metas, because iOS ignores the manifest's display mode.
  - **The service worker is the omission, not an unfinished task** (F12.9).
  - **The manifest is cacheable** (`max-age=3600`): it is a function of configuration, which
    changes at restart. The icons are static assets and are cached with them.
  - **The install surface is not themed.** The manifest cannot carry a per-account colour,
    so both `theme_color` and the page's `theme-color` meta are the light palette's chrome,
    which matches the icon. The *page* still follows the account's Q9 choice.

## 6. Security requirements (non-functional, mandatory)

- **S1 Threat model.** The SQLite file and every backup **may be obtained by an
  attacker**. The environment-held key may not. Confidentiality of all customer,
  invoice and financial data rests entirely on S2. All other controls assume the
  perimeter has already failed once.
- **S2 Encryption at rest.** The database is encrypted as a whole. There is no
  unencrypted mode and no fallback key. A wrong key **fails closed**: the app must
  never create or open an empty database in place of an undecryptable one. See ADR-002
  for the chosen mechanism and its alternatives.
- **S3** No secret is ever logged: no password, session token, CSRF token, TOTP secret,
  recovery code, database key, or full bank account number. A redaction helper exists
  and is used.
- **S4** Password hashing is Argon2id. TOTP, if enabled, is RFC 6238 SHA-1/6-digit/
  30-second with ±1 step drift tolerance.
- **S5** All tokens from `crypto/rand`.
- **S6** All HTML is rendered through `html/template` auto-escaping. No string-built
  HTML. No `template.HTML` on user data, ever.
- **S7** Security headers: `Content-Security-Policy` with no `unsafe-inline` on scripts,
  `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` (or `frame-ancestors
  'none'`), and HSTS when behind TLS. All assets self-hosted; no CDN, no remote fonts,
  no analytics, no telemetry.
  - `Referrer-Policy: same-origin`, not `no-referrer`. The requirement's intent is that
    no URL leaks to a third party, and `same-origin` achieves exactly that: a
    cross-origin request sends no Referer at all. The stricter value was measured to
    break the app — with `no-referrer`, Chrome sends `Origin: null` and no Referer for a
    **same-origin** form POST, which is indistinguishable from a cross-site request, so
    the login was unsubmittable in any real browser. See F1.9 and
    `internal/web/csrf.go` `sameOrigin`.
  - The CSP widens for Cloudflare Turnstile's origins **only** when a site key is
    configured; the default deployment keeps `script-src 'self'`. A widget loaded under
    a policy that forbids it is a login that can never succeed, so the template and the
    header are kept in step by test.
- **S8** `X-Forwarded-*` is trusted only when `TRUST_PROXY=true`, because getting this
  wrong silently defeats rate limiting by making every client look like one IP. When it
  is trusted, only the rightmost `X-Forwarded-For` entry (the one the proxy appended) is
  used; client-supplied entries to its left are ignored, not searched for a plausible
  address.
- **S9** SQL is always parameterised. No string-built queries, not even for `ORDER BY`
  (use an allow-list of column names).
- **S10** Uploaded files (statement PDFs, receipts) are validated by content, stored
  under an opaque key, served with `Content-Disposition: attachment` and
  `X-Content-Type-Options: nosniff`, and never served from a path containing user input.
- **S11** Files on the volume are **not** individually encrypted (owner decision). The
  position is acceptance of residual risk plus **minimisation**, not encryption:
  - **Statement PDFs/CSVs are transient** (F7.9/F12.8): deleted on successful import,
    kept only while an import is being reviewed or has failed, and swept at startup if
    orphaned. Statement files should almost never exist at rest.
  - **Expense receipts are retained** for the ATO five-year record-keeping requirement
    and are therefore **plaintext in `/data/blobs/` for years**. This is the real
    residual exposure and it is stated plainly: the database is encrypted, these files
    are not. A backup therefore contains both encrypted and plaintext data.
  - Mitigations that do apply: `/data` is `0700` and owned by the runtime uid; blobs are
    never served without auth, never served inline, and never bundled into an export by
    default; the container runs read-only apart from `/data`.
  - Upgrade path if the receipt exposure later becomes unacceptable: per-file AES-GCM
    with a key derived from `DB_KEY`, or small files as a BLOB in the encrypted DB. Both
    are contained changes to the blob store only.
- **S12** Dependencies are minimised and pinned to exact tags. Every added dependency
  needs a one-line justification ("stdlib cannot do X"). `govulncheck` is run in CI and
  clean.

## 7. Quality requirements

- **Q1** Works without JavaScript for reads and all form submissions. HTMX enhances;
  it does not gate.
- **Q2** The matching screen is keyboard-operable end to end. Typing an amount and
  pressing Enter matches and advances. This is the screen used most. Concretely: the amount
  field for the first unmatched credit is focused on load; submitting a match redirects back
  with the next matchable line focused, so a batch is one keystroke per line and no pointer.
  Lines that are done, and debits, are skipped rather than becoming dead stops.
- **Q3** Invoice PDF generation takes < 200 ms and is not on the HTTP request path for
  sending.
- **Q4** A statement PDF of 40 pages / 800 transactions parses in < 2 s.
- **Q5** Every form returns inline errors and preserves entered values. No unhandled
  500 on expected validation failure.
- **Q6** `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean, offline,
  before anything is called done.
- **Q7** Idle RSS comfortably under 100 MB.
- **Q9** **Dark mode is an account preference, applied server-side.** The owner chooses light
  or dark in Settings; the choice is a column on the account row and is written into
  `<html data-theme="…">` on every render, so the correct palette is in the first byte.
  - **No flash and no script.** A `localStorage` + inline-script approach would paint the
    wrong theme for a frame and would not work with JavaScript off (Q1); a
    `prefers-color-scheme` media query would ignore an explicit choice. The server knows the
    preference, so neither is needed.
  - **Implemented by redefining the palette, not by `dark:` on every utility.** One block in
    `web/input.css` flips the colour tokens; a new screen is dark because it uses the same
    tokens as every other, not because someone remembered to add a variant. The two cases a
    flip gets wrong are handled by name: the primary button (`bg-slate-900 text-white`)
    and genuine document content (`<pre>`, the TOTP secret), which keep their own colours.
  - **Contrast is measured, not eyeballed, and asserted in the build.** Body, secondary and
    muted text all ≥ 4.5:1 on both the page and a card (muted is used for real text, so the
    3:1 large-text allowance is not claimed for it); the card is delineated by a border at
    ≥ 1.5:1 because a luminance step large enough to read as a card is a grey slab.
    `scripts/css-check.py` fails the build when a pair drops below its floor.
  - **Print is always light.** A dark P&L or invoice is unreadable on paper; the palette is
    reset in `@media print` and `scripts/css-check.py` asserts the rule exists (a print-only
    regression is invisible on screen).
  - **The sign-in page follows the choice** through a non-secret hint cookie, because there is
    no session to read the row with. A fresh browser gets light, and a crafted cookie is
    ignored (allow-listed on read) rather than becoming a CSS attribute.
- **Q8** Usable at 375 px wide, since invoices get chased from a phone. The page measure is
  `max-w-6xl` (72rem) on a wide screen: the invoice editor's line table is eight columns, and
  a narrower page squeezed the description — the only field with real text — to a few words.
  A page that wants a narrower column (a login form) still says so on its own container.

## 8. Explicitly deferred, with the upgrade path recorded

| Deferred | Why | Upgrade path |
|---|---|---|
| Bank APIs (CDR/open banking) | Accreditation cost and 12-month consent churn dwarf the value for one business. See ADR-004. | The `bank_transactions` schema is source-agnostic; an API feed becomes another importer. |
| ESP / HTTP email API | Stalwart is in good standing; an API adds a vendor. | `Mailer` interface already allows it. |
| Open/receipt tracking | Spam signal, creepy on invoices. | Never. |
| Quotes/estimates | Not requested. | Share the invoice document core. |
| Multi-currency | Not needed. | Store `currency` from day one (already in F2/F4). |
| 2FA mandatory | Single trusted user; keeps bootstrap simple. | TOTP is implemented optionally; flip to mandatory. |
| Offline use / service worker | An offline invoice figure is a wrong figure and a cached POST is a duplicate payment (F12.9). | Never. The app installs to a home screen (F12.10) and needs the network to be right. |

## 9. Definition of done

A milestone is done when: its acceptance criteria are met and demonstrated; `go build`,
`go vet`, `gofmt`, `go test` are clean offline; the new behaviour is reflected in this
document; an adversarial review has been run for anything touching money, auth, or the
parser, with findings either fixed or explicitly accepted in writing; and no secret, real
customer detail, or database key appears in the repo.
