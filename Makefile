# caff-invoices — build targets.
#
# `make test` and `make vet` must work offline. The Tailwind CLI is only needed
# by `make css`; the generated web/static/app.css is committed, so a clone
# builds and runs without it.

BINARY  := caff-invoices
CMD     := ./cmd/caff-invoices
VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

TAILWIND ?= tailwindcss

.PHONY: build test vet fmt fmt-check css run dev dev-sops dev-sops-worker clean check vuln log-redaction at-rest restore-drill

## build: compile the single binary
build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) $(CMD)

## test: run the whole test suite offline
test:
	go test ./...

## vet: go vet across all packages
vet:
	go vet ./...

## fmt: rewrite files with gofmt
fmt:
	gofmt -w .

## fmt-check: fail if any file is not gofmt-clean
fmt-check:
	@out="$$(gofmt -l .)"; \
	if [ -n "$$out" ]; then echo "not gofmt-clean:"; echo "$$out"; exit 1; fi

## css: rebuild web/static/app.css from web/input.css
##   requires tailwindcss v4.3.5 — the version the Dockerfile pins and the
##   version the committed app.css was generated with. A different version may
##   produce a diff the image would never produce.
css:
	$(TAILWIND) -i web/input.css -o web/static/app.css --minify

## css-check: fail when a class used in a template is missing from the committed
##   app.css. This exists because the committed sheet is a build artefact that is
##   ALSO embedded in the binary, so forgetting `make css` after adding a class
##   gives a correctly-marked-up page with no styling — and, if the class was a
##   spacing or flex utility, a layout defect that reads as a template bug. The M7
##   browser pass hit exactly that: `mt-5` was missing and "…did it not arrive."
##   ran into the ATTEMPTS heading. The check lives in a script because doing it in
##   a Makefile recipe needs three levels of shell quoting, which is how a check
##   becomes something nobody trusts.
##
##   It also regenerates the sheet and diffs it against the committed one (M15b
##   review, F1). Without that, `web/input.css` and `web/static/app.css` can diverge
##   and every check still passes, because the scripts all read the committed file —
##   which is how a dark-mode token change was briefly shipped without being the
##   value the source said. Needs the tailwindcss CLI; `css-check` degrades to the
##   script-only check when it is absent, so `make check` still works on a machine
##   without it.
css-check:
	@if command -v $(TAILWIND) >/dev/null 2>&1; then \
		$(TAILWIND) -i web/input.css -o /tmp/app.css.check --minify >/dev/null 2>&1 || { \
			echo "css-check: tailwindcss failed; run 'make css'"; exit 1; }; \
		if ! diff -q /tmp/app.css.check web/static/app.css >/dev/null; then \
			echo "css-check: web/static/app.css differs from what web/input.css generates."; \
			echo "css-check: run 'make css' and commit the result."; \
			exit 1; \
		fi; \
		echo "css-check: web/static/app.css matches web/input.css"; \
	else \
		echo "css-check: tailwindcss not on PATH; skipped the regenerate-and-diff check" >&2; \
	fi
	@python3 scripts/css-check.py

## run: start the server with the current environment
run:
	go run $(CMD) serve

## dev: migrate a throwaway .dev/ database, then serve it with synthetic data
##   and no SMTP. Values already exported win, so `CAFF_LISTEN_ADDR=:9090 make dev`
##   works. This is the only target that generates a key: it does so once, keeps
##   it in .dev/db.key (gitignored), and never prints it.
dev:
	scripts/dev.sh

## dev-watch: `make dev` under Air — rebuilds and restarts when Go, template, CSS,
##   JS or SQL changes. It exists because the templates are //go:embed-ed, so
##   editing one changes nothing until the binary is rebuilt, which has already
##   sent two browser checks at a stale build. Run `make dev` once first to create
##   and migrate .dev/; the watcher then reuses it.
dev-watch:
	@command -v air >/dev/null || { echo "air not found: go install github.com/air-verse/air@latest (or mise use air@latest)"; exit 1; }
	air

## dev-sops: `make dev`, but with the business identity, bank details and SMTP settings
##   taken from the homelab SOPS Secret (~/projects/homelab-k8s), so a local test
##   invoice looks and sends like a real one. Data directory, listen address, base URL
##   and the database key stay local. Writes .dev/dev.env (0600, gitignored) and runs
##   the same dev server; `rm -rf .dev` resets the database and the invoice counter.
##
##   Override with CAFF_DATA_DIR=... CAFF_DB_KEY=... to change any single value:
##     `make dev-sops` uses .dev/, a fresh local key, :8080
##     `make dev-sops CAFF_LISTEN_ADDR=:9090` is the same server elsewhere
##   Needs sops, jq, and an age key that decrypts the Secret.
dev-sops:
	scripts/dev-sops.sh

## dev-sops-worker: the email worker against the same .dev/ tree, with the SOPS values
##   re-decrypted and re-sourced on every start. It exists because the worker is a second
##   process that reads its environment from its shell: sourcing .dev/dev.env by hand in
##   another terminal and then editing the Secret leaves that terminal holding the old
##   SMTP password, which fails as 535 Authentication credentials invalid and looks
##   exactly like a wrong app password. There is no second terminal to get wrong here.
##
##     make dev-sops-worker ARGS=--once     # drain the queue once and exit
##
##   Migrates first (idempotent) so it works on a fresh tree; does not bootstrap the account.
dev-sops-worker:
	scripts/dev-sops.sh --worker $(ARGS)

## check: everything CI must pass. Q6 names `go build ./...` explicitly, so it is
## a dependency here rather than implicitly covered by `go test` compiling the
## same packages — `make check` should express the documented command set.
check: fmt-check css-check vet build test

## log-redaction: M13/S3 drill — run the real binary at debug through a login, an issue and an
##   attempted send, then grep the log for every secret type. Requires `make build` first.
log-redaction: build
	@scripts/log-redaction-drill.sh

## at-rest: M13/S2 proof — scan the database and WAL for a known plaintext marker.
## restore-drill: M13/F12.5 — seed, back up, destroy, restore, verify with a decrypting read.
##   Both need `make build` first. They are the executed evidence M13 requires, and both print
##   what they do NOT prove.
at-rest: build
	@scripts/at-rest-proof.sh

restore-drill: build
	@scripts/restore-drill.sh

## vuln: govulncheck over the module (S12).
##
## It runs the tool through `go run` rather than expecting a `govulncheck` on PATH. A
## version manager that provisions the Go toolchain does not necessarily provision this
## separate tool, and the failure mode is a confusing "not provided by the active go"
## rather than "no vulnerabilities found" — measured on the machine this was written on.
## `go run` fetches and caches the pinned version, so the result is reproducible and the
## command needs nothing pre-installed but the Go toolchain S12 already requires.
##
## It needs network on a cold cache (to fetch the tool and the vulnerability database);
## everything else in `make check` is offline.
GOVULNCHECK ?= golang.org/x/vuln/cmd/govulncheck@v1.10.0

vuln:
	go run $(GOVULNCHECK) ./...

## clean: remove build output
clean:
	rm -f $(BINARY)
