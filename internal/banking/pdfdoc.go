package banking

// The geometry layer: turning a PDF page into visual rows of words, and turning a
// header row into money columns.
//
// This is the part the prototype proved and the part every other rule depends on,
// so it is kept apart from the Westpac-specific parse. It knows nothing about
// Westpac except the three column names, which are the words a bank prints above
// its money columns.
//
// Why coordinates and not text: a statement's font is not monospace, so
// pdftotext-style fixed-width output drifts. The prototype's measurements are in
// docs/research/bank-statement-parsing.md §6 — a table row's cells arrive as
// separate drawn runs, and the only stable anchor is where each glyph was drawn.
//
// Why words and not glyphs: a money figure is drawn as one run per character in
// some PDFs and as one run for the whole figure in others. Clustering glyphs by
// horizontal gap reconstructs the token either way, which is why the same code
// reads the real statement and a generated fixture.
//
// The two tolerances are derived from the page's own font size rather than
// hardcoded in points. The PDF library reports coordinates in a scaled user space
// whose factor is not fixed (a 595pt page arrives as ~8260 units in one document
// and 595 in another), so a tolerance in points would be wrong on one of them. An
// em is an em in any scale.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dslipak/pdf"
)

const (
	// maxPageGlyphs bounds the number of drawn text runs a single page may contain. A dense
	// statement page draws a few hundred; ten thousand is two orders of magnitude of headroom
	// and still small enough that the row clustering below stays fast.
	maxPageGlyphs = 10_000
	// maxPageTextBytes bounds the characters a page may carry. A statement page is a few
	// kilobytes of text; 256 KiB is generous for a dense A4 table and refuses the sizes a
	// decompression bomb produces.
	maxPageTextBytes = 256 << 10
)

// glyph is one drawn text run, in the page's own coordinate space. Y grows
// upward, so a row higher on the page has a larger Y.
type glyph struct {
	text   string
	x0, x1 float64
	y      float64
}

// word is a run of glyphs with no significant gap between them. x1 is the right
// edge, which is what money columns are matched on.
type word struct {
	text   string
	x0, x1 float64
}

// textRow is one visual line: words left to right, all at the same baseline.
type textRow struct {
	y     float64
	words []word
}

// text joins the row's words with single spaces. It is what the summary and
// header readers scan, and it is only ever used for text matching — never for
// column assignment, which uses word edges.
func (r textRow) text() string {
	var b strings.Builder
	for i, w := range r.words {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w.text)
	}
	return b.String()
}

// pdfPage is one page's rows in reading order (top to bottom).
type pdfPage struct {
	number int
	rows   []textRow
}

// glyphRows groups a page's glyphs into visual rows and words.
//
// Row clustering: the tolerance is a small fraction of the page's largest font.
// Glyphs on one visual line share an exact baseline in every statement measured
// (delta 0), while adjacent lines are at least one leading apart, so a tight
// tolerance is both safe and scale-independent. A generous one merges a heading
// with the line beneath it, which is how "Account Name" ends up glued to
// "Westpac Business One".
//
// Word clustering: split where the horizontal gap exceeds a small fraction of an
// em. Inter-letter gaps are zero for a drawn run and a fraction of a point for
// positioned glyphs, while a word space is a quarter of an em or more. Explicit
// space glyphs are dropped and act as separators, so both ways of drawing a space
// produce the same word boundaries.
func glyphRows(page pdf.Page) ([]textRow, error) {
	texts := page.Content().Text
	if len(texts) == 0 {
		return nil, nil
	}
	// A page's text is bounded before it is turned into strings and rows.
	//
	// This is the mitigation F7.10's comment claims but did not have: the PDF library inflates
	// content streams with no size limit, so a small upload becomes an arbitrarily large glyph
	// list (measured: a 4 KB upload expanded to 1 MiB of text and cost 458 GB of allocation
	// over two minutes, because glyphs were joined with `+=` and rows were copied). The upload
	// cap bounds bytes on the wire, not this. Refusing a page that claims more text than a
	// statement could hold turns an out-of-memory into a parse error the owner can read.
	if len(texts) > maxPageGlyphs {
		return nil, fmt.Errorf("banking: this page draws %d text runs, which is more than a statement can contain (%d)",
			len(texts), maxPageGlyphs)
	}
	total := 0
	for _, t := range texts {
		total += len(t.S)
		if total > maxPageTextBytes {
			return nil, fmt.Errorf("banking: this page's text is larger than a statement can contain (%d bytes)", maxPageTextBytes)
		}
	}

	var maxSize float64
	for _, t := range texts {
		if t.FontSize > maxSize {
			maxSize = t.FontSize
		}
	}
	if maxSize <= 0 {
		// A page with no usable font metric cannot be parsed by geometry. Fall back to
		// a nominal em so the tolerance is still sane rather than zero.
		maxSize = 10
	}
	yTol := 0.05 * maxSize // baseline jitter only
	xTol := 0.15 * maxSize // an inter-word space is ~0.25em

	glyphs := make([]glyph, 0, len(texts))
	for _, t := range texts {
		if t.S == "" || t.S == "\n" {
			continue
		}
		glyphs = append(glyphs, glyph{text: t.S, x0: t.X, x1: t.X + t.W, y: t.Y})
	}
	if len(glyphs) == 0 {
		return nil, nil
	}
	// Top of the page first. The library's Y grows upward, so descending Y is
	// reading order; X ascending within a line is left to right.
	sort.SliceStable(glyphs, func(i, j int) bool {
		if glyphs[i].y != glyphs[j].y {
			return glyphs[i].y > glyphs[j].y
		}
		return glyphs[i].x0 < glyphs[j].x0
	})

	var rows []textRow
	var current []glyph
	flush := func() {
		if len(current) == 0 {
			return
		}
		if r, ok := buildRow(current, xTol); ok {
			rows = append(rows, r)
		}
		current = nil
	}
	for _, g := range glyphs {
		if len(current) > 0 && abs(g.y-current[0].y) > yTol {
			flush()
		}
		current = append(current, g)
	}
	flush()
	return rows, nil
}

