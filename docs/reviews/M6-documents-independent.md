# M6 — independent adversarial review: stored invoice documents (PDF)

- **Commit:** `7f591ff`. Reviewer: independent session (did not build M6).
- **Method:** fresh copy at `/tmp/m6-review2` (`git archive 7f591ff | tar -x`); every
  command below ran there. The live tree was touched only by this file.
- **Spec read first:** `requirements.md` § F9 (F9.1–F9.5), § F4.10, § F5a; the
  `pdf-library-spike.md`; ADR-003.
- **Question asked of this review:** are the stored bytes trustworthy — correct,
  immutable in the right way, unreachable without a session, recoverable after a config
  change — given M7 will email exactly these bytes?

## 1. Verdict

**Yes, conditional on one small fix (F1).** I could not break determinism, the
content-keyed immutability, "the download reads the row", the session gate, or the
corrupt-hash refusal — and re-checked that the tests which claim those properties
actually bite by reverting the fixes. The two real defects are control flow, not byte
quality: **a voided invoice can be re-rendered into a *new current* document, including
a "Tax invoice"** (blocker), and the idempotent path is unreachable so no-op re-renders
fabricate audit history (high). Fix F1 before M7 sends anything; F2 is a one-file
correction that would otherwise poison the audit trail M7's whole purpose rests on.

## 2. Claims verified (requirement → command → result)

| # | Claim | How | Result |
|---|---|---|---|
| 1 | Builds, vets, formats, tests clean offline | `go build ./... && go vet ./... && gofmt -l . ; go test ./...` | **pass** — exit 0, all 9 packages `ok` offline (web 12.5 s, pdf 2.1 s) |
| 2 | F9.2 deterministic in-process | `TestZZProbe`: 20 renders of the fixture doc, sha256 counted | **pass** — 1 distinct hash `dafe8e57…` x20 |
| 3 | F9.2 deterministic **across processes and timezones** | 6 separate `go test` invocations × 20 renders; then `TZ=UTC / Australia/Sydney / America/New_York / Pacific/Kiritimati` | **pass** — `dafe8e57…` in all 6 processes and all 4 zones, 20/20 each (480 renders, one hash) |
| 4 | F9.2 breaks without `SetCatalogSort`, suite notices | removed the call in /tmp, 6 procs × 20 renders, then the real test | **pass both ways** — mutant: 4 distinct hashes (`dafe8e57` x6, `6b82cb28` x5, `58777dff` x5, `f29f4814` x2); `TestRenderIsDeterministic` **failed** "render #5 differs" |
| 5 | F9.1 download serves stored bytes, not a re-render | overwrote the current row with a 36-byte marker + matching sha, `GET /invoices/1/document.pdf` | **pass** — `isMarker=true len=36`; a re-render is ~25 376 B |
| 6 | A tampered hash is refused on read | set `content_hash` to zeros, download | **pass** — `code=500`, not the bytes. Mutation: removing the check fails `TestACorruptStoredDocumentIsRefused` |
| 7 | F9.1 config change appends, first doc untouched | issue unregistered, flip `true`, `POST /invoices/1/document` | **pass** — v2 (27 206 B) current; v1 (25 376 B) byte-identical to what was issued; `?version=1` serves v1 |
| 8 | Re-render is idempotent on unchanged content | `POST /invoices/1/document` twice, same config | **pass** (no duplicate version) — but not harmless, see **F2** |
| 9 | Both GST modes reach the stored bytes (F5a/F4.10) | `pdftotext` of the v1/v2 bytes from #7 | **pass** — v1 "Invoice", v2 "Tax invoice"; "GST not collected" only in v1 |
| 10 | Deny-by-default covers the new routes | anonymous GET/POST of `.../document.pdf`, `.../document` | **pass** — both `303 → /login`, no `%PDF` in the body |
| 11 | CSRF on the mutating re-render | `POST /invoices/1/document` with `csrf_token=bogus` | **pass** — `403` "form expired…" |
| 12 | Hostile ids/versions cannot escape or 500 | 16 probes: `id=0/-1/abc/999999`, `version=abc/-5/0/999/1e3/9223372036854775808/2&1/%20`, 3 traversal shapes | **pass** — see §4; nothing escaped, nothing 500'd |
| 13 | A draft cannot get a document | `POST .../document` on a draft | **pass** — `err=not-issued`; `CurrentDocument` → `ErrNotFound` |
| 14 | No float in a money path | `grep float64` over `internal/pdf`, `store/invoice_document.go` | **pass** — only column widths and font sizes |
| 15 | "Current" is singular at the DB level | removed `AND is_current = 1` from `readDocument` | **caught** — 3 tests fail |

