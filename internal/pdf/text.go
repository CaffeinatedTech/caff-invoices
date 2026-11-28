package pdf

// Layout constants and the two text guards every string passes through.
//
// Both guards exist for measured reasons rather than tidiness:
//
//   - The font library indexes a [65536]int table when it builds the CID font
//     map, so any rune above U+FFFF is an index-out-of-range panic (spike M6:
//     "index out of range [65536] with length 65536"). cleanText replaces those
//     with U+FFFD, which the font does have.
//   - Control characters have no glyph and gofpdf draws nothing for them, but a
//     carriage return inside a MultiCell would still advance a line and put the
//     document out of step with the layout arithmetic. They are folded to spaces
//     or dropped here.

import (
	"strings"
	"unicode/utf8"
)

const (
	// A4 portrait in points, the unit gofpdf is configured with.
	pageWidth  = 595.28
	pageHeight = 841.89

	marginLeft   = 47.0
	marginRight  = 47.0
	marginTop    = 47.0
	marginBottom = 47.0

	rowPad        = 20.0
	rowLineHeight = 13.0
	rowMinHeight  = 20.0

	// fontFamily is the name the two embedded faces are registered under. The
	// faces are DejaVu Sans Condensed, chosen for coverage: it renders the Latin
	// diacritics, Greek, Cyrillic and the punctuation an Australian business name
	// or item description is likely to contain, and it is metrically stable
	// between the regular and bold faces, so a wrapped description does not
	// reflow when a word is bolded.
	fontFamily = "DejaVuSansCondensed"

	// pagePlaceholder is what gofpdf substitutes with the page number.
	pagePlaceholder = "{nb}"
)

// cleanText makes a string safe to draw as wrapped multi-line text: it folds
// newlines, tabs and control characters into spaces, collapses runs of
// whitespace, and replaces runes the font cannot index.
func cleanText(s string) string {
	s = sanitise(s)
	// Fold every whitespace run to a single space. A MultiCell re-wraps at the
	// column width, so the caller's line breaks are noise; converting them keeps
	// the number of lines a function of the text and the width only.
	s = strings.Join(strings.Fields(s), " ")
	return s
}

// cleanLine is cleanText for a single-line field (a name, a number, an amount):
// no wrapping is expected, so the whitespace rule is the same but the intent is
// clearer at the call site.
func cleanLine(s string) string { return cleanText(s) }

// sanitise replaces every rune the font cannot handle and drops the ones that
// would corrupt the layout.
func sanitise(s string) string {
	if s == "" {
		return ""
	}
	if utf8.ValidString(s) {
		if !hasRudeRune(s) {
			return s
		}
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		// A lone surrogate or a truncated sequence decodes to U+FFFD already, so
		// the only invalid input that survives here is an out-of-range rune.
		if r > 0xFFFF || r == utf8.RuneError {
			b.WriteRune('\uFFFD')
			continue
		}
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\v' || r == '\f':
			b.WriteByte(' ')
		case r < 0x20 || (r >= 0x7F && r < 0xA0):
			// Other control characters have no glyph and would silently consume
			// horizontal space in the content stream.
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hasRudeRune reports whether s contains anything sanitise would change beyond
// the common case, so the fast path avoids allocating for ordinary ASCII text.
func hasRudeRune(s string) bool {
	for _, r := range s {
		if r > 0xFFFF || r == '\n' || r == '\r' || r == '\t' || r < 0x20 || (r >= 0x7F && r < 0xA0) {
			return true
		}
	}
	return false
}

// wrapLines splits a stored address into rendered lines. The store keeps an
// address in columns, so a caller that joins them with commas gets a sentence;
// splitting on the separators keeps a printed address looking like an address.
//
// An empty line is dropped rather than printed as a blank row: a customer with
// no suburb should not have a gap in their address block.
func wrapLines(address string) []string {
	fields := strings.FieldsFunc(address, func(r rune) bool {
		return r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if t := strings.TrimSpace(f); t != "" {
			out = append(out, t)
		}
	}
	return out
}
