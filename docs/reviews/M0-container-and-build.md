I have enough evidence to write the report. Producing the artifact now (no write tool available in this session, so the full document is my final response; it must be persisted to the stated path).

# Review — M0 container and build deliverables

- Reviewer: adversarial review subagent (M0 slice: container + build)
- Date: not recorded here — see the M0 entry in `PROGRESS.md`
- Scope: `Dockerfile`, `.dockerignore`, `Makefile`, `go.mod`, `README.md`, `web/static/README.md`, cross-checked against `internal/config/config.go`, `cmd/caff-invoices/{main,healthcheck,serve}.go`, `web/embed.go`, `web/input.css`, `docs/runbooks/deployment.md` § D/E/F, `docs/decisions/README.md` ADR-001/ADR-002, `docs/requirements.md` F12.5–F12.8, S12, Q6, Q8, `PLAN.md` M0.
- Verdict: **PASS WITH FIXES**

**Every Docker/registry/deploy claim below is inspection-only.** No daemon was available and none was invoked. Nothing in this report is "verified" in the sense of executed; `PASS (inspection)` means the file says the right thing, `NOT-VERIFIABLE` means the answer lives in an upstream registry or an unrun binary. Per `PLAN.md` ("Docker is written but NOT executed in this plan"), no Docker-dependent criterion is marked passed anywhere in this document.

## Checklist D, item by item

| # | Item (deployment.md § D) | Evidence I relied on | Result |
|---|---|---|---|
| 1 | `USER` is a non-root uid/gid | `Dockerfile`: `USER 65532:65532`, after both `COPY`s | PASS (inspection) |
| 2 | Base images pinned (tag + digest preferred) | `FROM golang:1.27.4-bookworm@sha256:ce59…`, `FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5…` | PASS (inspection) for *form*; digest identity and architecture class NOT-VERIFIABLE → F1 |
| 3 | No secret copied in, in a build arg, or in a layer | Only two `ARG`s (`TAILWIND_VERSION`, `VERSION`); `ENV` carries `CAFF_DATA_DIR` and `CAFF_LISTEN_ADDR` only; `.dockerignore` drops `.env`, `.env.*`, `*.pem`, `*.key`, `secrets/` | PASS (inspection) |
| 4 | Build stage sets `CGO_ENABLED=0` | `RUN CGO_ENABLED=0 GOOS=linux go build -trimpath …` | PASS (inspection) |
| 5 | `HEALTHCHECK` calls the binary's own `healthcheck` | `HEALTHCHECK … CMD ["/caff-invoices", "healthcheck"]`; `cmd/caff-invoices/healthcheck.go` loads config and calls `health.Checker` (currently `health.NotConfigured{}`) | PASS (inspection) for the *form*; green/red behaviour NOT-VERIFIABLE, and red by design at M0 |
| 6 | No shell in the runtime image | `distroless/static-debian12:nonroot`; `ENTRYPOINT`/`CMD`/`HEALTHCHECK` are all exec-form, so no `sh -c` is needed | PASS (inspection) |
| 7 | `.dockerignore` excludes `.git`, `data/`, `*.db`, `prototype/`, local env | `.git`, `.gitignore`, `.github`; `data/`; `*.db`, `*.db-wal`, `*.db-shm`, `backups/`; `prototype/`; `.env`, `.env.*` | PASS (inspection) |
| 8 | `EXPOSE` matches the default listen addr / healthcheck port | `EXPOSE 8080`; `defaultListenAddr = ":8080"` in `config.go`; the healthcheck probes no port at all (it is a DB read, F12.3) | PASS (inspection) with note — there is no healthcheck port to match |
| 9 | `VOLUME` / workdir matches `CAFF_DATA_DIR` (`/data`) | `ENV CAFF_DATA_DIR=/data`, `VOLUME ["/data"]`, `COPY --chown=65532:65532 /out/data /data`, `WORKDIR /` | PASS (inspection) with note — `WORKDIR /` is inert because every path the app uses is absolute (`cfg.DataDir`, `/caff-invoices`); mounting ownership is a separate risk, F8 |
| 10 | No `apt-get`/`apk` package the binary does not need at run time | Runtime stage has **zero** `RUN` lines; the only downloaded artefact is the Tailwind CLI in the *build* stage | PASS (inspection) |

## Ordering next to the task's harder questions

