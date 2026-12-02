# AGENTS.md — caff-invoices

Guidance for agent sessions in this repository. Read this first, then
then the specific doc the work touches. `docs/requirements.md` is the spec, and
`docs/decisions/` holds the ADRs that explain why it says what it says.

## What this is

A single-user invoicing, expense and bank-reconciliation system for one Australian
business. Not a general accounting package, not multi-user, not multi-tenant. The
system of record for invoices and payments; the bank statement is external, authoritative
evidence that gets matched against it.

**Invoices are legal documents and at least one person's income depends on them getting
paid.** A wrong invoice number, a lost payment, or an invoice that never lands in an
inbox is a real-world failure, not a bug report. Correctness beats elegance, and an
obvious mistake in front of a customer is worse than a slower feature.

Read `docs/requirements.md` before changing behaviour. If code and spec disagree, one is
a bug — say which.

## Non-negotiables

1. **No unencrypted database path, ever.** Not for tests, not for a "quick fix", not
   behind a flag. The key comes from the environment; a wrong key fails closed.
2. **Money is `int64` cents.** No `float64` in any money column, calculation, or
   comparison. A float in a money path is a blocking review finding.
3. **An issued invoice is immutable.** Void and reissue. Never edit amounts of an
   issued invoice, never renumber.
4. **Invoice numbers are allocated in a transaction.** No read-then-write. Two issues
   must never collide, and a number once used is never reused.
5. **A statement parse that fails its balance check writes nothing.** No best-effort
   import. Quarantine and show the user.
6. **Never log or render** a password, session token, CSRF token, TOTP secret,
   recovery code, database key, or full bank account number.
7. **All HTML via `html/template`.** No `template.HTML` on user data, no string-built
   HTML.
8. **SQL is always parameterised.** `ORDER BY`/column names come from an allow-list.
9. **Email must follow `docs/research/email-deliverability.md`.** It is normative, not
   advisory. The body carries the invoice substance; one descriptive PDF; never a zip;
   never a password-protected file.
10. **No secrets in the repo.** No real customer names, emails, addresses, ABNs, bank
    details, tokens, or keys in code, fixtures, docs, tests, or commit messages. Use
    synthetic data (`Acme Welding`, `customer@example.com`).
11. **Any new dependency needs a one-line justification** ("stdlib cannot do X") and an
    exact pinned tag.12. **`X-Forwarded-*` is trusted only when `TRUST_PROXY=true`.** Getting this wrong
    silently disables per-IP rate limiting.
13. **Statement files are deleted after import** (F12.8). Never add a feature that keeps
    them around "for convenience". Expense receipts are the opposite: retained for five
    years and never auto-deleted.
14. **Bank matching is not reconciliation** (ADR-010). These accounts are personal; most
    lines are not business. Never add an unreconciled counter, a completion percentage,
    a zero-variance rule, or an adjustment record. If a screen starts nagging the owner
    about their groceries, it is wrong.

## Stack and conventions

| Concern | Choice |
|---|---|
| Language | Go, stdlib-first |
| HTTP | `net/http`, 1.22+ method+pattern routing. No router dependency. |
| Templates | `html/template` + `//go:embed`. No `templ`. |
| Styling | Tailwind standalone CLI at build time; one committed/generated CSS file. No Node runtime. |
| Interactivity | HTMX, vendored and served locally. No CDN. Progressive enhancement only. |
| Database | SQLite, WAL, encrypted at rest (ADR-002), `database/sql`, handwritten SQL, no ORM |
| Migrations | embedded `.sql`, forward-only, applied at startup, `PRAGMA user_version` |
| Sessions | server-side rows + opaque cookie, hash-only storage (ADR-005) |
| Passwords | Argon2id (`golang.org/x/crypto/argon2`) |
| TOTP | stdlib `crypto/hmac` + `encoding/base32` + `crypto/rand` |
| PDF | `github.com/phpdave11/gofpdf` v1.4.3, pinned (ADR-003). Zero non-stdlib deps; two determinism fixes and an astral-plane guard in `internal/pdf` are load-bearing — see `docs/research/pdf-library-spike.md` |
| Email | `github.com/wneessen/go-mail`, SMTP to Stalwart |
| Money | `int64` cents (ADR-006) |
| Logging | `log/slog`, structured, redacted |
| Config | env only, validated at startup, fail fast |
| Deploy | Docker → private registry → Coolify; state on `/data` |

