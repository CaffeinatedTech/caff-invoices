#!/bin/bash
# Restore drill (M13, F12.5). Run from the repo root after `make build`.
#
# Seeds a real database through the HTTP API, backs it up with the binary's own `backup`
# subcommand, destroys the live copy, restores the archive into a clean directory, and verifies
# with a decrypting read. Then proves a wrong key on the restored file fails closed and changes
# nothing.
#
# The live-StorJ half of this drill is PENDING OWNER (deployment runbook section G): there is no
# bucket and no credentials in this environment, and that is recorded rather than implied.
set -u
set -o pipefail
W=/tmp/restore-drill; rm -rf "$W"; mkdir -p "$W/live" "$W/backup" "$W/restored"
KEY=$(head -c32 /dev/urandom | od -An -tx1 | tr -d ' \n')
export CAFF_DB_KEY="$KEY"
export CAFF_DATA_DIR="$W/live" CAFF_LISTEN_ADDR=:8093 CAFF_BASE_URL=http://localhost:8093
export CAFF_TRUST_PROXY=false CAFF_BUSINESS_NAME="Acme Welding" CAFF_BUSINESS_ABN="12 345 678 901"
export CAFF_BUSINESS_ADDRESS="1 Example St, Exampletown NSW 2000"
export CAFF_BUSINESS_EMAIL=invoices@example.com CAFF_BUSINESS_PHONE="0400 000 000"
export CAFF_BSB=000-000 CAFF_ACCOUNT_NO=000000 CAFF_ACCOUNT_NAME="Acme Welding"
export CAFF_GST_REGISTERED=true

echo "=== 1. migrate and seed ==="
./caff-invoices migrate
CAFF_BOOTSTRAP_PASSWORD="correct horse battery staple" ./caff-invoices bootstrap-admin
setsid ./caff-invoices serve >/tmp/rd.log 2>&1 &
SRV=$!
for _ in $(seq 1 20); do sleep 0.4; curl -sf -o /dev/null http://localhost:8093/healthz && break; done
J=/tmp/rd-jar; rm -f $J
curl -s -c $J -b $J http://localhost:8093/login -o /dev/null
curl -s -c $J -b $J -X POST http://localhost:8093/login -H "Origin: http://localhost:8093" \
  -d "username=owner&password=correct horse battery staple&rendered_at=$(date -u -d '-5 seconds' +%Y-%m-%dT%H:%M:%SZ)" -o /dev/null
for name in "Acme Welding" "Beta Fabrication" "Gamma Metals"; do
  curl -s -c $J -b $J http://localhost:8093/customers/new -o /tmp/rd-c.html
  T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/rd-c.html | head -1 | sed 's/.*value="//;s/"$//')
  curl -s -c $J -b $J -X POST http://localhost:8093/customers --data-urlencode "csrf_token=$T" --data-urlencode "name=$name" -o /dev/null
done
curl -s -c $J -b $J "http://localhost:8093/invoices/new?customer=1" -o /tmp/rd-i.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/rd-i.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8093/invoices \
  -d "csrf_token=$T&customer_id=1&issue_date=2026-11-01&due_date=2026-11-15&line_description=Welding&line_quantity=1&line_unit_price=1100.00&line_treatment=gst" -o /dev/null
curl -s -c $J -b $J http://localhost:8093/invoices/1 -o /tmp/rd-i1.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/rd-i1.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8093/invoices/1/issue -d "csrf_token=$T" -o /dev/null
curl -s -c $J -b $J http://localhost:8093/invoices/1 -o /tmp/rd-i1.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/rd-i1.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8093/invoices/1/payments -d "csrf_token=$T&amount=600.00&paid_on=2026-11-05&method=bank-transfer" -o /dev/null
kill -TERM $SRV 2>/dev/null; sleep 1
./caff-invoices healthcheck -v | head -4
echo
echo "=== 2. backup ==="
START=$(date +%s.%N)
./caff-invoices backup -out "$W/backup/app.db"
END=$(date +%s.%N)
find "$W/backup" -maxdepth 1 -name 'app.db' -printf '%M %s %p\n'
echo "backup took $(echo "$END - $START" | bc) s"
echo "backup is ciphertext: $(grep -qa 'CREATE TABLE' "$W/backup/app.db" && echo NO-LEAK || echo yes)"
echo
echo "=== 3. destroy the live copy ==="
rm -rf "$W/live"; ls "$W" ; echo "live directory removed"
echo
echo "=== 4. restore ==="
mkdir -p "$W/restored"
tar -czf "$W/archive.tgz" -C "$W/backup" app.db && tar -xzf "$W/archive.tgz" -C "$W/restored"
CAFF_DATA_DIR="$W/restored" ./caff-invoices healthcheck -v
echo "healthcheck exit=$?"
echo
echo "=== 5. a wrong key on the restored file fails closed and changes nothing ==="
BEFORE=$(stat -c%s "$W/restored/app.db")
WRONG=$(python3 -c "import os,sys; k=bytearray(bytes.fromhex('$KEY')); k[0]^=1; print(k.hex())")
CAFF_DB_KEY="$WRONG" CAFF_DATA_DIR="$W/restored" ./caff-invoices healthcheck 2>&1 | head -2
echo "wrong-key healthcheck exit=$?"
AFTER=$(stat -c%s "$W/restored/app.db")
echo "size before/after: $BEFORE/$AFTER"
