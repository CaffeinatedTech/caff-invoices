# Runbook — Kubernetes (k3s, Flux, Tailscale)

The supported deployment is **Kubernetes**, with the ingress reachable only from a
Tailscale tailnet. Everything in `deploy/k8s/` is a template to be edited: this file
explains the parts that are not obvious from the YAML, and the ones that will silently
break the app if changed.

Coolify is not supported. Earlier drafts of this project targeted it; the manifests here
replace that path entirely.

## Read this first: the app is not hardened for the public internet

There is **one account**, no multi-user model, no account recovery, no admin lockdown and
no rate limit that survives a distributed attacker. The intended deployment is behind
Tailscale, where the login form is not reachable from the internet at all.

If you expose this on a public hostname anyway, you own that decision and its consequences.
There is no configuration flag that makes it safe.

## Layout

`deploy/k8s/` is the template set. In a live cluster it looks like this, which is how
`homelab-k8s` stores it:

```
deploy/k8s/             ← in this repo; the template
  README.md             ← edit-before-you-apply list
  00-namespace.yaml
  10-pvc.yaml
  20-secret.example.yaml
  30-service.yaml
  40-deployment.yaml    ← serve + worker, one pod
  50-ingress.yaml
  61-networkpolicy.yaml

apps/caff-invoices/     ← in the cluster repo, one file per resource
```

## The three things that matter

### 1. `strategy: Recreate`, always

`strategy: Recreate` is not a style preference. `serve` and `worker` are two long-lived
processes over **one** SQLite file on a `ReadWriteOnce` volume. A `RollingUpdate` starts a
second pod against the same volume while the old one is still draining, and SQLite's
answer to two writers is `SQLITE_BUSY` after `busy_timeout` (5s) — mid-email-queue-drain.
That is a lost invoice email, not a failed request.

Every SQLite-backed app in `homelab-k8s` sets it for the same reason (`bshdev`,
`cve-watcher`: `# single-writer state file on RWO volume`).

The cost is a real gap in service during a rollout, which is acceptable: this is a
single-owner tool, not a shop front.

### 2. Migrations run in an initContainer

```yaml
initContainers:
  - name: migrate
    args: ["migrate"]
```

`migrate` is idempotent and takes the write lock before it reads the version
(`BEGIN IMMEDIATE` in `internal/store/migrate.go`), so it is safe on every pod start and
two pods cannot corrupt each other. A migration failure stops the pod from starting, which
is the only correct outcome: an app running against a schema it does not understand is
worse than an app that is down.

`serve` never migrates (F12.4). It will refuse to start against an unmigrated database and
say so.

### 3. `CAFF_BASE_URL` must be exactly the Tailscale hostname

Every manifest here uses a **single DNS label**:

```yaml
tls:
  - hosts: [invoices]        # → https://invoices.<tailnet>.ts.net
```

The Tailscale operator only ever uses one label. A `invoices.caff.tech.<tailnet>.ts.net`
name is not available, and asking for one produces an ingress that never becomes ready.

So:

```
CAFF_BASE_URL=https://invoices.<your-tailnet>.ts.net
```

That value is load-bearing in three places, and none of them fail loudly:

| Uses `CAFF_BASE_URL` | Failure when wrong |
|---|---|
| Session cookie `Secure` flag | Login appears to succeed, session is never sent back |
| CSRF `Origin`/`Referer` comparison (`internal/web/csrf.go`) | Every form POST rejected with no useful error |
| TOTP relying-party name | Authenticator entry labelled wrongly; codes still valid |

Get the trailing slash off, and use `https`, not `http` — the ingress always terminates TLS.

## `CAFF_TRUST_PROXY` — leave it unset

Counter-intuitive, so: **do not set `CAFF_TRUST_PROXY=true` in this deployment.**

`internal/web/clientip.go` trusts `X-Forwarded-For` only when the flag is on, and reads the
**rightmost** entry — the one the proxy appended. The Tailscale operator's ingress proxy
does not append or rewrite `X-Forwarded-For`; it passes whatever the client sent. So with
the flag on, any tailnet device can send its own header and get a fresh rate-limit bucket
per request. That converts a lockout into unlimited brute force.

With the flag unset, `clientIP()` falls back to `RemoteAddr`, which is the Tailscale proxy
pod — so `from-address` on the login rate limit is effectively one bucket for the whole
tailnet.

**Accepted trade-off:** per-IP rate limiting degrades to a global limit for the tailnet.
For a single-owner app behind a private overlay this is fine, and it is strictly better
than a spoofable bucket. Revisit only if the ingress ever starts appending the real peer,
and then update `clientIP()` in the same commit.

## One secret, two consumers

`serve` and `worker` read `CAFF_DB_KEY` from the same Secret. Nothing else needs it.

If you ever run `caff-invoices backup` by hand it will need the same key — see
[`backup-restore.md`](backup-restore.md) — because a consistent copy of an *encrypted*
SQLite file cannot be taken without opening it. `cp` captures a torn WAL and
`sqlite3 .backup` cannot read an Adiantum database at all, so the copy has to come from the
binary. That is not part of the Kubernetes deployment described here.

## Storage sizing

The database holds a small business's ledger — hundreds of invoices, thousands of bank
lines — and is tens of megabytes after a few years. `blobs/` holds expense receipts and
grows with the ATO five-year retention window, so it is the part that actually needs room.

`1Gi` is plenty to start. `longhorn` gives you volume snapshots and off-cluster S3 backup;
`local-path` is simpler but pinned to one node and has neither.

`blobs/` must not use `ReadWriteMany` semantics you do not need, and statement files are
deleted after import (F12.8) so they do not accumulate.

## Backups: Longhorn only

