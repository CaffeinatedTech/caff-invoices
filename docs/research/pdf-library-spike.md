# ADR-003 spike — which pure-Go PDF library, and the two traps in it

**Status:** resolved (2026-11-28). Decision: **`github.com/phpdave11/gofpdf` v1.4.3**.
This document is the evidence ADR-003 asked for, recorded so the next person does
not repeat it.

The ADR named three candidates and said the spike must pick one and pin it with a
rendered sample of the real layout. It also said the deciding fact would be
"pure Go, deterministic, fast". What it did not anticipate is that the two
strongest candidates differ on all three, in ways only a render reveals — and one
of them has a crash on input a customer name can legally contain.

---

## 1. How the three were measured

Every number below was observed on this machine (Go 1.27.4, linux/amd64) with a
throwaway module, not read from a README. The probe programs are not committed:
they were a render-twice-and-compare, a render-into-a-buffer, and a `pdftotext`
round trip.

| Criterion | `phpdave11/gofpdf` v1.4.3 | `signintech/gopdf` v0.38.6 | `maroto/v2` v2.4.4 |
|---|---|---|---|
| Non-stdlib dependencies of the **root package** | **none** | 3 (`pkg/errors`, `gofpdi`, its own `fontmaker`) | pulls **`pdfcpu`**, `gofpdf`, `gopdf`, `google/uuid`, `xdg-go/stringprep`, YAML … |
| `go.sum` lines added to a fresh module | **13** | 20 | 60+ |
| Byte-identical render, same input, 50 renders in one process | **1 distinct** | 1 distinct | not measured — dependency surface disqualified it first |
| Byte-identical across **separate processes** | **yes** (see §2) | yes | — |
| Deterministic out of the box | **no** — needs `SetCatalogSort` | yes | — |
| Unicode (accented Latin, Greek, Cyrillic) with an embedded TTF | yes | yes | — |
| CJK | renders (font-dependent) | **drops silently** in the probe | — |
| Astral-plane runes (emoji) | **panics** | no panic (drops) | — |
| 20-line A4 page, render time | ~1 ms | ~0.4 ms | — |
| Page size (one A4 page, embedded DejaVu) | ~32 KB | ~29 KB | — |
| API shape | low-level `CellFormat`/`MultiCell` | low-level `Cell`/`SetXY` | grid/row layout |

`maroto/v2` was eliminated on dependencies alone. It is the pleasantest API of the
three, but it reaches `pdfcpu` (itself a large project) for what is one page of
text and rules. For a single-user invoice a dependency tree that size is a
liability with no matching benefit, and S12 asks for a justification per
dependency; "it was nicer to write" is not one.

Between the other two, **gofpdf wins on the dependency count** (zero non-stdlib in
the root package is the strongest possible answer to S12) and on UTF-8 handling of
the scripts an Australian customer list is likely to contain. It **loses on
determinism out of the box**, which is a real cost, and it **panics on emoji**,
which is a real defect. Both are contained, and both are documented below rather
than hidden.

---

## 2. Trap one — gofpdf is not deterministic by default, and looks like it is

F9.2 requires byte-identical re-renders. A naive test — render twice, compare —
**passes** on gofpdf without any fix, because within one process the map iteration
that writes the resource catalog happens to order consistently often enough that a
two-render check is a coin flip. It took **50 renders** to see it:

```
distinct outputs in-process: 4
  5259ff65ac73 2
  09ce1321f598 15
  103e7c593dda 1
  f088c65fde04 2
```

The cause is `putfonts`, which iterates `map[string]fontFileType` to write the
`/Font` resource dictionary. Go randomises map iteration order per range
statement, so the *same document* serialises its font references in a different
order on different runs. The bytes differ; the page does not.

**The fix is one call:** `f.SetCatalogSort(true)` sorts the catalog. With it, 50
renders gave one hash, and — the test that actually matters — **five separate
process invocations produced identical bytes**:

