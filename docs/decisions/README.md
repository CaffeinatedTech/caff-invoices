# ADR-001 — Go + HTMX + Tailwind + SQLite, single binary

- Status: accepted (2026-11-27)
- Context: single-user invoicing app for an Australian business, one container on a
  Coolify host, no appetite for a SPA, an ORM, or a second stateful service. Existing
  local projects (`staticsend`, `brygen-2`, `caffeinated-clients`, `domain-minder`)
  establish the house style: `net/http`, `html/template`, HTMX vendored locally,
  Tailwind compiled at build time, embedded migrations, `log/slog`.
- Decision:
  - Go, stdlib-first. `net/http` with 1.22+ method+pattern routing
    (`mux.HandleFunc("POST /invoices/{id}/issue", ...)`). No router dependency.
  - Templates: stdlib `html/template` with `//go:embed`. No `templ`.
  - HTMX: vendored static file, served locally, no CDN. Tailwind: standalone CLI
    during the Docker build into one minified CSS file. No Node in the runtime.
  - SQLite, single file, WAL, handwritten SQL. No ORM.
  - One binary with subcommands: `serve`, `worker`, `migrate`, `bootstrap-admin`,
    `healthcheck`, `version`.
- Consequences:
  - Deploy is one image + one volume. No PHP-FPM, no Node runtime, no DB server.
  - Handwritten SQL means explicit queries and explicit tests; it also means no
    lazy-loading N+1 surprises, which mattered in `brygen-2`'s legacy system.
  - SQLite serialises writers. At this volume that is fine; the worker must keep
    transactions short and batch writes.
  - HTMX keeps rendering server-side, which means the HTML→PDF path and the HTML
    print stylesheet can share markup — a real benefit for F9/F8.5.
- Alternatives rejected: SPA (a JS runtime and API layer for one user); `templ`
  (a codegen step and a second template language for no gain here); an ORM
  (hides SQL, and this app's correctness lives in SQL-level constraints like the
  invoice-number allocator).

# ADR-002 — Encryption at rest: pure-Go page-level VFS, not SQLCipher

- Status: **accepted and confirmed by owner** (2026-11-27). No CGO, no SQLCipher.
  The M1 spike validates the mechanics (see "Reversibility"); the SQLCipher recipe is
  retained as a documented escape hatch only, not as plan B.
- Context: S2 requires the whole database encrypted at rest, assuming the file and
  backups leak. Two working patterns exist in `~/projects`:
  - `caffeinated-clients`: **SQLCipher** via `github.com/sjzar/go-sqlcipher` (CGO),
    statically linked against musl, key from env, `PRAGMA key = "x'<64 hex>'"`
    (`internal/store/store.go`).
  - `lookout-go` / `ymt-receipts-2`: **pure-Go page-level encryption** via
    `github.com/ncruces/go-sqlite3` + `vfs/adiantum` (or `vfs/xts`), no CGO.
- Decision: **pure-Go**, `github.com/ncruces/go-sqlite3` with a page-level encrypting
  VFS, key from the environment as a 32-byte value.
  - `github.com/ncruces/go-sqlite3` v0.38.1, plus `vfs/adiantum` (registered as a VFS
    by side-effect import).
  - Open via the `database/sql` driver package with the key applied by a
    per-connection initialiser as the **first** statement, so it is never in the URI
    (a URI key is readable by any code that can see `vfs.Filename.URIParameters` —
    stated explicitly in the upstream docs).
  - `PRAGMA hexkey='<64 hex>'` first, then `temp_store=memory`, `foreign_keys=ON`,
    `journal_mode=WAL`, `busy_timeout=5000`.
  - Wrong key must fail closed on the first decrypting read (`SELECT count(*) FROM
    sqlite_master`), never create an empty file.
- Why not SQLCipher (the pattern in `caffeinated-clients`):
  - It works, and it is the more battle-tested cipher construction (AES-256 CBC +
    per-page HMAC-SHA512). But it forces **CGO**, which forces a musl static link
    and an `alpine`/`build-base` build stage, and it makes cross-compilation
    (amd64 + arm64) harder than it needs to be for a container that does no
    crypto-sensitive work at speed.
  - Driver maintenance is the real risk. `mutecomm/go-sqlcipher` is stale;
    `sjzar/go-sqlcipher` is a recent fork tracking `mattn/go-sqlite3`. Choosing a
    fork of a driver that itself is CGO-based adds two churn surfaces.
- **Honest trade-off, recorded rather than hidden:** Adiantum/AES-XTS are
  **length-preserving** ciphers. They do **not** provide per-page authentication
  (no HMAC), so they do not detect tampering the way SQLCipher does. That is a
  real difference for a financial system-if someone can write to your volume, an
  XTS-mode database can be silently modified.
  - Mitigation: the threat model in S1 is *confidentiality* (the file leaks; the key
    does not). Tampering requires write access to the volume, which is a different
    and more severe compromise than the one S1 assumes.
  - If tamper-evidence is later wanted, `gosqlite.org/vfs/vault` (pure Go,
    per-page integrity with a signed root, multi-recipient keys) is the documented
    upgrade path. Verified to exist on the proxy at v0.14.0.
- Reversibility: the pure-Go path is the decided implementation. The M1 spike exists to
  prove the mechanics, not to re-litigate the choice. It must (a)
  write and read a row, (b) fail closed on a wrong key, (c) prove the file on disk is
  ciphertext (`strings`/`grep` for a known plaintext must find nothing), (d) confirm
  `VACUUM INTO` produces a backup that reopens with the same key, and (e) confirm the
  build works for both `linux/amd64` and `linux/arm64`. If the pure-Go path fails
  any of these, stop and escalate to the owner before swapping mechanisms: the
  `caffeinated-clients` SQLCipher recipe is known-good here, but adopting it means
  accepting CGO and a musl static link, which the owner has declined.
- **Backup consequence (important):** because encryption is at the VFS/file layer and
  the key is not in the file, a backup restored without the key is permanent loss.
  The backup script must copy with `.backup`/`VACUUM INTO` on the *live* connection
  (which sees plaintext), not by copying raw ciphertext pages while writing. Record
  this in `runbooks/backup-restore.md` and test a restore in M1, not at the end.

# ADR-003 — PDF invoices: pure-Go library, no browser, no Python

- Status: accepted (2026-11-27)
- Context: F9 needs a deterministic, stored PDF. Options surveyed:
  - `brygen-2` uses **WeasyPrint** (HTML→PDF) via subprocess. That works but drags a
    Python runtime and a GTK/Pango stack into the image.
  - Headless Chrome/`chromedp` — a large dependency and a moving target.
  - `jung-kurt/gofpdf` is **archived** (2021). `go-pdf/fpdf` is also read-only.
    Do not start here.
