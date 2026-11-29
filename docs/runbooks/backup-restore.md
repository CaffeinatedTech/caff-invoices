# Runbook — backup and restore

Backups are a separate script, not in-process. The shape deliberately matches the
existing SQLite projects (`staticsend/backup.sh`), so operational habits carry over.

## Non-negotiable facts

1. **The database is encrypted with a key that is not in the file.** Losing
   `CAFF_DB_KEY` is permanent, total loss of every backup you hold. The key belongs in
   a password manager *and* wherever Coolify stores secrets — two independent copies,
   neither of them in this repo, neither of them in the bucket.
2. **Never `cp` a live database.** Copying `.db` without checkpointing the WAL captures
   a torn state. Use `sqlite3 .backup` (or `VACUUM INTO`), which goes through the live
   connection and therefore produces a consistent, correctly-encrypted copy.
3. **A backup that has never been restored is not a backup.** The restore drill is part
   of M1's acceptance, and is repeated in M13 against the real bucket.
4. **The backup contains plaintext files next to an encrypted database.** Expense
   receipts are retained in `/data/blobs/` unencrypted (S11), so the archive is a mix.
   Do not describe it as "an encrypted backup". Statement PDFs/CSVs should not be in the
   archive at all because they are deleted after import (F12.8) — if one is present, the
   import did not complete, which is worth investigating before trusting the backup.

## What is backed up

| Path | What | Encryption |
|---|---|---|
| `/data/*.db` (+ `-wal`, `-shm`) | The database | Encrypted at rest (ADR-002) |
| `/data/blobs/` | **Expense receipts only** — retained 5+ years | **Plaintext** (S11, accepted) |
| ~~statement PDFs/CSVs~~ | **Not backed up** — deleted after import (F12.8) | n/a |
| `/data/certs/` (if any) | Nothing yet | — |

## Script outline (`scripts/backup.sh`)

**Correction (2026-11-27, pre-M1):** the stock `sqlite3` CLI **cannot read this
 database** — it is Adiantum-encrypted at the VFS layer (ADR-002), so
`sqlite3 .backup` fails the same way any other unkeyed reader does. The consistent copy
is therefore produced by the binary itself over the live, keyed connection:

```
caff-invoices backup -out "$STAGE/app.db"    # VACUUM INTO over the encrypted conn
```

The shell script drives that and then uploads. This is the same instruction ADR-002
already gives ("copy with `.backup`/`VACUUM INTO` on the *live* connection"), just
executed by `caff-invoices` rather than by `sqlite3`.

**Two traps that constrain the subcommand (measured, see PROGRESS.md M1 pre-flight):**
1. The destination URI of `VACUUM INTO` **must** carry `hexkey=`, because Adiantum reads
   a new database's key from a URI parameter or a per-schema `PRAGMA`. There is no
   keyless-URI alternative for a main database: a VFS wrapper cannot substitute the key
   because the upstream code only consults its HBSH factory when a key was supplied.