| Question | Answer | Result |
|---|---|---|
| Is `curl` in `golang:*-bookworm`? | Yes, by inheritance: the official `golang` image is built `FROM buildpack-deps:<suite>-scm`, and the `-scm` variant installs `curl` (plus git/mercurial/svn/openssh-client). `dpkg` and `sha256sum` are also present (Debian base) | PASS (inspection, upstream fact) — not executed. No `--retry`, so a single network hiccup fails the build |
| Are the two Tailwind `sum=` values plausible? | Format is right (`echo "<sum>  <path>" \| sha256sum -c -`, two spaces, so a mismatch fails the build rather than shipping a swapped binary). Values themselves are literals I cannot recompute offline | NOT-VERIFIABLE → F10. Note the safety property: `TAILWIND_VERSION` is an `ARG`, but the sums are pinned to one version, so overriding the ARG without new sums *fails the build* — that is a feature, not a bug |
| Does `/out` exist before `go build -o /out/caff-invoices`? | The explicit `mkdir -p /out/data` runs **after** the build; the build therefore relies on `cmd/go` creating the target's parent directory | NOT-VERIFIABLE (Go's builder does create it, but this is not a documented contract) → F15. Zero-cost fix: move `mkdir -p /out/data` above the build |
| Dependency layer once M1 adds a `go.sum` | `COPY go.mod ./` is correct **today** (no `require` block, no `go.sum`, so `go mod download` is a no-op) and the comment is factually right that `COPY go.mod go.sum ./` would fail now. The overnight hazard is that nothing forces M1 to change the line, and the exact failure mode (hard `missing go.sum entry` error vs a silent no-op layer) is not determinable offline | NOT-VERIFIABLE → F4 |
| Does `COPY . .` minus `.dockerignore` drop anything the build needs? | Nothing the compiler needs. Full enumeration of paths the build touches: `go.mod`, `cmd/**`, `internal/**`, `web/templates/*.html`, `web/static/*`, `web/input.css`, plus `web/embed.go`'s `//go:embed static` (whole directory). Every one survives. The one casualty is `web/static/README.md`, which the *whole-directory* embed would otherwise pick up | PASS for compilation; FAIL for binary-content parity → F3 |
| `HEALTHCHECK` as non-root against a DB that does not exist | `health.NotConfigured{}` returns an error → `unhealthy: …` → exit 1. No write, no directory creation, so a read-only rootfs is fine. Per the Dockerfile comment, M0 is deliberately, permanently unhealthy | PASS (inspection) — red by design |
| `/data` ownership shadowed by a mounted volume | `chown 65532:65532 /out/data` + `COPY --chown` is inherited by a **fresh named volume** (Docker populates it from the image, preserving uid/gid). A **bind mount** or an orchestrator that pre-creates the dir as root discards it, and `serve` then fails at `os.MkdirAll(cfg.DataDir, 0o700)` (`cmd/caff-invoices/serve.go`) | PASS for `docker run -v caff-data:/data` as written in the README; risk recorded as F8 — and already a PENDING OWNER item in deployment.md § F |

Pinning both tag and digest (question 3) is correct usage: when a digest is present it is authoritative and the tag is documentary, so an upstream tag move cannot change the compiler under you. The one thing pinning a *single* digest costs you is architecture coverage — see F1.

`README.md`/`docs/` exclusion is safe: nothing in `cmd/`, `internal/`, `web/` reads a `.md` at build or run time (checked every `//go:embed` and every `os.ReadFile`-class call under those trees). Excluding `.git` cannot break `-ldflags` versioning today because versioning is `ARG VERSION=dev` → `-X main.version=${VERSION}`, and `var version = "dev"` exists at `cmd/caff-invoices/main.go:20`, so the flag always lands. The consequence to note is the inverse: **there is no `git describe` path and cannot be one** without adding `.git` to the context — deliberate, and worth one line in a comment if someone later wants real versions.

