# caff-invoices

Single-user invoicing, expense tracking and bank income/expense matching for an
Australian business. Go + HTMX + Tailwind + SQLite, one binary, one container, encrypted at rest.

**Status: planning.** No application code exists yet. `prototype/` contains a working
bank-statement parser extracted from the research phase.

## Read this first

| Document | What it is |
|---|---|
| [`docs/requirements.md`](docs/requirements.md) | The spec. Behaviour changes require an edit here. |
| [`AGENTS.md`](AGENTS.md) | Rules for agents and humans working in the repo. |
| [`PLAN.md`](PLAN.md) | Milestone plan and how to orchestrate it with subagents. |
| [`PROGRESS.md`](PROGRESS.md) | What has actually happened, session by session. |
| [`docs/decisions/`](docs/decisions/) | ADRs, including the ones that are deliberately still open. |
| [`docs/research/`](docs/research/) | Evidence: bank statement parsing, email deliverability. |
| [`docs/runbooks/`](docs/runbooks/) | Backup/restore and email verification procedures. |
| [`docs/reviews/`](docs/reviews/) | Adversarial review protocol and reports. |
| [`docs/runbooks/deployment.md`](docs/runbooks/deployment.md) | Owner-executed deploy steps, and the `PENDING OWNER` checklist |
| [`docs/kickoff-prompt.md`](docs/kickoff-prompt.md) | The prompt that starts autonomous building |

## What it does

- Customers, vendors, invoices, payments, expenses.
- PDF tax invoices, emailed as an attachment (no links, no tracking).
- Recurring invoices on a monthly/yearly schedule, numbered `R2026-0042` from the next
  available sequence.
- Bank statements uploaded as PDF/CSV, parsed with **proof of completeness**, then used
  to match the few business transactions out of a mostly personal account. The statement
  file is deleted after import; only the parsed rows are kept.
- Profit & loss per Australian financial year (1 July – 30 June).

## What it deliberately does not do

Multi-user, multi-currency, bank APIs, payment gateways, quotes, BAS lodgement,
inventory, time tracking. See `docs/requirements.md` §3.

## Security posture, stated plainly

The database file and every backup are assumed leakable; the encryption key lives only
in the environment. **Losing `CAFF_DB_KEY` is permanent, total data loss** — there is no
recovery path, by design.

## Development

Requires Go, and the Tailwind standalone CLI for CSS. Bank statement fixtures are not
committed (they contain personal data).

```
go build ./...
go test ./...        # offline, no network
go vet ./... && gofmt -l .
```

Configuration is environment-only; the full table is in `AGENTS.md`.

## Prototype

`prototype/` is research output, not shipped code — a Python statement parser proving
the approach against a real Westpac eStatement, with 15 passing tests. `PLAN.md` M9
ports the design into `internal/banking`.

```
python3 prototype/test_westpac_parser.py
python3 prototype/westpac_parser.py prototype/fixtures/westpac_au_real_sample.pdf
```