Module path: `github.com/CaffeinatedTech/caff-invoices`.

### Repository shape (target)

```
cmd/caff-invoices/        main + subcommands (serve, worker, migrate, bootstrap-admin,
                          healthcheck, backup, version)
internal/config/          env loading + validation
internal/store/           DB open (encryption), migrate, one file per aggregate
internal/store/migrations embedded .sql
internal/auth/            passwords, sessions, CSRF, TOTP, rate limit
internal/web/             routing, middleware, handlers, one package per feature screen
internal/invoice/         numbering allocator, totals, status derivation
internal/money/           cents type, GST, rounding, formatting
internal/pdf/             invoice rendering
internal/mail/            message construction, SMTP transport, queue, bounces
internal/banking/         statement parsers (per institution) + reconciliation
internal/reports/         P&L and period logic (Australian FY)
web/templates/            html/template files, partials named by what they render
web/static/               htmx.min.js, generated app.css, icons
docs/                     requirements, decisions, research, reviews, runbooks
```

### Agricultural idiom rules

These are the rules that keep this codebase debuggable in six months:

- **One package per aggregate**, one file per operation. A 900-line `store` package is
  a review finding.
- **Handlers are thin.** Parse, validate, call store/service, render. Business logic in
  `internal/invoice`, `internal/money`, etc., where it is testable without HTTP.
- **No interface with one implementation.** Interfaces exist at real seams: the mail
  transport, the statement parser.
- **Derive, don't store,** anything that can go stale: `overdue`, `amount outstanding`,
  invoice status where derivable. A stored `overdue` column is a bug.
- **Tests use a temp SQLite file** opened with the same encrypted open path as
  production. A test that bypasses encryption does not test production.
- **Table-driven tests for money, GST, invoice numbering, and the parser.** These are
  where correctness lives.
- **Time is injected,** never read from a global in logic that is being tested: the
  recurring-invoice scheduler and `overdue` both need a controllable clock.

## Security rules

Full list in `docs/requirements.md` §6. The ones agents get wrong most often:

- A mutating route without CSRF validation is a defect, including HTMX routes.
- A GET that changes state is a defect (logout, mark-paid, void).
- Rate limiting must key on the **real** client IP, which means honouring the proxy
  config correctly and not trusting headers otherwise.
- Timing: password and TOTP comparison use constant-time compares.
- Session tokens are compared by hashing, not by comparing raw tokens to stored
  hashes in a loop with early exit.
- Uploaded PDFs are validated as PDFs by magic bytes, size-capped, stored under an
  opaque key, and never served inline.
- Any new route is behind auth unless it is on an explicit small allow-list
  (`/healthz`, `/login`, `/static/*`).

## Testing rules

- `go test ./...` runs **offline**, with no live SMTP and no network. SMTP is tested
  against a fake transport that records the message it *would* have sent, and there is
  a test asserting the built message's headers (this is how you catch a regression that
  drops `Message-ID` or the plain-text part).
- Parser tests use **committed fixtures** (anonymised real statements + synthetic ones
  covering the pathological cases) and assert on the integrity checks, including
  **sabotage tests**: corrupt a fixture and assert the parser rejects it.
- Money tests include the GST rounding edge cases and the 1/11 boundary values.
- Invoice numbering has a **concurrency test**: N goroutines issuing at once produce N
  distinct sequential numbers.
- Recurring invoices are tested with a fake clock: monthly, yearly, 29 February,
  double-run idempotency, and missed-run catch-up.

## Definition of done

From `docs/requirements.md` §9. In short, for any milestone:

1. Acceptance criteria demonstrated, not asserted.
2. `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean offline.
3. Behaviour reflected in `requirements.md`; this file updated if a rule changed.
4. An adversarial review run for money, auth, email, or parser work. Findings are either
   fixed or explicitly accepted in writing, in a comment next to the code or in the commit.
5. No secret, real customer detail, or key in the repo or in the diff.
6. For anything user-facing: checked at 375 px and 1440 px.
7. **Committed.** Work is not done because the tests pass — it is done when it is in the
   history. Commit every completed piece of work, including any fixture changes it carries,
   before starting the next thing. An uncommitted tree is one `git checkout` away from
   losing the fix and the note explaining why it was needed.

## Ponytail

Lazy-senior-dev discipline is in effect: the simplest thing that actually works. Stdlib
before custom code, native features before dependencies, one line before fifty. Climb
the ladder — does this need to exist (YAGNI)? Is it already in the repo? Stdlib? A
native platform feature (SQLite constraint, `net/http` route pattern, Postgres-style
feature SQLite already has)? An already-installed dependency? Then: minimum code.

Because this is a security- and money-sensitive app, the "never simplify away" list
applies in full: input validation at trust boundaries, error handling that prevents
data loss, **security measures, money-correctness, and anything explicitly requested in
`requirements.md` are not candidates for laziness.** Whole-database encryption is itself
the lazy-correct choice; do not replace it with bespoke field crypto.

Laziness shortens the solution, never the reading. Trace the whole flow before choosing
the short path. Mark deliberate corner-cuts with a `ponytail:` comment naming the
ceiling and the upgrade path.

## Commands

```
go build ./...                                  # build everything
go vet ./... && gofmt -l .                      # must be clean
go test ./...                                   # offline, no network
go run ./cmd/caff-invoices migrate              # apply migrations
go run ./cmd/caff-invoices bootstrap-admin       # create the single account (password via stdin/env)
go run ./cmd/caff-invoices serve                 # HTTP server
make dev                                        # migrate + serve a throwaway .dev/ DB with synthetic data
make dev-watch                                  # the same under Air: rebuild on template/CSS/Go change
go run ./cmd/caff-invoices worker                # scheduler: recurring invoices, email queue
go run ./cmd/caff-invoices healthcheck           # decrypting DB read; exit 0/1 for HEALTHCHECK
go run ./cmd/caff-invoices healthcheck -v        # + schema version and per-table row counts
go run ./cmd/caff-invoices backup -out /tmp/b.db # consistent copy (VACUUM INTO, keyed)
go run ./cmd/caff-invoices version
tailwindcss -i web/input.css -o web/static/app.css --minify   # build CSS
docker build -t caff-invoices:dev .
```

## Environment variables

Prefix `CAFF_`. Validated at startup; a missing required value is a startup error
naming the variable. Never a config file.

| Variable | Required | Notes |
|---|---|---|
| `CAFF_DATA_DIR` | yes | `/data` in the container; DB and blob storage live here |
| `CAFF_DB_KEY` | yes | 32-byte key, hex or base64. **Losing it is permanent data loss.** |
| `CAFF_LISTEN_ADDR` | no | default `:8080` |
| `CAFF_BASE_URL` | yes | e.g. `https://invoices.example.com`; drives cookie `Secure`, CSRF origin, TOTP RP |
| `CAFF_TRUST_PROXY` | no | `true` behind Coolify's proxy; gates `X-Forwarded-*` |
| `CAFF_SESSION_TTL` | no | default `720h` (30 days) absolute |
| `CAFF_STATEMENT_GRACE` | no | default `168h` (7 days); how long a refused import's file survives the startup sweep (F12.8) |
| `CAFF_SMTP_HOST` / `_PORT` / `_USER` / `_PASS` | yes (to send) | Stalwart |
| `CAFF_SMTP_FROM` | yes | `Acme Welding <invoices@invoices.example.com>` |
| `CAFF_SMTP_ENVELOPE_FROM` | no | bounce address; must be on the authenticated domain |
| `CAFF_SMTP_REPLY_TO` | no | monitored reply mailbox; defaults to `CAFF_BUSINESS_EMAIL` so a customer's reply reaches a human |
| `CAFF_BOUNCE_IMAP_*` | no | mailbox polled for DSNs (F10.8). Unset means polling is off, and the worker warns that a delivery failure will not be recorded |
| `CAFF_BUSINESS_NAME` / `_ABN` | yes | rendered on invoices |
| `CAFF_BUSINESS_ADDRESS` / `_EMAIL` / `_PHONE` | yes | rendered on invoices |
| `CAFF_BSB` / `CAFF_ACCOUNT_NO` / `CAFF_ACCOUNT_NAME` | yes | payment details printed on invoices and in email bodies |
| `CAFF_PAYID` | no | primary payment method: printed **above** the BSB/account in the PDF and the email body. A phone number, an email address or an ABN — printed as-is, no format assumed |
| `CAFF_INVOICE_TEMPLATE` | no | default `INV-{year}-{seq}`; `{year}` = calendar year (ADR-007) |
| `CAFF_INVOICE_START` | no | seed for the continuous sequence, default `1`. **Must exceed the highest number issued by the previous system.** Seeded once; ignored after that. |
| `CAFF_GST_REGISTERED` | no | default `false`. False prints `$0.00` GST + "GST not collected" and the heading "Invoice" (F5a) |
| `CAFF_TURNSTILE_SITE_KEY` / `_SECRET` | no | bot mitigation; off when unset |
| `CAFF_DISABLE_2FA` | no | break-glass; logs a loud warning |
| `CAFF_BACKUP_*` | no | consumed by `scripts/backup.sh`, not by the app. Not used by the Kubernetes deployment, which backs up the Longhorn volume instead |