- Decision: a **pure-Go PDF library**, pinned to a real tag, chosen in a short spike in
  **M6** (PLAN.md is authoritative; M1's spike is reserved for encryption mechanics).
  Candidates verified present on the module proxy at the time of writing:
  | Module | Latest | Notes |
  |---|---|---|
  | `github.com/signintech/gopdf` | v0.38.6 (2026-11-21) | Actively released, low-level, easy to control exactly |
  | `github.com/johnfercher/maroto/v2` | v2.4.4 (2026-10-22) | Grid/row layout on top of gofpdf lineage; pleasant for invoices |
  | `github.com/phpdave11/gofpdf` | v1.4.3 (2025-05-01) | Maintained gofpdf fork, most familiar API |
  - Note: a well-marketed `gpdf.dev` "pure Go, zero deps" library appeared in search
    results; **it is not a resolvable Go module** (`go get gpdf.dev` → "unrecognized
    import path"). Do not plan around it. This is exactly the kind of claim a
    planning document must verify rather than repeat.
- Consequences: PDF layout is code, not HTML/CSS. That is more work for a pretty
  invoice and far less work for a deterministic, sub-200ms, dependency-free one. The
  **print/HTML views for reports stay HTML+CSS** (F8.5), so only invoices need PDF.
- Alternative if invoice design needs to be HTML-driven later: render the same
  `html/template` to PDF with a headless browser **in a separate build-stage-only
  tool**, never the runtime image, keeping the runtime distroless.

## ADR-003 resolution — M6 (2026-11-28)

**Decided: `github.com/phpdave11/gofpdf` v1.4.3**, exact-pinned. Evidence and the
full comparison are in `docs/research/pdf-library-spike.md`; the headline facts:

- Its **root package imports nothing outside the standard library.** That is the
  strongest possible answer to S12, and it is what eliminated `maroto/v2` (which
  reaches `pdfcpu`, `gofpdf`, `gopdf`, `google/uuid` and more) despite its nicer
  API. `signintech/gopdf` has three non-stdlib dependencies and silently drops CJK
  glyphs; gofpdf renders the scripts a customer list is likely to contain.
- It is **not deterministic out of the box**, which F9.2 needs. Its resource
  catalog is written by iterating a Go map, so the same document serialises its
  font references in a different order run to run — measured, **four distinct byte
  streams from twenty identical renders**. One call, `SetCatalogSort(true)`, fixes
  it, and the renderer also pins the two dates gofpdf otherwise takes from the wall
  clock. Both are in `internal/pdf` with a test that fails when the fix is
  reverted.
- It **panics on any rune above U+FFFF** (an index into a `[65536]int`), which an
  emoji in a customer name triggers — measured with DejaVu, Liberation and Noto, so
  it is not a font choice. `internal/pdf/text.go` replaces those runes with U+FFFD
  before they reach the library, and `Render` has a `recover` backstop so a defect
  is a refused issue rather than a dropped connection.

Consequence worth carrying forward: the stored-document identity in the database is
the **content hash**, not `GeneratorVersion`, because a configuration change (GST
registration) changes the document without changing the layout. This was found by a
live drill, not by reasoning — see `docs/reviews/M6-documents.md`.

# ADR-004 — Bank data by PDF/CSV statement parsing, not an API

- Status: accepted (2026-11-27)
- Context: wanted read-only transaction access to a Westpac account to reconcile.
  Researched at length (see `research/bank-statement-parsing.md`):
  - Westpac's public open banking API is **Product Reference Data only** — a
    catalogue of products, no account data.
  - Real account/transaction data requires **CDR accreditation** (ACCC, information
    security controls, biannual reporting, consent dashboards, conformance testing)
    or a **sponsored affiliate** arrangement (1-3 months, still ACCC-approved), or an
    intermediary ADR (Basiq, Fiskil, Adatree, BankSync) at a monthly cost.
  - Consent expires on a ~12-month cycle and must be re-authorised, which is a
    recurring operational bug surface for a single-user app.
- Decision: **parse the PDF statements the bank already sends.** A CSV import path
  is the fallback for institutions that offer it (Ubank does).
- Why this is better here, not just cheaper:
  - Statements are **self-validating**: opening + movements = closing is printed on
    the document, so a complete parse is *proved*, not assumed. An API feed silently
    dropping a webhook is invisible by comparison.
  - No accreditation, no consent expiry, no third party holds the business's data,
    no monthly fee, no vendor lock-in.
  - A working prototype already reconciles a **real** Westpac AU eStatement with
    three independent integrity checks (`prototype/`, 15 tests).
- Consequences:
  - Layout drift is the one risk that cannot be eliminated. Containment: columns are
    learned from each page's header rather than hardcoded (proven: the parser survives
    column shifts of 10-40pt, redesigned geometry, and a different page size), and a
    new layout means a new fixture + parser, not a config tweak.
  - **Fail loudly, never guess:** a document that fails the balance check is
    quarantined and nothing is written. `research/bank-statement-parsing.md` §6
    documents what the checks do and do not catch (a verbatim duplicated row printed
    by the bank is undetectable; that needs a review flag).
  - Manual upload is a workflow cost the user accepted, and it matches how they
    already work.

# ADR-005 — Sessions: long-lived, server-side, no re-login

- Status: accepted (2026-11-27)
- Context: F1.5 — the user does not want to log in on every visit; it is a personal
  tool used several times a week. But this is a finance app on the public internet.
- Decision:
  - Server-side sessions in SQLite, opaque 256-bit token in a cookie, **only the
    SHA-256 hash stored**. Absolute TTL 30 days, sliding on use, so an active user is
    never logged out but an abandoned session eventually dies.
  - Cookie `__Host-`-prefixed where possible, `HttpOnly`, `Secure`, `SameSite=Lax`.
  - A "remember me" is therefore unnecessary — the default *is* remembered, and the
    absolute cap is what eventually forces re-auth.
  - Optional TOTP (recommended on) so the long session is not the only factor.
- Why not JWT: a JWT cannot be revoked without a server-side list, so you end up with
  a session table anyway, plus a signing key to manage. `staticsend` uses JWT and pays
  that cost for no benefit here.
- Why not "session forever": an absolute cap limits the value of a stolen cookie, and
  the sliding window means it never annoys the actual user.
- Consequences: sessions are rows in the encrypted DB, so a leaked DB does not yield
  usable cookies (hashes only). The session table needs a periodic cleanup of expired
  rows (`DeleteExpiredSessions` at startup, per `caffeinated-clients`).

# ADR-006 — Money as integer cents

- Status: accepted (2026-11-27)
- Context: invoices, GST at 1/11, partial payments, P&L totals.
- Decision: store all money as `INTEGER` **cents** in SQLite. All arithmetic in
  `int64`. GST = `round_half_up(amount_cents * 1 / 11)`. Rounding happens per line
  then sums; pinned by table-driven tests including the classic 1/11 cases that
  expose truncation-vs-rounding differences.
- Consequences: no float ever touches money; `float64` in a money column is a review
  finding. Display formatting is one helper. CSV/report output formats from cents.
  Cross-checks (`subtotal + gst == total`) are asserted, not assumed.
- Rejected: `shopspring/decimal` (a dependency to do what `int64` already does when
  the scale is fixed at 2), and float64 (wrong).

# ADR-007 — Invoice numbering: continuous sequence, cosmetic year segment

- Status: accepted (2026-11-27)
- Context: owner decision. Format `INV-2026-0001`, year = **calendar** year of issue,
  sequence **continuous forever** (no annual reset), and a **configurable starting
  number** because the business is migrating from another system that has already used
  numbers.
- Decision:
  - One counter, `invoice_sequences`, keyed on a constant row. It never resets. The
    `{year}` in the rendered number is decoration; uniqueness comes from `{seq}`.
  - `INVOICE_START` seeds the counter **once**, in the migration that creates the
    table, and refuses to seed if any invoice already exists. It is not re-read at
    startup, so changing the env var later cannot rewind or jump the counter.
  - Issued numbers are also `UNIQUE`-constrained as rendered strings. Belt and braces:
    even if a template change mid-year produced a collision, the database refuses it
    rather than issuing a duplicate invoice.
  - Padding is a minimum width, not a cap: `INV-2026-10000` is valid.
- Why continuous rather than per-year reset:
  - Per-year reset requires "what is the next number for *this* year", which is a
    different question every January and a classic source of duplicate numbers when a
    clock, a timezone, or a backdated invoice crosses the boundary.
  - A continuous sequence makes the number itself a monotonic audit trail: a lower
    number is always an older invoice. That is genuinely useful when reconciling.
  - The owner's requirement is explicit and it removes a whole class of bug.
- Why the year is still printed: it is most of what a customer or an accountant uses to
  locate the invoice, and it costs nothing. Its repetition (`INV-2026-0001` and
  `INV-2026-0154` … `INV-2026-0320` all existing in 2026) is harmless because the
  sequence disambiguates.
- Consequence for migration: the starting number must be **greater than the highest
  number issued by the old system**, or history becomes ambiguous. The bootstrap step
  documents this and the app shows the configured start on the settings page so it can
  be sanity-checked before the first issue.
- Consequence for recurring invoices (F11.3): a recurring invoice consumes a sequence
  number like any other, and renders with `R` prepended: `RINV-2026-0042`. Because `R`
  is prepended to the whole rendered number, and the sequence advanced normally, the
  next manual invoice is `INV-2026-0043` with no ambiguity.

# ADR-008 — Ubank via CSV, and the integrity guarantee it costs

- Status: accepted (2026-11-27)
- Context: ADR-004 chose statement parsing over bank APIs specifically because a
  statement **proves its own completeness** (`opening + movements = closing`, printed on
  the document). The owner supplied a Ubank **CSV** export, not a PDF. Verified against
  the real file (`prototype/fixtures/ubank-statement.csv`, 32 rows, Oct 2026):
  - Format: `"Date","Description","Debit","Credit","Balance"`, quoted, `$`/`+`/`,` in
    money, dates as `01 Oct 2026`, unsigned Debit/Credit columns — same sign convention
    as the Westpac PDF, so the same sign-from-balance-delta rule applies.
  - **Every row carries a running balance.** Summing deltas reproduces the final balance
    exactly (opening derived as `balance − amount` of row 1 = $272.13; closing $804.44;
    `opening + credits − debits = 804.44`; **0 drift rows**).
  - **But there is no opening/closing summary block and no statement header.** The CSV
    is a row range, not a statement.
- Decision: parse Ubank **CSV**, and state the reduced guarantee honestly rather than
  pretending it equals the PDF path.
  - **Detectable:** any missing, duplicated or misread **interior** row — the running
    balance stops reconciling at that point, and the app names the row.
  - **Undetectable on a single import:** a missing **first** or **last** row, because
    there is no printed opening/closing to anchor against. A truncated export looks
    perfectly consistent.
  - **Mitigation, and it is not optional:** the importer requires the user to confirm the
    opening and closing balances shown by the bank's own UI for the period (two fields,
    defaults derived from the file). If the confirmed closing does not match the last
    row's balance, the import is refused. This converts an undetectable truncation into
    a detected one, at the cost of two numbers typed per statement.
  - Overlap between consecutive exports is expected (date ranges usually overlap) and
    merges idempotently per F7.4/F7.5 — the balance-delta check runs per *file*, so
    overlap does not confuse it.
