# Review — M14 blocker fixes, round 2 (parser stream guards)

- **Reviewer:** a fresh adversarial subagent session, no build memory. Worked in a disposable
  worktree at `f7fccae` with a differential worktree at `70777f6`. Nothing written to the
  repository.
- **Orchestrator note:** the verdict below is **BLOCKED** and the orchestrator reproduced
  findings F1, F2 and F3 independently before accepting them (the numbers are in the resolution
  table at the end). This report is committed unedited apart from this preamble; no finding was
  removed.
- **Round 1** is `docs/reviews/M14-review.md` (the original milestone review, BLOCKED).
  **Round 1.5** is the review of the first four fixes, which found P-F1 still open for
  truncated streams; that finding is recorded in this file's resolution table as R-F1 because
  the round-1.5 report was returned as session output rather than committed (an orchestrator
  process error, noted so the gap is visible rather than hidden).

# Review — P-F1/P-F2, second adversarial round (part (c), the delimiter-balance scan)

- **Reviewer:** adversarial subagent, fresh context, no build memory. Worked in `/tmp/rev3-all` (f7fccae) with a differential worktree at `70777f6`. Nothing written to `/home/adam/projects/caff-invoices`.
- **Date:** 2026-12-01
- **Scope:** `1428291` (merged `f7fccae`), parts (a) decode-error refusal, (b) single-parse refusal path, (c) `unbalancedDelimiter`. Files: `internal/banking/pdfdoc.go`, `internal/banking/westpac_pdf.go`, `internal/web/statements.go`, `internal/banking/content_streams_test.go`, `internal/web/m9_acceptance_test.go`. Requirements: F7.1/F7.3/F7.3a, F7.10, Q4, S-rules on untrusted input.
- **Verdict: BLOCKED** — one unguarded stream still hangs the parser and leaks a spinning goroutine per upload.

## Claims I verified independently

