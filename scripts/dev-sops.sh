#!/bin/bash
# Build a local dev environment from the homelab SOPS Secret: `make dev-sops`.
#
# The Secret in ~/projects/homelab-k8s/apps/caff-invoices/secret.sops.yaml holds every
# value this app reads, but four of them are wrong for a laptop and copying them verbatim
# produces a server that starts and then behaves confusingly:
#
#   CAFF_DATA_DIR   /data                      does not exist outside the container; the
#                                              store would fail to open it.
#   CAFF_BASE_URL   https://invoices....ts.net drives the cookie Secure flag, the CSRF
#                                              origin check and the TOTP RP. Copying it makes
#                                              the login form submit and never stick while
#                                              you are on http://localhost.
#   CAFF_DB_KEY     the real key                fine, but then the local throwaway database
#                                              is encrypted with the key that protects the
#                                              real ledger. Default is a fresh local key;
#                                              --real-key opts in (for a restore drill).
#   CAFF_TRUST_PROXY unset is correct in prod   and must stay unset/false locally: nothing
#                                              in front of a laptop, so trusting
#                                              X-Forwarded-* would let a header pick the
#                                              rate-limit bucket.
#
# Everything else is copied as-is, which is the point: the business identity, the bank
# details and the SMTP settings are what make a local invoice look and send like a real
# one. INVOICE_START is copied too, so a local test draws numbers from the same block as
# production without colliding with it — and `rm -rf .dev` reseeds it.
#
# Nothing is ever printed. The produced file is 0600, under .dev/ (gitignored).
#
#   scripts/dev-sops.sh                # write .dev/dev.env, then serve against it
#   scripts/dev-sops.sh --worker       # write it, then run the worker against it
#   scripts/dev-sops.sh --env-only     # just write the file
#   scripts/dev-sops.sh --real-key     # use the production CAFF_DB_KEY locally
#   CAFF_SOPS_SECRET=/path/to/other.sops.yaml scripts/dev-sops.sh
#
# --worker takes `--once` and `--interval` through to the worker, so a one-shot drain is
#   scripts/dev-sops.sh --worker --once
set -euo pipefail

cd "$(dirname "$0")/.."

SECRET="${CAFF_SOPS_SECRET:-$HOME/projects/homelab-k8s/apps/caff-invoices/secret.sops.yaml}"
DATA_DIR="${CAFF_DEV_DATA_DIR:-.dev}"
PORT="${CAFF_DEV_PORT:-8080}"

# An explicitly exported CAFF_LISTEN_ADDR / CAFF_BASE_URL is honoured, but only if it is a
# loopback URL. Sourcing the production CAFF_BASE_URL into a local shell is the exact
# mistake that produces "the login form submits and never sticks" (the cookie goes Secure
# over http, and the CSRF origin check compares against a host this server is not serving).
LISTEN_ADDR="${CAFF_LISTEN_ADDR:-:$PORT}"
BASE_URL="${CAFF_BASE_URL:-http://localhost:$PORT}"
case "$BASE_URL" in
    http://localhost:* | http://127.0.0.1:*) ;;
    *)
        echo "dev-sops: refusing CAFF_BASE_URL=$BASE_URL — a local run needs a loopback URL." >&2
        echo "dev-sops: unset it (the file will use http://localhost:$PORT) or set CAFF_DEV_PORT." >&2
        exit 1
        ;;
esac

env_only=false
real_key=false
run_worker=false
dev_args=()
worker_args=()
for arg in "$@"; do
    case "$arg" in
        --env-only) env_only=true ;;
        --real-key) real_key=true ;;
        # --worker and anything after it belongs to the worker, not to dev.sh.
        --worker) run_worker=true ;;
        *)
            if [ "$run_worker" = true ]; then worker_args+=("$arg"); else dev_args+=("$arg"); fi
            ;;
    esac
done
if [ "$env_only" = true ] && [ "$run_worker" = true ]; then
    echo "dev-sops: --env-only and --worker are mutually exclusive" >&2
    exit 2
fi

for tool in sops jq; do
    command -v "$tool" >/dev/null || { echo "dev-sops: $tool is not on PATH" >&2; exit 1; }
done
[ -r "$SECRET" ] || { echo "dev-sops: cannot read $SECRET" >&2; exit 1; }

mkdir -p "$DATA_DIR"
DATA_DIR="$(cd "$DATA_DIR" && pwd)"
ENV_FILE="$DATA_DIR/dev.env"

umask 077
tmp="$ENV_FILE.tmp"