## Claims I checked independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| Q6 (`requirements.md:498-499`) | `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` all clean, offline | `make check: fmt-check vet test`; `fmt-check` is literally `gofmt -l .`; `test` is `go test ./...` with no network-touching test in the tree (only `httptest`; no `http.Get`/`net.Dial`/`exec.Command` in any `_test.go`) | PARTIAL — `go build` is absent → F5 |
| S12 (`requirements.md:483-485`) | Dependencies minimised, exact pins, one-line justification, `govulncheck` in CI and clean | `go.mod` has a module path and a `go` line and nothing else; no `require`, no `go.sum`; no CI configuration anywhere in the tree and no `vuln` target in the Makefile | PASS for minimisation, FAIL/absent for the CI clause → F6 |
| F12.6 | One image, private registry, non-root, read-only rootfs where practical, state on `/data` | Non-root and `/data` hold; nothing in the image requires a writable root (`temp_store=memory` per ADR-002, no temp writes at M0) | PASS (inspection) |
| F12.3 | Healthcheck is a decrypting DB read, not a port probe | `HEALTHCHECK` → `healthcheck` subcommand → `config.Load` (catches a wrong/missing key) → `health.Checker` | PASS (inspection) |
| ADR-002 | No CGO, no libc, cross-build both arches | `CGO_ENABLED=0`; distroless static base; the Tailwind step has explicit `amd64`/`arm64` branches | PASS (inspection) — but the arm64 branch is dead if F1 is real |
| ADR-001 | Tailwind standalone CLI at build time, no Node | `RUN tailwindcss -i web/input.css -o web/static/app.css --minify` in the build stage; runtime has no Node | PASS (inspection). Also consistent: `web/input.css` uses v4 syntax (`@import "tailwindcss"`, `@source`) and the pinned CLI is `v4.3.5` — a v3 pin would fail on that file. Good |
| README env table vs `config.go` | Every variable, correct required/optional marker, no extras, no omissions | Enumerated all 26 `env*` constants: DATA_DIR, DB_KEY, LISTEN_ADDR, BASE_URL, TRUST_PROXY, SESSION_TTL, SMTP_{HOST,PORT,USER,PASS,FROM,ENVELOPE_FROM}, BOUNCE_IMAP_{HOST,PORT,USER,PASS,MAILBOX}, BUSINESS_{NAME,ABN,ADDRESS,EMAIL,PHONE}, BSB, ACCOUNT_NO, ACCOUNT_NAME, PAYID, INVOICE_TEMPLATE, INVOICE_START, GST_REGISTERED, TURNSTILE_{SITE_KEY,SECRET}, DISABLE_2FA. All present once, all with the right marker, no extras (`CAFF_BACKUP_*` is explicitly not an app variable) | PASS — one under-documented rule → F14 |
| Q8 / 375 px | usable on a phone | CSS is generated at build time in both `make css` and the image; no responsive claim testable from these files | NOT-VERIFIABLE here (M0 has one placeholder page) |

## Findings

### F1 — Base-image digests may be single-architecture, which would break the documented multi-arch build [P1]
- Requirement: F12.6 + deployment.md § E ("`buildx build --platform linux/amd64,linux/arm64` produces both architectures") + ADR-002 reversibility item (e).
- Evidence: `Dockerfile` pins `golang:1.27.4-bookworm@sha256:ce59…` and `gcr.io/distroless/static-debian12:nonroot@sha256:afa5…`. The Tailwind step carries an `arm64` case (`arm64) asset=tailwindcss-linux-arm64; sum=ffcd…`), and the Go build is explicitly `GOOS=linux` + `CGO_ENABLED=0`, so multi-arch is clearly intended. If either digest is a **manifest** digest (per-arch) rather than an **index/manifest-list** digest, `docker buildx build --platform linux/amd64,linux/arm64` fails with `no matching manifest for linux/arm64` at the `FROM` line, before any of the stage's own logic runs — and the arm64 Tailwind branch becomes unreachable.
- Observed: cannot distinguish index from manifest offline. This is not a claim that it is wrong; it is a claim that the two facts cannot both be assumed.
- Expected: index digests, or `FROM --platform=$TARGETPLATFORM` with per-arch digests, so the E checklist item is satisfiable.
- Suggested direction: owner runs `docker buildx imagetools inspect <ref>@sha256:…` once for both images and records the `MediaType` in `PROGRESS.md`/the deployment runbook. If either is a manifest, switch to the index digest.

