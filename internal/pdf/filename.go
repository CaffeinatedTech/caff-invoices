package pdf

// Filenames (F9.3).
//
// The document's filename identifies the customer: a machine that has received
// twelve invoices must not have twelve files called invoice.pdf. The shape F9.3
// asks for is
//
//	2026-0001-Acme-Pty-Ltd-INV.pdf
//
// which is the number's year and sequence, the customer, then the document type,
// so files sort by year and sequence in a folder listing regardless of customer.
//
// Two constraints make this more than string concatenation:
//
//   - The name is derived from a customer name, which is user data. It must be
//     reduced to characters that are safe in a filename on every filesystem the
//     invoice may be saved to (Windows forbids <>:"/\|?* and treats a trailing
//     dot or space as nothing), and it must not be able to escape a directory.
//   - MIME headers are 7-bit. The bytes on the wire come from Filename's ASCII
//     form and, for a customer name outside ASCII, from FilenameUTF8 encoded per
//     RFC 2231 as the message's `filename*` parameter (M7). Both are produced
//     here so the PDF package is the only place the rule lives.

import (
	"fmt"
	"strings"
	"unicode"
)

// Filename is the ASCII form of the document's filename: safe on any
// filesystem, safe in a MIME header, and stable for the same inputs.
//
// A customer name that cannot be represented in ASCII without loss is
// transliterated to a coarse approximation (see slug); the lossless form is
// FilenameUTF8, which the mail layer sends alongside this one as RFC 2231's
// `filename*` parameter.
func Filename(number, customerName string) string {
	return buildFilename(number, customerName, false)
}

// FilenameUTF8 is the same name with the customer segment kept in Unicode, for
// RFC 2231. It is what a modern mail client displays.
func FilenameUTF8(number, customerName string) string {
	return buildFilename(number, customerName, true)
}

// buildFilename assembles the segments, sanitising the customer name for the
// requested character set.
func buildFilename(number, customerName string, utf8OK bool) string {
	year, seq := splitNumber(number)
	customer := slug(customerName, utf8OK)
	if customer == "" {
		customer = "customer"
	}

	parts := make([]string, 0, 3)
	if year != "" {
		parts = append(parts, year)
	}
	if seq != "" {
		parts = append(parts, seq)
	}
	parts = append(parts, customer, docSuffix)
	name := strings.Join(parts, "-") + ".pdf"

	// A pathological customer name could still produce a long filename; most
	// filesystems cap a component at 255 bytes, and mail systems are stricter.
	if len(name) > maxFilenameLen {
		// truncate loses the extension and replaces the tail with the type
		// marker, so the suffix has to include the separator that joins them:
		// "-INV.pdf" is one byte longer than docSuffix+".pdf".
		tail := "-" + docSuffix + ".pdf"
		name = truncate(name, maxFilenameLen-len(tail)) + tail
	}
	return name
}

const (
	// docSuffix is the trailing type marker F9.3 asks for, so the file is
	// discoverable by name and not only by extension.
	docSuffix = "INV"
	// maxFilenameLen keeps the whole name inside the 255-byte component limit
	// with room for a duplicate suffix ("... (1).pdf") the receiving OS may add.
	maxFilenameLen = 180
)

