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

- Status: accepted (2026-11-27), **review before M1** — see "Reversibility".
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
- Reversibility: **decide in M1 with a spike, not on faith.** The spike must (a)
  write and read a row, (b) fail closed on a wrong key, (c) prove the file on disk is
  ciphertext (`strings`/`grep` for a known plaintext must find nothing), (d) confirm
  `VACUUM INTO` produces a backup that reopens with the same key, and (e) confirm the
  build works for both `linux/amd64` and `linux/arm64`. If the pure-Go path fails
  any of these, fall back to the `caffeinated-clients` SQLCipher recipe, which is
  known-good in this environment.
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
- Decision: a **pure-Go PDF library**, pinned to a real tag, chosen in M1 by a short
  spike. Candidates verified present on the module proxy at the time of writing:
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