### F2 — The README's `docker run` example cannot start a container [P1]
- Requirement: README "Container"; deployment.md § F env list; F12.1 (fail fast naming the variable).
- Evidence: the example passes only `CAFF_DB_KEY`. `config.LoadFrom` requires, with no default: `CAFF_DATA_DIR` (satisfied by the image `ENV`), `CAFF_BASE_URL` (`l.required(envBaseURL)`), `CAFF_BUSINESS_NAME/ABN/ADDRESS/EMAIL/PHONE` (`business()` → five `required`), `CAFF_BSB`, `CAFF_ACCOUNT_NO`, `CAFF_ACCOUNT_NAME` (`bank()` → three `required`). `ENTRYPOINT`/`CMD` is `serve`, which loads config first and exits 1 on error.
- Observed (by inspection): the documented command produces a container that exits immediately with a list of "required but not set" errors, and the `HEALTHCHECK` can never pass.
- Expected: the copy-paste example runs, or it says plainly which variables it is omitting.
- Suggested direction: extend the block with the minimum set already listed in deployment.md § F (BASE_URL, the five business values, BSB/account/name), or replace it with `--env-file .env` plus a pointer. It fails closed, so nothing unsafe happens — but an operator-facing snippet that cannot succeed is how first-run improvisation starts.

### F3 — `.dockerignore`'s `*.md` silently removes a file that `//go:embed static` embeds, so the image's binary serves a different `/static/` tree than the tested one [P2]
- Evidence: `web/embed.go:24` is `//go:embed static` — the whole directory, not a pattern. `.dockerignore` contains `*.md`, which (Docker treats slash-free patterns as matching at any depth) excludes `web/static/README.md` from the context, so the file is absent from the build stage and not embedded. Locally, `make build`/`go test` embed it, and `GET /static/README.md` is served (the handler is `http.FileServerFS`, `internal/web/server.go:68`, with no extension allow-list); in the image it 404s.
- Reproduction: `go run ./cmd/caff-invoices serve` (with config set) then `curl -i localhost:8080/static/README.md` → 200 with the htmx provenance table. In the image, 404 — by inspection, not executed.
- Why it matters: "the binary under test" and "the binary that ships" differ in content, and no test catches it (`TestStaticAssetsAreServed` only checks `htmx.min.js` and `app.css`). It is also the exact class of drift that later becomes "why does the container not serve the thing I see locally".
- Suggested direction: one line — `!web/static/README.md` after the `*.md` rule. (Alternative, also one line: narrow the embed to `//go:embed static/*.js static/*.css`, which additionally stops any future stray file under `web/static/` from being published.)

### F4 — The M1 dependency-layer edit is documented but unenforced [P2]
- Evidence: `Dockerfile` — `COPY go.mod ./` then `RUN go mod download`, with a comment that `go.sum` "joins it in M1". Correct today (`go.mod` has no `require`). Once M1 adds a dependency, either the `COPY` line grows `go.sum`, or `go mod download` runs without it.
- Observed: nothing in the repo forces that edit — no CI, no test, no Makefile target building the image. The failure surfaces as a failed or a silently-unhelpful build the first time someone builds after adding a dependency.
- Not determinable offline: whether it is a hard `missing go.sum entry` error or a cached-but-useless layer. Both need the same one-token fix, so the ambiguity does not change the action.
- Suggested direction: add the M1 checklist item before the dependency lands ("Dockerfile: `COPY go.mod go.sum ./`; rebuild and confirm the layer caches"), and give `make check` a `docker build` sibling target once a daemon exists.

### F5 — `make check` does not cover `go build ./...`, which Q6 names explicitly [P2]
- Requirement: `requirements.md:498-499` — "`go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean, offline".
- Evidence: `Makefile` — `check: fmt-check vet test`. `build` exists but is not a dependency of `check`.
- Honest severity: what it misses in practice is small, because `go test ./...` compiles every package including `package main`, so a type or syntax break still fails. What it does not express is the *documented* command set, and `make check` is described in the README as "everything CI must pass" — so a reader is entitled to believe Q6 is wired up.
- Suggested direction: `check: fmt-check vet build test`. One word.

### F6 — S12's `govulncheck`-in-CI clause has nowhere to run [P2]
- Requirement: S12 — "`govulncheck` is run in CI and clean."
- Evidence: no `.github/`, no CI file, and no `vuln`/`govulncheck` target in the `Makefile` (`.github` is even excluded by `.dockerignore`, though it does not exist). `PLAN.md:609` defers "`govulncheck` clean" to M13, which is reasonable — but then there is still no CI to run it in.
- Suggested direction: a `vuln:` target now (`govulncheck ./...` with a pinned version documented) so the command exists in one place; the CI decision itself is a M13/owner item. Report-only at M0.

