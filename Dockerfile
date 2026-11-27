# syntax=docker/dockerfile:1

# --- build stage ---------------------------------------------------------------
# Pinned to an exact patch tag plus its index digest: a moving tag would make
# the image non-reproducible and let a compromised tag upstream change the
# compiler out from under us.
FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build

WORKDIR /src

# Tailwind standalone CLI: no Node, no npm. Pinned version, and the download is
# verified against the checksum published in that release's sha256sums.txt, so a
# corrupted or swapped binary fails the build instead of shipping.
# (Alpine would need the -musl asset; this stage is Debian, so it takes the
# glibc asset. See AGENTS.md on tailwindcss + Alpine.)
ARG TAILWIND_VERSION=v4.3.5
RUN set -eu; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
      amd64) asset=tailwindcss-linux-x64; sum=e47695cee3f0d90623a91f3939b08bdee610eb5ad99340adff9d4145b284d6cc ;; \
      arm64) asset=tailwindcss-linux-arm64; sum=ffcd0d21dbd7c605dc12743ff0c0b47debc963c86b399674084c1c8f2c96ecad ;; \
      *) echo "unsupported architecture: $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /usr/local/bin/tailwindcss \
      "https://github.com/tailwindlabs/tailwindcss/releases/download/${TAILWIND_VERSION}/${asset}"; \
    echo "${sum}  /usr/local/bin/tailwindcss" | sha256sum -c -; \
    chmod +x /usr/local/bin/tailwindcss

# Dependency layer, kept separate so a source change does not re-download the
# module graph. `COPY go.mod go.sum ./` is correct from M1 on, when the first
# real dependency (ncruces/go-sqlite3, ADR-002) brings a go.sum; before that the
# wildcard form would fail the build outright, which is why this line and the
# dependency land together (PROGRESS.md M1).
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Version stamped into the binary; set at build time by CI or a release script.
ARG VERSION=dev

# Rebuild the committed CSS so a template change cannot ship unstyled, and
# prove web/input.css compiles.
RUN tailwindcss -i web/input.css -o web/static/app.css --minify

# The output directory is created explicitly rather than left to `go build -o`
# making its parent: that behaviour is real but undocumented, and this is the
# only unexplained precondition in the stage.
RUN mkdir -p /out/data && chown 65532:65532 /out/data

# CGO_ENABLED=0 is the build-time proof of ADR-002: the whole stack is pure Go,
# so there is no C toolchain, no musl static link, and no libc in the runtime
# image. A CGO build would defeat the distroless static base.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/caff-invoices ./cmd/caff-invoices

# The non-root runtime uid (65532 in the distroless nonroot image) must own
# /data before the volume is mounted, or the database cannot be created. A
# *named* volume inherits this ownership; a bind mount of a root-owned host
# directory does not, which the deployment runbook calls out.

# --- runtime stage -------------------------------------------------------------
# distroless/static: no shell, no package manager, no libc beyond what a static
# Go binary needs. This is why the checklist's "no shell" item passes without an
# exception: there is no shell to disable.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

COPY --from=build /out/caff-invoices /caff-invoices
COPY --from=build --chown=65532:65532 /out/data /data

# Non-secret configuration only. CAFF_DB_KEY, CAFF_SMTP_PASS and the other
# secrets arrive from the environment at run time and are never baked in.
ENV CAFF_DATA_DIR=/data \
    CAFF_LISTEN_ADDR=:8080

WORKDIR /
VOLUME ["/data"]
EXPOSE 8080
USER 65532:65532

# F12.3: the healthcheck is the binary's own decrypting database read, not a
# port probe — a port that accepts connections proves nothing about the key.
# Until M1 wires the store this reports unhealthy by design; the container is
# expected to be unhealthy at M0 and green from M1.
HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
  CMD ["/caff-invoices", "healthcheck"]

ENTRYPOINT ["/caff-invoices"]
CMD ["serve"]