## 3. Findings

### F1 — **BLOCKER for M7.** A voided invoice can be re-rendered into a *new current* document, including a "Tax invoice"

`handleInvoiceRerender` (`invoices.go:705`) guards on `inv.IsDraft()` only; it never
asks whether the invoice is voided. `StoreDocument` only checks that `invoices.number`
is non-empty — which a voided invoice still satisfies. Voiding keeping its document is
correct (`TestVoidingAnInvoiceKeepsItsDocument`); the repair path then attaching a
*different, later* document and calling it current is not.

```
$ go test ./internal/web -run TestZZVoidThenFlipGST -count=1 -v
VG void code=303 loc="/invoices/1?msg=voided"
VG rerender-after-void+gst code=303 loc="/invoices/1?msg=rendered"
VG currentVersion=2 heading="Tax invoice"
VG download heading="Tax invoice" code=200
VG voided page offers download link=true
```

The invoice was **voided**, then a re-render produced version 2 headed
**"Tax invoice"**, marked *current*, downloadable from the voided invoice's page. Without
the GST flip the same thing happens — a withdrawn invoice grows "version 2 of the
document we sent":

```
$ go test ./internal/web -run TestZZVoidedRerender -count=1 -v
VD void code=303 loc="/invoices/1?msg=voided"
VD gerr=<nil> status=void isDraft=false     # the store knows it is void
VD rerender-after-void code=303 loc="/invoices/1?msg=rendered"
VD doc version=1 current=true
VD download-after-void code=200 len=25376 ct="application/pdf"
```

- AGENTS.md 3 makes void-and-reissue the correction mechanism. F9.1 exists so "the
  current document" is an unambiguous answer to *which PDF did we send*; after this, a
  withdrawn invoice's current document can be one nobody was sent, carrying a tax
  position the business had not registered for at the time — the same class of failure
  the GST drill already fixed once, on a live invoice.
- M7 will email "the current document"; `CurrentDocument` is the obvious predicate, so
  it inherits this. A downstream refusal to email voided invoices does not exist yet,
  and assuming one is exactly how the GST bug happened.
- It also makes `ErrInvoiceNotIssued` a lie: its comment says the guard is "a draft has
  no document", and it silently admits a withdrawn one.

**Fix:** `store.Invoice` already has `IsVoid()` (`store/invoice.go:99`). After the
`IsDraft` check in `handleInvoiceRerender`:
`if inv.IsVoid() { s.redirectInvoiceError(w, r, id, "not-issued"); return }` — and read
`voided_at` inside `StoreDocument`'s transaction alongside `number`, returning
`ErrInvoiceNotIssued`, so it is a store condition and not a handler's care (the file's
own stated rule). Test: void, flip GST, POST → no second version, no `msg=rendered`.

### F2 — **High.** A no-op re-render writes audit rows claiming a document was rendered and tells the user "the previous version is kept"

`renderAndStoreDocument` (`invoice_document.go:129`) swallows `ErrDocumentExists` and
returns the stored doc, so `handleInvoiceRerender`'s
`case errors.Is(err, store.ErrDocumentExists)` (`invoices.go:724`) is **unreachable**,
and so is its "nothing needed doing" message. The handler falls through to
`Audited(..., "document-rendered", "v1")` and `msg=rendered` every time.