### F7 — The runtime image's timezone data and CA roots are inherited assumptions, and two later milestones depend on them [P2]
- Evidence: the runtime stage is `distroless/static-debian12:nonroot` with no `RUN` lines, no `TZ`, and no vendored zoneinfo. Two forward dependencies are load-bearing: FY boundaries and `overdue` need `time.LoadLocation("Australia/Sydney")` (M11/M5), and SMTP to Stalwart over TLS needs CA roots (M7).
- Observed: whether `static-debian12` ships `/usr/share/zoneinfo` and `/etc/ssl/certs` is an upstream fact I cannot check here. If zoneinfo is absent, `time.LoadLocation` fails *only in the container*, which is the worst possible place to discover it.
- Suggested direction: `import _ "time/tzdata"` in `cmd/caff-invoices/main.go` — stdlib, no CGO, ~450 KB, removes the base image from the equation entirely (and honours ADR-002's "no libc/no external state"). Verify the CA bundle at M7 with a real send, or accept and record it.

### F8 — `/data` ownership survives a named volume but not a bind mount [P2]
- Evidence: `RUN mkdir -p /out/data && chown 65532:65532 /out/data` + `COPY --from=build --chown=65532:65532 /out/data /data`, then `VOLUME ["/data"]`. Fresh named volumes inherit the image layer's uid/gid, so the README's `-v caff-data:/data` works. A bind mount, or a Coolify volume provisioned outside the image, does not — `serve` then fails at `os.MkdirAll(cfg.DataDir, 0o700)` (`serve.go`) or later at DB creation, as uid 65532 with no write access.
- Suggested direction: no image change; already a PENDING OWNER item in deployment.md § F ("persistent volume mounted at `/data`, owned by the runtime uid"). Make sure the handover says *named volume or pre-chowned host dir*, not just "mount a volume".

### F9 — The Dockerfile frontend is pinned to a moving tag, which contradicts the file's own rationale [P2]
- Evidence: line 1 is `# syntax=docker/dockerfile:1`. The stage comment argues that "a moving tag would make the image non-reproducible and let a compromised tag upstream change the compiler out from under us". `docker/dockerfile` is not a Docker Official Image, so it does not get the official-image checksum verification either.
- Suggested direction: pin the frontend by digest, or add half a sentence saying the frontend is deliberately floating because nothing here uses a feature newer than `dockerfile:1.7` and the risk is accepted. Silence is the only bad option, since the file asserts the opposite principle two lines later.

### F10 — Three checksum values are unverifiable offline and must be confirmed once by the owner [P2]
- Evidence: `Dockerfile` — `sum=e47695ce…` (x64), `sum=ffcd0d21…` (arm64); `web/static/README.md` — htmx `d6fdc75f…` and the version pin `2.0.11`.
- Observed: the *design* is right — a wrong or swapped asset fails `sha256sum -c -` rather than shipping, and the htmx blob is pinned by version + hash with the `next` dist-tag trap called out. The values themselves are facts about releases I cannot reach.
- Suggested direction: one owner command per value (`curl -fsSL <url>/sha256sums.txt | grep <asset>`) recorded in the runbook, once. Until then, deployment.md § E's "build succeeds" is the only thing that can prove them.

### F11 — Vendored htmx has a documented licence but no vendored notice [P2]
- Evidence: `web/static/README.md` records "Licence | BSD 2-Clause" and the exact npm tarball, but there is no `web/static/htmx.LICENSE` (or any notice file) in the tree, and the licence is only named in a `.md` that `.dockerignore` strips from the image (F3). BSD-2-Clause requires retaining the copyright notice on redistribution.
- Observed: whether the minified file retains its banner header could not be checked — reading `web/static/htmx.min.js` is prohibited in this review (minified blob). So the finding is conditional on that.
- Suggested direction: add `web/static/htmx.LICENSE` with the upstream notice (a few lines), independent of whether the banner survives minification.

### F12 — The patch-level `go` directive is offline-hostile [P2]
- Evidence: `go.mod` — `go 1.27.4`. A patch-level `go` directive is a *minimum toolchain* requirement: a developer or CI box with 1.27.0–1.27.3 makes `cmd/go` acquire a newer toolchain, over the network, on the first `go build`/`go test`. That undercuts the README's and Makefile's "offline by design" promise. Inside the image this is fine — the base is exactly `golang:1.27.4` and official Go images set `GOTOOLCHAIN=local`, so a mismatch fails loudly rather than downloading.
- Suggested direction: `go 1.27` in `go.mod` (keep the image pinned at `1.27.4`), or add a `toolchain go1.27.4` line only if a specific patch is genuinely required.

### F13 — `make css` uses an unpinned local Tailwind; the image pins `v4.3.5` [P2]
- Evidence: `Makefile` — `TAILWIND ?= tailwindcss`, no version check; `Dockerfile` — `ARG TAILWIND_VERSION=v4.3.5`. `web/static/README.md` says "Rebuild with `make css`" for a committed artifact, so the committed `app.css` has two possible provenances and `make css` can produce a diff the image would never produce (or vice versa, if the build's copy differs — the image rebuilds it at build time, so the shipped CSS and the committed CSS are already allowed to diverge).
- Suggested direction: note the pinned version next to the `css` target (`# requires tailwindcss v4.3.5`) and, in `web/static/README.md`, say that the *image's* CSS is authoritative. Cheap; no tooling.

### F14 — README's `CAFF_INVOICE_TEMPLATE` row omits that `{seq}` is mandatory [P2]
- Evidence: README says "default `INV-{year}-{seq}`; only those two placeholders". `config.go` `invoiceTemplate()` additionally fails when `{seq}` is absent ("must contain the {seq} placeholder"). So `CAFF_INVOICE_TEMPLATE=INV-{year}` is a startup error the table says is legal.
- Suggested direction: "; `{seq}` is mandatory (`{year}` optional)". Fails fast and names the variable, so this is documentation accuracy only.

### F15 — `/out` is created only implicitly by `go build -o` [P2]
- Evidence: the `RUN mkdir -p /out/data && chown …` step runs *after* `RUN … go build -o /out/caff-invoices …`, so the build depends on `cmd/go` creating the target's parent directory (it does, in practice, but this is not a documented contract and I cannot run it here to confirm the behaviour of 1.27.4).
- Suggested direction: move `mkdir -p /out/data && chown 65532:65532 /out/data` above the `go build`. Free, removes the only unexplained precondition in the build stage.

## Attacks I attempted and could NOT land

- **Bake a secret into a layer.** Walked every `ARG`/`ENV`/`COPY` in the Dockerfile, plus `.dockerignore`: no secret-shaped value, no `.env`/key/pem path survives the ignore rules, `CAFF_DB_KEY` never appears outside comments and `config.go` validation. Could not land.
- **Get a real bank fixture into the image.** `prototype/` is excluded as a whole by `.dockerignore`; `*.db*`, `data/` and `backups/` likewise. Could not land. (Per instructions I did not open `prototype/`.)
- **Make an ignored file break the build.** Enumerated every path the Go build and both `//go:embed` directives touch (`go.mod`; `cmd/**`; `internal/**`; `web/templates/layout.html`; `web/templates/pages/*.html`; the whole `web/static` dir; `web/input.css`) and matched each against the ignore rules. Only `web/static/README.md` is collateral, and only as embedded *content*, not as a compile input (F3). Could not break the build.
- **Break `-ldflags` versioning via the `.git` exclusion.** `-X main.version=${VERSION}` targets `var version = "dev"` at `cmd/caff-invoices/main.go:20`, which exists; no `git describe` anywhere. A silently empty version is not reachable today (F-adjacent note only: it can never become git-derived without adding `.git` to the context).
- **Make `go mod download` need the network today.** `go.mod` has no `require` and no `go.sum` exists, so there is nothing to fetch and nothing to verify. Could not land; the M1 variant is F4.
- **Find an env-var drift between README and `config.go`.** Enumerated all 26 `env*` constants and matched each row, marker included. All present, no extras, no omissions — only the `{seq}` rule is under-documented (F14). Could not land a wrong marker.
- **Show `make test` reaching the network.** Grepped every `_test.go` for `http.Get`, `net.Dial`, `exec.Command`, `127.0.0.1`/`localhost` dialling and `time.Sleep`-based polling: the only hits are `httptest` recorders and a `BaseURL: "http://localhost:8080"` config value that is never dialled. No SMTP, no fixtures fetch. Could not land.
- **Show `make check` passing on an unbuildable tree.** Attempted via "`go build` is not in `check`": it does not land as a compile gap, because `go test ./...` builds every package including `main`. It lands only as a spec/contract mismatch (F5).
- **Get `EXPOSE` and the listen address out of step.** `EXPOSE 8080`, image `ENV CAFF_LISTEN_ADDR=:8080`, `defaultListenAddr = ":8080"`. Could not land.
- **Find an unnecessary run-time package.** The runtime stage has no `RUN` at all. Could not land.

## Notes / observations (not defects)

- `HEALTHCHECK --start-period=10s --retries=3 --interval=30s` means a cold container can take ~100 s to report healthy (three successes are not required to flip state, but the schedule is coarse). Coolify's own `/healthz` probe with a start period long enough for migrations is already a PENDING OWNER item (deployment.md § F); this image's `HEALTHCHECK` is a secondary signal.
- `CMD ["serve"]` + `ENTRYPOINT ["/caff-invoices"]` means `docker run <img> healthcheck` and `docker run <img> version` work unchanged — useful for the § E checklist items and for the F12.4 "worker as a second application, same image" decision.
- No `STOPSIGNAL` is set, so Docker sends `SIGTERM`, which `main.go` already traps via `signal.NotifyContext(os.Interrupt, syscall.SIGTERM)`. F12.7's shutdown path is therefore wired to the default. Correct, and worth keeping that way.
- If the root filesystem is later run read-only (F12.6 "where practical"), nothing at M0 needs `/tmp` (ADR-002 pins `temp_store=memory`). M7/M9 must not introduce `os.CreateTemp("")` for uploads without a writable location; route staging through `CAFF_DATA_DIR` instead.
- `go.mod` having no `require` block *is* the correct state under S12 (stdlib-first), and the rule for the next dependency is already written down in AGENTS.md § Non-negotiables 11: one-line justification ("stdlib cannot do X") plus an exact pinned tag. ADR-002 already names the first two (`ncruces/go-sqlite3` v0.38.1 + `vfs/adiantum`) with a justification — so M1's `go.sum` and the F4 Dockerfile edit arrive together.
- `web/static/README.md`'s htmx table (`2.0.11`, npm tarball, SHA-256, "the `next` tag is 4.x") is exactly the right form for a vendored JS dependency. Its only gap is the licence file (F11).

## Must be handed to the owner, unverified

Nothing here was executed. The following are `PENDING OWNER` and remain unproven by this review:

1. `docker build` succeeds at all (deployment.md § E, item 1) — F1, F10, F15 are the items most likely to fail it.
2. Both base-image digests are **index** digests, i.e. `buildx --platform linux/amd64,linux/arm64` produces both architectures and `docker manifest inspect` shows both (§ E) — F1.
3. Image runs as non-zero uid; `docker run --rm <img> sh -c true` fails (§ E).
4. `/healthz` green inside the container with a real key and `HEALTHCHECK` healthy; wrong key → unhealthy **and** no empty database created (§ E, the S2 runtime claim).
5. Named-volume vs bind-mount ownership of `/data` (§ F) — F8.
6. Tag `vX.Y.Z` + `latest` + sha pushed to the private registry, and Coolify can pull it (§ E).
7. Tailwind `sum=` values and the htmx SHA-256 (F10); `curl` presence in the pinned base (inspection-only claim).
8. `time.LoadLocation("Australia/Sydney")` and the CA bundle inside `distroless/static-debian12:nonroot` (F7) — cheap to de-risk with `import _ "time/tzdata"`.

**Blocks M1?** Nothing in this slice blocks M1 from starting. Two items must be discharged before M1's first build with a dependency, and both are one-line edits already identified: the Dockerfile dependency layer (`COPY go.mod go.sum ./`, F4) and the `.dockerignore`/embed divergence (F3, optional but free). F1 and F2 should be closed in the same pass, because both are cheap now and expensive to discover at the first real `docker build` — F1 in particular decides whether the arm64 half of the documented deploy path exists at all.

## Resolution (appended by the orchestrator)

| Finding | Resolution |
|---|---|
| — | — || Finding | Resolution |
|---|---|
| F1 (digests may be single-arch) | **Not a defect — investigated and disproved.** Queried both registries directly with an OCI accept header. `golang:1.27.4-bookworm@sha256:ce59b414…` returns `application/vnd.oci.image.index.v1+json` listing `linux/amd64` and `linux/arm64` (and others); `distroless/static-debian12:nonroot@sha256:afa5c872…` returns `application/vnd.oci.image.index.v1+json` listing `linux/amd64` and `linux/arm64`. Both are index digests, so the multi-arch build path is intact. Recorded as evidence, not as a claim that `buildx` was run. |
| F2 (README `docker run` cannot start) | **Fixed.** README now uses `--env-file ./caff.env`, states plainly that eleven variables are required and that a `-e CAFF_DB_KEY`-only snippet exits immediately, and warns that a bind mount of a root-owned directory discards `/data` ownership (also F8). |
| F3 (`.md` exclusion changes embedded `/static/`) | **Fixed at the root, not patched at the symptom.** `web/embed.go` now embeds `static/*.js static/*.css` instead of the whole directory, so `web/static/README.md` is no longer published at all — locally or in the image — and the deliverable and the tested binary agree. New test `TestStaticMigrationDocIsNotPublished` fails if the embed is widened again. |
| F4 (M1 dependency layer unenforced) | **Fixed.** The Dockerfile now reads `COPY go.mod go.sum ./`; M1 landed `go.sum` in the same session, so the line is correct now rather than prospectively. |
| F5 (`make check` omits `go build`) | **Fixed.** `check: fmt-check vet build test`, with a comment citing Q6. |
| F6 (`govulncheck` has no home) | **Partially accepted.** Added a `vuln:` Makefile target so the command has one home. A real CI pipeline is an owner/M13 decision and is recorded as such in the target's comment; no CI exists and none is claimed. |
| F7 (tzdata / CA roots in distroless) | **Fixed for tzdata, deferred for CA.** `cmd/caff-invoices/main.go` now imports `_ "time/tzdata"` (stdlib, no CGO); verified the built binary contains `TZif` and `Australia/Sydney` and that `LoadLocation("Australia/Sydney")` resolves. This matters because FY boundaries (M11) and `overdue` (M5) are Australia/Sydney-specific and a failure only in the container is the worst case. CA roots are M7's proof (a real TLS send) and are already `PENDING OWNER` in deployment.md § H. |
| F8 (`/data` bind mounts) | **Recorded.** README and the Dockerfile comment now say named volume or pre-chowned host dir; deployment.md § F already lists it as `PENDING OWNER`. |
| F9 (floating `# syntax=` frontend) | **Accepted with reason.** The frontend is not pinned by digest. Nothing here uses a BuildKit feature newer than `dockerfile:1.7`, and a frontend digest must be re-verified whenever the builder on the owner's host changes, so pinning it creates a maintenance trap for a file whose only exotic feature is `COPY --chown`. Recorded here rather than silently contradicting the file's own pinning rationale. |
| F10 (checksums unverifiable) | **Discharged — both Tailwind sums verified against upstream.** Downloaded `tailwindcss-linux-x64` and `tailwindcss-linux-arm64` from the v4.3.5 release and hashed them: `e47695ce…` and `ffcd0d21…`, both matching the Dockerfile exactly. The vendored htmx SHA-256 was already verified against the committed file. |
| F11 (no vendored licence) | **Fixed.** `web/static/htmx.LICENSE` added with the BSD-2-Clause text and the pin. It is excluded from the embed (which is narrowed to `*.js`/`*.css`), so it is a source-distribution notice, not a served asset. |
| F12 (patch-level `go` directive) | **Fixed.** `go.mod` is `go 1.27`; the image still pins the `golang:1.27.4` toolchain, so the patch level is enforced where it matters without making an offline build try to fetch a toolchain. |
| F13 (`make css` unpinned) | **Fixed as documentation.** The `css` target now names the pinned version (`# requires tailwindcss v4.3.5, as pinned in the Dockerfile`) and `web/static/README.md` states that the image's CSS is authoritative. No functional risk either way: the image always rebuilds CSS from source, so it cannot ship stale styling, and the committed file was verified byte-identical to a fresh v4.3.5 build. |
| F14 (`{seq}` mandatory undocumented) | **Fixed.** README env table now says `{seq}` is mandatory and `{year}` optional. |
| F15 (`/out` created implicitly) | **Fixed.** `mkdir -p /out/data && chown 65532:65532 /out/data` now runs before the build. |
