# Deploying caff-invoices on Kubernetes

These are **default templates**. Edit them before you apply them. Nothing here contains
real credentials, a real business identity, or a real hostname.

The full rationale, the failure modes, and the operator procedures are in
[`docs/runbooks/kubernetes.md`](../../docs/runbooks/kubernetes.md). This file is the
checklist.

## Before you apply

**This app is intended to run behind a private network — Tailscale, WireGuard, or a VPN.**
It has one account, no account recovery, no multi-user model and no protections designed
for a hostile internet. Do not port-forward it. Do not put it on a public hostname without
an authenticating proxy in front. See the runbook for what "not hardened" means concretely.

Then:

| # | File | Edit |
|---|---|---|
| 1 | `10-pvc.yaml` | `storageClassName` — `longhorn` (snapshots + replication) or `local-path` (simple, one node) |
| 2 | `20-secret.example.yaml` | **Every value.** `CAFF_DB_KEY` from `openssl rand -hex 32`; `CAFF_BASE_URL` exactly matching the ingress host; real business identity and bank details |
| 3 | `40-deployment.yaml` | The three `image:` tags — pin a release, never `latest` |
| 4 | `50-ingress.yaml` | One example only — delete the other. `hosts:` is a **single DNS label** for Tailscale: `invoices` becomes `invoices.<tailnet>.ts.net` |
| 5 | `61-networkpolicy.yaml` | SMTP egress — narrow it to your mail server |

Then:

```bash
kubectl apply -f 00-namespace.yaml

# The Secret. Edit a COPY that is never committed, then apply that copy as YAML.
# Do NOT reach for `kubectl create secret generic --from-env-file=20-secret.example.yaml`:
# that flag reads a KEY=value file, not YAML, and silently creates an EMPTY Secret —
# the pod then exits listing every variable as "required but not set".
cp 20-secret.example.yaml /tmp/caff-secret.yaml
$EDITOR /tmp/caff-secret.yaml
kubectl apply -f /tmp/caff-secret.yaml

kubectl apply -f 10-pvc.yaml -f 30-service.yaml -f 40-deployment.yaml -f 50-ingress.yaml
```

`CAFF_INVOICE_START` is the one value you cannot guess. It must be **one more than the
highest invoice number your previous system issued**. Leave it at `1` for a new business.
Getting it wrong creates ambiguous invoice numbers in your permanent history, and issued
invoices are immutable.

## Create the account once

A fresh deploy has **no account**. The login page renders and rejects every password until
you do this — that is not a broken deploy, it is step 3 of the startup order.

```bash
kubectl -n caff-invoices exec -it deploy/caff-invoices -c serve -- \
  /caff-invoices bootstrap-admin --username owner
```

`/caff-invoices` is an absolute path and must stay one — the binary is at `/caff-invoices`
and `/` is not on the image's `PATH`, so a bare `caff-invoices ...` fails with
`executable file not found in $PATH`. `-c serve` because the pod has two containers. `-it`
because without a TTY the password prompt has nothing to read.

There is no shell in the image (`distroless/static`), so `kubectl exec -- sh` will not work
either. `/caff-invoices` plus a subcommand is the whole interface.

Do not put the password in the Secret. Do not put it in argv. The command prompts twice with
echo off, and refuses if an account already exists — so if you need to change it later, that
is Settings, not this.

**Put the password in a password manager immediately.** There is no account recovery, no
reset subcommand, and no recovery email. Losing it means restoring a backup from before the
change.

## Flux

If you manage your cluster with Flux, convert this into an app directory. In
[`homelab-k8s`](https://github.com/CaffeinatedTech) that is `apps/caff-invoices/`, one
file per resource, with the Secret SOPS-encrypted as `secret.sops.yaml` and a
`clusters/homelab/caff-invoices.yaml` Kustomization. `hack/add-app` will do the conversion
for you, and will skip `20-secret.example.yaml` because of the `.example.` in its name.

## What is deliberately not here

- **No HorizontalPodAutoscaler.** SQLite, one writer, one `ReadWriteOnce` volume. Scaling
  out does not make it faster, it makes it corrupt.
- **No `strategy: RollingUpdate`.** See the runbook; this is the single most likely thing
  to cause a lost invoice email.
- **No `CAFF_TRUST_PROXY`.** Counter-intuitive but deliberate — the Tailscale ingress does
  not append `X-Forwarded-For`, so trusting it would let any tailnet device reset its own
  rate limit.
- **No backup CronJob.** Backups are Longhorn volume backups, driven by a Longhorn
  RecurringJob so they need no Secret, no extra image and no database key. See the runbook
  for what that guarantees and the restore drill you must run before trusting it.