```
$ for i in 1..5; do ./render > gr$i.pdf; done
$ md5sum gr?.pdf
13b62d2b3e018fd2fb9ab95fe7df6909  gr1.pdf
13b62d2b3e018fd2fb9ab95fe7df6909  gr2.pdf   … all five identical
```

The second determinism input is the clock: gofpdf defaults `CreationDate` and
`ModDate` to `time.Now()`. `internal/pdf` sets both to the invoice's own issue
date. The test for *that* cannot be "render twice in a row" — both renders happen
inside the same second and format to the same string. It has to **sleep past a
second boundary**, which is why `TestRenderIsDeterministicAcrossAChangedClock`
takes ~1.1 s and is skipped under `-short`.

Both traps are pinned by tests that fail when the fix is reverted; the mutation
audit in `PROGRESS.md` records the observed failures.

---

## 3. Trap two — gofpdf panics on runes above U+FFFF

A customer called `Zoë 🔧 Welding`, or a line description with an emoji, crashes
the renderer:

```
panic: runtime error: index out of range [65536] with length 65536
  gofpdf.(*Fpdf).generateCIDFontMap
```

The library builds a `[65536]int` lookup for the CID font map and indexes it with
the rune value; U+1F527 is 128,295. This is a library bug, and it is not fixed by
choosing a different font — the same panic occurs with DejaVu, Liberation Sans and
Noto Sans. (gopdf does not panic; it silently drops the glyph. Silent loss is worse
for a legal document than a loud replacement, so gofpdf's crash does not on its own
make gopdf the better choice.)

**The fix is a guard, not a workaround:** `internal/pdf/text.go` replaces any rune
above U+FFFF with U+FFFD before it reaches the library, folds control characters to
spaces, and collapses whitespace. Every string the renderer draws goes through it.
`Render` also has a `recover` backstop that turns any residual library panic into
an error, so a defect is a refused issue rather than a dropped HTTP connection.

Tested: `TestRenderRefusesRunesTheFontCannotIndex` draws emoji in the customer
name, a line description and the notes, and asserts the rest of the text survives.
Tested that the sanitiser is not over-eager: `TestLayoutSurvivesLongAndUnicodeText`
draws `Zoë Müller`, Greek, Cyrillic and curly quotes and asserts they are printed.

---

## 4. What the chosen library renders

The acceptance sample is committed at `docs/reviews/fixtures/invoice-sample.pdf`
(synthetic data only). `go test ./internal/pdf/` re-renders the same Document and
asserts the committed bytes still match, so the fixture is a **regression test**,
not a screenshot; `UPDATE_FIXTURES=1` regenerates it when a layout change is
intended. The live drill produced the same layout through the real handler chain
(`docs/reviews/M6-documents.md`).

Observed on the sample: `pdfinfo` reports "no syntax or stream encoding errors",
`qpdf --check` says "the file may still contain errors that qpdf cannot detect"
(its standard caveat, not a warning about this file), the page is A4, both dates
are the invoice's, and `pdftotext -layout` extracts every figure.

---

## 5. Consequences

- The dependency is `github.com/phpdave11/gofpdf v1.4.3`, exact-pinned, and it is
  the **only** new module dependency of M6. One-line justification: *the standard
  library cannot emit a PDF, and this library is the only candidate whose root
  package imports nothing outside the standard library.*
- Two font files (~1.3 MB of TTF) are committed under `internal/pdf/fonts/` with
  their Bitstream Vera license, because the runtime must not depend on system
  fonts. gofpdf subsets them, so the embedded cost is ~9 KB per face per document,
  not the source size.
- `GeneratorVersion` (currently 1) is bumped whenever a render of the same invoice
  would produce different bytes. The stored-document identity is the content hash,
  not this number — see the M6 migration — so a bump appends rather than replaces.
- If invoice design ever needs real HTML/CSS, ADR-003's escape hatch stands: render
  the `html/template` to PDF with a headless browser in a **build-stage-only**
  tool, never the runtime image.