// buildRow clusters one baseline's glyphs into words, left to right.
func buildRow(glyphs []glyph, xTol float64) (textRow, bool) {
	sorted := make([]glyph, len(glyphs))
	copy(sorted, glyphs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].x0 < sorted[j].x0 })

	row := textRow{y: sorted[0].y}
	var (
		text   strings.Builder
		start  float64
		end    float64
		haveIn bool
	)
	endWord := func() {
		if text.Len() == 0 {
			haveIn = false
			return
		}
		row.words = append(row.words, word{text: text.String(), x0: start, x1: end})
		text.Reset()
		haveIn = false
	}
	for _, g := range sorted {
		if isSpace(g.text) {
			endWord()
			continue
		}
		if haveIn && g.x0-end > xTol {
			endWord()
		}
		if text.Len() == 0 {
			start = g.x0
			haveIn = true
		}
		text.WriteString(g.text)
		end = g.x1
	}
	endWord()
	return row, len(row.words) > 0
}

// isSpace reports a glyph that is only whitespace. It separates words but is never
// part of one: keeping it would make a money token " 1,234.56" and fail the money
// test on a trivial detail.
func isSpace(s string) bool {
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\u00a0' && r != '\u2007' && r != '\u202f' {
			return false
		}
	}
	return true
}

// moneyColumns are the right edges of the DEBIT, CREDIT and BALANCE headers.
//
// The right edge, not a band: money is right-aligned exactly at its column, so the
// test is proximity to that edge. A left-anchored band wide enough for
// "$1,234,567.00" would overlap the neighbouring column, and a shifted layout
// would then silently steal a figure — which is precisely the failure the
// prototype's sabotage tests were written to catch.
type moneyColumns struct {
	debit, credit, balance float64
	// tol is how far a figure's right edge may sit from an edge and still belong to
	// that column. It is derived from the closest pair of columns, so it can never be
	// wide enough to reach the wrong one.
	tol float64
}

// moneyColumnsFromRow recognises a table header and reads the column edges.
//
// All three of DEBIT, CREDIT and BALANCE must be present. DATE is not required: a
// header that lost its DATE word still describes its money columns, and refusing
// it would turn a cosmetic change into a failed import. The three words are also
// what stops a summary line ("Opening Balance", "Closing Balance") being mistaken
// for a header — those contain "balance" alone.
func moneyColumnsFromRow(row textRow) (moneyColumns, bool) {
	var c moneyColumns
	var haveDebit, haveCredit, haveBalance bool
	for _, w := range row.words {
		switch upperTrim(w.text) {
		case "DEBIT", "DEBITS":
			c.debit, haveDebit = w.x1, true
		case "CREDIT", "CREDITS":
			c.credit, haveCredit = w.x1, true
		case "BALANCE":
			c.balance, haveBalance = w.x1, true
		}
	}
	if !haveDebit || !haveCredit || !haveBalance {
		return moneyColumns{}, false
	}
	// The tolerance is 40% of the smallest gap between two money columns. On the real
	// statement the credit and balance edges are ~67 units apart and a figure lands
	// within 0.15 units of its edge, so 40% of the gap is both far wider than the
	// measurement error and far narrower than the distance to the wrong column.
	c.tol = 0.4 * minPositive(
		abs(c.credit-c.debit),
		abs(c.balance-c.credit),
		abs(c.balance-c.debit),
	)
	if c.tol <= 0 {
		return moneyColumns{}, false
	}
	return c, true
}