// splitNumber pulls the year and sequence out of a rendered invoice number.
//
// The number is formatted by internal/invoice from a configurable template
// (F4.9), so this cannot assume "INV-{year}-{seq}". It takes the digits it
// finds: the first four-digit run is the year and the last run after it is the
// sequence. Everything else — an "INV-" prefix, a recurring "R", a different
// layout — is dropped, because the filename is not the document and must not
// repeat the whole number twice.
//
// An unrecognisable number yields empty segments rather than an error: the
// document is still deliverable, and inventing a year would be worse than
// omitting one.
func splitNumber(number string) (year, seq string) {
	var runs []string
	var cur strings.Builder
	for _, r := range number {
		if r >= '0' && r <= '9' {
			cur.WriteRune(r)
			continue
		}
		if cur.Len() > 0 {
			runs = append(runs, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		runs = append(runs, cur.String())
	}
	switch len(runs) {
	case 0:
		return "", ""
	case 1:
		return "", runs[0]
	default:
		// The first run of four digits is the year; anything before it is a
		// prefix. The last remaining run is the sequence.
		for i, r := range runs[:len(runs)-1] {
			if len(r) == 4 {
				return r, runs[len(runs)-1]
			}
			_ = i
		}
		return "", runs[len(runs)-1]
	}
}

// slug reduces a customer name to a filename segment.
//
// ASCII mode folds accented Latin letters to their base letter, keeps other
// ASCII letters and digits, and turns every other run (spaces, punctuation, and
// non-Latin scripts) into a single hyphen. A name in a script with no ASCII
// approximation therefore becomes short or empty; the caller falls back to
// "customer", and the real name travels in FilenameUTF8.
//
// Unicode mode keeps letters and digits from any script and still replaces
// separators, because a separator is the one thing a filename cannot contain.
func slug(s string, utf8OK bool) string {
	var b strings.Builder
	b.Grow(len(s))
	lastHyphen := false
	for _, r := range s {
		if piece, ok := slugRune(r, utf8OK); ok {
			b.WriteString(piece)
			lastHyphen = false
			continue
		}
		if !lastHyphen && b.Len() > 0 {
			b.WriteByte('-')
			lastHyphen = true
		}
	}
	// A name that is entirely unusable is empty rather than a run of hyphens.
	return strings.Trim(b.String(), "-")
}

// slugRune returns the filename-safe form of r, which may be more than one
// character: "ß" folds to "ss" in ASCII mode. The second return is whether r is
// usable at all; false makes it a separator.
func slugRune(r rune, utf8OK bool) (string, bool) {
	if r < 0x80 {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return string(r), true
		default:
			// Spaces, hyphens, underscores, dots and punctuation are all
			// separators here: a name is hyphen-separated words, and letting a
			// dot through would produce an extension-looking segment.
			return "", false
		}
	}
	if utf8OK {
		// Letters and digits from any script, minus combining marks: a mark on
		// its own is not a character, and keeping it would produce a filename
		// that sorts and compares surprisingly.
		if unicode.IsMark(r) {
			return "", false
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r) {
			return string(r), true
		}
		return "", false
	}
	if folded, ok := foldLatin(r); ok {
		return folded, true
	}
	return "", false
}

// foldLatin maps the accented Latin letters DejaVu can print to an ASCII base
// letter. It is deliberately a short table rather than a Unicode normalisation:
// bringing in golang.org/x/text for one filename would be a dependency for a
// cosmetic gain, and the lossless name is sent as filename* anyway.
//
// It is a map, not two parallel strings. The first version of this was
// `strings.IndexRune(lower, r)` against a matching `base` string, and the two
// ran out of step by one entry, so "ł" folded to "y" and "ą" to "c" — a silent
// filenames-corrupt bug that only a test of each letter would catch, which is
// what TestFilenameFoldsAccentsInASCII now does. A map cannot desynchronise.
var latinFold = map[rune]string{
	// Latin-1 Supplement and Latin Extended-A: one code point to one ASCII letter.
	'à': "a", 'á': "a", 'â': "a", 'ã': "a", 'ä': "a", 'å': "a", 'ā': "a", 'ă': "a", 'ą': "a",
	'ç': "c", 'ć': "c", 'č': "c", 'ď': "d",
	'è': "e", 'é': "e", 'ê': "e", 'ë': "e", 'ē': "e", 'ė': "e", 'ę': "e", 'ě': "e",
	'ğ': "g",
	'ì': "i", 'í': "i", 'î': "i", 'ï': "i", 'ī': "i", 'į': "i",
	'ñ': "n", 'ń': "n", 'ň': "n",
	'ò': "o", 'ó': "o", 'ô': "o", 'õ': "o", 'ö': "o", 'ø': "o", 'ō': "o", 'ő': "o",
	'ŕ': "r", 'ř': "r",
	'ś': "s", 'š': "s", 'ş': "s",
	'ť': "t",
	'ù': "u", 'ú': "u", 'û': "u", 'ü': "u", 'ū': "u", 'ů': "u", 'ű': "u",
	'ý': "y", 'ÿ': "y",
	'ź': "z", 'ż': "z", 'ž': "z",
	'ł': "l", 'đ': "d", 'þ': "th", 'ß': "ss", 'æ': "ae", 'œ': "oe",
	// The same letters, upper case.
	'À': "A", 'Á': "A", 'Â': "A", 'Ã': "A", 'Ä': "A", 'Å': "A", 'Ā': "A", 'Ă': "A", 'Ą': "A",
	'Ç': "C", 'Ć': "C", 'Č': "C", 'Ď': "D",
	'È': "E", 'É': "E", 'Ê': "E", 'Ë': "E", 'Ē': "E", 'Ė': "E", 'Ę': "E", 'Ě': "E",
	'Ğ': "G",
	'Ì': "I", 'Í': "I", 'Î': "I", 'Ï': "I", 'Ī': "I", 'Į': "I",
	'Ñ': "N", 'Ń': "N", 'Ň': "N",
	'Ò': "O", 'Ó': "O", 'Ô': "O", 'Õ': "O", 'Ö': "O", 'Ø': "O", 'Ō': "O", 'Ő': "O",
	'Ŕ': "R", 'Ř': "R",
	'Ś': "S", 'Š': "S", 'Ş': "S",
	'Ť': "T",
	'Ù': "U", 'Ú': "U", 'Û': "U", 'Ü': "U", 'Ū': "U", 'Ů': "U", 'Ű': "U",
	'Ý': "Y", 'Ÿ': "Y",
	'Ź': "Z", 'Ż': "Z", 'Ž': "Z",
	'Ł': "L", 'Đ': "D", 'Þ': "Th", 'Æ': "AE", 'Œ': "OE",
}

// foldLatin returns the ASCII form of an accented Latin letter. The value can be
// more than one byte ("ß" is "ss"), which is why the writer appends it as a
// string rather than as a rune.
func foldLatin(r rune) (string, bool) {
	folded, ok := latinFold[r]
	return folded, ok
}

// truncate shortens s to at most n bytes without splitting a UTF-8 sequence.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// isRuneStart reports whether b begins a UTF-8 sequence rather than continuing
// one.
func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ContentDisposition builds the `Content-Disposition` value for the attachment
// (F9.3, F10.6). It carries both the ASCII name and, when the customer's name is
// not ASCII, the RFC 2231 UTF-8 form, so a modern client shows the real name and
// an old one still gets a valid, distinct filename.
//
// The header is built here rather than in the mail package because the filename
// rules are the PDF package's, and a second implementation of them would drift.
func ContentDisposition(number, customerName string) string {
	ascii := Filename(number, customerName)
	out := fmt.Sprintf(`attachment; filename="%s"`, ascii)
	if utf8 := FilenameUTF8(number, customerName); utf8 != ascii {
		// RFC 2231: filename*=UTF-8''<percent-encoded>. The charset and language
		// are separated by single quotes, and the language is empty.
		out += "; filename*=UTF-8''" + rfc2231Encode(utf8)
	}
	return out
}

// rfc2231Encode percent-encodes a UTF-8 string for a MIME parameter value,
// leaving the RFC 3986 unreserved characters alone so the common case is
// readable.
func rfc2231Encode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0F])
		}
	}
	return b.String()
}
