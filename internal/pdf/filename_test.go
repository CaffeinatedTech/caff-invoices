package pdf

// Filename tests (F9.3). The requirement is one sentence — "descriptive and
// customer-identifying, never invoice.pdf" — and these are the cases that make it
// safe: a customer name is user data that ends up in a filename and in a MIME
// header, and both have rules.

import (
	"strings"
	"testing"
)

func TestFilenameShapeFollowsF93(t *testing.T) {
	got := Filename("INV-2026-0001", "Acme Pty Ltd")
	const want = "2026-0001-Acme-Pty-Ltd-INV.pdf"
	if got != want {
		t.Errorf("Filename() = %q, want %q", got, want)
	}
}

// TestFilenameIsNeverJustInvoicePDF is the requirement stated as a refusal.
func TestFilenameIsNeverJustInvoicePDF(t *testing.T) {
	for _, number := range []string{"INV-2026-0001", "RINV-2026-0042", "2026-0042", "INV-0042", "garbage"} {
		for _, customer := range []string{"Acme Pty Ltd", "Zoë Müller", "請付款", ""} {
			got := Filename(number, customer)
			if strings.EqualFold(got, "invoice.pdf") || got == ".pdf" {
				t.Errorf("Filename(%q, %q) = %q, which is not customer-identifying", number, customer, got)
			}
			if !strings.HasSuffix(got, ".pdf") {
				t.Errorf("Filename(%q, %q) = %q, want a .pdf extension", number, customer, got)
			}
		}
	}
}

// TestFilenameSeparatesAYearFromASequence pins the parsing: the number template
// is configurable (F4.9), so the split cannot assume "INV-{year}-{seq}".
func TestFilenameSeparatesAYearFromASequence(t *testing.T) {
	for _, tc := range []struct {
		number      string
		wantYear    string
		wantSeq     string
		description string
	}{
		{"INV-2026-0001", "2026", "0001", "the default template"},
		{"RINV-2026-0042", "2026", "0042", "a recurring invoice, R prefix"},
		{"2026-0042", "2026", "0042", "no INV prefix"},
		{"INV-0042", "", "0042", "no year segment"},
		{"INV-2026-10000", "2026", "10000", "a sequence wider than the padding"},
		{"garbage", "", "", "no digits at all"},
	} {
		tc := tc
		t.Run(tc.description, func(t *testing.T) {
			year, seq := splitNumber(tc.number)
			if year != tc.wantYear || seq != tc.wantSeq {
				t.Errorf("splitNumber(%q) = (%q, %q), want (%q, %q)", tc.number, year, seq, tc.wantYear, tc.wantSeq)
			}
		})
	}
}

// TestFilenameIsSafeOnEveryFilesystem covers the characters Windows forbids and
// the ones that would escape a directory.
func TestFilenameIsSafeOnEveryFilesystem(t *testing.T) {
	forbidden := `<>:"/\|?*`
	for _, name := range []string{
		"Acme Pty Ltd",
		"../../etc/passwd",
		`Acme\Welding / Pty`,
		`Bad: Name* With? Chars<>|`,
		"Trailing dot.",
		"Lead.ing",
		"..",
	} {
		name := name
		t.Run(name, func(t *testing.T) {
			got := Filename("INV-2026-0001", name)
			if strings.ContainsAny(got, forbidden) {
				t.Errorf("Filename() = %q, which contains a forbidden character", got)
			}
			if strings.Contains(got, "..") {
				t.Errorf("Filename() = %q, which contains ..", got)
			}
			if strings.Count(got, "-") > 12 {
				t.Errorf("Filename() = %q, which is mostly separators; a name should reduce, not explode", got)
			}
		})
	}
}