## Working with subagents

The patterns that worked on this project:

- **One writer per working tree.** Never run two builders that can write the same files.
- **Reviewers are adversarial and read-only.** They read the spec and the diff, try to
  make it fail, and report. They do not fix. A reviewer that only agrees is worthless.
- **No finding without a reproduction.** A command, a request, a test, with the observed
  output. "This could be a problem" is not a finding.
- **Reviewers are separate from builders**: a fresh session that has not read the
  builder's account of what it did, and derives intent from the spec instead.
- **Researchers** answer a specific question with sources; their output is a doc, not a
  code change.

## Things that will bite you (learned from sibling projects)

- **Never read the real bank fixtures.** `prototype/fixtures/westpac_au_real_sample.pdf`
  and `prototype/fixtures/ubank-statement.csv` contain a real name, address, BSB, account
  number and spending. They are gitignored on purpose. Do not open them, do not paste
  their contents into a doc, a test, a commit message, or an image layer. Use synthetic
  data only: `Acme Welding`, `customer@example.com`, BSB `000-000`, account `000000`.
  Never "fix" the ignore rules by adding a fixture to git.
- **There is no CGO in this project** (ADR-002, confirmed). `CGO_ENABLED=0` must be set
  in the Dockerfile and every cross-build. If you find yourself needing `build-base`,
  gcc, or a static musl link, something has pulled in a C dependency — that is a defect
  to investigate, not a build problem to work around. `ldd` on the binary should say
  "not a dynamic executable".
- **`tailwindcss` on Alpine** is musl; fetch the `-musl` release binary or it fails to
  exec with exit 127 (`caffeinated-clients` Dockerfile).
- **`pdftotext` column grouping lies.** Do not trust `<line>`/`<block>` from
  `-bbox-layout`; cluster glyphs by y yourself. The prototype in `prototype/` shows both
  the failure and the fix.
- **PDF text slicing by character offset breaks** when the font is not monospace
  (Westpac's is not). Use coordinates.
- **Money totals in a statement are not always where the layout suggests** (Westpac
  prints a summary with `$`/`+`/`-` decorations *above* the table). Parse the summary
  by label.
- **Two date formats.** Westpac PDF prints `01/10/26`; the Ubank CSV prints
  `01 Oct 2026`. Do not assume one across institutions.
- **A CSV is a row range, not a statement.** No header, no summary block, so a missing
  first or last row is invisible. That is why the CSV import requires the user to
  confirm opening/closing balances (ADR-008). Do not "simplify" that confirmation away.
- **A dated `STATEMENT OPENING BALANCE` row is not a transaction.** Westpac prints one
  inside the table.
- **Emails with only a body saying "see attached"** are the phishing template. This is
  a deliverability bug, not a style preference.