- Consequences:
  - `bank_statements` records the source (`pdf` / `csv`), the parsed opening and closing,
    and whether those were **printed** (PDF) or **user-confirmed** (CSV). The
    reconciliation screen shows which. A future audit can then tell how strong the
    assurance was for any given period.
  - The CSV parser must still run all three checks that apply: running-balance on every
    row, and the confirmed-opening/closing reconciliation.
  - If Ubank later supplies a PDF, the PDF parser wins and this ADR's gap disappears.
- Rejected: treating the CSV as equally trustworthy because it is machine-generated.
  A truncated or filtered export is a mundane accident, and the user's own requirements
  say a silently wrong reconcile is worse than no reconcile.

# ADR-009 — Backups are never pruned by the script

- Status: accepted (2026-11-27)
- Context: owner decision — "keep indefinitely, I will manually clean up as needed." The
  sibling projects (`staticsend/backup.sh`) prune at 30 days.
- Decision: `scripts/backup.sh` **uploads and never deletes**. There is no
  `RETENTION_DAYS`, no pruning loop, no `aws s3 rm` call in the script at all. Cleanup is
  a manual operation, by the owner, using StorJ's console or a documented `aws s3 rm`.
- Why this is the right default here despite being "unbounded":
  - The two failure modes of an automated pruner are (a) deleting more than intended
    during a bad date calculation, and (b) deleting the only surviving copy of a period
    after a run of failed backups. Both are silent and unrecoverable.
  - ATO record-keeping is five years. A 30-day prune contradicts it unless a second
    monthly tier exists, and two retention mechanisms is more machinery than this needs.
  - Backups here are small (single-user SQLite, tens of MB with receipts). Keeping every
    daily backup for years is a few dollars of StorJ, which is cheaper than the thinking
    time required to get a prune rule right.
- Consequences:
  - The script's job is narrow and safe: make one consistent encrypted copy, upload it,
    report. It is much harder to get that wrong.
  - The bucket grows monotonically. `docs/runbooks/backup-restore.md` documents a manual
    cleanup procedure, including "verify you are deleting a copy you also have elsewhere
    before deleting it", and warns that pruning is the only operation in this system
    that can destroy the last copy of a financial record.
  - Monitoring flips from "did the prune run" to "did the upload run", which is the
    question that actually matters.

# ADR-010 — Income/expense matching, not account reconciliation