// classify assigns each money-shaped word in the row to the column whose right edge
// it sits on. A word whose right edge is not within tolerance of any edge is not
// returned, which is how a decoy amount inside a description ("Usd 9.99") and a
// rate table's "0.00" are both left unclaimed.
//
// The returned map's keys are "debit", "credit" and "balance". A column appears at
// most once: two figures under DEBIT on one line is not a row this parser
// understands, and taking the last rather than merging them keeps the failure
// visible in the running-balance check.
func (c moneyColumns) classify(row textRow) map[string]string {
	out := map[string]string{}
	for _, w := range row.words {
		if !looksMoney(w.text) {
			continue
		}
		name := c.nearest(w.x1)
		if name == "" {
			continue
		}
		out[name] = w.text
	}
	return out
}

// nearest names the column whose right edge w's right edge sits on, or "" when it
// sits on none.
func (c moneyColumns) nearest(x1 float64) string {
	best, bestDist := "", c.tol
	for _, cand := range []struct {
		name string
		edge float64
	}{
		{"debit", c.debit},
		{"credit", c.credit},
		{"balance", c.balance},
	} {
		if d := abs(x1 - cand.edge); d <= bestDist {
			best, bestDist = cand.name, d
		}
	}
	return best
}

// date returns the row's first word read as a DD/MM/YY date, which is how Westpac
// dates a transaction row.
func (r textRow) date() (time.Time, bool) {
	if len(r.words) == 0 {
		return time.Time{}, false
	}
	return parseWestpacDate(r.words[0].text)
}

// description returns the row's text minus the date and minus any word that was
// classified as part of a money column.
//
// Both exclusions matter. Without dropping the date, every description starts with
// "01/10/26"; without dropping the classified money, the amount and the running
// balance are glued onto the description, and a description is what the owner
// reads when deciding whether a line is business (F7.6).
func (r textRow) description(c moneyColumns, hasDate bool) string {
	out := ""
	for i, w := range r.words {
		if hasDate && i == 0 {
			continue
		}
		if looksMoney(w.text) && c.nearest(w.x1) != "" {
			continue
		}
		if out != "" {
			out += " "
		}
		out += w.text
	}
	return out
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func minPositive(vals ...float64) float64 {
	var min float64
	for _, v := range vals {
		if v <= 0 {
			continue
		}
		if min == 0 || v < min {
			min = v
		}
	}
	return min
}

// upperTrim upper-cases and trims a word for keyword comparison.
func upperTrim(s string) string {
	b := []byte(s)
	out := make([]byte, 0, len(b))
	// trim ASCII/UTF-8 spaces and zero-width or replacement glyphs the bank's fonts
	// sometimes append to a word.
	for _, r := range string(b) {
		if r == ' ' || r == '\t' || r == '\u00a0' || r == '\ufffd' || r == '\u200b' {
			continue
		}
		out = append(out, string(upperRune(r))...)
	}
	return string(out)
}

// upperRune upper-cases a single rune without importing strings' full Unicode
// tables for a three-word comparison.
func upperRune(r rune) rune {
	if r >= 'a' && r <= 'z' {
		return r - ('a' - 'A')
	}
	return r
}

// looksMoney reports whether a word is a money-shaped figure: digits and separators
// with exactly two decimal places, optionally decorated with "$", a sign or a
// stray glyph.
//
// It is deliberately shape-only. "Usd 9.99" in a description is money-shaped, and
// so is a rate table's "0.00"; the column classifier is what rejects them, because
// their right edge is not on a money column. Being strict here instead would reject
// legitimate figures on a layout that decorates them differently.
func looksMoney(tok string) bool {
	cleaned := stripToMoney(tok)
	if cleaned == "" {
		return false
	}
	dot := -1
	digits := 0
	for i := 0; i < len(cleaned); i++ {
		ch := cleaned[i]
		switch {
		case ch >= '0' && ch <= '9':
			digits++
		case ch == '.':
			if dot >= 0 {
				return false // two dots is not an amount
			}
			dot = i
		}
	}
	if dot < 0 || digits < 1 {
		return false
	}
	return len(cleaned)-dot-1 == 2
}

// stripToMoney keeps only the characters an amount can carry, which drops a trailing
// replacement glyph or a currency symbol the font could not encode.
func stripToMoney(tok string) string {
	out := make([]byte, 0, len(tok))
	for i := 0; i < len(tok); i++ {
		ch := tok[i]
		switch {
		case ch >= '0' && ch <= '9', ch == '.', ch == ',', ch == '$', ch == '+', ch == '-':
			out = append(out, ch)
		}
	}
	return string(out)
}
