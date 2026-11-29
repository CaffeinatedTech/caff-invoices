#!/bin/bash
# Log redaction drill (M13, S3). Run from the repo root after `make build`.
#
# Runs the real binary at CAFF_LOG_LEVEL=debug through a login, a wrong password, an invoice
# issue and an attempted email send, then greps the log for every secret type named in
# requirements.md section 6. Exits non-zero if any appears.
#
# It is a script rather than a unit test because it exercises the process's slog wiring end to
# end, including the handler that decides the level. Its credibility is checked the way
# everything in this project is — by making it fail: injecting a Debug line that prints the key
# makes it report three LEAKs and exit 1. That is recorded in the M13 PROGRESS entry.
#
# It also found a real gap on its first run: the level was hardcoded to info, so the drill
# produced zero debug lines and printed PASS. CAFF_LOG_LEVEL now exists, is validated against a
# closed list, and the drill asserts at least one DEBUG line was written.
set -u
D=/tmp/redact-data
rm -rf "$D" /tmp/redact.log
mkdir -p "$D"
KEY=$(head -c32 /dev/urandom | od -An -tx1 | tr -d ' \n')
export CAFF_DB_KEY="$KEY"
export CAFF_DATA_DIR="$D" CAFF_LISTEN_ADDR=:8095 CAFF_BASE_URL=http://localhost:8095
export CAFF_TRUST_PROXY=false CAFF_BUSINESS_NAME="Acme Welding" CAFF_BUSINESS_ABN="12 345 678 901"
export CAFF_BUSINESS_ADDRESS="1 Example St, Exampletown NSW 2000"
export CAFF_BUSINESS_EMAIL=invoices@example.com CAFF_BUSINESS_PHONE="0400 000 000"
export CAFF_BSB=000-000 CAFF_ACCOUNT_NO=000000 CAFF_ACCOUNT_NAME="Acme Welding"
export CAFF_GST_REGISTERED=true
CAFF_LOG_LEVEL=debug ./caff-invoices migrate >/dev/null 2>&1
CAFF_BOOTSTRAP_PASSWORD="correct horse battery staple" ./caff-invoices bootstrap-admin >/dev/null 2>&1
CAFF_LOG_LEVEL=debug setsid ./caff-invoices serve > /tmp/redact.log 2>&1 &
SRV=$!
for _ in $(seq 1 20); do sleep 0.4; curl -sf -o /dev/null http://localhost:8095/healthz && break; done

J=/tmp/redact-jar; rm -f $J
curl -s -c $J -b $J http://localhost:8095/login -o /tmp/redact-login.html
# No CSRF token is needed for the login POST (it is authorised by the Origin header), so
# the page is fetched only to make the request shape a browser's.
curl -s -c $J -b $J -X POST http://localhost:8095/login -H "Origin: http://localhost:8095" \
  -d "username=owner&password=correct horse battery staple&rendered_at=$(date -u -d '-5 seconds' +%Y-%m-%dT%H:%M:%SZ)" -o /dev/null
curl -s -c $J -b $J http://localhost:8095/customers/new -o /tmp/redact-c.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/redact-c.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8095/customers -d "csrf_token=$T&name=Acme+Welding&email=customer@example.com" -o /dev/null
curl -s -c $J -b $J "http://localhost:8095/invoices/new?customer=1" -o /tmp/redact-i.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/redact-i.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8095/invoices \
  -d "csrf_token=$T&customer_id=1&issue_date=2026-11-01&due_date=2026-11-15&line_description=Welding&line_quantity=1&line_unit_price=1100.00&line_treatment=gst" -o /dev/null
curl -s -c $J -b $J http://localhost:8095/invoices/1 -o /tmp/redact-i1.html
T=$(grep -o 'name="csrf_token" value="[^"]*"' /tmp/redact-i1.html | head -1 | sed 's/.*value="//;s/"$//')
curl -s -c $J -b $J -X POST http://localhost:8095/invoices/1/issue -d "csrf_token=$T" -o /dev/null
# A wrong password too, so the failure path is logged.
curl -s -c $J -b $J http://localhost:8095/login -o /tmp/redact-login2.html
curl -s -X POST http://localhost:8095/login -H "Origin: http://localhost:8095" \
  -d "username=owner&password=WRONG-PASSWORD-MARKER&rendered_at=$(date -u -d '-5 seconds' +%Y-%m-%dT%H:%M:%SZ)" -o /dev/null
# The email path, unconfigured: the refusal is logged.
curl -s -c $J -b $J -X POST http://localhost:8095/invoices/1/email -d "csrf_token=$T" -o /dev/null
sleep 0.5
kill -TERM $SRV 2>/dev/null; sleep 1

echo "=== log lines: $(wc -l < /tmp/redact.log) ==="
fail=0
check() { # label, pattern
  if grep -qF -- "$2" /tmp/redact.log; then echo "LEAK [$1]: found $2"; fail=1; fi
}
# The limits are what actually leak, so the strongest check is the reverse: these must NOT be
# in the log. Section 6 of requirements.md names every one.
check "db key (hex)" "$KEY"
check "db key (first 16 hex)" "${KEY:0:16}"
check "password" "correct horse battery staple"
check "wrong password marker" "WRONG-PASSWORD-MARKER"
CSRFV=$(grep -o 'csrf=[^ ;]*' /tmp/redact-jar | head -1 | cut -d= -f2)
[ -n "${CSRFV:-}" ] && check "csrf token" "$CSRFV"
SESS=$(awk '$6=="caff_session"{print $7}' /tmp/redact-jar)
[ -n "${SESS:-}" ] && check "session token" "$SESS"
check "bsb" "000-000"
check "account number" "000000"
grep -o '"level":"DEBUG"[^}]*' /tmp/redact.log | head -3
echo "=== debug lines present: $(grep -c '"level":"DEBUG"' /tmp/redact.log) ==="
# A drill that produced no DEBUG lines checked nothing, and that is exactly how the first
# version of this passed while the level was hardcoded. The assertion is the difference between
# a test and a checkbox.
if [ "$(grep -c '"level":"DEBUG"' /tmp/redact.log)" -eq 0 ]; then
  echo "FAIL: no DEBUG lines were written, so this run proved nothing"
  exit 1
fi
if [ "$fail" = 0 ]; then echo "PASS: no secret found in the log"; exit 0; else echo "FAIL: a secret reached the log"; exit 1; fi
