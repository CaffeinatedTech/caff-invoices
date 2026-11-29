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
- [ ] `PENDING OWNER` — `CAFF_SMTP_REPLY_TO` set to a mailbox that is actually read, so a
      customer's reply does not land in a send-only mailbox.
- [ ] `PENDING OWNER` — `CAFF_BOUNCE_IMAP_*` set, and `caff-invoices worker --once` reporting
      `bounces: fetched=N`. Without it the worker warns at startup that a delivery failure
      will not be recorded, which is an honest warning and a real gap.
- [ ] `PENDING OWNER` — a deliberate hard bounce confirmed to be parsed and to mark the
      address (steps in `email-verification.md` §4).

## I. PENDING OWNER — first-run and cutover

- [ ] `PENDING OWNER` — `CAFF_INVOICE_START` set to **one more than the highest number
      issued by the previous system** (ADR-007). Getting this wrong creates ambiguous
      invoice history.
- [ ] `PENDING OWNER` — first invoice issued, PDF inspected, **emailed to self**, and
      archived. The worker must be running for the email to leave the queue:
      `caff-invoices worker` is a second process, and without it a queued invoice sits at
      "queued" for ever — which the invoice page states rather than hiding.
- [ ] `PENDING OWNER` — one real statement imported, three lines matched, and the file
      confirmed deleted from the volume (F12.8).
- [ ] `PENDING OWNER` — P&L for the current financial year reviewed against the previous
      system's numbers for the same period.

## J. The 375 px / 1440 px check

`requirements.md` Q8 and the definition of done both require every user-facing screen to
be checked at 375 px and 1440 px.

**2026-11-27: done for the M2 and M4 screens, in a real browser.** An earlier session
recorded this as impossible for an agent, which was wrong — `chrome-devtools` can set a
device viewport with `emulate` and measure the result with `evaluate_script`. Doing it
found two login-breaking bugs (see PROGRESS.md), so the lesson is that this check is not
a formality.

How to repeat it (works headless, no human needed):

```js
// Set a real device viewport — resize_page does NOT work in this environment.
emulate({ viewport: "375x812x1,mobile,touch" })
evaluate_script(() => ({
  overflow: document.documentElement.scrollWidth > innerWidth,
  small: [...document.querySelectorAll('button,a')]
    .filter(e => { const r = e.getBoundingClientRect(); return (r.width||r.height) && r.height < 44 })
    .map(e => e.textContent.trim().slice(0, 20)),
}))
```

Pass conditions: `overflow === false` and `small` empty on every screen, at both widths.
Do not rely on a screenshot — measuring is what catches the 20 px nav links.

Screens verified so far: `/login`, `/customers`, `/customers/new`, `/customers/{id}`,
`/customers/{id}/edit`, `/vendors`, `/vendors/new`, `/settings`, `/settings/sessions` at
375×812 and 1440×900.

**Status at handover (2026-11-29): every screen checked at 375 and 1440 px in a real
Chromium, measured rather than eyeballed.**

- [x] M2 — `/login`, `/settings`, `/settings/sessions`, enrolment and recovery pages.
- [x] M4 — `/customers` list/new/detail/edit, `/vendors` list/new.
- [x] M5 — invoice editor, detail, list; `smallTapTargets: 0` after the input floor fix.
- [x] M6/M7 — invoice Document section, email preview, suppression list.
- [x] M8 — invoice Payments panel, `/payments` list (amount column visible at 375 px).
- [x] M9 — `/statements`, `/statements/match`, `/statements/accounts`.
- [x] M10 — `/expenses`, the expense form with a receipt, `/receipts/{key}`.
- [x] M11 — `/reports` at 375 and 1440 px; `overflow: false`, and the print rules verified
      by promoting them to `all` and reading computed styles (a print sheet cannot be seen
      in a screenshot — see `scripts/css-check.py`).
- [x] M12 — `/recurring`, `/recurring/new`, the generated invoice's page with its
      "issued but not emailed" banner. Two real defects came out of this pass: every link
      inside a paragraph measured 32 px (now `inline-block` with an explicit 44 px floor),
      and the held list printed `$0.00` for a real invoice.

The 768 px width was checked at M13 as well (Q8 names three widths): `/reports`,
`/invoices/{id}` and `/statements/match` all report `overflow: false` at 768×1024. The only
sub-44 px targets at 768 are nav and in-prose links, which is the documented exemption above
the 640 px breakpoint (a mouse does not need a thumb target, and forcing 44 px there spaces
out prose for no benefit).

How to check, rather than "look at it":

1. A 375 px viewport in the browser's device toolbar, on a real device if available.
2. No horizontal scroll on the page body (a wide table scrolls inside its own
   `overflow-x-auto` container, which is intended and different).
3. Every tap target at least 44×44 px.
4. Every form field usable one-thumbed, and the submit button reachable without
   scrolling past a footer.
5. At 1440 px the content stays readable rather than stretching to full width (the shell
   caps at `max-w-3xl` for exactly this).

## What the build agent's handover must contain

In `PROGRESS.md`, at the end of M13:

1. Every item in sections E–I, copied as an unticked checklist with an owner note.
2. A statement of exactly which criteria were **provable locally** and the command/output
   that proved each.
3. A statement of which criteria were **not verifiable here**, and why — never a claim
   that they passed.

## D2. Verified-by-inspection findings from the M0 review (2026-11-27)

Recorded so the owner does not re-derive them, and so nothing here reads as tested.

- **Both base-image digests are multi-arch index digests** (queried via the registry API
  with an OCI accept header, not inferred): `golang:1.27.4-bookworm@sha256:ce59b414…`
  and `distroless/static-debian12:nonroot@sha256:afa5c872…` each return
  `application/vnd.oci.image.index.v1+json` listing `linux/amd64` and `linux/arm64`.
  So the `buildx --platform linux/amd64,linux/arm64` path in § E is not blocked by the
  pinning.
- **Both Tailwind checksums in the Dockerfile match upstream.** Downloaded
  `tailwindcss-linux-x64` and `tailwindcss-linux-arm64` from the v4.3.5 release and hashed
  them: `e47695ce…` and `ffcd0d21…` as written. A wrong sum fails the build rather than
  shipping a swapped binary.
- **The runtime image embeds its own timezone database** (`import _ "time/tzdata"`), so
  `Australia/Sydney` resolves without `/usr/share/zoneinfo` and without `TZ`. Verified in
  the built binary. This is load-bearing for FY boundaries and `overdue`.
- **CA roots are still an assumption.** A TLS send from `distroless/static-debian12` has
  not been attempted; it is the § H proof, not something to take on trust.
- **`/data` must be a named volume or a pre-chowned host directory.** A bind mount of a
  root-owned directory discards the image's `chown 65532` and the app cannot create its
  database. This is the § F item, restated because it is the likeliest first-run failure.
- **State that the image has never been built.** Neither `docker build` nor `buildx` was
  run here; § E items 1–7 remain untouched.