| # | Claim / requirement | Observed at `f7fccae` | Result |
|---|---|---|---|
| 1 | Headline: no malformed document can hang the parser (`maxParseTime` is a net, not the mechanism) | **`/ToUnicode` CMap stream is not guarded.** A 1093-byte upload at the real HTTP route: `status=422 elapsed=5.001330002s goroutines 3->4`. Direct `banking.Parse`: truncated deflate 5.000496s `gor 2->3`, half deflate 5.000854s `gor 3->4`, unbalanced plain `(abc` 5.001146s `gor 4->5`. Four sequential identical uploads: `2->3->4->5->6`. Refused only by the 5 s deadline; the goroutines never die. | **FAILED — F1** |
| 2 | Part (a) closes the truncated-stream class | `/Length ` short on a deflated `/Contents`: 70777f6 = 5.000s hang, `gor 2->3`; f7fccae = 0.19 ms page-naming "damaged" refusal, `gor 2->2`. Independently reproduced, not taken from the shipped test. | **PASS** |
| 3 | Part (c) closes the unbalanced-delimiter class | `(`, `(abc`, `(a\)`, `(abc\`, `[`, `[1 2`, `<<`, `<< /A 1`, `<41`, `<4`: at 70777f6 each hangs 5.000s with `gor +1`; at f7fccae each refuses in 135–211 µs, `gor 2->2`, page-naming `ProblemUnreadable`/`malformed`. Load-bearing, confirmed. | **PASS** |
| 4 | Part (c) fails open: braces, stray close tokens, comments, `%` in strings | `{1`, `]`×3, `>>`×3, `% (unclosed` in a comment and at EOF, `(100% (x))` → all parse; library-level probe shows these never hung anyway (40 µs, 0 texts). Positive controls hold. | **PASS** |
| 5 | Positive control: `/Length` pessimistic still parses | Deflated +1 and +64 → identical 11 rows (`TestAnHonestLengthStillParsesToTheSameRows`). Uncompressed +400 → refuses at f7fccae (see F4). | **PASS with note (F4)** |
| 6 | Part (b): refusal path is single-parse and nothing lost | `statementConfirmModel(r, format, …)` has no `[]byte` (statements.go:383); format threaded from the one parse; `TestTheRefusalScreenIsBuiltWithoutTheUpload` pins it. HTTP refusal: `rows=0 quarantine=0`. The two balance inputs were already always rendered "(CSV only)" (statements.html:72,80), so `CSVNeedsBalances` being template-unwired is pre-existing, not lost here. | **PASS** |
| 7 | A refused parse writes nothing at the HTTP layer, for the new shapes | Truncated-stream upload: 422, 0 rows, 0 quarantined, <1 s, no goroutine left (shipped test; re-ran in the full suite). **`/ToUnicode` upload: 422, 0 rows, 0 quarantined, but 5.0 s and +1 goroutine.** | **PASS on data safety; FAILED on cost — F1** |
| 8 | Q4: 40-page / 800-transaction PDF parses in < 2 s | Mine: 200,455-byte, 40-page, 800-row statement — **f7fccae best 144.5 ms / last 176.2 ms, 64.5 MiB allocated**; **70777f6 best 165.2 ms / last 165.3 ms, 64.2 MiB**. Delimiter scan + retained bytes cost nothing measurable at real size. | **PASS** |
| 9 | New memory cost is bounded by `maxPageContentBytes`, not `maxPDFPages × 1 MiB` | Content exactly 1 MiB: f7fccae 1.021 s / 353 MiB vs 70777f6 978 ms / 349 MiB (library glyph work dominates). Content 1 MiB+1: f7fccae 2.76 ms / 5.5 MiB vs 70777f6 1.60 ms / 1.6 MiB — the delta is the retained slice. `contentStreams` rebinds `decoded` per stream and refuses on the first page over the cap, so at most **one** 1 MiB+1 slice is live at a time. Worst case is 1 MiB, not 200 MiB. | **PASS** |
| 10 | Corrected `maxPageContentBytes` headroom arithmetic (M14-review F3) | Real statement page: my fixture 5,514 B / 1 page; dense 40-page document 200,455 B / 40 = 5,011 B per page — inside the claimed 2.4–5.5 KB. At the cap, 1,048,576 B produced 31,775 runs = **33 B/run**, below the comment's claimed 53 B floor. | **PASS on the constant; note on the range (F6)** |
| 11 | Every new guard test bites when its fix is reverted | **Not verified by reverting** — I ran out of wall clock. What I did instead is stronger for (a) and (c): an independent differential at `70777f6` showing hang→refusal. Part (b) is pinned structurally (signature change). | **PARTIAL — stated plainly** |
| 12 | `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean, offline | All clean; `go test ./... -timeout 900s` green across all 13 entries, `EXIT=0` (banking 0.556 s, web 36.2 s, store 5.3 s). | **PASS** |
| 13 | M-F1 (backup umask) / M-F2 (allocator test) still closed | Suite green covers them; I did **not** re-probe the `0666` window or re-run the allocator mutant this round. | **NOT VERIFIED** |

## Findings

### F1 — A truncated `/ToUnicode` CMap stream still hangs the parser for the full deadline and leaks one spinning goroutine per upload [blocker]

**Requirement:** F7.10 / P-F1 residual. The commit explicitly claims the residual is "narrow" and reachable only by "a document that defeats all three structural checks". It is not: it is reachable by a document that never meets them.

**Exact reproduction** (public API, one page, `/Contents` a perfectly valid statement, `/F1` naming a truncated `/ToUnicode`):

```go
ops  := statementOps()                                    // a full 11-row statement, parses+verifies
def  := zlib("begincmap 1 begincodespacerange <00> <ff> endcodespacerange endcmap")
objs := []string{
  "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
  "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
  "<< /Length <len(ops)> >>\nstream\n"+ops+"\nendstream",
  "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 32 /LastChar 126 /Encoding /Identity-H /ToUnicode 6 0 R >>",
  "<< /Filter /FlateDecode /Length <len(def)-1 >>\nstream\n"+string(def)+"\nendstream",   // one byte short
}
```
Same fixture with an honest `/Length` (control): **372 µs**, "no transactions found". With `/Length` one byte short: **5.000496 s, goroutines 2→3, "This PDF could not be read within 5s"**. Deflate halved: 5.000854 s, `2→3`. Plain unbalanced `"<< /Length 6 >>\nstream\n(abc\nendstream": 5.001146 s, `2→3`.

At the real authenticated route (`env.uploadStatement`, 1093-byte multipart POST to `/statements`):
`upload 1093 bytes: status=422 elapsed=5.001330002s goroutines 3->4 rows=0 quarantine=0`.

Accumulation, four sequential uploads of the same 5724-byte document:
```
repeat 0: 5.000163s gor 2->3
repeat 1: 5.000974s gor 3->4
repeat 2: 5.000517s gor 4->5
repeat 3: 5.000277s gor 5->6
```

**Mechanism (source proof).** `glyphRows` (pdfdoc.go:127) gates `page.Content()` (pdfdoc.go:147) on `contentStreams` (pdfdoc.go:254), which applies `checkContentFilter` → `decodedContent` (pdfdoc.go:364) → `unbalancedDelimiter` (pdfdoc.go:409) **to `/Contents` only**. `Content()` → `readContent` → `Tf` → `p.Font(f).Encoder()` (`page.go:161-166`, `:921-923`) → `getEncoder` → `charmapEncoding()` (`page.go:191-199`) → `readCmap(toUnicode)` (`page.go:341`) → `Interpret(toUnicode, …)`. That is the same `buffer`/lexer with the same fabricated-`'\n'` loop (`lex.go:83-92` `readByte`, `:120-138` `reload` sets `eof` only on `io.EOF`). `checkFilterName` (pdfdoc.go:502) allow-lists only `FlateDecode`/`ASCII85Decode`, but it is only ever called on `/Contents`'s `/Filter`, so a `/ToUnicode` with `/Filter /Bogus` reaches `applyFilter`'s panic and is recovered cheaply (281 µs) — the decode path is what is unguarded, not the filter name.

This is not an artificial shape: `getEncoder` reaches `charmapEncoding` whenever the font names a `/ToUnicode` stream, which is normal for any PDF that embeds subset fonts — including any statement re-saved, or "printed to PDF". The committed Westpac fixture is Type1 Helvetica with `/Widths` and no `/ToUnicode`, which is exactly why no test sees this.

**Expected:** a malformed stream anywhere in the document is refused in milliseconds.

**Smallest fix:** in `glyphRows`, before `page.Content()`, run the existing three checks over each font's `/ToUnicode` stream — `for _, name := range page.Fonts() { if v := page.Font(name).V.Key("ToUnicode"); v.Kind() == pdf.Stream { checkContentFilter(v, n); decoded, err := decodedContent(v, n); if err != nil { return nil, err }; if unbalancedDelimiter(decoded) { return nil, malformedContent(n) } } }`. ~12 lines, no new helpers, same refusal vocabulary. Test: the fixture above must refuse in < 250 ms with `gor 2→2`.

---

### F2 — The delimiter scan refuses a legitimate statement that carries an inline image with an unbalanced `(`/`[`/`<` in its binary payload; the message blames the file [should-fix]

**Requirement:** F7.3 (a refused import blocks a real one); AGENTS.md "the failure mode is a refused statement import".

**Exact reproduction.** A 5,514-byte statement that parses to 11 rows and passes `Verify` (baseline: `err=<nil>, rows=11, verified=true, 4.355 ms`), with one inline image appended:

```
BI /W 1 /H 1 /CS /G /BPC 8 ID \x5b\xff\xff\xff EI        -> 196µs, refused, rows=-1, verified=false
BI /W 1 /H 1 /CS /G /BPC 8 ID \x5b\x5b\xff\xff EI        -> 227µs, refused
BI /W 1 /H 1 /CS /G /BPC 8 ID \x3c\xff\xff\xff EI        -> 206µs, refused
BI /W 1 /H 1 /CS /G /BPC 8 ID \x3c\x3c\xff\xff EI        -> 170µs, refused
BI /W 1 /H 1 /CS /G /BPC 8 ID \x28\xff\xff\xff EI        -> 245µs, refused
BI /W 1 /H 1 /CS /G /BPC 8 ID \x29\xff\xff\xff EI        -> 4.542ms, rows=11, verified=true   (passes)
BI /W 2 /H 2 /CS /G /BPC 8 /F /AHx ID <PNG-ish, 0x5b> EI -> 236µs, refused
```
All refusals read: `Page 1 of the PDF is malformed: part of its content is opened and never closed, so its transactions cannot be read. Download the statement again and retry.`

**Differential at `70777f6`, same documents:** `0x5b` → 4.508 ms, **rows=11, verified** (passed); `0x5bx2` → 3.997 ms passed; `0x3c` → 4.035 ms passed; `0x3cx2` → **5.000571 s, gor 2→3** (hung); `0x28` → **5.000125 s, gor 4→5** (hung); `0x29` → 2.523 ms passed; PNG `0x5b` → 2.274 ms passed.

**Rate.** Pseudo-random high-entropy payloads injected into an otherwise-valid statement: 4 B → 4 %, 64 B → 44 %, 1 KiB → 90 %, 4 KiB → 94 % refused. Printable-ASCII payloads: 16 B → 38 %, 256 B → 56 %.

**My judgement, as asked.**

1. *Is it a regression?* It is **two things at once, and both are real.** For the shapes that hung at `70777f6` (`0x3cx2`, `0x28`) it is a straight improvement: 5 s plus a permanently spinning goroutine becomes a 200 µs refusal. For the shapes that **parsed and verified** at `70777f6` (`0x5b`, `0x3c`, `0x5bx2`, the PNG payload) it is a **behavioural regression**: import worked on the previous revision and now refuses. The orchestrator's framing — "the same document hangs at 70777f6, so the refusal is not a regression" — is true for the unbalanced payloads and false for the balanced ones. That distinction matters and I would not let it go unstated.
2. *How likely is a real statement?* For this institution, low: the committed Westpac eStatement is text-only, no image object at all, so today's exposure is nil. For the parser as a general statement reader, moderate: high-entropy compressed image data (DCT/Flate) contains `<`/`[`/`(` at roughly 3 % per byte each, so a 1 KiB compressed logo is refused ~90 % of the time by measurement. A hand-drawn 1-bit bitmap of `0x00`/`0xFF` (the orchestrator's case) and any payload with balanced delimiters passes — I confirm that.
3. *Is the message misleading?* **Yes, and independently of the severity question.** "Part of its content is opened and never closed" asserts the document is malformed. It is not; the parser cannot lex `BI … ID … EI` binary data. "Download the statement again and retry" is advice that will never work. That is a wrong sentence on a screen the owner acts on.

**Severity: should-fix, not blocker.** Reasons: nothing is written (F7.3 holds), the refusal is fast, it names the page, and every newly-refused document is one that at least one sibling shape of which used to hang — so the change is net-positive for availability and net-negative for exactly one thing: documents that previously parsed. I would not block the merge on it, but I would not ship a general statement importer without it either.

**Smallest fix (two options, in preference order):**
- Teach the scanner to skip inline-image data: after matching the `ID` keyword following a `BI`, advance to the next whitespace-delimited `EI`. Inline images are precisely a construct the scanner does not understand and should not judge, and the commit's own rule is "fails OPEN on anything it does not fully understand". Add the missing positive control: a balanced inline image **and** one with an unbalanced `[` in its payload must both parse to 11 rows and verify.
- If the real statements are known to carry no inline images, accept the limitation in writing and change the sentence to name the limitation, not the file: "Page %d contains an embedded image, which this parser does not read. Export the statement again without images, or as CSV." That converts a mystery into an instruction for the cost of one string.

Either way, a test is missing today: `TestBalancedButUnusualOperatorsStillParse` has no inline-image case, which is why `.git`-green did not catch this.

---

### F3 — `DecodeParms /Columns` is unguarded: a 1,061-byte upload allocates 16 GiB before the decode bound can fire [should-fix]

**Requirement:** F7.10 / P-F2 ("bound the parse before the work, not after it"). The class the commit claims to close is still open through a sibling parameter.

**Exact reproduction.** `/Contents` = `<< /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns N >> /Length <len> >>` with a 20-byte deflate body; document 1,055–1,061 bytes.

| `Columns` | f7fccae | f7fccae alloc / Sys Δ | 70777f6 alloc / Sys Δ |
|---|---|---|---|
| 1,000 | 176 µs | 104 KiB | — |
| 1,000,000 | 543 µs | 2.0 MiB | — |
| 67,108,864 | 1.339 ms | 128.1 MiB / 136.7 MiB | 256.2 MiB / 273.4 MiB |
| 536,870,912 | 2.772 ms | 1,024.1 MiB / 1,034.0 MiB | — |
| 2,147,483,648 | 5.379 ms | 4,096.1 MiB / 4,109.3 MiB | — |
| 8,589,934,592 | 1.116 s | **16,384.1 MiB / 16,410.1 MiB** | — |

All of them return a refusal ("its content stops part-way through") — no hang, no leak. But the allocation happens *inside the filter*, before a single byte reaches `io.LimitReader`, because `pngUpReader` allocates `make([]byte, 1+columns)` twice from an uploader-written integer (`read.go:879`) and the parser never inspects `/DecodeParms`. The commit's cost claim — "Holding one page's content costs at most maxPageContentBytes (1 MiB) … the memory is a rounding error" — is falsified: our bound measures the filter's *output*, not its scratch.

**Severity: should-fix.** Each request is one transient spike and the process survived here, but 16 GiB from 1 KB on a small container is an OOM-kill, and P-F2's whole point was that a declared number must not amplify into work.

**Smallest fix:** in `checkContentFilter`, when `/DecodeParms` is a dict, refuse a `/Columns` above a sane bound (e.g. 64 KiB) or an unsupported `/Predictor`, with a page-naming refusal. A statement content stream does not need a PNG predictor; refusing it names a page and costs nothing legitimate.

---

### F4 — The "`/Length` long is harmless" claim is only true for deflate; on an uncompressed stream a long `/Length` is now a refusal [note]

Reproduction: `/Contents` uncompressed, `/Length` = `len(ops)+400`. f7fccae: 145 µs, `Page 1 … malformed`. 70777f6: 5.000745 s hang, `gor 2→3`. The overrun scoops in `endstream`, `endobj` and the start of the next object, and the scan refuses the resulting tail. Again hang→refusal, so not a regression, but the commit's stated asymmetry (short hangs, long is harmless, "zlib terminates at the deflate end marker") describes deflate only, and `TestAnHonestLengthStillParsesToTheSameRows` tests only deflated streams. Smallest fix: one line in the comment, or one test case with a plain stream at `+1`.

### F5 — A string opened in one `/Contents`-array stream and closed in the next is refused: correct, not a false refusal [note]

`/Contents [4 0 R 6 0 R]` with `ops+"(abc"` and `"def)"`: f7fccae 165 µs refusal; 70777f6 5.001734 s hang. Also `array_good_bad` (good stream + `[1 2`): f7fccae 180 µs, 70777f6 5.000278 s. A bank would not split a string across streams, but more importantly the library calls `Interpret` once per stream with a fresh buffer, so the construct is unreadable by the library too. Refusing is right. No action.

### F6 — The corrected headroom comment's 53 B/run floor is still ~1.6× too high [note]

The comment (pdfdoc.go:53-70) says a statement-shaped run costs 53–91 B, so 10,000 runs is 0.52–0.87 MiB. My measurement at the cap: 1,048,576 B of `BT /F1 10 Tf 48 700 Td (x) Tj ET\n` = **33 B/run**, so the minimal form is 0.34 MiB at 10,000 runs and the 1 MiB cap binds above ~31,000 runs, not 11,500–19,800. The constant remains right for the stated reason (a real page is ~5 KB, so 1 MiB is ~200× headroom) and my measured real-page figures (5,514 B single page; 5,011 B/page on the dense 40-page document) sit inside the claimed 2.4–5.5 KB. Only the range needs widening.

### F7 — The residual is not "narrow", and the ponytail note understates it [note, evidence in F1]

`westpac_pdf.go:527-541` says the leak needs "a document that defeats all three structural checks". `/ToUnicode` does not defeat them; it bypasses them, and no cleverness is required — any PDF that embeds a subset font and is truncated, or any PDF where someone corrupts a CMap, reproduces it. The note should say: *any stream the library interprets — `/Contents`, `/ToUnicode`, and any future one — is a leak point unless it passes the same three checks; today only `/Contents` does.*

## Attacks I attempted and could NOT land

Every item below was driven through `banking.Parse` in an isolated process, timed, and checked for `runtime.NumGoroutine()` before/after. At f7fccae all returned in **135–211 µs** with `gor 2→2` unless noted.

**Delimiter shapes (all refused, page-naming, no leak):** `(` alone; `(abc`; `(a\)`; `(abc\` (backslash at EOF); an escaped close after an open paren; `[`; `[1 2`; `{1` (parses — never hung); `<<`; `<< /A 1`; `<41`; `<4` (one nibble); a literal string embedded in a real statement line (`BT /F1 10 Tf 48 760 Td (01/08/26 SOMETHING 100.00 Tj ET`). Individually confirmed to hang at 70777f6: `[`, `[1 2`, `<<`, `<< /A 1`, `(`, `<41`, `<4`.

**Shapes that pass and must (positive controls):** balanced `[ ]` and `[1 2]`; `<< /A 1 >>`; `<414243>`; `{1}`; `(a(b)c)`; `(a\)b)`; `(a\(b)`; `% (unclosed` inside a comment; `% (unclosed` at EOF with no newline; `(100% (x))`; stray close tokens `]]]` and `>> >> >>` (library returns in 40 µs — they never hung); `q`×100,000 balanced (45.384 ms); nested `<<` depth 5,000 (4.146 ms); empty content; `TJ` with a 50,000-element array (42.92 ms, refused by `maxPageGlyphs`).

**`/Contents` structure:** self-referential page, array mixing a good stream with an unbalanced one, 8 pages with page 7 broken (`Page 7 … malformed`, 17.754 ms, `gor 2→2`), empty array, `null`, dict, name, integer — all covered by the shipped suite and all refused fast.

**Inline images:** PNG-signature payload with `0x5b`; DCT/JFIF-framed payload; `/AHx` hex-form data; payload of only `0x29`; payload of `]]]>>`; 1-bit bitmap of `0x00`/`0xFF`. All of these pass except the F2 shapes.

**Filters:** unknown `/Filter /Bogus` on a `/Contents` and on a `/ToUnicode` — both recovered to a page-naming refusal in 281 µs.

**Differential / no-regression:** parse-and-dump over every committed fixture (`clean`, `singlePage`, `sabotaged`, `csvClean`) at 70777f6 vs f7fccae: **byte-identical output** (`IDENTICAL PARSE OUTPUT ACROSS REFS`, 77 lines) — formats, institution, opening/closing, printed totals, all 11 rows with dates/amounts/balances, and `Verify` results. Every document that parsed before still parses; every refusal that changed was hang→refusal, except F2's balanced inline-image cases.

**What I could not land, and it is the point:** I could not hang the parser **through `/Contents`**. The three guards plus the deadline hold against every `/Contents` shape I could construct. I hung it through `/ToUnicode` (F1) and I amplified through `/DecodeParms` (F3).

**Not attempted (stated plainly):** the 200-pages-each-one-byte-short case (I built it but the wall clock ran out before I captured the number); reverting each of (a)/(b)/(c) to watch the shipped named tests fail; `go test ./internal/banking -race` and `go test ./internal/store -race`; re-probing the M-F1 umask window and the M-F2 allocator mutant.

## Notes

- **Cleanliness:** `/tmp/rev3-all` at f7fccae, `git status --porcelain` empty, zero untracked files. Both scratch worktrees (`/tmp/rev2`, `/tmp/rev2-old`) removed and pruned; only the pre-existing `/tmp/fix-*`, `/tmp/pre-fix` worktrees remain. `/home/adam/projects/caff-invoices` never touched.
- **Parts (a), (b), (c) as engineering:** (a) is correct and correctly reasoned — the three-outcome analysis of the lexer's non-`io.EOF` error is exactly right and the positive control on `/Length` long is the right shape. (b) is the best part of the commit: making the second parse a *signature* change rather than a line a future author might re-add is the correct way to pin a cost defect. (c) is well-scoped and genuinely fails open on everything I threw at it except inline images — the failure mode is the one its own ponytail note predicted, and the note's stated consequence (a refused import) is accurate.
- **The commit message is more confident than the code.** "Docs reviewed, every guard load-bearing, 8 hanging shapes refuse in 0.06–0.2 ms" is true of the shapes tested. "Defence in depth … fourth: the deadline" implies the deadline is the only remaining net, which is what makes the `/ToUnicode` bypass a blocker rather than a note: the reader of that message would conclude the class is closed.
- **Q4 verdict:** comfortable. 144–176 ms for 40 pages / 800 rows against a 2 s target, and the new scan's cost is unmeasurable at that size (f7fccae is within noise of, and possibly slightly faster than, 70777f6). Worst-case new memory is one 1 MiB slice, not 200.

## Recommendation to the orchestrator

Fixed before merge:
1. **F1** — guard `/ToUnicode` (and any other stream the library interprets) with the same three checks in `glyphRows`; add the truncated-CMap test. This is the blocker and it is ~12 lines.
2. **F3** — bound `/DecodeParms /Columns` in `checkContentFilter`; add the 16 GiB-style fixture at a small bound.

Fixed before this is relied on for any statement whose PDF carries a logo:
3. **F2** — skip `BI … ID … EI` payloads in the scanner, or rename the refusal to name the limitation; add a balanced-inline-image positive control either way.

Report-only: F4 (comment), F5 (no action), F6 (widen the range), F7 (restate the residual).

**Verdict: BLOCKED** — F1 reproduces a 5.001 s hang and a permanent spinning goroutine per upload at `f7fccae`, at both the `banking.Parse` and HTTP layers, through a stream the three new guards never inspect.