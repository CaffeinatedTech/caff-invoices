# Runbook — deployment (owner-executed)

Nothing in `PLAN.md` executes these steps. The build agent stops at M13's handover.
Everything here needs Docker, a registry, Coolify, or StorJ, and is therefore **owner
work**. Each item is marked `PENDING OWNER` until executed and dated.

The purpose of this file is to make the unverified surface explicit, so "the agent said
it was done" never applies to something the agent could not run.

---

## D. Dockerfile review checklist (inspection only, no daemon required)

A reviewer must be able to tick every one of these by reading the files:

- [ ] `USER` is set to a non-root uid/gid for the runtime stage.
- [ ] Base images are pinned (tag **and** digest preferred; at minimum a specific tag,
      never `latest`).
- [ ] No secret is copied in, passed as a build arg, or left in a layer. No `.env`, no
      key file. `CAFF_DB_KEY` arrives from the environment at run time only.
- [ ] Build stage sets `CGO_ENABLED=0` (pure-Go stack, ADR-002). If it does not, the
      Dockerfile contradicts an accepted ADR — that is a blocker, not a nit.
- [ ] `HEALTHCHECK` calls the binary's own `healthcheck` subcommand (a decrypting DB read),
      not a bare `curl` to a port that is up before the DB is.
- [ ] Runtime stage contains no shell if using a distroless image; if a shell is present,
      the reason is written down.
- [ ] `.dockerignore` excludes `.git`, `data/`, `*.db`, `prototype/` fixtures, and any
      local env file — so a real bank statement cannot be baked into an image layer.
- [ ] `EXPOSE` matches `CAFF_LISTEN_ADDR`'s default and the healthcheck port.
- [ ] `VOLUME` / working dir matches `CAFF_DATA_DIR` (`/data`).
- [ ] No `apt-get`/`apk` package installed that the binary does not need at run time.

## E. PENDING OWNER — image and registry

- [ ] `PENDING OWNER` — `docker build` succeeds locally on the owner's machine.
- [ ] `PENDING OWNER` — the image runs as non-root: `docker run --rm <img> id` shows a
      non-zero uid.
- [ ] `PENDING OWNER` — no shell (or the documented exception):
      `docker run --rm <img> sh -c true` fails as expected.
- [ ] `PENDING OWNER` — `/healthz` is green inside the container with a real key, and the
      container's `HEALTHCHECK` reports healthy.
- [ ] `PENDING OWNER` — container with a **wrong** key reports unhealthy **and** does not
      create an empty database in the volume. (This is the S2 claim at runtime; it is
      tested in Go during M1, but not in the image.)
- [ ] `PENDING OWNER` — `docker buildx build --platform linux/amd64,linux/arm64` produces
      both architectures, and `docker manifest inspect` shows both.
- [ ] `PENDING OWNER` — image tagged `vX.Y.Z` + `latest` + sha, pushed to the private
      registry, and Coolify can pull it.

## F. PENDING OWNER — Coolify

- [ ] `PENDING OWNER` — application created from the private registry image (not from a
      git build).
- [ ] `PENDING OWNER` — persistent volume mounted at `/data`, owned by the runtime uid.
- [ ] `PENDING OWNER` — environment set: at minimum `CAFF_DATA_DIR`, `CAFF_DB_KEY`,
      `CAFF_BASE_URL`, `CAFF_TRUST_PROXY=true`, SMTP settings, business identity, BSB /
      account / PayID, `CAFF_INVOICE_START`.
- [ ] `PENDING OWNER` — **`CAFF_DB_KEY` is stored in a password manager as well as
      Coolify.** Two independent copies. Losing it is permanent total data loss.
- [ ] `PENDING OWNER` — health check configured to hit `/healthz`, with a start period
      long enough for migrations.
- [ ] `PENDING OWNER` — TLS terminated by the proxy; `CAFF_BASE_URL` matches the public
      https URL, so cookies are `Secure` and CSRF origin checks pass.
- [ ] `PENDING OWNER` — a redeploy with no dropped request (log continuity across the
      rolling update).
- [ ] `PENDING OWNER` — `bootstrap-admin` run once, interactively, with the password on
      stdin. Then confirmed the login page works and no default credential exists.

## G. PENDING OWNER — backups on the real bucket

- [ ] `PENDING OWNER` — StorJ bucket created; credentials minted with access limited to
      that bucket.
- [ ] `PENDING OWNER` — `scripts/backup.sh` run once by hand and the object appears in the
      bucket.
- [ ] `PENDING OWNER` — **the restore drill run against the real object**, not a local
      stand-in: download, unpack to a scratch dir, `healthcheck` with the real key,
      compare row counts, and confirm a wrong key fails closed.
- [ ] `PENDING OWNER` — the backup runs on a schedule (Coolify cron or system cron) and
      the monitor ping is green.
- [ ] `PENDING OWNER` — confirm the script contains **no delete/prune call** (ADR-009).
- [ ] `PENDING OWNER` — decide bucket versioning/object-lock (recommended, since deleting
      is the only operation that can destroy the last copy of a financial record).

## H. PENDING OWNER — email deliverability proof

These are the ones the build agent genuinely cannot do, and the ones that decide whether
invoices arrive. See `docs/runbooks/email-verification.md`.

- [ ] `PENDING OWNER` — SPF/DKIM/DMARC records published and verified with `dig`.
- [ ] `PENDING OWNER` — a real invoice sent to Gmail, Outlook.com and an M365 tenant, with
      the received `Authentication-Results` headers pasted into the runbook, dated,
      showing `spf=pass dkim=pass dmarc=pass` and inbox (not spam) placement.
- [ ] `PENDING OWNER` — a deliberate hard bounce confirmed to be parsed and to mark the
      address.

## I. PENDING OWNER — first-run and cutover

- [ ] `PENDING OWNER` — `CAFF_INVOICE_START` set to **one more than the highest number
      issued by the previous system** (ADR-007). Getting this wrong creates ambiguous
      invoice history.
- [ ] `PENDING OWNER` — first invoice issued, PDF inspected, emailed to self, and
      archived.
- [ ] `PENDING OWNER` — one real statement imported, three lines matched, and the file
      confirmed deleted from the volume (F12.8).
- [ ] `PENDING OWNER` — P&L for the current financial year reviewed against the previous
      system's numbers for the same period.

## What the build agent's handover must contain

In `PROGRESS.md`, at the end of M13:

1. Every item in sections E–I, copied as an unticked checklist with an owner note.
2. A statement of exactly which criteria were **provable locally** and the command/output
   that proved each.
3. A statement of which criteria were **not verifiable here**, and why — never a claim
   that they passed.
