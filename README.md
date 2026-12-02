# caff-invoices

Single-user invoicing, expense tracking and bank income/expense matching for one
Australian business. Go + HTMX + Tailwind + SQLite, one binary, one container, encrypted
at rest.

**Status: M6 — PDF invoices.** Encrypted database, migrations and backup/restore
(M1); one account, server-side sessions, CSRF on every mutating request, login rate
limiting and optional TOTP (M2); money core and invoice numbering (M3); customers and
vendors with search and archival (M4); issuing, voiding and the immutable legal document
(M5); and now the stored PDF — rendered on issue, deterministic, keyed by its own
content so a re-render keeps the old version, and downloadable exactly as it was stored.
Email is next (M7). `prototype/` contains a working bank-statement parser from the
research phase.

## Losing `CAFF_DB_KEY` is permanent, total data loss

The database file and every backup are assumed leakable, so the whole database is
encrypted at rest and the key exists **only** in the environment. There is no recovery
path, no reset, and no support channel that can decrypt it. If the key is lost,
mangled, or rotated without a re-key, the data is gone. Back the key up somewhere that
is not the same disk as the backups.

The same applies to a restore: a backup restored without its matching key is worthless.

## Licence and intended use

MIT — see [`LICENSE`](LICENSE).

**Run this behind a private network.** It is a single-user tool: one account, no account
recovery, no multi-user model, and no protections designed for a hostile internet. The
intended deployment is a container reachable only over Tailscale (or an equivalent VPN),
where the login form is not on the public internet at all. Exposing it on a public hostname
without an authenticating proxy in front is not supported.

## Read this first

| Document | What it is |
|---|---|
| [`docs/requirements.md`](docs/requirements.md) | The spec. Behaviour changes require an edit here. |
| [`AGENTS.md`](AGENTS.md) | Rules for agents and humans working in the repo. |
| [`docs/decisions/`](docs/decisions/) | ADRs, including the ones that are deliberately still open. |
| [`docs/research/`](docs/research/) | Evidence: bank statement parsing, email deliverability. |
| [`docs/runbooks/`](docs/runbooks/) | Kubernetes deployment, backup/restore, email verification. |

## What it will do

- Customers, vendors, invoices, payments, expenses.
- PDF tax invoices, emailed as an attachment (no links, no tracking).
- Recurring invoices on a monthly/yearly schedule, numbered `RINV-2026-0042` from the
  next available sequence.
- Bank statements uploaded as PDF/CSV, parsed with **proof of completeness**, then used
  to match the few business transactions out of a mostly personal account. The statement
  file is deleted after import; only the parsed rows are kept.
- Profit & loss per Australian financial year (1 July – 30 June).

## What it deliberately does not do

Multi-user, multi-currency, bank APIs, payment gateways, quotes, BAS lodgement,
inventory, time tracking. See `docs/requirements.md` §3.

## Subcommands

```
caff-invoices serve            # HTTP server
caff-invoices worker           # scheduler: recurring invoices, email queue
caff-invoices migrate          # apply migrations, then exit
caff-invoices bootstrap-admin  # create the single account (password from stdin/env)
caff-invoices healthcheck      # decrypting DB read; exit 0 healthy, 1 unhealthy
caff-invoices version          # print the build version
```

Also `caff-invoices backup -out <path>`: a consistent copy via `VACUUM INTO` over the keyed
connection, written `0600` through a temp name. `serve` never migrates (F12.4) — run
`migrate` first, or nothing works and the error says so.

## Configuration

Environment variables only. There is no config file, and validation happens at startup:
a missing or malformed variable is a startup error naming that variable. Required
variables have no defaults, because a default key or a default business name is a
silent misconfiguration.