- Status: accepted (2026-11-27)
- Context: the owner's banks are **personal accounts**, not dedicated business
  accounts. A typical month of the supplied Ubank export contains 25-30 transactions of
  which perhaps 2-4 are business. The original F7 was written as accounting-grade
  reconciliation: match every statement line, require zero variance, drive an
  "unreconciled" list to empty.
- Decision: the feature is **matching business income and business expenses**. It is
  explicitly not reconciliation.
  - In scope: link a credit to an invoice payment; create an expense from a debit in one
    action; mark lines business/not-business in bulk.
  - Out of scope: clearing every line, bank-vs-book balance agreement, transfer
    reconciliation, variance/adjustment records, and any "statement is closed" concept.
  - **The UI must not present an unreconciled count as a task or progress bar.** That
    framing is actively wrong here — it would nag the owner about their groceries
    forever, and a permanent red badge is a badge you learn to ignore, which destroys
    its value everywhere else in the app.
- Why this is better, not just smaller:
  - A reconciliation UI optimised for clearing hundreds of lines is slower for the
    actual job (find the 3 business lines in 30), because it foregrounds completeness
    instead of relevance.
  - **The zero-variance rule was a trap.** In a personal account a business expense
    frequently differs from the receipt by cents (tips, FX, partial refunds). Requiring
    an "adjustment record" to close a cent gap is bureaucracy that produces fudged data.
    The honest actions are: fix the expense, or mark the line as not business.
  - Dropping the balance-agreement claim removes a class of false confidence. The app
    never says its numbers equal the bank's, because in a mixed personal account they
    legitimately will not.
- Consequences:
  - The import integrity checks (F7.3) **stay exactly as they are**. Proving the *parse*
    is complete is unaffected by whether every row is later categorised — these are
    different questions and conflating them is what made the original design heavy.
  - `reconciliations` becomes a light `bank_match` link (credit→payment,
    debit→expense) plus a `business`/`not_business` classification on the transaction.
    No adjustment table.
  - Reports must not claim completeness either: the P&L is built from invoices and
    expenses, never from a "fully reconciled bank" premise, so nothing in M11 depends on
    matching coverage.

# ADR-011 — Statement files are transient, not stored

- Status: accepted (2026-11-27)
- Context: S11 was open — files on the volume are plaintext while the DB is encrypted.
  The owner declined per-file encryption and instead asked that statement files be kept
  only as long as needed.
- Decision: uploaded statement PDFs/CSVs are **deleted after use** (F12.8).
  - On a successful import the file is deleted in the same operation that commits the
    transactions.
  - A failed or quarantined import keeps the file so the failure can be inspected, and
    offers an explicit discard.
  - A startup sweep removes orphaned statement files older than the grace period
    (default 7 days).
  - Provenance persists even though the file does not: the `bank_statements` row keeps
    the source format, the printed-or-confirmed balances, the row count, the source
    filename and when the file was deleted. The reviewed implementation puts these
    columns on `bank_statements` rather than on a separate `statement_files` table, which
    is equivalent in effect — this line named a table that was never created, corrected
    after the M9 review's N2.
  - **A quarantined file has no `bank_statements` row** — a refused import writes nothing
    (F7.3). So the sweep cannot find kept files by querying that table; it walks the
    quarantine directory and removes files older than the grace period. The first
    implementation swept by filename from the database and therefore removed nothing at
    all, which the M9 review's F3 caught and `serve.go` now gets right.
- Scope boundary that must not blur: **expense receipts are not deleted.** They are
  business records with a five-year ATO requirement, so they persist in `/data/blobs/`
  as plaintext. See S11 — that is the real residual exposure, and it is accepted
  deliberately rather than by oversight.
- Consequences:
  - Re-importing a statement means re-downloading it. That is cheap and the owner
    accepted it.
  - The transient-file design means the backup will normally contain **no** statement
    files; if one is present, an import did not finish, which the runbook tells you to
    investigate.
  - It also means a parse bug discovered later cannot be re-run against the original
    file. That is a genuine cost: the parsed rows are the durable record, so
    `bank_transactions` must keep everything needed for a human to re-derive the
    matching decision (description, amount, date, balance) — which it does.

## ADR-002 validation record — M1 (2026-11-27)

The spike is `internal/store/encryption_test.go` rather than a throwaway program, so every
later change re-proves it. Observed output, all run in this session:

| Check the ADR asked for | Observed |
|---|---|
| Write and read a row through the encrypted path | ok, both directions |
| Wrong key → open fails closed, **no empty database created** | `sqlite3: file is not a database`, exit 1, file size unchanged (233472 → 233472) |
| A known plaintext is not findable on disk | byte scan of `.db`/`-wal`/`-shm` for `Acme Welding`: absent. `CREATE TABLE` and the table names are also absent, i.e. the schema itself is encrypted |
| `VACUUM INTO` backup reopens with the same key and the same rows | ok; row counts and `user_version` survived the round trip |
| Cross-builds for `linux/amd64` and `linux/arm64`, `CGO_ENABLED=0` | both `statically linked`; `ldd` says `not a dynamic executable` |

Three things the ADR did not anticipate, now recorded because they constrain the code:

1. **The key must go in `VACUUM INTO`'s destination URI.** Adiantum reads a new database's
   key from a URI parameter or a per-schema `PRAGMA`, and there is no keyless-URI
   alternative for a main database: a VFS wrapper cannot substitute the key, because the
   upstream `hbshFile` only consults its HBSH factory when a key was supplied. Attempted
   and failed — a keyless open leaves every write failing `unable to open database file`.
2. **SQLite echoes that URI, key included, in its error text** — even when the destination
   is bound as a parameter. So `store.Backup` scrubs the key (hex, upper-hex, base64,
   query-escaped base64) out of every error it returns and never logs the statement. This
   is S3 compliance, not tidiness.
3. **`VACUUM INTO` creates the destination `0644`.** The backup is written to a temp name,
   chmodded `0600`, then renamed, so a partial or world-readable copy can never be mistaken
   for a good backup.

One consequence worth restating for the operator: a **wrong key on an existing database
must not create one**. Adiantum treats a missing path as empty so `PRAGMA key` can follow,
and SQLite then leaves a **0-byte file even with a wrong key**. `store.Open` therefore
opens an existing file with `mode=rw` and never creates; only `migrate` has a create path,
and it is a different function whose name says so.

# ADR-012 — Authentication gate: deny-by-default, one allow-list, CSRF in middleware

- Status: accepted (2026-11-27)
- Context: M2 adds the first authenticated pages. The common Go pattern is to wrap
  the handlers that need auth in a middleware and leave the rest bare. That fails
  silently in one specific way: a handler written later is public by default, and
  nothing about the code says so. For an app holding customer bank details, "the new
  page was public for three weeks" is the failure worth designing out.