2. SQLite then **echoes that URI in its error text** ("unable to open database file:
   ... ?vfs=adiantum&hexkey=0001..."), and binding the destination as a placeholder
   does not help. So `backup` must scrub both the hex and base64 forms of the key out of
   every error it returns, and must write the copy `0600` (`VACUUM INTO` creates `0644`)
   via a temp name and rename.

Same skeleton as `staticsend/backup.sh`, adapted:

```bash
#!/bin/bash
set -euo pipefail

# 1. Validate env: S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY, S3_SECRET_KEY, DATABASE_PATH
# 2. Monitor ping "start" (Cronivore or equivalent), with a failure trap
# 3. caff-invoices backup -out "$STAGE/app.db"        # VACUUM INTO, keyed connection
#    The subcommand writes the copy 0600 and scrubs the key from any error it
#    returns; see the "Two traps" note above. Do not re-implement this with the
#    sqlite3 CLI — it cannot read the database at all.
# 4. Copy /data/blobs into the staging dir
# 5. tar -czf archive.tar.gz -C "$STAGE" .                   # code + blobs together
# 6. aws s3 cp archive "s3://$BUCKET/caff-invoices-backup-$(date +%F-%H%M%S).tar.gz"
# 7. Monitor ping "success"

# THERE IS NO PRUNE STEP. Do not add one. See ADR-009.
```

Notes carried over from the sibling script because they were learned the hard way:
- Set `AWS_CONFIG_FILE` with
  `request_checksum_calculation = when_required` /
  `response_checksum_validation = when_required`. Newer AWS CLI versions otherwise
  fail against StorJ with a Content-Length/checksum error.
- `aws-cli` must be present in the runtime image (or the backup container).
- `curl -fsS --retry 3` for the monitor ping so a flaky network does not page you.
- Trap on `ERR` and ping a **failure** with the line number. A backup that silently
  stops running is the normal failure mode, and the monitor is the only thing that
  catches it.

## Restore drill (run this, do not just read it)

```bash
# 1. Fetch the newest archive
aws s3 ls "s3://$BUCKET/" --endpoint-url "$S3_ENDPOINT" | sort | tail -1
aws s3 cp "s3://$BUCKET/<archive>" /tmp/ --endpoint-url "$S3_ENDPOINT"

# 2. Unpack to a scratch dir — never over the live volume
mkdir -p /tmp/restore && tar -xzf /tmp/<archive> -C /tmp/restore

# 3. Prove the key opens it and the data is intact
#    `healthcheck` takes the data directory from the environment only (F12.1: no
#    config file, no flags that duplicate env), so point it at the scratch dir:
CAFF_DATA_DIR=/tmp/restore CAFF_DB_KEY=... ./caff-invoices healthcheck; echo $?   # want 0
CAFF_DATA_DIR=/tmp/restore CAFF_DB_KEY=... ./caff-invoices healthcheck -v
#   -v additionally prints the schema version and one row count per table, which is
#   the sqlite3-free way to compare against the numbers written down before the
#   drill. Verified working against a restored archive (see the executed drill).
#   There is deliberately no `sqlite3` step anywhere in this drill: the file is
#   ciphertext to anything without the key, so a plain sqlite3 invocation would fail
#   confusingly — or, worse, create an empty database beside the real one.

# 4. Prove a WRONG key fails closed (does not silently create an empty DB)
CAFF_DATA_DIR=/tmp/restore CAFF_DB_KEY=0000... ./caff-invoices healthcheck; echo $?  # want non-zero
#   and /tmp/restore/app.db must still be the same size —
#   `stat -c%s /tmp/restore/app.db` before and after must match.

# 5. Prove the restored DB is usable, not just readable
#    Point a scratch instance at it, log in, open an invoice, render a PDF.
```

Record the observed output and date in `PROGRESS.md` under M1, and again under M13.

## Restore drill — EXECUTED 2026-11-27 (local, no bucket)

This was run, not read. It is the M1 acceptance evidence. It stands in for the live
StorJ drill, which is `PENDING OWNER` in `deployment.md` § G — the difference is the
storage backend, not the procedure.

Environment: `CAFF_INVOICE_START=1000`, schema v1, seeded with 3 customers and 1 vendor so
the row counts mean something. `/tmp/drill/bucket/` stood in for the S3 bucket.

```
STEP 1  $ caff-invoices backup -out /tmp/drill/bucket/app.db
        backup: /tmp/drill/bucket/app.db (233472 bytes, mode 0600)

STEP 2  $ tar -czf /tmp/drill/bucket/backup.tar.gz -C /tmp/drill/bucket app.db
        $ ls -la /tmp/drill/bucket/
        -rw-r--r-- 1 adam adam 233715 backup.tar.gz

STEP 3  $ rm -rf /tmp/drill/data && mkdir -p /tmp/drill/data     # destroy the "volume"
        (empty)

STEP 4  $ tar -xzf /tmp/drill/bucket/backup.tar.gz -C /tmp/drill/restore
        -rw------- 1 adam adam 233472 app.db

STEP 5  $ CAFF_DATA_DIR=/tmp/drill/restore caff-invoices healthcheck
        ok
        exit=0

STEP 6  row counts, and the schema version, through the keyed connection:
        customers = 3
        vendors = 1
        invoices = 0
        settings = 1
        schema_version = 1
        first customer name = "Acme Welding"

STEP 7  $ CAFF_DATA_DIR=/tmp/drill/restore CAFF_DB_KEY=<wrong> caff-invoices healthcheck
        unhealthy: sqlite3: file is not a database
        exit=1
        size before/after: 233472/233472     # the wrong key changed nothing
```

What this proves, and what it does not:

- Proves the copy is consistent, restores into a clean directory, reopens with the same
  key, and that row counts and `user_version` survive the round trip.
- Proves a wrong key is refused **without modifying the restored file**, which is the S2
  claim and the failure mode that would otherwise destroy the only surviving copy.
- Proves the backup is `0600`. `VACUUM INTO` writes `0644`, so this is the subcommand's
  own doing and worth keeping: a world-readable copy of the whole financial history is a
  quiet disaster on a shared host.
- Does **not** prove anything about StorJ, credentials, the monitor ping, or the
  scheduled run. Those are § G and remain untouched.

Note the shape of step 6: there is deliberately **no `sqlite3` call anywhere in this
drill**. The restored file is ciphertext to anything without the key, so a plain
`sqlite3 app.db ".tables"` would fail confusingly — or, worse, create an empty database
next to the real one.

## Restore into production

1. Stop the `serve` and `worker` processes (Coolify: stop the app, so nothing writes).
2. Move the current `/data` aside — do not delete it. You may need to recover a
   single invoice from it.
3. Unpack the archive into `/data`, owned by the runtime uid (`65532` in the
   distroless image, or whatever the Dockerfile sets).
4. Start. `/healthz` must be green, which proves the key matches the file.
5. Verify row counts against the pre-restore numbers you wrote down.
6. Only then delete the old `/data` directory.

## Retention — indefinite, cleaned up by hand (ADR-009)

**The script never deletes anything.** There is no `RETENTION_DAYS`, no pruning loop,
and no `aws s3 rm` anywhere in `scripts/backup.sh`. Backups accumulate until the owner
removes them deliberately.

Why: the two ways an automated pruner fails are (a) deleting more than intended because
of a date-calculation bug, and (b) deleting the last good copy after a run of silent
backup failures. Both are silent and unrecoverable. Backups here are small, and StorJ
storage costs a few dollars a year, which is cheaper than getting a prune rule right.
It also sidesteps the five-year ATO record-keeping requirement entirely.

### Manual cleanup, when you want to reclaim space

You do not have to do this. If you do, the rule is: **never remove a copy that is the
only copy of a period you might need.**

```bash
# See what is there, oldest first
aws s3 ls "s3://$BUCKET/" --endpoint-url "$S3_ENDPOINT" | sort

# Before deleting anything, verify the newest backup restores (run the drill below).
# Then delete a specific object — never a date-prefix wildcard.
aws s3 rm "s3://$BUCKET/caff-invoices-backup-2026-01-05-030000.tar.gz"   --endpoint-url "$S3_ENDPOINT"
```

Guidance that keeps this safe:

- Keep at least one backup per month for the last seven years (ATO: five years, plus
  margin). Dailies older than a few months are the safe ones to drop.
- **Deleting is the only operation in this system that can destroy the last copy of a
  financial record.** Treat it as the dangerous operation it is: restore-verify, then
  delete one specific object.
- Consider enabling object lock / versioning on the bucket so an accidental `rm` is
  recoverable. That is cheaper than discipline.

---

## Restore drill — RE-EXECUTED 2026-11-29 (M13), as a script

The M1 drill was a manual sequence. M13 makes it repeatable: `scripts/restore-drill.sh`
(`make restore-drill`) seeds a database **through the HTTP API** — three customers, an issued
invoice with a stored PDF, and a payment — backs it up with the binary's own subcommand,
destroys the live copy, restores the archive into a clean directory, and verifies with a
decrypting read. Observed output:

```
=== 1. migrate and seed ===                      schema v0 -> v5, account created,
                                                 customers = 3, invoices = 1,
                                                 invoice_documents = 1, payments = 1
=== 2. backup ===
backup: /tmp/restore-drill/backup/app.db (323584 bytes, mode 0600)
backup took 0.0146 s
backup is ciphertext: yes                        grep -a 'CREATE TABLE' found nothing
=== 3. destroy the live copy ===                 rm -rf live/ — only backup/ and restored/ remain
=== 4. restore ===                               tar -czf | tar -xzf into restored/
healthcheck -v → schema_version = 5, all row counts identical, exit 0
=== 5. a wrong key on the restored file ===
unhealthy: sqlite3: file is not a database       exit=1
size before/after: 323584/323584                 nothing was written
```

What this proves: the backup is a consistent, restorable, keyed copy, the archive round-trips,
and a wrong key fails closed without touching the file. What it does **not** prove: the live
StorJ path. There is no bucket and no credentials here; that remains **PENDING OWNER**
(deployment runbook § G), and `scripts/backup.sh` is still inspection-only for the same reason.

## At-rest proof — EXECUTED 2026-11-29 (M13)

`scripts/at-rest-proof.sh` (`make at-rest`) creates a customer named
`ZZTOPSECRETCUSTOMERNAME`, stops the server, and scans the database, WAL and SHM for it and for
schema text:

```
app.db:        marker absent
app.db-wal:    absent (checkpointed on clean shutdown)
app.db-shm:    absent
app.db: 'CREATE TABLE' absent
app.db: 'customers' absent
app.db: 'invoice_sequences' absent
```

The schema-text scan matters as much as the marker: ciphertext that leaked table names would
tell an attacker what to look for. Stated in the script's own output, so nobody has to infer it:
**this does not cover expense receipts** (`<data>/blobs/`, plaintext by decision, S11) and
**does not cover statement files** (deleted after import, F12.8).