```
$ go test ./internal/web -run TestZZNoOpRerenderAudit -count=1 -v
AU before=0 docs=1
AU noop1 code=303 loc="/invoices/1?msg=rendered"
AU noop2 code=303 loc="/invoices/1?msg=rendered"
AU after=2 docs=1 (audit rows added=2)
AU last-audit action="document-rendered" detail="v1"
AU page contains "Document rendered" = true
AU page contains "nothing needed doing" = false
AU page contains "already emailed" = true
```

Two POSTs that changed nothing produced **two audit rows** saying a document was
rendered at v1, and the page claimed "Document rendered. The previous version is kept,
so nothing already emailed was replaced." — false for that request: nothing was
rendered. The audit log is what settles "what did we send when"; rows for renders that
did not happen are worse than no rows. Fix: make the sentinel reachable (re-check
content in the handler, or let `renderAndStoreDocument` return it and have callers
decide) or delete the branch and its message. The first is better — a user who clicks
Re-render on an unchanged invoice deserves the truth.

### F3 — **Low.** `?version=` degrades silently

`abc`, `-5`, `0`, `1e3`, `9223372036854775808`, `%20` all serve the **current** PDF
(`code=200`, `len=25376`). Defensible for a mistyped link, not a security issue — but a
link that says `?version=1` and a corrupted one become indistinguishable in a log,
which defeats the parameter's forensic purpose. An out-of-range but well-formed `999`
redirects `?err=no-document`, the flag a *documentless draft* gets — misleading when the
invoice plainly has a document. Serving current is fine; doing it silently is the cost.

### N1 — note: stale keying in the error text and the file's rule 1

`store/invoice_document.go:51` still says "already has a document **for this generator
version**", and the header's rule 1 says `(invoice_id, generator_version) is UNIQUE`.
Both describe exactly the keying `0003` documents as wrong and replaced. Behaviour is
content-keyed (#7 proves it); the comments in the first file a maintainer reads mislead.

### N2 — note: flipping a config back does not restore the earlier document

Issue (v1, unregistered) → register → re-render (v2) → unregister → re-render. The
bytes equal v1, the store correctly writes nothing — but does not re-mark v1 current:

```
$ go test ./internal/web -run TestZZFlipBack -count=1 -v
FB rerender-back code=303 loc="/invoices/1?msg=rendered"
FB currentVersion=2 currentEqV2(taxinvoice)=true currentEqV1=false
FB renderNow==v1(already stored): true ; renderNow==current: false
```

Whether "current" should follow what we last sent or what we would render now is a
design call I will not settle here — but the owner pressed Re-render and got
`msg=rendered` while "current" is not what the app renders. Decide it before M7 picks
"current" as the thing to email. Follows from F2's dead branch.

## 4. Attacks that did not land

- **Determinism** — 480 renders, 6 processes, 4 timezones: one hash; reverting the fix
  gives 4 across 120, and both the in-process and cross-process tests exist.
- **Reaching bytes without a session** — anonymous GET → `303 /login`, no `%PDF`;
  anonymous POST → `303 /login`; `HEAD` with a session → `200` (it is a GET route,
  correct); `POST .../document.pdf` → `403`, so no method confusion serves bytes.
- **CSRF** — bad token → `403`; the writing route is a POST by construction and the
  download is a GET that writes nothing: no GET-changes-state defect.
- **Traversal** — `/invoices/1/../../etc/passwd/document.pdf` → `307` to
  `/etc/passwd/document.pdf` (ServeMux normalisation, then a 404: the stored filename is
  a header value, never opened as a path); `...document.pdf/../../../etc/passwd` →
  `307 /etc/passwd`; `1%2f..%2f..%2fetc%2fpasswd` → `400`.
- **Hostile ids** — `0`, `-1`, `abc` → `400`; `999999` → `303 ?err=no-document`. No
  unbounded read, no 500, no panic.
- **Serving a re-render instead of the row** — the marker came back verbatim, and a
  tampered checksum was refused rather than served: the stored sha is consulted at the
  one moment it matters.
- **Duplicating versions** — two identical POSTs: still one row, one version.
- **Store invariant** — dropping `AND is_current = 1` is caught by three tests.

## 5. Residual risks / what I did not do

- No live listener on :8097. Every handler attack went through the real
  `Server.Handler()` chain via `httptest` — same order
  (`securityHeaders → requestID → logger → recoverPanic → auth → routes`), only the
  transport differs. A deliberate trade for the time budget; it weakens nothing above.
- Mutation coverage: the three mutations named in #4, #6, #15, not a sweep.
- Not verified: the container/CGO claim (`ldd` = "not a dynamic executable") — outside
  M6's document path. The astral-plane guard: read `internal/pdf/text.go` and saw
  `TestRenderRefusesRunesTheFontCannotIndex` pass, no probe of my own.
- `Render`'s `recover` re-panics with a wrapped error (a `defer`/`recover` cannot
  return). The comment says it "turns any residual library panic into an error"; what
  actually prevents the dropped connection is `recoverPanic` in the middleware. Not a
  defect — worth knowing which layer does the work.

