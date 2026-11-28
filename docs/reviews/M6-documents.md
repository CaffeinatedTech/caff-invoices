# M6 adversarial review — PDF invoices

**Reviewer:** orchestrator acting as its own adversary, with a shell, a `/tmp` copy
for mutations, and a live server. This is a weaker separation than the M2/M3/M5
reviews (there the reviewer was a separate session that did not build the thing),
and it is recorded as the milestone's main process weakness — see §6. To compensate,
every claim below is backed by a command and its output rather than by reading, and
every fix is mutation-verified: the defect was re-introduced in `/tmp` and the new
test observed to fail.

**Scope:** `internal/pdf` (new), `internal/store/invoice_document.go` (new),
`internal/store/migrations/0003_invoice_documents_v3.sql` (new),
`internal/web/invoice_document.go` and the issue/download/re-render handlers,
the detail template's Document section. `docs/requirements.md` § F9 / § F4.10 / §
F5a, ADR-003 and its resolution, PLAN M6.
**Verdict: PASS WITH FIXES** — two real defects were found; both are fixed with
tests that fail when reverted. One is a blocker-class correctness bug (the stored
document did not describe the invoice a customer was billed for), and it was found
by the **live drill**, not by reading.

---

## 1. Claims verified

| Acceptance criterion | How verified | Result |
|---|---|---|
| Rendering the same invoice twice is byte-identical (F9.2) | `TestRenderIsDeterministic` (10 renders) and `TestRenderIsDeterministicAcrossAChangedClock` (1.1 s apart); mutation `SetCatalogSort(true)` removed → **fails** with 4 distinct hashes in 20 renders | **pass** |
| Byte-identical **across processes** | five separate invocations of the built binary rendered the same hash (`13b62d2b…`); recorded in `research/pdf-library-spike.md` §2 | **pass** |
| The PDF passes `pdfinfo` / `qpdf --check` | `TestPDFPassesAValidityCheck` on the sample; the live download ran `pdfinfo` clean | **pass** |
| Amounts on the page come from the store, not recomputed | `TestEachLineTotalIsTheStoredOne` sets a "wrong" stored total and asserts it is printed; `TestEveryFigureOnThePageComesFromTheDocument` changes each figure and asserts the page changes. Mutation: recompute `unitPrice × qty` at render → **fails** ($142.49 not printed) | **pass** |
| GST mode: heading, zero line, `$1,000` buyer rule (F4.10/F5a) | `TestGSTUnregisteredPrintsZeroAndTheNote`, `TestGSTRegisteredPrintsTaxInvoice`, `TestBuyerDetailsAppearOnlyWhenRequired`; live drill rendered both modes through the real handler chain | **pass** |
| Filename is descriptive, never `invoice.pdf` (F9.3) | `TestFilenameShapeFollowsF93`, `TestFilenameIsNeverJustInvoicePDF`; mutation: return `invoice.pdf` → **fails** | **pass** |
| The download serves the **stored** bytes, not a re-render (F9.1) | `TestDownloadServesTheStoredBytes` overwrites the stored row with a marker payload no render can produce; mutation: make the route re-render → **fails** (25376 bytes returned, marker not) | **pass** |
| A re-render appends; the old bytes survive (F9.1) | `TestAReissueAppendsRatherThanReplaces`, `TestAReRenderWithAChangedLayoutAppends`; live drill downloaded v1 after a v2 re-render and `cmp`ed identical | **pass** |
| A **configuration** change re-renders to a different document | live drill: registered the business, re-rendered, v2 says "Tax invoice $100.00 GST", v1 still says "GST not collected $0.00" | **FAILED first — F1** |
| A draft has no document (F4.10) | `TestADraftHasNoDocument` (store), `TestADraftHasNoDocumentAtTheScreen`, `TestADraftCannotBeRendered` (web) | **pass** |
| The document route is behind auth and writes are CSRF-checked | `TestDownloadingRequiresASession`, `TestNewRoutesRequireAuthAndCSRF` | **pass** |
| Corrupt stored bytes are refused, not emailed | `TestACorruptStoredDocumentIsRefused`; mutation: drop the hash check on read → **fails** | **pass** |
| Runes the font cannot index don't crash the renderer | `TestRenderRefusesRunesTheFontCannotIndex`; the library panic was measured (`index out of range [65536]`, spike §3) | **pass** |
| Suite health | `go build/vet/gofmt/test/race` clean; `go test -race ./...` all ok | **pass** |