# The key is handled below, not copied: without --real-key the file must not contain the
# production CAFF_DB_KEY at all. A value shadowed by a later assignment is still a
# plaintext key sitting in a file that someone will eventually cat, paste or back up.
#
# CAFF_DATA_DIR is dropped rather than overridden: it is `/data`, a path that exists only
# inside the container, and a file that keeps it is a file that points at the filesystem
# root on a machine where it is ever sourced without the override block below.
drop='del(.CAFF_DATA_DIR, .CAFF_BASE_URL, .CAFF_LISTEN_ADDR)'
[ "$real_key" = false ] && drop='del(.CAFF_DATA_DIR, .CAFF_BASE_URL, .CAFF_LISTEN_ADDR, .CAFF_DB_KEY)'

# stringData is the plaintext payload; json + @sh is what makes a value containing a
# space, a comma, `<`, `&` or a quote source correctly (dotenv output does not quote).
sops decrypt --extract '["stringData"]' --output-type json "$SECRET" \
    | jq -r "$drop | to_entries[] | \"export \\(.key)=\\(.value|@sh)\"" > "$tmp"

if [ "$real_key" = false ]; then
    KEY_FILE="$DATA_DIR/db.key"
    if [ ! -s "$KEY_FILE" ]; then
        head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$KEY_FILE"
    fi
    printf 'export CAFF_DB_KEY=%s\n' "$(cat "$KEY_FILE" | sed "s/.*/'&'/")" >> "$tmp"
fi

# Last assignment wins when sourced, so the overrides go at the end.
{
    printf '# The four values a laptop must not inherit verbatim. See the header of this script.\n'
    printf 'export CAFF_DATA_DIR=%s\n' "'$DATA_DIR/data'"
    printf 'export CAFF_LISTEN_ADDR=%s\n' "'$LISTEN_ADDR'"
    printf 'export CAFF_BASE_URL=%s\n' "'$BASE_URL'"
    printf 'export CAFF_TRUST_PROXY=%s\n' "'false'"
} >> "$tmp"

# The invoice counter is the one copied value that can collide with production: the seeded
# block is the same, so a local test issue draws the same number the next real invoice will
# get. Different databases, so nothing is corrupted — but two documents reading
# INV-2026-11117, one of them a test, is the kind of ambiguity this app exists to avoid.
# An exported CAFF_INVOICE_START is therefore honoured, and the recommended local value is a
# block far above anything real.
if [ -n "${CAFF_INVOICE_START:-}" ]; then
    printf 'export CAFF_INVOICE_START=%s\n' "'$CAFF_INVOICE_START'" >> "$tmp"
    TEST_START="$CAFF_INVOICE_START"
else
    TEST_START="$(sed -n "s/^export CAFF_INVOICE_START='\{0,1\}\([^']*\)'\{0,1\}$/\1/p" "$tmp")"
fi

mv "$tmp" "$ENV_FILE"
chmod 600 "$ENV_FILE"

echo "dev-sops: wrote $ENV_FILE (600) from $(basename "$SECRET")" >&2
echo "dev-sops: overrode CAFF_DATA_DIR, CAFF_LISTEN_ADDR, CAFF_BASE_URL, CAFF_TRUST_PROXY$([ "$real_key" = false ] && echo ', CAFF_DB_KEY')" >&2
echo "dev-sops: invoice counter seeds at $TEST_START — export CAFF_INVOICE_START=<unused block> to keep test numbers apart from real ones" >&2

if [ "$env_only" = true ]; then
    echo "dev-sops: source it with:  set -a; . $ENV_FILE; set +a" >&2
    exit 0
fi

set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

# The worker is a second process over the same database, and it reads its environment from
# this shell. Running it through this script is the point of --worker: the values are
# re-decrypted and re-sourced here every time, so a terminal that sourced the file before an
# edit to the Secret cannot run a worker against a stale SMTP password and report a 535 that
# looks like a bad credential.
if [ "$run_worker" = true ]; then
    # Migrating here is idempotent and costs one read when up to date, and it is what makes
    # --worker work on a fresh tree. It deliberately does NOT bootstrap the account: the
    # worker does not need one, and creating it behind the operator's back would make the
    # "no account yet" first-run state unreachable.
    go run ./cmd/caff-invoices migrate
    echo "dev-sops: starting the worker (data: $CAFF_DATA_DIR)" >&2
    echo "dev-sops: bounce polling stays off unless CAFF_BOUNCE_IMAP_* is set" >&2
    exec go run ./cmd/caff-invoices worker "${worker_args[@]}"
fi

echo "dev-sops: serving $CAFF_BASE_URL (data: $CAFF_DATA_DIR)" >&2
echo "dev-sops: test data only — 'rm -rf $DATA_DIR' resets the database and the counter" >&2
exec scripts/dev.sh "${dev_args[@]}"
