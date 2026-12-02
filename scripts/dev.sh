#!/bin/bash
# Run the server locally against a throwaway encrypted database: `make dev`.
#
# `make dev-watch` runs this file under Air with --watch-child, which skips the
# migrate and bootstrap steps: Air rebuilt the binary, but the database is not new,
# so re-migrating and re-bootstrapping on every template edit would be noise (and the
# bootstrap would print its refusal each time). The environment below is still set,
# which is the point — one definition of the dev environment, shared by both targets.
#
# Every value below is synthetic (AGENTS.md non-negotiable 10) and every value is
# only a *default*, so anything already exported wins:
#
#   CAFF_LISTEN_ADDR=:9090 make dev
#   CAFF_DATA_DIR=/tmp/x CAFF_DB_KEY=$(openssl rand -hex 32) make dev
#
# The database lives under .dev/ (gitignored) and its key is generated once and
# kept beside it, so restarting keeps the data instead of silently starting over.
# The key is a local working-tree artefact, never a committed one.
set -euo pipefail

cd "$(dirname "$0")/.."

DATA_DIR="${CAFF_DEV_DATA_DIR:-.dev}"

# Absolute, and it must be: the store builds a `file:` DSN from CAFF_DATA_DIR and
# the SQLite VFS resolves that against /, so a relative path fails as
# `lstat /.dev: no such file or directory`.
mkdir -p "${DATA_DIR}/data"
DATA_DIR="$(cd "${DATA_DIR}" && pwd)"
KEY_FILE="${DATA_DIR}/db.key"

umask 077

if [ ! -s "${KEY_FILE}" ]; then
    # 32 bytes of /dev/urandom as 64 hex characters: the shape config accepts.
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "${KEY_FILE}"
    echo "dev: generated a new database key at ${KEY_FILE}" >&2
fi

: "${CAFF_DB_KEY:=$(cat "${KEY_FILE}")}"
: "${CAFF_DATA_DIR:=${DATA_DIR}/data}"
: "${CAFF_LISTEN_ADDR:=:8080}"
# http, not https: this is not behind the proxy, so trusting X-Forwarded-* would
# be wrong, and the Secure/HSTS paths are exercised by the container instead.
: "${CAFF_BASE_URL:=http://localhost:8080}"
: "${CAFF_TRUST_PROXY:=false}"

# Synthetic business identity.
: "${CAFF_BUSINESS_NAME:=Acme Welding}"
: "${CAFF_BUSINESS_ABN:=12 345 678 901}"
: "${CAFF_BUSINESS_ADDRESS:=1 Example St, Exampletown NSW 2000}"
: "${CAFF_BUSINESS_EMAIL:=invoices@example.com}"
: "${CAFF_BUSINESS_PHONE:=0400 000 000}"
: "${CAFF_BSB:=000-000}"
: "${CAFF_ACCOUNT_NO:=000000}"
: "${CAFF_ACCOUNT_NAME:=Acme Welding}"
# Synthetic and phone-shaped on purpose: a PayID may be a phone number, an email address or
# an ABN, and dev should exercise the shape the owner actually uses.
: "${CAFF_PAYID:=0400 000 123}"

# On by default so dev renders the GST-bearing invoice, not the F5a fallback.
: "${CAFF_GST_REGISTERED:=true}"

# SMTP, Turnstile and bounce polling are deliberately left unset: unset means
# "not configured", which is the local path. Setting them half-way is a startup
# error by design.

export CAFF_DB_KEY CAFF_DATA_DIR CAFF_LISTEN_ADDR CAFF_BASE_URL CAFF_TRUST_PROXY \
    CAFF_BUSINESS_NAME CAFF_BUSINESS_ABN CAFF_BUSINESS_ADDRESS CAFF_BUSINESS_EMAIL \
    CAFF_BUSINESS_PHONE CAFF_BSB CAFF_ACCOUNT_NO CAFF_ACCOUNT_NAME CAFF_PAYID \
    CAFF_GST_REGISTERED

if [ "${1:-}" = "--watch-child" ]; then
    # Under Air: the binary already exists and the database is already set up.
    # `serve` never migrates by design (F12.4), so the watch child must not either;
    # it was migrated by the first `make dev` that created this .dev/ directory.
    echo "dev-watch: serving ${CAFF_BASE_URL} on ${CAFF_LISTEN_ADDR} (data: ${CAFF_DATA_DIR})" >&2
    exec ./.air/caff-invoices serve
fi

# Migrations are explicit and never run from `serve` (F12.4). Idempotent, so this
# is safe on every start, including a first run with no database at all.
go run ./cmd/caff-invoices migrate

# Bootstrap a dev account once, or the login page has nothing to sign in to. The
# password is the same synthetic value every session (it is in the README and is
# not a secret — it only ever unlocks a throwaway .dev/ database). bootstrap-admin
# refuses when an account exists, which is exactly the once-only behaviour wanted
# here, so its refusal is the normal path on every run after the first.
CAFF_BOOTSTRAP_PASSWORD="${CAFF_DEV_PASSWORD:-correct horse battery staple}" \
    go run ./cmd/caff-invoices bootstrap-admin >/dev/null 2>&1 \
    || echo "dev: account already exists, signing in as owner" >&2

echo "dev: serving ${CAFF_BASE_URL} on ${CAFF_LISTEN_ADDR} (data: ${CAFF_DATA_DIR})" >&2
echo "dev: sign in at ${CAFF_BASE_URL}/login as owner / correct horse battery staple" >&2
exec go run ./cmd/caff-invoices serve "$@"