---

## 2. Findings

### F1 — `blocker` — a configuration change could not be re-rendered, so the stored document disagreed with the invoice

- Requirement: F9.1 (the stored PDF is the document), F5a.4 (both GST modes).
- Reproduction: issue an invoice with `CAFF_GST_REGISTERED=false`; the stored PDF
  says `Invoice`, `GST not collected $0.00`. Restart with
  `CAFF_GST_REGISTERED=true` — the business has registered. POST
  `/invoices/1/document`. **Observed:** `?msg=rendered` and nothing changes; the
  stored document still says "GST not collected".
- Cause: the store keyed document identity on `(invoice, generator_version)`, and
  the handler skipped the re-render when the current document's generator version
  matched the binary's. A config change alters the bytes without altering the
  layout version, so the store refused the correct document as a duplicate and the
  handler told the owner there was nothing to do.
- Why it is a blocker: two documents then exist that disagree — the invoice row
  knows GST applies, the PDF a customer was sent says it does not. The owner's only
  recourse was to void and reissue, burning a number for a configuration change.
- **Found by:** the live drill, not by reading. The first automated re-render test
  compared generator versions and passed; it was testing the buggy rule.
- Fix: document identity is the **content hash**. Different bytes append a version;
  identical bytes are idempotent. The re-render handler decides by asking the store
  to store, and treats `ErrDocumentExists` as "nothing to do" rather than comparing
  a version itself. `TestDifferentBytesAtTheSameGeneratorVersionAreBothStored` and
  `TestAReRenderWithAChangedLayoutAppends` fail when the hash key is reverted to the
  version key (measured).

### F2 — `should-fix` — the detail page showed the same version number for two different documents

- Requirement: F9.1's "keeps the old" is only meaningful if the page distinguishes
  them.
- Reproduction: issue, register GST, re-render, open `/invoices/1`. **Observed
  (before the fix):** the current document row said "version 1" and the earlier
  rendering also said "version 1", because the view was built from
  `GeneratorVersion` instead of the display ordinal.
- Fix: `storedDocument.Version` comes from `InvoiceDocument.Version` (the ordinal).
  `TestTheDetailPageShowsDistinctVersionsAfterAReRender` fails when reverted
  (measured). Fixing F1 is what made this visible: before it, a re-render never
  appended, so the two-number bug could not show.

### F3 — `note` — the first download test could not tell "stored" from "re-rendered"

Found by the mutation audit, not by the drill. `TestDownloadServesTheStoredBytes`
originally asserted the response equalled `CurrentDocument`'s bytes. Because
rendering is deterministic (F9.2), a route that **re-rendered** returns identical
bytes and the test passed — the mutation proved it (replacing the read with a
render left it green). Rewritten to overwrite the stored row with a payload no
render can produce; the same mutation now fails. This is the same lesson as M5's
F3 and M4's LIKE-wildcard test: a test at the wrong layer proves nothing.

---

## 3. Attacks attempted and NOT landed

Required to be listed; an empty list would mean the review was not adversarial.

- `GET /invoices/0/document.pdf` and `-1` → **400** (path id rejected).
- `GET /invoices/999999/document.pdf` → **303** to `err=no-document`, not a leak.
- `GET /invoices/1/document.pdf/../../etc/passwd` → **307** (the mux does not match
  the extra segments; no traversal reaches the filesystem, because the route reads
  a database row and has no filesystem path at all).
- `?version=999` → **303** (no such row); `?version=abc`, `?version=-5` → **200**
  with the current document (intentional: a malformed version still has a document
  to deliver).
- Customer named `<script>alert(1)</script>`: the detail page escapes it; the PDF
  filename becomes `2026-0001-script-alert-1-script-INV.pdf`, which is ugly but
  **safe** — the slug keeps only letters and digits, so no quote, semicolon or
  angle bracket reaches the `Content-Disposition` header or a filesystem.
