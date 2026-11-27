#!/bin/bash
# Backup the caff-invoices database and expense receipts, then upload the archive.
#
# Shape deliberately matches the sibling SQLite projects (staticsend/backup.sh),
# adapted for two differences that matter:
#
#   1. The database is Adiantum-encrypted, so the stock `sqlite3` CLI cannot read
#      it. The consistent copy comes from `caff-invoices backup`, which runs
#      VACUUM INTO over the live, keyed connection (ADR-002).
#   2. THERE IS NO PRUNE STEP, and none may be added (ADR-009). The script uploads
#      and never deletes. Retention is a human decision; the two ways an automatic
#      pruner fails are both silent and both unrecoverable.
#
# The archive mixes an encrypted database with plaintext expense receipts (S11).
# Do not describe it as "an encrypted backup".
set -euo pipefail

# --- configuration -------------------------------------------------------------
# Consumed from the environment; nothing secret is written here.
: "${CAFF_DATA_DIR:?CAFF_DATA_DIR is required (e.g. /data)}"
: "${CAFF_DB_KEY:?CAFF_DB_KEY is required; losing it makes every backup useless}"
: "${CAFF_BACKUP_BUCKET:?CAFF_BACKUP_BUCKET is required (e.g. s3://bucket/path)}"
: "${CAFF_BACKUP_ENDPOINT:?CAFF_BACKUP_ENDPOINT is required (e.g. https://gateway.storjshare.io)}"
: "${CAFF_BACKUP_ACCESS_KEY:?CAFF_BACKUP_ACCESS_KEY is required}"
: "${CAFF_BACKUP_SECRET_KEY:?CAFF_BACKUP_SECRET_KEY is required}"

# Optional monitor. A backup that silently stops running is the normal failure
# mode, so if a ping URL is configured it is used on both paths.
CAFF_BACKUP_PING_URL="${CAFF_BACKUP_PING_URL:-}"

BINARY="${CAFF_BINARY:-$(command -v caff-invoices || echo ./caff-invoices)}"

STAMP="$(date -u +%Y-%m-%d-%H%M%S)"
ARCHIVE="caff-invoices-backup-${STAMP}.tar.gz"
STAGE="$(mktemp -d)"
WORKDIR=""

ping_monitor() {
    # $1 = "/start", "/fail", or "" for success. Never let a flaky monitor turn a
    # good backup into a failed one, hence the || true.
    [ -n "$CAFF_BACKUP_PING_URL" ] || return 0
    curl -fsS --retry 3 --max-time 10 -o /dev/null "${CAFF_BACKUP_PING_URL}${1}" || true
}

cleanup() {
    rm -rf "$STAGE"
    [ -n "$WORKDIR" ] && rm -rf "$WORKDIR"
}

on_error() {
    local line="$1"
    echo "backup: FAILED at line ${line}" >&2
    # The failure ping is what stops a silent outage; the line number is so the
    # alert says something useful.
    [ -n "$CAFF_BACKUP_PING_URL" ] || return 0
    curl -fsS --retry 3 --max-time 10 -o /dev/null "${CAFF_BACKUP_PING_URL}/fail?line=${line}" || true
}

trap 'on_error $LINENO' ERR
trap cleanup EXIT

echo "backup: ${STAMP}: starting"
ping_monitor "/start"

# --- 1. the database, over the keyed connection ---------------------------------
# Not `cp`: copying a live database without checkpointing the WAL captures a torn
# state. Not `sqlite3 .backup`: it cannot decrypt the file.
"$BINARY" backup -out "${STAGE}/app.db"

# --- 2. expense receipts -------------------------------------------------------
# Retained business records (S11). Statement files are transient and should not
# exist; if one is present an import did not finish, which is worth a warning but
# not a failed backup.
if [ -d "${CAFF_DATA_DIR}/blobs" ]; then
    cp -a "${CAFF_DATA_DIR}/blobs" "${STAGE}/blobs"
fi
shopt -s nullglob
stray_statements=( "${CAFF_DATA_DIR}"/statements/* )
if [ ${#stray_statements[@]} -gt 0 ]; then
    echo "backup: WARNING: ${#stray_statements[@]} statement file(s) still on disk;" \
         "an import probably did not complete (F12.8). They are NOT backed up." >&2
fi

# --- 3. archive -----------------------------------------------------------------
# One tar invocation with an explicit member list, not a "try with blobs, fall back
# to app.db only" pair. The fallback form was actively dangerous: any tar failure
# with blobs present (I/O error, a full staging disk, an unreadable receipt) would
# quietly produce an archive with no receipts, print "uploaded", and ping success.
# Receipts are ATO five-year records (S11) and this directory is normally their
# only copy, so a tar failure must fail the backup, not shrink it.
members=(app.db)
if [ -d "${STAGE}/blobs" ]; then
    members+=(blobs)
fi
tar -czf "${STAGE}/${ARCHIVE}" -C "${STAGE}" "${members[@]}"

# Prove the archive contains what it was supposed to, before it is uploaded. A
# tar that exits 0 but wrote a truncated archive is the other silent shape.
for member in "${members[@]}"; do
    tar -tzf "${STAGE}/${ARCHIVE}" "${member}" >/dev/null
done

# --- 4. upload ------------------------------------------------------------------
# AWS CLI config: newer versions fail against StorJ on checksum negotiation
# unless told to ask. Written to a temp file so no credential file is left behind.
WORKDIR="$(mktemp -d)"
cat > "${WORKDIR}/config" <<EOF
[default]
request_checksum_calculation = when_required
response_checksum_validation = when_required
EOF

AWS_CONFIG_FILE="${WORKDIR}/config" \
AWS_ACCESS_KEY_ID="$CAFF_BACKUP_ACCESS_KEY" \
AWS_SECRET_ACCESS_KEY="$CAFF_BACKUP_SECRET_KEY" \
aws s3 cp "${STAGE}/${ARCHIVE}" "${CAFF_BACKUP_BUCKET%/}/${ARCHIVE}" \
    --endpoint-url "$CAFF_BACKUP_ENDPOINT" \
    --only-show-errors

echo "backup: ${ARCHIVE}: uploaded"
ping_monitor ""

# No prune step. ADR-009. If you are reading this looking for where old backups
# are deleted: they are not. Cleanup is manual, documented in
# docs/runbooks/backup-restore.md, and is the only operation in this system that
# can destroy the last copy of a financial record.
