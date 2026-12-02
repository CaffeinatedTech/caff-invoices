# caff-invoices

Invoicing, expenses and bank matching for one Australian small business. One binary,
one container, an encrypted database, no accounts to manage beyond your own.

Written for a single operator: your customers, your invoices, your money. It is not a
multi-user system and it is not an accounting package.

## What it does

- **Invoices.** Issue, PDF, email. Issued invoices are immutable — you void and reissue,
  never edit, and numbers are never reused.
- **Customers and vendors**, with duplicate-name protection and archival.
- **Payments**, applied against invoices; the status you see is calculated, not stored.
- **Expenses**, with receipt uploads kept for the ATO five-year requirement.
- **Bank statements**, uploaded as PDF or CSV. The parser proves the statement balances
  before anything is written, then you claim the few lines that are business. The file is
  deleted after import.
- **Reports.** Profit and loss per Australian financial year.
- **Recurring invoices** on a monthly or yearly schedule.

Not included, by design: multi-user, multiple currencies, bank feeds, payment processing,
quotes, BAS lodgement, inventory, time tracking. See
[`docs/requirements.md`](docs/requirements.md) §3.

## Before you start

Two things will bite you if you skip them.

**Back up `CAFF_DB_KEY` the moment you create it.** The database is encrypted with it and
there is no recovery, no reset and no support channel. Lose the key and every invoice,
customer and backup becomes unreadable — permanently. Put it in a password manager, and
somewhere that is not the same disk as your backups.

**Run it behind a private network.** There is one account, no account recovery and no
multi-user model, so the login page should not be on the public internet. Tailscale,
WireGuard or a VPN is the intended setup. If you must expose it, put something that
authenticates in front of it.

## Quickstart

You need a container runtime. The image is public, so no registry login.

Put the configuration in a file — there are eleven required values, and an `-e` chain that
sets only `CAFF_DB_KEY` just exits with a list of complaints.

The quotes are not decoration: several values contain spaces, and docker reads the file by
line. An unquoted `CAFF_BUSINESS_NAME=Acme Welding` sets the name to `Acme`.

```bash
mkdir -p ~/caff/data
cat > ~/caff.env <<EOF
CAFF_DB_KEY=$(openssl rand -hex 32)
CAFF_BASE_URL=http://localhost:8080
CAFF_BUSINESS_NAME="Acme Welding"
CAFF_BUSINESS_ABN="12 345 678 901"
CAFF_BUSINESS_ADDRESS="1 Example St, Exampletown NSW 2000"
CAFF_BUSINESS_EMAIL="you@example.com"
CAFF_BUSINESS_PHONE="0400 000 000"
CAFF_BSB="000-000"
CAFF_ACCOUNT_NO="000000"
CAFF_ACCOUNT_NAME="Acme Welding"
EOF
chmod 600 ~/caff.env
```

**Save `CAFF_DB_KEY` from that file into a password manager now.** It is the only thing
that can decrypt the database, and there is no recovery.

Then three runs: create the database, create your account, start the server.

```bash
image=ghcr.io/caffeinatedtech/caff-invoices:latest

docker run --rm --env-file ~/caff.env -v ~/caff/data:/data $image migrate
docker run --rm -it --env-file ~/caff.env -v ~/caff/data:/data $image \
  /caff-invoices bootstrap-admin --username you

docker run -d --name caff-invoices -p 8080:8080 \
  --env-file ~/caff.env -v ~/caff/data:/data $image serve
```

Open <http://localhost:8080> and sign in.

`bootstrap-admin` asks for the password twice with echo off. It is the only way to create
an account: there is no default user, so the login page rejects everything until it has run.

The `migrate` step is not optional. The server never changes its own schema — it refuses to
start against an unmigrated database rather than doing it implicitly, and the error says so.
On Kubernetes this is an init container instead, which is why there it looks automatic.

Two details that produce confusing errors if you skip them:

- `/caff-invoices` is an absolute path because the image has no shell and that is the only
  executable in it. A bare `caff-invoices` is not on `PATH`.
- `bootstrap-admin` must run before the server is useful, so either as above or with
  `docker exec -it caff-invoices /caff-invoices bootstrap-admin --username you` once it is up.

## Kubernetes

Templates live in [`deploy/k8s/`](deploy/k8s/) with a checklist of what to change.
[`docs/runbooks/kubernetes.md`](docs/runbooks/kubernetes.md) explains the decisions that
matter and the ones that will silently break things — the `Recreate` strategy, why
migrations run in an init container, and the Tailscale ingress.

Set `strategy: Recreate` and keep replicas at one — a second writer against the same
SQLite file does not make it faster, it corrupts it. The templates already do this.

## Configuration

A YAML file of every variable, with the defaults and what they do, is
[`deploy/k8s/20-secret.example.yaml`](deploy/k8s/20-secret.example.yaml) — the same names
work for Docker.

The five worth knowing:

| Variable | What it does |
|---|---|
| `CAFF_DB_KEY` | Encrypts everything. 64 hex characters. Unrecoverable. |
| `CAFF_BASE_URL` | The address you actually browse. Must match exactly, or login fails with a bare `403`. |
| `CAFF_GST_REGISTERED` | `true` prints a tax invoice with GST; `false` prints "Invoice", "GST not collected". Defaults to false. |
| `CAFF_INVOICE_START` | One more than the highest number your old system issued. Ignored after the first invoice. |
| `CAFF_BUSINESS_*`, `CAFF_BSB`, `CAFF_ACCOUNT_NO` | Printed on every invoice. Get them right before your first one — a wrong BSB on an issued invoice means voiding and reissuing. |

Email is optional. Leave the `CAFF_SMTP_*` block unset and everything works except sending;
the worker will tell you so at startup rather than failing when you click send.

Configuration is environment only, validated at startup, and a problem names the variable
at fault. Half-configured SMTP is an error rather than a surprise later.

## Backups

```bash
# a consistent copy of the encrypted database, safe to run against a live instance
docker exec caff-invoices /caff-invoices backup -out /data/backup.db

# then copy /data/backup.db and /data/blobs/ somewhere else
```

`backup.db` is encrypted with the same key. It is worthless without it.

The database cannot be copied with `cp` — that captures a half-written state — and the
`sqlite3` CLI cannot read it at all. Use the subcommand.

On Kubernetes you can snapshot the volume instead, which needs no key and also captures the
expense receipts. It is crash-consistent rather than clean, so restore the whole volume —
including the `-wal` file beside the database — or you have restored a torn copy.

Either way, the step people skip: restore one and check it opens. A backup you have never
restored is a guess. The drill is in
[`docs/runbooks/backup-restore.md`](docs/runbooks/backup-restore.md).

## Building

Requires Go 1.27. The Tailwind CLI is only needed if you change styles.

```bash
make build      # binary, CGO disabled
make check      # format, vet, tests
make dev        # throwaway database with sample data, then serve
```

`make dev` is the one to use for looking at the app: it generates a key in `.dev/`, seeds
synthetic data, and leaves email unconfigured. Use `make dev-watch` while editing templates
or CSS — they are compiled into the binary, so nothing changes until it is rebuilt.

Tests run offline. There is no network access, no live mail server and no real data
involved.

Building the image:

```bash
docker build -t caff-invoices:dev .
```

## Licence

MIT. See [`LICENSE`](LICENSE).

The `prototype/` directory is research output, not shipped code: a Python parser that
proved the statement-reading approach. Its fixtures contain personal data and are
deliberately untracked.
