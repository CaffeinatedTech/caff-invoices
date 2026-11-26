# PROGRESS.md — caff-invoices

Append an entry at the end of every session. Newest last. Record what actually
happened, including surprises and deferrals — not a restatement of `PLAN.md`.

Format:

```
## YYYY-MM-DD — session title
Milestone: <n> (<name>)   Status: started / in progress / done
What happened:
  - ...
Evidence:
  - command → observed result
Deferred / open:
  - ...
Next:
  - ...
```

---

## 2026-11-27 — planning session (no code)

Milestone: pre-M0. Status: planning complete, awaiting approval.

**What happened**

- Researched bank data access for Westpac AU and settled it: no usable API without
  CDR accreditation (or a paid intermediary), so statement parsing is the approach.
  Written up in `docs/research/bank-statement-parsing.md`, with ADR-004 recording the
  decision and its consequences.
- Built a working statement-parsing prototype against a **real** Westpac Business One
  eStatement found in the repo, not just synthetic data. It reconciles with three
  independent integrity checks; 15 tests pass. Code lives in `prototype/`, and M9
  ports it.
  - The real statement corrected five assumptions the synthetic fixture had wrong
    (summary above the table with `$`/`+`/`-` decorations, header printed once,
    dated `STATEMENT OPENING BALANCE` rows, an interest-rate table with `0.00`
    figures before the header, and a non-monospace font that breaks character-offset
    slicing). These are recorded in `prototype/fixtures/README.md` so they are not
    re-learned.
- Researched email deliverability and wrote `docs/research/email-deliverability.md`,
  which is normative for M7. The central finding is uncomfortable and useful: a PDF
  attachment with a body that only says "please see attached" is the exact shape of
  invoice phishing, so the body must carry the invoice substance.
- Surveyed sibling projects for the two decisions that needed local evidence:
  - `caffeinated-clients` = SQLCipher via `sjzar/go-sqlcipher`, CGO + static musl,
    hashed server-side sessions, `VACUUM INTO` backups.
  - `lookout-go` / `ymt-receipts-2` = pure-Go `ncruces/go-sqlite3` + `vfs/adiantum`.
  - `brygen-2` = invoice/bounce handling lessons (never resend once SMTP accepted;
    a hard-bounce webhook can be forged, prefer our own logged state).
  - `staticsend/backup.sh` = the backup-to-S3 shape to copy.
- Wrote `docs/requirements.md`, `AGENTS.md`, this plan, six ADRs, and the review
  scaffolding.

**Evidence**

- `python3 prototype/test_westpac_parser.py` → `15/15 passed`.
- `python3 prototype/westpac_parser.py prototype/fixtures/westpac_au_real_sample.pdf`
  → 1 transaction, `PASS movements`, `PASS per-column totals`, `PASS running balance`.
- Module versions verified against the Go module proxy (not from search results):
  `ncruces/go-sqlite3` v0.38.1, `sjzar/go-sqlcipher` v0.0.6, `signintech/gopdf`
  v0.38.6, `maroto/v2` v2.4.4, `wneessen/go-mail` v0.8.2, `gosqlite.org` v0.14.0.
- Negative finding worth keeping: `gpdf.dev` advertises itself as a zero-dependency
  pure-Go PDF library but is **not a resolvable Go module** (`go get` fails). Recorded
  in ADR-003 so nobody plans around it.

**Deferred / open**

- ADR-002 (encryption) is deliberately **undecided in code**: the pure-Go VFS is
  chosen but must be proven by the M1 spike, with the SQLCipher recipe as the recorded
  fallback.
- ADR-003 (PDF library) pinned to candidates; the choice is the M6 spike.
- Five owner decisions listed at the end of `PLAN.md` § Orquestration need answers
  before M5/M7 (invoice prefix, TOTP default, auto-send default, payment details on
  the PDF, and the encryption fallback acceptability).
- `prototype/fixtures/westpac_au_real_sample.pdf` contains real personal data (name,
  address, BSB, account number). It is gitignored. It should be replaced with a
  redacted variant before the repo is shared. **Owner action.**
- Ubank statement layout not yet examined. M9 needs a real Ubank PDF (or CSV) before
  its parser can be written honestly.

**Next**

- Owner approves `requirements.md` and answers the five open decisions.
- M0: scaffold, then M1's encryption spike. No feature code until the spike's evidence
  is recorded.