// TestFilenameFallsBackWhenTheNameHasNoUsableCharacters: a customer identified
// only in a script with no ASCII form still gets a distinct, valid filename.
func TestFilenameFallsBackWhenTheNameHasNoUsableCharacters(t *testing.T) {
	got := Filename("INV-2026-0001", "請付款")
	if got != "2026-0001-customer-INV.pdf" {
		t.Errorf("Filename() = %q, want the documented fallback 2026-0001-customer-INV.pdf", got)
	}
	// The lossless form keeps the real name, which is what the mail layer sends
	// as filename* (RFC 2231).
	if !strings.Contains(FilenameUTF8("INV-2026-0001", "請付款"), "請付款") {
		t.Errorf("FilenameUTF8() = %q, want the customer's own characters kept", FilenameUTF8("INV-2026-0001", "請付款"))
	}
}

// TestFilenameFoldsAccentsInASCII covers the transliteration table, which is the
// difference between "Zoe-Muller" and "Zo-M-ller".
func TestFilenameFoldsAccentsInASCII(t *testing.T) {
	for _, tc := range []struct{ customer, want string }{
		{"Zoë Müller", "Zoe-Muller"},
		{"ÀÉÎÕÜ", "AEIOU"},
		{"Škoda", "Skoda"},
		{"Łódź", "Lodz"},
	} {
		got := Filename("INV-2026-0001", tc.customer)
		if !strings.Contains(got, tc.want) {
			t.Errorf("Filename(%q) = %q, want it to contain %q", tc.customer, got, tc.want)
		}
	}
}

// TestFilenameIsBounded: a pathological customer name must not produce a
// filename the receiving filesystem or mail server rejects.
func TestFilenameIsBounded(t *testing.T) {
	long := strings.Repeat("Verylongname", 100)
	got := Filename("INV-2026-0001", long)
	if len(got) > maxFilenameLen {
		t.Errorf("Filename() is %d bytes, over the %d limit", len(got), maxFilenameLen)
	}
	if !strings.HasSuffix(got, ".pdf") {
		t.Errorf("Filename() = %q, want a .pdf extension after truncation", got)
	}
}

// TestContentDispositionIsRFC2231 proves the header carries both forms when the
// name is not ASCII, and only the simple form when it is.
func TestContentDispositionIsRFC2231(t *testing.T) {
	ascii := ContentDisposition("INV-2026-0001", "Acme Pty Ltd")
	if !strings.HasPrefix(ascii, `attachment; filename="`) {
		t.Errorf("ContentDisposition() = %q, want a plain attachment disposition", ascii)
	}
	if strings.Contains(ascii, "filename*") {
		t.Errorf("ContentDisposition() = %q, want no filename* for an all-ASCII name", ascii)
	}

	unicode := ContentDisposition("INV-2026-0001", "Zoë Müller")
	if !strings.Contains(unicode, "filename*=UTF-8''") {
		t.Errorf("ContentDisposition() = %q, want an RFC 2231 filename* for a non-ASCII name", unicode)
	}
	if !strings.Contains(unicode, "Zo%C3%AB%20M%C3%BCller") && !strings.Contains(unicode, "Zo%C3%AB-M%C3%BCller") {
		t.Errorf("ContentDisposition() = %q, want the name percent-encoded in filename*", unicode)
	}
	// The ASCII form must still be present and valid, because an old client uses
	// it and a header with a broken quoted filename is a delivery risk.
	if !strings.Contains(unicode, `filename="2026-0001-Zoe-Muller-INV.pdf"`) {
		t.Errorf("ContentDisposition() = %q, want the ASCII filename alongside filename*", unicode)
	}
}

// TestContentDispositionHasNoHeaderInjection: a customer name containing a CRLF
// must not be able to inject a header. The percent-encoding and the slug both
// drop it, and this asserts the result has no raw control character.
func TestContentDispositionHasNoHeaderInjection(t *testing.T) {
	evil := "Acme\r\nBcc: attacker@example.com"
	got := ContentDisposition("INV-2026-0001", evil)
	for _, r := range got {
		if r == '\r' || r == '\n' {
			t.Fatalf("ContentDisposition() contains a raw CR/LF: %q", got)
		}
	}
}