| Variable | Required | Notes |
|---|---|---|
| `CAFF_DATA_DIR` | yes | `/data` in the container; DB and blobs live here, mode `0700` |
| `CAFF_DB_KEY` | yes | 32-byte key, 64 hex or 44 base64 characters. **Losing it is permanent total loss.** |
| `CAFF_LISTEN_ADDR` | no | default `:8080`; must be `host:port` with a numeric port |
| `CAFF_BASE_URL` | yes | e.g. `https://invoices.example.com`; drives HSTS, cookie `Secure`, CSRF origin, TOTP RP |
| `CAFF_TRUST_PROXY` | no | `true` behind Coolify's proxy; gates `X-Forwarded-*`. Default `false` (S8) |
| `CAFF_SESSION_TTL` | no | Go duration, default `720h` (30 days) absolute |
| `CAFF_STATEMENT_GRACE` | no | Go duration, default `168h` (7 days). How long a refused statement import's file is kept before the startup sweep deletes it (F12.8) |
| `CAFF_SMTP_HOST` / `_PORT` / `_USER` / `_PASS` | all four together | Stalwart. Host unset = mail not configured |
| `CAFF_SMTP_FROM` | with SMTP | `Acme Welding <invoices@example.com>`; stored as the bare address |
| `CAFF_SMTP_ENVELOPE_FROM` | no | bounce address; must be on the authenticated domain |
| `CAFF_SMTP_REPLY_TO` | no | monitored reply mailbox; defaults to `CAFF_BUSINESS_EMAIL` so a customer's reply reaches a human |
| `CAFF_BOUNCE_IMAP_HOST` / `_PORT` / `_USER` / `_PASS` | all four together | mailbox polled for DSNs (F10.8) |
| `CAFF_BOUNCE_IMAP_MAILBOX` | no | default `INBOX` |
| `CAFF_BUSINESS_NAME` | yes | rendered on invoices |
| `CAFF_BUSINESS_ABN` | yes | 11 digits, spaces and dashes accepted; stored as digits |
| `CAFF_BUSINESS_ADDRESS` | yes | rendered on invoices |
| `CAFF_BUSINESS_EMAIL` | yes | rendered on invoices; must parse as an address |
| `CAFF_BUSINESS_PHONE` | yes | rendered on invoices |
| `CAFF_BSB` | yes | 6 digits; `000-000` and `000000` both accepted, stored as `000-000` |
| `CAFF_ACCOUNT_NO` | yes | 5–10 digits |
| `CAFF_ACCOUNT_NAME` | yes | printed with the payment details |
| `CAFF_PAYID` | no | alternative payment method, printed alongside the bank details |
| `CAFF_INVOICE_TEMPLATE` | no | default `INV-{year}-{seq}`; `{seq}` is **mandatory**, `{year}` optional; `{year}` is the calendar year (ADR-007) |
| `CAFF_INVOICE_START` | no | seed for the continuous sequence, default `1`, must be `>= 1`. **Must exceed the highest number issued by the previous system.** Seeded once; ignored after that. |
| `CAFF_GST_REGISTERED` | no | default `false`. False prints `$0.00` GST, "GST not collected" and the heading "Invoice" (F5a) |
| `CAFF_TURNSTILE_SITE_KEY` / `CAFF_TURNSTILE_SECRET` | both or neither | bot mitigation on the login form; off when unset |
| `CAFF_DISABLE_2FA` | no | break-glass; logs a loud warning on every start |
| `CAFF_LOG_LEVEL` | no | `info` (default) or `debug`. Debug exists for diagnosis and for the log-redaction drill; nothing writes a credential at any level |
| `CAFF_ARGON2_MEMORY_KIB` / `_TIME` / `_PARALLELISM` | no | Argon2id cost; RFC 9106 floors are enforced as startup errors, not silently lowered |
| `CAFF_BACKUP_*` | no | consumed by the backup script, not the app |

Optional integrations are all-or-nothing: half-configured SMTP is a startup error, not
a surprise when an invoice fails to send.

Secrets are never logged, never echoed in an error, and never rendered. `CAFF_DB_KEY`
in a log line, a stack trace or a commit is a defect.

## Backup and restore

Losing `CAFF_DB_KEY` is permanent total loss; losing the *database* is recoverable only
from a backup, and a backup you have never restored is a guess. Both drills are scripted:

```
make at-rest        # scan the database and WAL for a known plaintext marker (S2 proof)
make restore-drill  # seed, back up, destroy, restore, verify with a decrypting read
```

`scripts/backup.sh` drives `caff-invoices backup`, tar+gzips the database **and** the
expense receipts, uploads to StorJ, pings a monitor, and **never prunes** (ADR-009: keep
forever, clean up by hand). It is inspection-only until the owner runs it against a real
bucket. The full procedure, with the executed drill output, is in
[`docs/runbooks/backup-restore.md`](docs/runbooks/backup-restore.md).

## Development

Requires Go 1.27 (or a toolchain that honours the `go` directive in `go.mod`) and,
only to rebuild CSS, the Tailwind standalone CLI.

```
make build     # single binary, CGO disabled
make test      # offline; no SMTP, no network
make vet
make fmt       # gofmt -w .
make check     # fmt-check + vet + test
make css       # rebuild web/static/app.css from web/input.css
make run       # go run ./cmd/caff-invoices serve
make dev       # migrate + serve a throwaway .dev/ database with synthetic data
make dev-watch # the same, but rebuild and restart when code/templates/CSS change
```

`make dev` is the one to use to look at the app: it generates a throwaway key in
`.dev/db.key` (gitignored, never printed), keeps it across restarts, sets the synthetic
business identity above, and leaves SMTP, Turnstile and bounce polling unset. Anything
already exported wins, so `CAFF_LISTEN_ADDR=:9090 make dev` re-points it.