- A hand-edited row with `byte_size` disagreeing with the blob → **CHECK constraint
  failed** (`length(pdf) = byte_size`); a row whose bytes disagree with the hash →
  refused on read (`TestACorruptStoredDocumentIsRefused`).
- A document for a nonexistent invoice id → **ErrNotFound** (the store reads the
  number before writing; no orphan row).
- Voiding an invoice → the document **survives** (`TestVoidingAnInvoiceKeepsItsDocument`),
  which is required: the emailed PDF is evidence of what was sent.
- A second `is_current = 1` row inserted directly → **UNIQUE constraint** on
  `invoice_documents_current` (measured).
- A filename with `/`, `\`, a leading `..`, a trailing dot or a control character →
  refused by `checkDocumentFilename` (`TestStoreRefusesSuspiciousFilenames`).

## 4. Notes / observations (not defects)

- **N1 — the embedded fonts are ~1.3 MB of committed TTF.** Justified in
  `internal/pdf/fonts.go`: the runtime must not depend on system fonts, and the
  license (Bitstream Vera) is committed beside them. The library subsets, so a
  page is ~32 KB. Accepted.
- **N2 — the library panics on astral-plane runes.** Contained by the sanitiser
  and a `recover`; recorded in the spike. A future upgrade should re-check whether
  the library fixed it, and only then remove the guard.
- **N3 — `SetCatalogSort` is documented upstream as "typically only used for test
  purposes".** It is used here in production, because F9.2 is a production
  requirement and not a test convenience. Nothing about the call is test-only in
  effect.
- **N4 — the fixture is a regression test, not a screenshot.** It is committed and
  a test asserts a re-render still matches it; a layout change requires bumping
  `GeneratorVersion` and `UPDATE_FIXTURES=1`. That is the intended friction.
- **N5 — the stored document is a BLOB in the encrypted database, not a file on
  the volume.** S11 permits plaintext receipt files because they must be retained;
  an invoice PDF is small and ours, so putting it inside the encrypted DB widens
  no plaintext exposure and a backup carries it. Accepted.

## 5. What this review did not do

- No test at 375 px: the PDF is a fixed A4 page and does not reflow; the *detail
  page's* Document section was checked at the breakpoint in the browser during the
  live drill but not screenshotted. Recorded as the remaining verification gap.
- No real-Gmail check: that is M7's proof, not M6's.
- The `recover` in `Render` is not exercised by a test that forces a panic, because
  a forced panic would be a test of the test; the sanitiser test proves the input
  never reaches a panicking path.

## 6. Process weakness, stated plainly

M2, M3 and M5 had a **fresh adversarial session** as the reviewer. This one did
not: the orchestrator reviewed its own work with a shell. That is exactly the
review shape the protocol says is worthless, and it is why F1 was found by a live
drill rather than by the review. The compensating factors are real (every finding
has a reproduction and a mutation-verified fix; three defences-in-depth probes were
run) but they do not replace an independent reader. **Recommendation: run an
independent M6 review before M7 relies on the stored document's correctness**, since
M7 attaches the exact bytes this milestone stores.

---

## Resolution (appended by the orchestrator)

| Finding | Resolution |
|---|---|
| F1 | Fixed: identity is the content hash (`0003_invoice_documents_v3.sql`, `invoice_document.go`, `handleInvoiceRerender`). Tests `TestDifferentBytesAtTheSameGeneratorVersionAreBothStored`, `TestAReRenderWithAChangedLayoutAppends`; both mutation-verified. |
| F2 | Fixed: `storedDocument.Version` uses the ordinal. Test `TestTheDetailPageShowsDistinctVersionsAfterAReRender`; mutation-verified. |
| F3 | Fixed: the download test uses a marker payload. Mutation (route re-renders) now fails it. |
| N1–N5 | Accepted with reasons above. |
| §6 | Accepted as a process gap; an independent M6 review is recommended before M7 ships a document produced here. Recorded in `PROGRESS.md`. |