- Decision:
  - **One allow-list, in one place.** `publicRoutes` in `internal/web/authmw.go` names
    every public method+path and the reason it is safe. `authMiddleware` wraps the whole
    mux, so a route that is not on the list requires a session. Adding a public route is
    a deliberate edit to a list with a comment on each entry.
  - **CSRF is checked in the middleware, not per handler.** For any non-safe method on
    a route with a session, the token is validated before the handler runs. There is no
    per-route opt-out, so a new mutating handler cannot forget it. The token is stored
    only as a SHA-256 hash on the session row; the presented value is hashed and
    compared in constant time.
  - **The login form is authorised by origin, not by CSRF.** There is no session yet to
    bind a token to, so the login POST requires a same-origin `Origin` (or, failing
    that, `Referer`). A request with neither is refused. `form-action 'self'` in the CSP
    is the second layer.
  - **The session cookie is HttpOnly and so is the CSRF cookie.** The usual double-submit
    pattern lets JavaScript read the CSRF cookie; here it does not, because the token is
    rendered into the page by the server and read back from the form/header. Keeping it
    HttpOnly costs nothing (no script needs it) and denies an XSS payload the ability to
    read and exfiltrate it.
  - **Two expiries on the session row**, and both are in the WHERE clause of the query
    that resolves a session. Sliding idle expiry (`CAFF_SESSION_TTL`) plus an absolute
    cap at twice it. Putting the conditions in SQL rather than in Go means a new caller
    cannot check one and forget the other.
  - **`X-Forwarded-For` is read only when `TRUST_PROXY=true`, and then only the
    rightmost entry.** The proxy appends the real peer; entries to the left are
    client-supplied text and are ignored rather than searched.
  - **Recovery codes and the TOTP replay guard are single-write.** Both are consumed by
    an `UPDATE ... WHERE <still-unused>` whose `RowsAffected` is the authorisation, not
    by a read-then-write. Two simultaneous submissions cannot both win.
- Why: the failure modes this removes are all silent. A public route, a missing CSRF
  check, a session that never expires, or a replayed TOTP code all look fine in review
  and fail in production. Making each one a structural property (a list, a middleware
  step, a SQL predicate, a guarded UPDATE) turns them into things a test can assert.
- Consequences:
  - Every new page costs one line in `routes` and nothing in `publicRoutes`, which is the
    right ratio: the common case is authenticated.
  - The login path is a special case with its own control (origin), which is worth one
    clearly-commented exception rather than a token that pretends to mean something
    before a session exists.
  - The pending TOTP secret between "show me the secret" and "here is my code" lives in
    memory, not in the account row. The row's CHECK constraint prohibits a half-enrolled
    state, and a pending secret is exactly that; a restart mid-enrolment just starts
    over. Ceiling: one process. Upgrade path: a `pending_totp` table with the same
    15-minute expiry.
- Alternatives rejected:
  - **Per-route auth middleware** (`mux.Handle("GET /settings", requireAuth(h))`): public
    by default, and the omission is invisible.
  - **A CSRF token in a non-HttpOnly cookie** (classic double-submit): readable by
    script, so a single XSS becomes a CSRF bypass as well.
  - **Session-fixation defence by regenerating the token on login** is done by simply
    minting a new session row at login and never trusting a pre-login token; there is no
    pre-login session to fix, because `/login` is stateless until the POST succeeds.

# ADR-013 — Email: go-mail for construction, SMTP to Stalwart, IMAP for bounces

- Status: accepted (2026-11-28), M7.
- Context: F10 requires queued asynchronous sending with a persisted state machine, a
  `multipart/alternative` body that carries the invoice substance, one descriptive PDF, and
  bounce handling that does not trust SMTP acceptance as delivery. F10.2 names the
  transport (SMTP to a self-hosted Stalwart) and asks for a narrow interface so an ESP/API
  transport can be added later. Two dependencies are needed and S12 requires a one-line
  justification for each.