This deployment does **not** run a backup CronJob and does not use `scripts/backup.sh`.
Backups are Longhorn volume backups.

That means your Longhorn `backupTarget` and credentials (`infrastructure/longhorn` in a
homelab repo) have to be configured, or a volume backup has nowhere to go. Once they are:

```bash
# one-off, from a Longhorn volume snapshot
kubectl -n longhorn-system get volumes.longhorn.io
# then create a RecurringJob for snapshots + backups, or do it in the Longhorn UI
```

A Longhorn RecurringJob is the whole mechanism — no Secret, no extra image, no
`CAFF_DB_KEY` anywhere near it.

### What this does and does not guarantee

| | Longhorn volume backup |
|---|---|
| Copies | the whole PVC: `app.db`, its WAL, `blobs/` |
| Consistent? | **Crash-consistent.** It is a block-level snapshot of a live volume |
| Needs `CAFF_DB_KEY`? | No — nothing decrypts anything |
| Restores the database correctly? | Yes, in practice, **provided the restore is of the whole volume including the WAL sidecars** |

Crash-consistent is weaker than app-consistent. A snapshot taken mid-transaction can
contain a WAL that has to be replayed, and SQLite will replay it on open — that is what the
WAL is for, so a restored volume normally comes up clean. It is not the same guarantee as
`VACUUM INTO` from the live keyed connection, which cannot capture a half-applied
transaction at all.

The rule that follows: **restore the entire volume, never just `app.db`.** Restoring
`app.db` alone, without the `-wal` and `-shm` files next to it, is how a crash-consistent
backup turns into a torn one.

### Restore drill — do this before you trust it

Longhorn backups are only proven by restoring one:

```bash
# 1. create a fresh PVC from the backup (Longhorn UI: Backup → Restore, or
#    a volume with fromBackup: <backup url>), do NOT touch the live volume
# 2. scale the Deployment to 0
kubectl -n caff-invoices scale deploy/caff-invoices --replicas=0
# 3. swap the restored PVC in (rename, or point claimName at it)
# 4. scale back up and prove the database decrypts and reads
kubectl -n caff-invoices scale deploy/caff-invoices --replicas=1
kubectl -n caff-invoices exec deploy/caff-invoices -c serve -- caff-invoices healthcheck -v
# 5. confirm the row counts look like what you expect, and that a known
#    invoice number is present
```

A `healthcheck` that exits 0 with plausible per-table counts is the pass condition. A
failure here means the volume was not the one you thought, or the WAL did not come with it.

### What you give up

No off-cluster copy beyond whatever your Longhorn `backupTarget` is (an S3 bucket, in the
homelab). If that bucket and the cluster are the same failure domain, so is your backup.
If you later want an independent copy, `scripts/backup.sh` still exists and still works —
it just is not part of this deployment.

## Bootstrapping the account

`bootstrap-admin` must run **once**, before or during first deploy, and it needs a terminal
or a pipe — never argv.

```bash
kubectl -n caff-invoices exec -it deploy/caff-invoices -- \
  caff-invoices bootstrap-admin --username owner
# prompts for the password with echo off
```

Or non-interactively, with the password on stdin so it never reaches `ps` or shell history:

```bash
printf '%s' "$PASSWORD" | kubectl -n caff-invoices exec -i deploy/caff-invoices -- \
  caff-invoices bootstrap-admin --username owner
```

Do **not** put `CAFF_BOOTSTRAP_PASSWORD` in the Secret. It is supported for scripted
provisioning, but a permanent env var in a pod spec is a second copy of the owner password
sitting in a Secret for the app's whole life. The command refuses if an account exists, so
there is nothing to leave behind.

## Verification after first deploy

```bash
kubectl -n caff-invoices rollout status deploy/caff-invoices
kubectl -n caff-invoices get pods                       # 1/1, not 0/1 Init
kubectl -n caff-invoices exec deploy/caff-invoices -- caff-invoices healthcheck -v
kubectl -n caff-invoices logs deploy/caff-invoices -c serve | fast_forward
kubectl -n caff-invoices logs deploy/caff-invoices -c worker | fast_forward
```

The worker logs a warning when SMTP or bounce polling is unconfigured. That warning is
honest, not a misconfiguration of the pod: without SMTP, invoices queue and never send.

From a tailnet device, not a cluster node:

```
curl -fsS https://invoices.<tailnet>.ts.net/healthz   # {"status":"ok"}
```

A `503` with `"unhealthy"` means the database could not be decrypted — wrong `CAFF_DB_KEY`,
or a volume that was not the one you think. The reason is in the pod log; it is
deliberately never in the HTTP response.

## Rollback

There is no down-migration. Migrations are forward-only.

To roll back a bad release: restore the previous `app.db` from a backup, **and** roll the
image tag back to the matching version. Rolling the tag back without the database gives you
an app whose code predates its schema, which is a 500 on every page.

The restore drill is in `backup-restore.md`; run it against a scratch directory, not the
live volume.

## Deliberately not configured

- **No HorizontalPodAutoscaler.** SQLite, one pod, one writer. An HPA here is a data-loss
  generator.
- **No `readOnlyRootFilesystem: true`.** The Tailscale ingress is fine without it, but
  enabling it on the app pod requires proving `/tmp` is never used — `mktemp` in the backup
  script and the `VACUUM INTO` temp file both live outside `/data`. Left `false` and stated
  here rather than half-enabled. If you enable it, mount `emptyDir` at `/tmp` and re-run
  the restore drill.
- **No liveness probe on `worker`.** The worker's failure mode is "idle", not "wedged", and
  a liveness probe that restarts it during a long SMTP drain makes things worse. The
  container exit is what matters, and Kubernetes already restarts on non-zero exit.