```acceptance-report
{
  "criteriaSatisfied": [
    {
      "id": "criterion-1",
      "status": "satisfied",
      "evidence": "Report at docs/reviews/M6-documents-independent.md: 15 claims verified with commands and observed output; 1 blocker (voided invoice re-render), 1 high (dead ErrDocumentExists branch -> false audit rows), 1 low (silent ?version fallback), 2 notes; 8 attack classes tried and not broken; verdict: ship to M7 conditional on F1."
    }
  ],
  "changedFiles": [
    "docs/reviews/M6-documents-independent.md"
  ],
  "testsAddedOrUpdated": [],
  "commandsRun": [
    {
      "command": "git -C /home/adam/projects/caff-invoices archive 7f591ff | tar -x -C /tmp/m6-review2",
      "result": "passed",
      "summary": "Read-only copy of the review target; live tree untouched apart from the report"
    },
    {
      "command": "go build ./... && go vet ./... && gofmt -l .",
      "result": "passed",
      "summary": "Clean: no output, exit 0"
    },
    {
      "command": "go test ./...",
      "result": "passed",
      "summary": "All 9 packages ok offline (web 12.5s, pdf 2.1s)"
    },
    {
      "command": "go test ./internal/pdf -run TestZZProbe (20 renders x 6 processes x 4 TZ)",
      "result": "passed",
      "summary": "1 distinct sha256 dafe8e57... across 480 renders"
    },
    {
      "command": "go test ./internal/pdf after removing SetCatalogSort",
      "result": "failed",
      "summary": "Mutant: 4 distinct hashes in 120 renders; TestRenderIsDeterministic fails at render #5 -- the fix is load-bearing and pinned"
    },
    {
      "command": "go test ./internal/web -run TestZZAttacks",
      "result": "passed",
      "summary": "16 hostile id/version/traversal probes: no escape, no 500, no re-render; anon GET/POST -> /login; bad CSRF -> 403"
    },
    {
      "command": "go test ./internal/web -run TestZZConfigChange / TestZZConfigFlip",
      "result": "passed",
      "summary": "Marker row served verbatim (len=36); tampered hash refused; GST flip made v2 current with v1 byte-identical"
    },
    {
      "command": "go test ./internal/web -run TestZZVoidThenFlipGST / TestZZVoidedRerender",
      "result": "passed",
      "summary": "Proves F1: a voided invoice gets a new current 'Tax invoice' v2 and a download link"
    },
    {
      "command": "go test ./internal/web -run TestZZNoOpRerenderAudit",
      "result": "passed",
      "summary": "Proves F2: 2 no-op POSTs -> 2 audit rows + 'nothing already emailed was replaced'"
    },
    {
      "command": "go test ./internal/store after dropping 'AND is_current = 1'",
      "result": "failed",
      "summary": "3 tests catch it; the current-document invariant is pinned"
    }
  ],
  "validationOutput": [
    "go test ./... => ok internal/{auth,config,health,invoice,money,pdf,store,web}, cmd/caff-invoices -- offline, exit 0",
    "Determinism: 6 processes x 20 renders x 4 timezones => sha256 dafe8e57ee4848f77053b9079c434ae2a969a462886dde540092553e220595d8, 20/20, every time",
    "Without SetCatalogSort: dafe8e57 x6, 6b82cb28 x5, 58777dff x5, f29f4814 x2 (4 distinct) and TestRenderIsDeterministic fails",
    "F1: VG void -> status=void; VG rerender-after-void+gst -> msg=rendered; VG currentVersion=2 heading=\"Tax invoice\"; VG download heading=\"Tax invoice\" code=200",
    "F2: AU before=0 docs=1; AU noop1/noop2 -> msg=rendered; AU after=2 docs=1 (audit rows added=2)"
  ],
  "residualRisks": [
    "F1 (blocker for M7): handleInvoiceRerender guards only on IsDraft, so a voided invoice can be re-rendered into a new current document -- even a 'Tax invoice' -- which the page then offers for download. StoreDocument's issued-check is only 'number is non-empty', which a voided invoice satisfies.",
    "F2 (high): renderAndStoreDocument converts ErrDocumentExists into success, so handleInvoiceRerender's ErrDocumentExists branch is dead; a no-op re-render writes 'document-rendered v1' audit rows and shows 'the previous version is kept, so nothing already emailed was replaced' when nothing was rendered.",
    "N2: flipping GST back leaves 'current' pointing at the registered rendering while the app renders the unregistered one; StoreDocument dedupes the bytes but does not re-mark the original row current",
    "Handler attacks were driven through httptest against the real Handler() middleware chain, not a live listener on :8097 -- same chain, different transport",
    "Mutation coverage limited to 3 deliberate mutations rather than a full sweep; container/CGO and astral-plane behaviour checked by reading code and existing tests, not by my own probe"
  ],
  "noStagedFiles": true,
  "diffSummary": "Added one file: docs/reviews/M6-documents-independent.md. No source, test, config or fixture touched; all mutations were applied in /tmp/m6-review2 only.",
  "reviewFindings": [
    "blocker: internal/web/invoices.go:705 - handleInvoiceRerender checks IsDraft but not IsVoid, so a voided invoice acquires a new current document (observed: heading 'Tax invoice', downloadable). Fix: reject voided like draft, and enforce it in StoreDocument (internal/store/invoice_document.go:81) so it is a store condition.",
    "high: internal/web/invoices.go:724 - the errors.Is(err, store.ErrDocumentExists) branch is unreachable because internal/web/invoice_document.go:129 already swallows it; two no-op POSTs wrote two 'document-rendered v1' audit rows and the page claimed 'nothing already emailed was replaced'. Fix: make the sentinel reachable or delete the branch and its message.",
    "low: internal/web/invoices.go:749 - ?version= is silently coerced to 'current' for abc/-5/0/1e3/overflow (code=200, serving the current PDF), and an out-of-range version 999 redirects with err=no-document, the flag a documentless draft uses. Serving current is fine; doing it silently is a forensic cost.",
    "note: internal/store/invoice_document.go:51 - ErrDocumentExists and the file's rule-1 comment still say 'for this generator version' / '(invoice_id, generator_version) is UNIQUE', which is the keying 0003 says was wrong and replaced",
    "note: flipping GST_REGISTERED back does not restore the earlier document as current (dedupe writes nothing and re-marks nothing); decide before M7 picks 'current' as the thing to email"
  ],
  "manualNotes": "Timeout discipline: the report was written after the first 8 verifications and grown in place, so a late cut-off leaves a usable artifact. I could not break determinism (480 renders, 6 processes, 4 timezones, one hash), the content-keyed immutability, the download-reads-the-row guarantee, the session gate, or the corrupt-hash refusal -- those are genuinely solid and the tests that claim to prove them do bite (I reverted the fixes and watched them fail). The two real problems are both status/control-flow, not byte quality: a voided invoice can be re-rendered into a new 'Tax invoice' current document (F1), and the idempotent path is unreachable so no-op re-renders fabricate audit history (F2). F1 is a few lines and I would fix it before M7 sends anything."
}
```