- Decision:
  - **`github.com/wneessen/go-mail` v0.8.2 for message construction**, not hand-rolled
    MIME. Stdlib cannot build a correct `multipart/alternative`-inside-`multipart/mixed`
    with base64 attachments and RFC 2047 header encoding without writing a MIME writer;
    hand-rolling it is how a message loses its plain-text part or its `Message-ID` and
    nobody notices until a customer does. It is already proven in two sibling projects.
    Two deliberate deviations from its defaults: `WithNoDefaultUserAgent()` (the default
    writes `User-Agent: go-mail v0.8.2`, which the deliverability doc §8 forbids as a
    fingerprint), and the `Message-ID` is **ours**, set with
    `SetMessageIDWithValue`, because F10.4 requires an id we generated and recorded before
    the send, not one the library generates and discards.
  - **`github.com/emersion/go-imap/v2` v2.0.0-beta.9 for bounce polling**, and only for
    that. It pulls `go-message` and `go-sasl` (two mature transitive modules); an IMAP
    client is not something stdlib can do. **Beta is accepted and recorded**: v2 is the
    maintained line and v1 pulls a larger, unmaintained dependency set (`go-textwrapper`,
    `go-tools`). The risk is bounded by how it is used — connect, UID SEARCH UNSEEN, FETCH
    BODY.PEEK, STORE \Seen, LOGOUT, on a per-poll connection — and by the fact that a
    failed poll is a logged warning, not a wrong send.
  - **Bounce handling is a mailbox poll, not a webhook.** A webhook URL can be POSTed to by
    anything, so a forgotten endpoint becomes a way to mark an invoice undelivered (the
    `brygen-2` lesson reproduced in AGENTS.md and in `docs/reviews/README.md`'s M7 focus).
    A mailbox behind our own credentials requires the DSN to quote a `Message-ID` we
    generated before anything is believed.
  - **A hard bounce warns; it does not suppress.** F10.8 says the address is "marked
    suspect and warns before the next send" and F10.10's suppression list is a *customer
    request*, honoured absolutely. Conflating them would mean a forged or misdirected bounce
    could silently stop a real customer's invoices, and the send path would have no
    override. The warning requires an explicit override checkbox; the suppression does not
    permit one at all.
- Consequences:
  - Two new direct dependencies, both justified above and both pinned.
  - The message is a value (`mail.Message`) built by `Build`, so F10's acceptance criteria
    are assertions about a struct and a serialised message, not about a mail server. The
    suite runs offline against `FakeTransport`, and the real transport is proven by the
    live drill recorded in `PROGRESS.md`.
  - The IMAP client is behind `bounceFetcher`, so every polling decision is tested with a
    fake mailbox over the committed DSN fixtures. What is *not* tested offline is the IMAP
    protocol conversation; that is a runbook drill, stated as such.
- Alternatives rejected:
  - **Hand-rolled MIME**: reimplements a well-specified format, and the failure modes are
    silent.
  - **A webhook for DSNs**: forgeable, and it adds an unauthenticated inbound endpoint to a
    system whose only network surface is meant to be the authenticated UI.
  - **`net/smtp` directly**: stdlib, but it is frozen (deprecated for new features), has no
    STARTTLS policy management, and would need the MIME writer above anyway.

# ADR-014 — A queued email's identity is its Message-ID, and acceptance is terminal

- Status: accepted (2026-11-28), M7.
- Context: F10.7's hard sentence is "a crash mid-send must not double-send: once an SMTP
  acceptance is recorded, the row is never retried." The process can die at any instant,
  including between the server's `250` and the local `UPDATE`. Something has to decide what
  happens to a row found mid-flight, and the decision cannot be "retry" or "drop" chosen ad
  hoc at each call site.
- Decision:
  - **The queue row is created with our `Message-ID` already stored**, before any send is
    attempted. A retry therefore carries the same id, which is what a receiving server
    dedupes on. An id generated at send time would make every retry a distinct message.
  - **`smtp_accepted_at` is the terminal fact.** A row with it set is never claimable, and
    `FailEmail` refuses to write a failure over it (it returns `IsAlreadyAccepted`). The
    claim query states `smtp_accepted_at IS NULL` in its `WHERE`, so no code path can pick
    such a row up.
  - **A row found in `sending` is resolved by the recorded acceptance, not by a guess.**
    `RecoverInFlight` moves an accepted row to `sent` and an unaccepted row back to
    `queued`. An accepted row is never resent; an unaccepted one is.
  - **The crash window is accepted and written down.** A crash in the instants between the
    server's `250` and the local `UPDATE` loses the acceptance, and the retry sends a second
    copy. That is the failure this design chooses, because the alternative — never retrying
    an unrecorded send — loses invoices the customer never received, which is worse for a
    business whose income depends on them being paid. The window is minimised by doing
    nothing between the transport returning and the acceptance being written.
  - **The document is pinned on the row (`document_id`).** F9.1's stored bytes are the
    attachment, and a re-render appends a version. Without the pin, a queued send could
    attach a document the customer was not sent, which is a wrong legal document in an
    inbox.
- Consequences:
  - `email_log` gained `retriable` and `document_id` (migration v4). `retriable` is what
    distinguishes "failed, retry later" from "failed, never again" — a distinction the
    three-state column could not hold, and the reason the retry loop previously had to
    guess.
  - A hard bounce sets `retriable = 0`; a 5xx does the same; a 4xx and a dial failure leave
    it retriable with a backoff capped at `MaxSendAttempts`.
  - The retry loop is bounded (`MaxSendAttempts = 5`, backoffs 5m/30m/2h/6h), so a typo'd
    address damages the sending reputation for at most a day.

# ADR-015 — Reading statement PDFs: a stdlib-only PDF fork, not a subprocess

- Status: accepted (2026-11-29), M9
- Context: ADR-004 chose statement-parsing over a bank API, and the M9 prototype
  (`prototype/westpac_parser.py`) proved the approach by shelling out to
  `pdftotext -bbox-layout`, which needs a C++ PDF library in the runtime image. The
  runtime is distroless and **has no CGO** (ADR-002), so a subprocess is not an option:
  it means a second binary, a poppler dependency, and a process spawn on every import.
  The parse needs glyph coordinates and widths, because the whole method is geometry
  (columns learned from the header, money matched by right-aligned edge).
- Decision: parse PDFs in-process with **`github.com/dslipak/pdf` v0.0.2**, exact-pinned.
  It is a maintained fork of `rsc.io/pdf` whose only imports are the standard library
  (`bytes`, `compress/zlib`, `crypto/{aes,cipher,md5,rc4}`, `encoding/ascii85`, `fmt`,
  `io`, `os`, `sort`, `strconv`, `unicode`, `unicode/utf16`). `rsc.io/pdf` v0.1.1 was the
  first candidate and is **rejected on evidence**: it *panics* reading a real Westpac
  eStatement — `malformed PDF: reading at offset 0: stream not present` from
  `Page.Content()` — so it cannot parse the primary document.
- Justification (AGENTS.md rule 11 — stdlib cannot do this): the standard library has no
  PDF reader at all. Decoding xref tables, object streams, Flate, and the text-operators
  that carry the coordinates is a substantial parser; writing one is the opposite of
  lazy-correct, and a bug in it is a silently wrong statement.
- The trap this ADR exists to record: **glyph widths are only real when the document
  carries a `/Widths` table.** With an unembedded base-14 font (no `/Widths`), both
  `rsc.io/pdf` and this fork report `W = 0` for every glyph, so a figure's right edge
  collapses onto its left and the whole geometry method silently breaks. Every real
  statement embeds widths, so this is fine in production; it is why the **test fixtures
  are generated with an explicit widths array** (`internal/banking/pdfwrite.go`) rather
  than with `pdftotext`/`gs`, and why a fixture that dropped the table would fail the
  parser tests rather than pass them by accident.
- Consequences:
  - No poppler, no C++, no subprocess in the runtime; `CGO_ENABLED=0` and `ldd` saying
    "not a dynamic executable" both stay true.
  - The parser is testable offline against generated fixtures; the real statements stay
    gitignored because they contain personal data (they were confirmed by hand, once,
    during the prototype — `docs/research/bank-statement-parsing.md` §6).
  - The library is read-only and small, but it is **not** a PDF *writer*, so the invoice
    PDF stays on `phpdave11/gofpdf` (ADR-003). Two libraries, two jobs, no overlap.
  - A future layout that defeats the geometry gets a new `Parser` implementation, not a
    change to this one (F7.2).

---

# ADR-016 — Recurring invoices: catch-up is one invoice computed arithmetically, never a loop

- Status: **superseded by ADR-017** (2026-11-29, M14) — the "one invoice plus a count"
  policy was replaced by the owner's decision that a missed period is owed, not written
  off. The arithmetic this ADR describes, and its rejection of an unbounded walk, still
  stand and are what ADR-017 builds its ceiling on. Originally accepted (2026-11-29), M12
- Context: F11.5 requires that a container that was down across three periods produces
  **one** catch-up invoice and an explicit warning listing the periods skipped — "never
  back-fills several periods silently". F11.4 requires one invoice per period, for ever.
  The obvious implementation is to walk the schedule forward from the template's stored
  cursor, collecting the periods that have come due, and generate them. That is a flood by
  construction: a template whose cursor was never advanced (a restore, a bug, a year of
  downtime) generates N invoices in one tick, and the owner discovers it when customers
  start replying.
- Decision: the period arithmetic (`internal/invoice/recurrence.go`) **computes** the
  answer instead of walking to it. `Schedule.Settle(cursor, now)` returns three things —
  whether anything is due, the **last** due period, and how many earlier periods were
  skipped — from a single subtraction on month or year indices (`stepsFrom`). The caller
  generates exactly the period returned and reports the count. There is no function that
  returns a list of missed periods, because a list is an invitation to iterate it.
- Consequences:
  - Catch-up is one invoice plus a count, and that is true *by construction*: the function
    that decides what to generate cannot return more than one period.
  - The count is bounded arithmetic, not a walk, so a cursor stuck in 2019 is one
    subtraction rather than hundreds of thousands of loop iterations inside a scheduler
    tick.
  - The anchor day is clamped inside the month (`IssueDateFor`), so 31 April is 30 April
    and a yearly template on 29 February issues on 28 February without drifting forward —
    `time.Date`'s normalisation of an overflowing day is exactly the trap, and it is
    avoided rather than relied on.
  - The warning's count and the generated invoice cannot disagree, because both come from
    the same call. A walk would have had two chances to differ.
  - Rejected: a `recurring_generations` table (the period belongs on the invoice it
    produced; a separate table stores a pointer that goes stale, against AGENTS.md's
    derive-don't-store rule), and generating every missed period with a "catch-up" marker
    (that is the flood, wearing a label).

---

# ADR-017 — Recurring invoices: a missed period is caught up, not written off

- Status: **accepted (owner decision, 2026-11-29), M14. Supersedes ADR-016.**
- Context: ADR-016 chose "one catch-up invoice plus a count of the periods skipped", to make a
  flood impossible by construction. A whole-product review then found that the arithmetic was
  right but the *policy* was wrong: the periods being counted were periods the business was
  owed, and the count was a log field nobody read. The owner's ruling, in their words:
  *"It's not the recipient's fault we didn't generate the invoice on-time."* A customer whose
  January and February were missed is owed January and February. Skipping them is not
  conserving anything; it is deciding the business does not want to be paid for that month.
- Decision:
  - Generation catches up **every** period that came due, oldest first, each invoice dated its
    own period so the history is right rather than all stamped with the restart date.
  - The work is **bounded per pass** by `MaxCatchUpPeriods` (12 — a year of monthly invoices).
    A larger backlog is worked off oldest-first across successive passes, and the remainder is
    reported (`GenerationResult.Remaining`), so a long outage is visible rather than either
    flooding a customer in one minute or vanishing.
  - The catch-up is **all-or-nothing per pass**: one failed period rolls the batch back and the
    cursor stays put, so a retry restarts from the same place. A partial catch-up would leave a
    hole in the middle of the history, which is the shape nobody notices until an accountant
    asks.
  - The owner is **told**. `store.CaughtUpPasses` derives "this template wrote more than one
    period in one pass" from the rows themselves (they share `created_at`), and `/recurring`
    renders it as a warning naming the template, the customer and the period range. The worker
    is a separate process, so handing the fact back in memory was not an option.
  - Idempotency is unchanged (F11.4): `(recurring_template_id, period_start)` is still unique, so
    a second pass over the same periods generates nothing.
- Consequences:
  - **The risk ADR-016 was guarding against is real and is accepted.** A customer can receive
    several months of invoices in one minute. The mitigations are the ceiling, one email per
    period (they are separate invoices, and each has its own document and number), and the
    visible warning so the owner can write one apologetic line rather than being surprised.
  - The cost of being wrong is now "several invoices to one customer", where before it was
    "months of revenue silently not invoiced". The owner chose the first, correctly: an extra
    email is recoverable, and an unbilled month is not.
  - The arithmetic stays a computation, not a walk: `DuePeriods` returns a bounded slice from a
    subtraction on month or year indices, so a cursor stuck in 2019 is one calculation. The
    walk ADR-016 rejected is still rejected — it was the *unbounded* form that was the problem,
    and the ceiling is what makes a list safe.
  - `Schedule.Settle` is kept only because the M12 tests pin the month/year arithmetic through
    it; production does not call it. Deleting it would delete those tests' subject, so it stays
    with a deprecation note.
  - Rejected: merging a catch-up into one invoice covering several months (wrong dates, wrong
    period on the row, and F11.4's uniqueness has nothing to key on); emailing only the newest
    (the others exist and were never sent — the F11.7 failure, reintroduced by policy).

# ADR-018 — Item codes are snapshots on the line, not foreign keys

- Status: accepted (2026-11-29), from owner feedback during manual testing ("line items
  should have a product code, like a SKU").
- Context: invoice lines need a product code, and a code needs a catalogue behind it —
  a list to pick from, with a description and a default price. Two ways to model that:
  - **A foreign key.** `invoice_lines.item_id REFERENCES items(id)`. Referential
    integrity for free; the database guarantees a line's item exists.
  - **A text snapshot.** `invoice_lines.item_code TEXT`, with the catalogue as a
    *picker*, and the line storing whatever code it was written with.
  - What decides it is F4.7: **an issued invoice is immutable.** A FK means the content
    of a legal document is a function of a mutable table: rename an item and every
    historical invoice silently renames with it, deleting one either fails (broken
    cascade) or rewrites history. The catalogue exists to make *typing* faster, not to
    be the authority for what a document says.
- Decision: **snapshot.** `invoice_lines.item_code` and
  `recurring_invoice_lines.item_code` are nullable `TEXT` (NULL means "no code"), with
  no reference to `items`. Consequences, all deliberate:
  - The catalogue price is a **default** offered when the code is picked; the line's own
    `unit_price_cents` is what the invoice charges (F4.4). Nothing in the totals path
    reads `items`.
  - **Renaming a code propagates** to every line and template carrying it, in the same
    transaction (`UpdateItem`). This is a considered exception to "documents do not
    change": a code is a *label*, not an amount, and a document naming a code the
    catalogue no longer contains is a document the owner cannot look anything up
    against. Amounts, descriptions and dates are never touched by a catalogue edit.
  - **Deleting is refused while any line or template uses the code**, enforced by the
    `items_in_use` view (which unions both tables, so the guard cannot be written for
    invoices and forgotten for templates). Archiving is the ordinary removal path: it
    hides the item from the picker and leaves every document alone, which is the same
    rule customers and vendors already follow (F2.4/F3.2).
  - A code that is **not** in the catalogue is legal on a line. That is what a migration
    from another system looks like, and refusing it would make the app unusable for the
    first invoice after a cut-over.
- Consequences:
  - The price of being wrong is a stale *label*, never a stale amount. A missed rename
    shows an old code; it cannot change what a customer was charged.
  - There is one more table and one more screen, which is the cost of a picker that can
    hold an item the owner has not invoiced yet (a `SELECT DISTINCT` over past lines
    cannot, and cannot be archived either).
  - Rejected: a FK with `ON DELETE RESTRICT` and a rename cascade (a cascade writes to
    issued invoices, which is exactly what F4.7 forbids); storing both the code and a
    FK (two truths, and a schema that has to decide which wins when they disagree).

# ADR-019 — A payment re-renders the document, and every version is kept

- Status: accepted (2026-11-29), from owner feedback during manual testing: *"when a payment
  is made, I would like the PDF to be rendered again to show the new amount, and PAID if it
  is fully paid."*
- Context: F9.1 says an invoice's PDF is **stored, not re-rendered on download**, because
  the copy a customer holds must stay reproducible. Read strictly that means the document
  never changes after issue — which was the original implementation: no re-render on a
  payment, so a settled invoice's PDF still said the full amount was owing, and downloading
  it gave the owner a document that contradicted their own ledger.
  - The rule F9.1 protects is **"the bytes we sent are still retrievable"**, not **"the
    document is frozen"**. Those are different claims, and only the first one is about
    correctness. A PDF that omits a payment the business has recorded is not a record of
    anything; it is a stale copy of a live fact.
- Decision: **a payment re-renders the document, and the previous bytes are kept.**
  - `invoice_documents` already appends a version per distinct content hash and keeps every
    row (that is F9.1's identity rule, unchanged). A payment therefore adds version N+1 and
    leaves versions 1..N downloadable from the Document panel.
  - The document prints **Paid** and **Outstanding** only once something has been received,
    and a **PAID** mark beside the heading when the invoice is settled. Both come from the
    store's derived figures, so the page and the document cannot disagree.
  - Deletion of a payment re-renders too. The content-hash identity means the original bytes
    are usually still stored, so this **re-marks an earlier version current** rather than
    appending — which is correct: those exact bytes are what the invoice now says, and a new
    row with the same content would be a duplicate.
  - A **voided** invoice is never re-rendered. It keeps the document it was issued with,
    because the correction for a withdrawal is a new invoice (F4.7, AGENTS.md 3), and the
    store already refuses a document for a voided row.
- Consequences:
  - An invoice accumulates one document version per payment. At this volume that is a few
    small rows per invoice, and the panel lists them so the growth is visible rather than
    hidden.
  - What a **new email** attaches is the current version, which is the point: a reminder sent
    after a partial payment shows what is actually outstanding. A copy already emailed is
    unchanged and still downloadable by version.
  - The render is best-effort relative to the payment: if it fails, the payment still stands,
    the page says the PDF is stale, and Re-render is the fix. Failing the payment because a
    PDF could not be produced would be the worse trade — the ledger is the record.
  - Rejected: re-rendering in place (overwrites the bytes a customer holds, and defeats the
    forensic purpose of the stored document); not re-rendering at all (the status quo, which
    produced a PDF contradicting the ledger); a separate "statement" PDF alongside the
    invoice (a second document to explain, and the invoice itself is the obvious place for
    the figure).

# ADR-020 — Dark mode is a redefined palette, not `dark:` on every utility

- Status: accepted (2026-11-29, owner request: "add a dark mode, switchable in settings")
- Context: the templates carry roughly a thousand palette utilities (`bg-white`,
  `text-slate-600`, `border-slate-200`). Two ways to make them dark:
  - **`dark:` variants on every utility.** Tailwind's own mechanism. It needs one edit per
    utility, every future screen must remember them, and the failure mode is silent: a
    card that forgets `dark:bg-slate-800` is white on a black page, noticed only by eye.
  - **Redefine the palette once.** Tailwind v4 emits `var(--color-slate-600)` from a
    `@theme` block, so setting those custom properties under `[data-theme="dark"]` changes
    every existing utility at once. No template changes at all.
- Decision: redefine the palette in one block in `web/input.css`, keyed on
  `<html data-theme="dark">`, which the server renders from the account's saved preference.
  Two idioms are handled by name because a flip gets them wrong:
  - **the primary button** (`bg-slate-900 text-white`, 30 identical occurrences) would become
    pale-on-dark and read as disabled, so it is restored to a solid high-contrast control;
  - **document content** (`<pre>` for the email body, the TOTP secret, the invoice preview)
    keeps its own white-on-dark-ink colours: the owner must see what a recipient sees.
  Print resets the palette to light unconditionally.
- Consequences:
  - `bg-slate-50` means two different colours in the two themes. That is the price, and it
    is why the two exceptions above are commented rather than assumed.
  - A new screen is dark for free, as long as it uses the same tokens — which every screen
    does, because the tokens are what the existing markup already uses.
  - The preference lives on the account row rather than in the browser, so it needs no
    script (Q1) and cannot flash the wrong theme. The cost is a non-secret hint cookie so
    the session-less sign-in page can honour it.
  - Contrast is checked with the WCAG formula and recorded as numbers, not chosen by feel:
    text ≥ 4.5:1 on page and card, and the card is delineated by a border at ≥ 1.5:1 because
    a luminance step big enough to read as a card at this level is a grey slab.
- Alternatives rejected: `dark:` per utility (a thousand edits and a permanent tax);
  `prefers-color-scheme` only (ignores an explicit choice); localStorage + inline script
  (flash, and dead with JavaScript off).

# ADR-021 — The purchase order is a snapshot string, not a purchase-orders table

- Status: accepted (2026-11-30, owner request: "Invoices need an optional Purchase Order
  field PO")
- Context: an Australian trade business is regularly invoiced by, and invoices, organisations
  whose accounts payable will not process a document without their own PO number on it. The
  field is therefore a **document requirement**, not bookkeeping: it goes on the PDF and in
  the email body, or the invoice sits in a queue and the owner waits another month to be paid.
  Three shapes were available:
  - a free-text `purchase_order` column on `invoices`;
  - a `purchase_orders` table with invoices pointing at it;
  - a status/approval workflow around the PO.
- Decision: **a nullable, length-capped `TEXT` column on `invoices` (and on
  `recurring_invoices`), storing exactly what the owner typed.** `NULL` means "no PO"; an
  empty string is refused by a `CHECK`, so the absence of a PO has one stored spelling.
  It is printed in the invoice-details block of the PDF (below the number, only when set),
  repeated as a `PO` fact line in the email body, and shown on the detail page; a template's
  PO is snapshotted onto each generated invoice because a generated invoice is issued
  immediately and its header is then immutable (F4.7).
- Why not a table: this system never creates, tracks, approves, or reconciles a purchase
  order. It only records the buyer's reference, which is a label like a line's item code —
  and ADR-018 already settled the same question for that case. A table would buy uniqueness
  (which nobody asked for: two invoices may legitimately quote one PO), and would put another
  row between the owner and a field they type in five seconds. It also invites the workflow
  that must not exist here: nothing in this app should ever be blocked waiting for an
  approval.
- Why not on the invoice only: a generated recurring invoice is issued inside the scheduler
  transaction, so a PO added afterwards could never be saved — an issued invoice is
  immutable. The template is therefore the only place a standing order's PO can be typed,
  and F11.2's snapshot rule copies it forward.
- Consequences:
  - A typo in a PO is corrected the same way as any other header mistake: void and reissue
    (F4.7). It is not editable after issue, deliberately.
  - The 60-character cap and the `NULL`-or-empty rule live in the schema as well as the
    validator, so a second write path cannot bypass them. A test asserts the schema's literal
    matches `store.MaxPurchaseOrderLen`.
  - The PDF's generator version moved to 5, so a document rendered before this field existed
    stays identifiable as the older layout rather than as a v5 that happened to have no PO.