**Use `make dev-watch` while changing templates or CSS.** The templates and assets are
`//go:embed`-ed, so editing one changes nothing until the binary is rebuilt — which has
already sent a browser check at a stale build twice in this project, once reporting a bug
that was fixed and once missing one that was not. `dev-watch` runs `make dev` under
[Air](https://github.com/air-verse/air) (`.air.toml`), rebuilds with `CGO_ENABLED=0` on a
Go/template/CSS/JS/SQL change, and restarts through the app's own graceful shutdown so
the encrypted database is closed properly each time. It ignores `.dev/`, so browsing the
app does not cause rebuilds.

Run `make dev` once first: it creates and migrates `.dev/`, and the watcher then reuses
that database rather than re-bootstrapping on every edit. Air is a developer tool only —
not a module dependency, not in the Dockerfile, and not required by `make check`.

`go test ./...` runs offline by design: the SMTP transport is faked, the clock is
injected, and bank-statement fixtures are synthetic. A test that needs the network is a
bug in the test.

Cross-build proof (ADR-002 — the whole stack must be CGO-free):

```
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/caff-amd64 ./cmd/caff-invoices
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /tmp/caff-arm64 ./cmd/caff-invoices
file /tmp/caff-amd64 /tmp/caff-arm64     # both "statically linked"
```

### Running locally

```
export CAFF_DATA_DIR=$(mktemp -d)
export CAFF_DB_KEY=$(openssl rand -hex 32)
export CAFF_BASE_URL=http://localhost:8080
export CAFF_BUSINESS_NAME='Acme Welding'
export CAFF_BUSINESS_ABN='12 345 678 901'
export CAFF_BUSINESS_ADDRESS='1 Example St, Exampletown NSW 2000'
export CAFF_BUSINESS_EMAIL='invoices@example.com'
export CAFF_BUSINESS_PHONE='0400 000 000'
export CAFF_BSB='000-000'
export CAFF_ACCOUNT_NO='000000'
export CAFF_ACCOUNT_NAME='Acme Welding'

go run ./cmd/caff-invoices serve
curl -i localhost:8080/healthz
```

Nothing above is a real credential; the values are synthetic.

## Container

```
docker build -t caff-invoices:dev .
docker run --rm -p 8080:8080 \
  -v caff-data:/data \
  --env-file ./caff.env \
  caff-invoices:dev
```

`--env-file` rather than a `-e` chain on purpose: the container needs **eleven** required
variables, not one, and a copy-pasteable snippet that only sets `CAFF_DB_KEY` produces a
container that exits immediately with a list of "required but not set" errors. The file
is the same set as the local section above plus `CAFF_DATA_DIR=/data` and
`CAFF_LISTEN_ADDR=:8080` (both already defaulted by the image). Keep it out of git —
`.gitignore` and `.dockerignore` both deny `.env*`.

The runtime image is distroless/static: no shell, no package manager, non-root uid
65532, state on `/data`. `HEALTHCHECK` calls `caff-invoices healthcheck`, which is a
decrypting database read (F12.3), not a port probe.

Use a **named volume** (`-v caff-data:/data`) or a host directory already chowned to
uid 65532. A plain bind mount of a root-owned directory discards the image's `/data`
ownership and the container then cannot create its database.

The image is built and smoke-tested in CI: `.github/workflows/docker.yml` builds it and
boots it against a fresh encrypted database, and `.github/workflows/release.yml` publishes
`vX.Y.Z`, `latest` and `sha-<7>` tags for `linux/amd64` and `linux/arm64` to
`ghcr.io/caffeinatedtech/caff-invoices` on a `v*` tag.

## Deployment

The supported deployment is Kubernetes: [`deploy/k8s/`](deploy/k8s/) holds a set of
templates to edit, and [`docs/runbooks/kubernetes.md`](docs/runbooks/kubernetes.md) explains
the parts that are not obvious from the YAML — why the Deployment is `Recreate`, why
migrations run in an initContainer, and why `CAFF_TRUST_PROXY` is deliberately unset.

**The intended deployment is behind a private network (Tailscale).** There is one account,
no account recovery and no multi-user model. It is not hardened for a public hostname; do
not port-forward it.

**A fresh deploy has no account.** The login page renders and rejects every password until
`bootstrap-admin` is run once against the running pod. The procedure, and what to do if the
password is lost, is in the runbook § "Creating the account".

[`docs/runbooks/deployment.md`](docs/runbooks/deployment.md) is the older Coolify-oriented
checklist, kept for its Dockerfile inspection section (D).


## Prototype

`prototype/` is research output, not shipped code — a Python statement parser proving
the approach against a real Westpac eStatement, with 15 passing tests. The design it proved
now lives in `internal/banking`. Its fixtures contain personal data and are
gitignored; never add one to git.
