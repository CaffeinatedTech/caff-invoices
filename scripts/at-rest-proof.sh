#!/bin/bash
# At-rest proof (M13, S2). Run from the repo root after `make build`.
#
# Creates a database, inserts a uniquely-named customer, stops the server, then scans the
# database, its WAL and its SHM for that name and for schema text. Ciphertext at rest means
# neither appears.
#
# It states what it does NOT prove, in its own output: expense receipts under <data>/blobs/ are
# plaintext by decision (S11), and statement files are deleted after import (F12.8). A proof
# that implies more than it shows is worse than no proof.
set -u
D=/tmp/atrest-data; rm -rf "$D"; mkdir -p "$D"
KEY=$(head -c32 /dev/urandom | od -An -tx1 | tr -d ' \n')
export CAFF_DB_KEY="$KEY" CAFF_DATA_DIR="$D" CAFF_LISTEN_ADDR=:8094 CAFF_BASE_URL=http://localhost:8094
export CAFF_TRUST_PROXY=false CAFF_BUSINESS_NAME="Acme Welding" CAFF_BUSINESS_ABN="12 345 678 901"
export CAFF_BUSINESS_ADDRESS="1 Example St" CAFF_BUSINESS_EMAIL=invoices@example.com
export CAFF_BUSINESS_PHONE="0400 000 000" CAFF_BSB=000-000 CAFF_ACCOUNT_NO=000000
export CAFF_ACCOUNT_NAME="Acme Welding"
./caff-invoices migrate >/dev/null 2>&1
CAFF_BOOTSTRAP_PASSWORD="correct horse battery staple" ./caff-invoices bootstrap-admin >/dev/null 2>&1
setsid ./caff-invoices serve >/tmp/atrest.log 2>&1 &
SRV=$!
for _ in $(seq 1 20); do sleep 0.4; curl -sf -o /dev/null http://localhost:8094/healthz && break; done
J=/tmp/atrest-jar; rm -f $J
curl -s -c $J -b $J http://localhost:8094/login -o /dev/null
curl -s -c $J -b $J -X POST http://localhost:8094/login -H "Origin: http://localhost:8094" \
  -d "username=owner&password=correct horse battery staple&rendered_at=$(date -u -d '-5 seconds' +%Y-%m-%dT%H:%M:%SZ)" -o /dev/null
MARKER="ZZTOPSECRETCUSTOMERNAME"
curl -s -c $J -b $J http://localhost:8094/customers/new -o /tmp/atrest-c.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/atrest-c.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8094/customers -d "csrf_token=$T&name=$MARKER&email=customer@example.com" -o /dev/null
# Force a WAL to exist rather than being checkpointed away.
curl -s -c $J -b $J http://localhost:8094/customers -o /dev/null
kill -TERM $SRV 2>/dev/null; sleep 1

echo "=== files ==="
find "$D" -maxdepth 1 -name 'app.db*' -printf '%s %p\n' 2>/dev/null
echo "=== plaintext marker scan ==="
for f in "$D"/app.db "$D"/app.db-wal "$D"/app.db-shm; do
  [ -e "$f" ] || { echo "$(basename "$f"): absent"; continue; }
  if grep -qa "$MARKER" "$f"; then echo "LEAK: $(basename "$f") contains $MARKER"; else echo "$(basename "$f"): marker absent"; fi
done
echo "=== schema text scan (ciphertext should not even reveal table names) ==="
for pat in "CREATE TABLE" customers invoice_sequences; do
  if grep -qa "$pat" "$D"/app.db; then echo "LEAK: app.db contains '$pat'"; else echo "app.db: '$pat' absent"; fi
done
echo "=== what this does NOT prove ==="
echo "  - expense receipts under <data>/blobs/ are PLAINTEXT by decision (S11); none were created here"
echo "  - statement files are deleted after import (F12.8); none were imported here"