## 6. Resolution (appended by the orchestrator, 2026-11-28)

Every finding is fixed, and each fix has a test that fails when reverted. The two that
matter were reproduced first.

| Finding | Resolution |
|---|---|
| **F1** (blocker) — a voided invoice could be re-rendered into a new current "Tax invoice" | **Fixed.** The store now reads `number` **and** `voided_at` in the same query as the insert's transaction and returns `ErrInvoiceVoided` (`internal/store/invoice_document.go`), so it is a database condition and not a handler's care — which is what that file's own header claims. The handler also checks `IsVoid()` so the user gets a sentence (`err=voided`) instead of an error page. Tests: `TestAVoidedInvoiceCannotBeRenderedAgain` (the reviewer's exact reproduction: void, then re-render, then assert still one document and the original bytes), `TestStoreRefusesADocumentForAVoidedInvoice` (the direct store call). |
| **F2** (high) — the `ErrDocumentExists` branch was unreachable, so no-op re-renders wrote false audit rows | **Fixed.** `renderAndStoreDocument` returns the sentinel instead of swallowing it. The branch now writes `document-render-skipped` (not `document-rendered`) and redirects `msg=unchanged`, whose text is "Nothing to render: the stored document is already what the invoice produces now." `TestReRenderIsIdempotentAtTheCurrentVersion` was **rewritten**: it previously asserted `msg=rendered` and passed against the bug, which is the same wrong-layer failure the M6 self-review's F3 recorded. It now asserts `msg=unchanged`, zero `document-rendered` audit rows and one `document-render-skipped` row. |
| **F3** (low) — `?version=` degraded silently | **Fixed (logged).** An unparseable or negative version still serves the current document (a mistyped link should work), but now logs `invoice document: unparseable version, serving the current document` with the offending value, so a corrupted link is visible in the log instead of indistinguishable from a clean one. Out-of-range-but-well-formed versions keep the existing `err=no-document` redirect; that flag is shared with a documentless draft, which is imprecise but not misleading on its own. |
| **N1** (note) — stale keying in `ErrDocumentExists`'s text and the file's rule 1 | **Fixed.** Both now say content hash, and the comment records that the generator-version keying was the migration's original design. |
| **N2** (note) — flipping the config back left `current` on the superseded version | **Fixed, and this one was a real defect behind a note.** The reviewer flagged it as a design call for M7; it is not. F9.1's "current" is what M7 emails, so if the app renders v1's bytes and reports v2 as current, the email and the page disagree about the document. `StoreDocument` now re-marks an already-stored document current when the render produces its bytes again. Test: `TestFlippingConfigBackMakesTheEarlierDocumentCurrentAgain` — and writing it found a second bug: returning the sentinel from inside `inTx` **rolled the re-mark back**, so the first attempt at the fix silently did nothing. The sentinel is now reported after the commit; the comment says why. |

One thing the review noted that is worth keeping: its §5 observation that `Render`'s
`recover` re-panics and the middleware is what actually protects the connection. That is
correct and the code comment has been left as the reviewer described it — the recovery that
matters is `recoverPanic`, and the `recover` in the renderer is a belt that incidentally
also braces.

**Verdict after fixes:** the stored bytes are trustworthy to email. `go build/vet/gofmt/test`
clean, `go test -race` clean on the affected packages.
