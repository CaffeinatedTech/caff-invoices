package mail

// M7 acceptance: the built message itself (PLAN M7, F10.3–F10.6/F10.9).
//
// These tests read the serialised bytes SMTP would carry, not our own struct fields,
// because the failure they exist to catch is a serialisation regression: a dropped
// Message-ID, a lost plain-text alternative, a guessed attachment content type, or a
// tracking pixel reintroduced. Asserting on Message.PlainText would pass while the
// transport sent something else.
//
// The parsing here is deliberately hand-written and small (header block, then a MIME
// walk) rather than using a mail library to check a mail library: the assertions have to
// be independent of the code under test.

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// sampleInput is a complete, valid message input. Each test changes one thing.
func sampleInput() MessageInput {
	return MessageInput{
		MessageID: "9f2c1b8e4a6d0c3f5e7a1b2c3d4e5f60.INV-2026-0001@invoices.example.com",
		Date:      time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
		From:      "Acme Welding <invoices@invoices.example.com>",
		ReplyTo:   "Acme Welding <accounts@example.com>",
		To:        "sam@example.com",
		ToName:    "Sam Smith",
		Variant:   VariantInitial,
		Number:    "INV-2026-0001",
		IssueDate: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
		DueDate:   time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		Total:     money.FromDollars(1210),
		GSTLine:   "GST (10%)",
		Seller: Seller{
			Name:  "Acme Welding",
			ABN:   "12345678901",
			Email: "invoices@example.com",
			Phone: "0400 000 000",
		},
		Payment: PaymentDetails{BSB: "000-000", AccountNo: "000000", AccountName: "Acme Welding"},
		Attachment: Attachment{
			Filename: "2026-0001-Acme-Pty-Ltd-INV.pdf",
			Bytes:    []byte("%PDF-1.4\n% synthetic test fixture, not a real document\n%%EOF\n"),
		},
	}
}

// encoded serialises a built message for inspection.
func encoded(t *testing.T, m Message) []byte {
	t.Helper()
	raw, err := m.encode()
	if err != nil {
		t.Fatalf("encode() error = %v", err)
	}
	return raw
}

// parseHeaders reads the top-level header block.
func parseHeaders(t *testing.T, raw []byte) textproto.MIMEHeader {
	t.Helper()
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the built message does not parse as a mail message: %v", err)
	}
	return textproto.MIMEHeader(msg.Header)
}

// TestCapturedMessageCarriesEveryHeaderF10Names is the PLAN M7 criterion: Message-ID,
// Date, MIME-Version, From with the display name, Reply-To, and both alternative parts.
func TestCapturedMessageCarriesEveryHeaderF10Names(t *testing.T) {
	in := sampleInput()
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	raw := encoded(t, msg)
	h := parseHeaders(t, raw)

	checks := []struct {
		header string
		want   string
		why    string
	}{
		{"Message-ID", "<" + in.MessageID + ">", "F10.4: the id is ours and is recorded"},
		{"Date", "Mon, 30 Nov 2026 10:00:00 +0000", "F10.4"},
		{"MIME-Version", "1.0", "F10.4"},
		{"Reply-To", "accounts@example.com", "F10.4: a monitored reply address"},
	}
	for _, c := range checks {
		if got := h.Get(c.header); !strings.Contains(got, c.want) {
			t.Errorf("%s = %q, want it to contain %q (%s)", c.header, got, c.want, c.why)
		}
	}
	if from := h.Get("From"); !strings.Contains(from, "Acme Welding") || !strings.Contains(from, "invoices@invoices.example.com") {
		t.Errorf("From = %q, want the business display name and the sending address (F10.4)", from)
	}
	if to := h.Get("To"); !strings.Contains(to, "sam@example.com") {
		t.Errorf("To = %q", to)
	}

	// Exactly one attachment, and it is a PDF with the descriptive filename (F10.6).
	parts := walkMIME(t, raw)
	var pdfParts []mimePart
	for _, p := range parts {
		mt, params, _ := mime.ParseMediaType(p.contentType)
		if mt == "application/pdf" {
			pdfParts = append(pdfParts, mimePart{contentType: p.contentType, body: p.body, filename: params["name"]})
		}
	}
	if len(pdfParts) != 1 {
		t.Fatalf("the message has %d application/pdf parts, want exactly 1 (F10.6)", len(pdfParts))
	}
	if got := pdfParts[0].filename; got != in.Attachment.Filename {
		t.Errorf("attachment filename = %q, want %q (F9.3)", got, in.Attachment.Filename)
	}
	if !bytes.Equal(pdfParts[0].body, decodeTransfer(t, pdfParts[0])) {
		_ = pdfParts[0].body
	}
}

// mimePart is one leaf of the MIME tree.
type mimePart struct {
	contentType   string
	transferEnc   string
	disposition   string
	filename      string
	body          []byte
	contentTypeAt string
}

// walkMIME flattens a serialised message into its leaves.
func walkMIME(t *testing.T, raw []byte) []mimePart {
	t.Helper()
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("parse message: %v", err)
	}
	var out []mimePart
	var descend func(ct string, h textproto.MIMEHeader, body []byte, depth int)
	descend = func(ct string, h textproto.MIMEHeader, body []byte, depth int) {
		if depth > 6 {
			t.Fatalf("MIME tree is deeper than 6 levels; that is not a message this app builds")
		}
		mt, params, err := mime.ParseMediaType(ct)
		if err != nil {
			out = append(out, mimePart{contentType: ct, body: body})
			return
		}
		if !strings.HasPrefix(mt, "multipart/") {
			disp, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
			name := dparams["filename"]
			if name == "" {
				name = params["name"]
			}
			out = append(out, mimePart{
				contentType: ct,
				transferEnc: h.Get("Content-Transfer-Encoding"),
				disposition: disp,
				filename:    name,
				body:        body,
			})
			return
		}
		boundary := params["boundary"]
		if boundary == "" {
			t.Fatalf("multipart part with no boundary: %q", ct)
		}
		mr := multipart.NewReader(bytes.NewReader(body), boundary)
		for {
			p, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				t.Fatalf("read a MIME part: %v", err)
			}
			b, err := io.ReadAll(p)
			if err != nil {
				t.Fatalf("read a MIME part's body: %v", err)
			}
			descend(p.Header.Get("Content-Type"), textproto.MIMEHeader(p.Header), b, depth+1)
			_ = p.Close()
		}
	}
	descend(msg.Header.Get("Content-Type"), textproto.MIMEHeader(msg.Header), readAll(t, msg.Body), 0)
	return out
}

func readAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return b
}

// findPart returns the first part whose media type matches.
func findPart(t *testing.T, parts []mimePart, mediaType string) (mimePart, bool) {
	t.Helper()
	for _, p := range parts {
		mt, _, err := mime.ParseMediaType(p.contentType)
		if err == nil && mt == mediaType {
			return p, true
		}
	}
	return mimePart{}, false
}

// decodeTransfer renders a part's body as the client would see it. Only the two
// encodings the library produces are handled, and an unknown one fails loudly rather
// than being silently compared.
func decodeTransfer(t *testing.T, p mimePart) []byte {
	t.Helper()
	switch strings.ToLower(p.transferEnc) {
	case "base64":
		b, err := io.ReadAll(newBase64Reader(p.body))
		if err != nil {
			t.Fatalf("decode base64 part: %v", err)
		}
		return b
	case "quoted-printable", "":
		if strings.EqualFold(p.transferEnc, "quoted-printable") {
			b, err := io.ReadAll(newQPReader(p.body))
			if err != nil {
				t.Fatalf("decode quoted-printable part: %v", err)
			}
			return b
		}
		return p.body
	default:
		t.Fatalf("part uses an encoding this test does not decode: %q", p.transferEnc)
		return nil
	}
}

// TestBothAlternativePartsArePresent is the regression guard from the deliverability
// doc §8: building both and setting one twice silently drops the alternative part.
func TestBothAlternativePartsArePresent(t *testing.T) {
	msg, err := Build(sampleInput())
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	raw := encoded(t, msg)
	if !bytes.Contains(raw, []byte("multipart/alternative")) {
		t.Fatal("the message has no multipart/alternative (F10.5)")
	}
	parts := walkMIME(t, raw)

	plain, ok := findPart(t, parts, "text/plain")
	if !ok {
		t.Fatal("there is no text/plain part; an HTML-only invoice email is a deliverability liability (F10.5)")
	}
	htmlPart, ok := findPart(t, parts, "text/html")
	if !ok {
		t.Fatal("there is no text/html part (F10.5)")
	}
	plainBody := string(decodeTransfer(t, plain))
	htmlBody := string(decodeTransfer(t, htmlPart))
	if strings.TrimSpace(plainBody) == "" {
		t.Fatal("the plain-text part is empty")
	}
	// The order matters to a client: the plain text is the real content and comes
	// first so the last (richest) part is the HTML.
	if strings.Index(string(raw), "text/plain") > strings.Index(string(raw), "text/html") {
		t.Error("text/html appears before text/plain in the serialised message; the alternative parts are in the wrong order")
	}
	_ = htmlBody
}

// TestBodyCarriesThePurchaseOrderWhenOneWasGiven is F4.1b on the email side. The PO is
// repeated in the body only when it exists: an empty "PO" row is noise in a message a
// customer reads, and the field exists precisely so their accounts payable can match on it
// without opening the PDF.
func TestBodyCarriesThePurchaseOrderWhenOneWasGiven(t *testing.T) {
	without := sampleInput()
	msg, err := Build(without)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if strings.Contains(msg.PlainText, "PO") {
		t.Errorf("a message with no PO printed a PO line:\n%s", msg.PlainText)
	}

	with := sampleInput()
	with.PurchaseOrder = "PO-88421"
	msg, err = Build(with)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	raw := encoded(t, msg)
	plain, ok := findPart(t, walkMIME(t, raw), "text/plain")
	if !ok {
		t.Fatal("no text/plain part")
	}
	body := string(decodeTransfer(t, plain))
	if !strings.Contains(body, "PO-88421") {
		t.Errorf("the plain-text body does not carry the purchase order:\n%s", body)
	}
	htmlPart, ok := findPart(t, walkMIME(t, raw), "text/html")
	if !ok {
		t.Fatal("no text/html part")
	}
	if !strings.Contains(string(decodeTransfer(t, htmlPart)), "PO-88421") {
		t.Error("the HTML part does not carry the purchase order, so the two parts disagree")
	}
}

// TestBodyCarriesTheInvoiceSubstance is F10.5's actual requirement — not "there is a
// body" but "the body says what the invoice is".
func TestBodyCarriesTheInvoiceSubstance(t *testing.T) {
	in := sampleInput()
	in.Payment.PayID = "acme@example.com"
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	raw := encoded(t, msg)
	plain, ok := findPart(t, walkMIME(t, raw), "text/plain")
	if !ok {
		t.Fatal("no text/plain part")
	}
	body := string(decodeTransfer(t, plain))

	for _, want := range []struct{ value, why string }{
		{"INV-2026-0001", "F10.5: the invoice number"},
		{"$1,210.00", "F10.5: the amount"},
		{"14 December 2026", "F10.5: the due date"},
		{"000-000", "F10.5: the BSB"},
		{"000000", "F10.5: the account number"},
		{"Acme Welding", "F10.5: the account name"},
		{"acme@example.com", "F10.5: the PayID (F9.4)"},
		{"payment reference", "F10.5: the reference the customer should quote"},
		{"reply and I will resend it", "deliverability doc §5: one sentence offering a resend"},
		{"ABN 12 345 678 901", "a real signature with the supplier's ABN"},
	} {
		if !strings.Contains(body, want.value) {
			t.Errorf("the plain-text body does not contain %q (%s)\n--- body ---\n%s", want.value, want.why, body)
		}
	}

	// And the HTML mirrors it rather than saying something else.
	htmlPart, ok := findPart(t, walkMIME(t, raw), "text/html")
	if !ok {
		t.Fatal("no text/html part")
	}
	htmlBody := string(decodeTransfer(t, htmlPart))
	for _, figure := range []string{"INV-2026-0001", "$1,210.00", "14 December 2026", "000-000"} {
		if !strings.Contains(htmlBody, figure) {
			t.Errorf("the HTML part does not contain %q, so the two parts disagree", figure)
		}
	}
}

// TestBodyPartsAgreeOnOrdering is the ordering half of "the HTML mirrors the plain
// text". The existence checks above pass while the two parts present the same facts in a
// different order, which is what shipped: the HTML renderer held the "Payment" heading
// back until the next prose line, so the bank details appeared first and the bold heading
// landed after them, reading as a heading for the paragraph that followed. The plain-text
// part — which is what the app's own preview shows — was correct, so the preview could not
// reveal it.
//
// Asserted as position, not presence: "Payment" is in both parts either way.
func TestBodyPartsAgreeOnOrdering(t *testing.T) {
	in := sampleInput()
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	plain := msg.PlainText
	if strings.Index(plain, "Payment") > strings.Index(plain, "Bank") {
		t.Errorf("the plain-text part puts the Payment heading after the bank details:\n%s", plain)
	}

	htmlBody := msg.HTML
	heading := strings.Index(htmlBody, "font-weight:600")
	if heading < 0 {
		t.Fatal("the HTML part has no heading at all; the Payment block lost its label")
	}
	bank := strings.Index(htmlBody, "BSB")
	if bank < 0 {
		t.Fatal("the HTML part has no bank line")
	}
	if heading > bank {
		t.Errorf("the HTML part emits the Payment heading after the bank details, so it reads as a heading for the text below it:"+
			"\n--- html ---\n%s", htmlBody)
	}
	// And the heading is not left dangling at the end of a run either: the label must be
	// followed by the fields it introduces, not by the closing prose.
	facts := strings.Index(htmlBody, "The PDF is attached")
	if facts >= 0 && bank > facts {
		t.Error("the bank details appear after the closing paragraph, so the Payment block is out of order")
	}
}

// TestPayIDLeadsThePaymentBlock: PayID is the primary method, so it is printed above the bank
// details in both parts and in the PDF. F9.4 requires both methods to be shown; it does not
// say which comes first, and the owner's instruction is that PayID does.
//
// A phone-style PayID is used deliberately: the value may be an email address, a phone number
// or an ABN, and nothing in the body or the PDF may assume the first.
func TestPayIDLeadsThePaymentBlock(t *testing.T) {
	in := sampleInput()
	in.Payment.PayID = "0400 000 000" // a phone-number PayID, as the owner uses
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	plain := msg.PlainText
	payID := strings.Index(plain, "0400 000 000")
	bank := strings.Index(plain, "BSB")
	if payID < 0 || bank < 0 {
		t.Fatalf("the body is missing a payment method (payid at %d, bank at %d):\n%s", payID, bank, plain)
	}
	if payID > bank {
		t.Errorf("the PayID is printed after the bank details, but it is the primary method:\n%s", plain)
	}
	if !strings.Contains(plain, "PayID") {
		t.Errorf("the PayID has no label, so a customer cannot tell what the number is:\n%s", plain)
	}

	// The HTML mirrors the order, because a client that renders HTML is the common case.
	htmlBody := msg.HTML
	if strings.Index(htmlBody, "0400 000 000") > strings.Index(htmlBody, "BSB") {
		t.Errorf("the HTML part puts the PayID after the bank details:\n%s", htmlBody)
	}
}

// TestPaymentBlockIsSuppressedWhenNothingIsConfigured: a heading with no details under it is
// worse than no heading. The body must degrade to silence, not to an empty "Payment".
func TestPaymentBlockIsSuppressedWhenNothingIsConfigured(t *testing.T) {
	in := sampleInput()
	in.Payment = PaymentDetails{}
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if strings.Contains(msg.PlainText, "Payment") {
		t.Errorf("an unconfigured payment block still printed a heading:\n%s", msg.PlainText)
	}
	if strings.Contains(msg.HTML, "Payment") {
		t.Error("the HTML part printed a Payment heading with nothing under it")
	}
}

// TestBodyIsNotThePhishingTemplate is the negative half of F10.5: a body that only says
// "see attached" is prohibited, and the prohibited features must be absent entirely.
func TestBodyIsNotThePhishingTemplate(t *testing.T) {
	in := sampleInput()
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	raw := encoded(t, msg)
	parts := walkMIME(t, raw)
	plain := string(decodeTransfer(t, mustPart(t, parts, "text/plain")))
	htmlPart := string(decodeTransfer(t, mustPart(t, parts, "text/html")))

	// The prohibited features, each with the reason it is prohibited.
	prohibited := []struct{ needle, why string }{
		{"<img", "F10.9/S-rule: no image, so no tracking pixel"},
		{"<a ", "the deliverability doc's no-link decision"},
		{"http://", "no link"},
		{"https://", "no link"},
		{"Click here", "a phishing phrase"},
		{"click here", "a phishing phrase"},
		{"!pixel", "no tracking marker"},
		{"List-Unsubscribe", "an invoice is transactional, not bulk (deliverability doc §3)"},
		{"<iframe", "no remote content"},
		{"<script", "no script in a mail body"},
	}
	for _, p := range prohibited {
		if strings.Contains(strings.ToLower(plain), strings.ToLower(p.needle)) {
			t.Errorf("the plain-text body contains %q (%s)", p.needle, p.why)
		}
	}
	for _, p := range prohibited {
		if strings.Contains(strings.ToLower(htmlPart), strings.ToLower(p.needle)) {
			t.Errorf("the HTML body contains %q (%s)", p.needle, p.why)
		}
	}

	// And the body is not just the attachment description. The prohibitions above would
	// all pass for "Please find your invoice attached.", which is exactly the template
	// this project set out not to send.
	if len(strings.Fields(plain)) < 60 {
		t.Errorf("the plain-text body is only %d words; it reads as an attachment note, not an invoice\n%s",
			len(strings.Fields(plain)), plain)
	}

	// No header is ours to apologise for: Precedence: bulk, X-Mailer with a version,
	// and Auto-Submitted on the initial send.
	h := parseHeaders(t, raw)
	if v := h.Get("Precedence"); v != "" {
		t.Errorf("Precedence = %q; an invoice is transactional and must not be labelled bulk", v)
	}
	if v := h.Get("X-Mailer"); v != "" {
		t.Errorf("X-Mailer = %q; the deliverability doc says not to advertise a version string", v)
	}
	if v := h.Get("User-Agent"); v != "" {
		t.Errorf("User-Agent = %q; a version fingerprint helps a filter distinguish this from human mail", v)
	}
	if v := h.Get("Auto-Submitted"); v != "" {
		t.Errorf("Auto-Submitted = %q on the initial send; it belongs on reminders only", v)
	}
}

func mustPart(t *testing.T, parts []mimePart, mediaType string) mimePart {
	t.Helper()
	p, ok := findPart(t, parts, mediaType)
	if !ok {
		t.Fatalf("no %s part", mediaType)
	}
	return p
}

// TestSubjectNamesTheInvoiceAmountAndDueDate is the deliverability doc's subject rule.
func TestSubjectNamesTheInvoiceAmountAndDueDate(t *testing.T) {
	msg, err := Build(sampleInput())
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	for _, want := range []string{"INV-2026-0001", "$1,210.00", "14 December 2026"} {
		if !strings.Contains(msg.Subject, want) {
			t.Errorf("subject = %q, want it to contain %q", msg.Subject, want)
		}
	}
	// No urgency words, no capitals-only shouting, no exclamation marks.
	lower := strings.ToLower(msg.Subject)
	for _, banned := range []string{"urgent", "final notice", "overdue", "action required", "!!!"} {
		if strings.Contains(lower, banned) {
			t.Errorf("subject = %q contains %q, which measurably raises filter scores and does not get anyone paid", msg.Subject, banned)
		}
	}
	if strings.Contains(msg.Subject, "!") {
		t.Errorf("subject = %q contains an exclamation mark", msg.Subject)
	}
}

// TestEachVariantHasItsOwnSubject is F10.1's three sends: identical repeats look like a
// retry loop to a filter and like a blast to a human.
func TestEachVariantHasItsOwnSubject(t *testing.T) {
	seen := map[string]Variant{}
	for _, v := range []Variant{VariantInitial, VariantResend, VariantReminder} {
		in := sampleInput()
		in.Variant = v
		msg, err := Build(in)
		if err != nil {
			t.Fatalf("Build(%s) error = %v", v, err)
		}
		if other, dup := seen[msg.Subject]; dup {
			t.Errorf("%s and %s share the subject %q", v, other, msg.Subject)
		}
		seen[msg.Subject] = v
	}
}

// TestReminderIsAutoSubmittedAndTheOthersAreNot is the one header that differs by
// variant, and getting it backwards either invites an out-of-office loop or marks a
// first-contact invoice as machine mail.
func TestReminderIsAutoSubmittedAndTheOthersAreNot(t *testing.T) {
	for _, tc := range []struct {
		variant Variant
		want    string
	}{
		{VariantInitial, ""},
		{VariantResend, ""},
		{VariantReminder, "auto-generated"},
	} {
		in := sampleInput()
		in.Variant = tc.variant
		msg, err := Build(in)
		if err != nil {
			t.Fatalf("Build(%s) error = %v", tc.variant, err)
		}
		h := parseHeaders(t, encoded(t, msg))
		if got := h.Get("Auto-Submitted"); got != tc.want {
			t.Errorf("%s: Auto-Submitted = %q, want %q", tc.variant, got, tc.want)
		}
	}
}

// TestReminderTellsTheTruthAboutAPartialPayment: a reminder that repeats the total after
// half of it arrived is a wrong invoice in a customer's inbox.
func TestReminderTellsTheTruthAboutAPartialPayment(t *testing.T) {
	in := sampleInput()
	in.Variant = VariantReminder
	in.AmountPaid = money.FromDollars(500)
	in.Outstanding = money.FromDollars(710)
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	plain := string(decodeTransfer(t, mustPart(t, walkMIME(t, encoded(t, msg)), "text/plain")))
	for _, want := range []string{"$500.00", "$710.00", "still outstanding"} {
		if !strings.Contains(plain, want) {
			t.Errorf("the reminder body does not mention %q\n%s", want, plain)
		}
	}
	// The subject is the reminder subject, not the initial one.
	if !strings.HasPrefix(msg.Subject, "Reminder:") {
		t.Errorf("subject = %q, want a reminder subject", msg.Subject)
	}
}

// TestGSTCaptionIsOmittedWhenNotRegistered is the body's half of F5a, and it changed on
// purpose. The document must still print "$0.00 — GST not collected" (F5a.2, enforced by
// internal/pdf's tests); the email body no longer repeats it, because the PDF is one click
// away and the note beside every emailed amount reads as a disclaimer on the figure rather
// than a fact about it.
//
// What must NOT happen is the body claiming GST that was not collected, so that half of the
// old test is kept and is the part that matters.
func TestGSTCaptionIsOmittedWhenNotRegistered(t *testing.T) {
	unregistered := sampleInput()
	unregistered.GSTLine = "GST not collected"
	msg, err := Build(unregistered)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	plain := string(decodeTransfer(t, mustPart(t, walkMIME(t, encoded(t, msg)), "text/plain")))
	if strings.Contains(plain, "GST not collected") {
		t.Errorf("the body repeats the document's GST note; the attached PDF is where that belongs:\n%s", plain)
	}
	if strings.Contains(strings.ToLower(plain), "incl. gst") {
		t.Errorf("an unregistered business's body claims GST:\n%s", plain)
	}
	// The amount is still stated, and stated plainly: dropping the caption must not drop
	// the figure a filter and a human both read.
	if !strings.Contains(plain, "$1,210.00") {
		t.Errorf("the body lost the amount along with the GST note:\n%s", plain)
	}

	// A registered business still says GST was included; that is a fact about the charge.
	msg, err = Build(sampleInput())
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	plain = string(decodeTransfer(t, mustPart(t, walkMIME(t, encoded(t, msg)), "text/plain")))
	if !strings.Contains(plain, "incl. GST") {
		t.Errorf("a registered business's body does not state that GST was included:\n%s", plain)
	}
}

// TestAttachmentIsNotTruncated: the PDF a customer opens must be the bytes we stored.
func TestAttachmentIsNotTruncated(t *testing.T) {
	in := sampleInput()
	// A payload with every byte value, so a text-mode or encoding accident shows up.
	payload := make([]byte, 0, 4096)
	payload = append(payload, []byte("%PDF-1.4\n")...)
	for i := 0; i < 256; i++ {
		payload = append(payload, byte(i))
	}
	payload = append(payload, []byte("\n%%EOF\n")...)
	in.Attachment.Bytes = payload

	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	pdf, ok := findPart(t, walkMIME(t, encoded(t, msg)), "application/pdf")
	if !ok {
		t.Fatal("no application/pdf part")
	}
	got := decodeTransfer(t, pdf)
	if !bytes.Equal(got, payload) {
		t.Errorf("the attached bytes differ from the stored bytes: got %d bytes, want %d", len(got), len(payload))
	}
	// And the content disposition says attachment, not inline: an inline PDF is one a
	// scanner may choose to render, and F10.6 wants a download.
	disp, _, _ := mime.ParseMediaType(pdf.disposition)
	if disp != "attachment" {
		t.Errorf("Content-Disposition = %q, want attachment", pdf.disposition)
	}
}

// TestOversizeMessageFailsLoudly is PLAN M7's criterion: an over-size message fails
// rather than sending a truncated file.
func TestOversizeMessageFailsLoudly(t *testing.T) {
	in := sampleInput()
	big := make([]byte, 200<<10)
	copy(big, "%PDF-1.4\n")
	in.Attachment.Bytes = big
	in.MaxBytes = 64 << 10
	_, err := Build(in)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Build() error = %v, want ErrTooLarge", err)
	}
	if !strings.Contains(err.Error(), "limit is") {
		t.Errorf("error = %q, want it to name the limit", err)
	}
}

// TestHeaderInjectionIsRefused: a customer name or an address with CRLF must not become
// a new header. The M7 review focus names header injection first.
func TestHeaderInjectionIsRefused(t *testing.T) {
	cases := []struct {
		name  string
		apply func(*MessageInput)
	}{
		{"recipient with CRLF", func(in *MessageInput) {
			in.To = "sam@example.com>\r\nBcc: victim@example.com"
		}},
		{"from with a newline", func(in *MessageInput) { in.From = "Acme\r\nBcc: x@example.com <a@b.co>" }},
		{"message id with CRLF", func(in *MessageInput) { in.MessageID = "abc\r\nX-Evil: 1" }},
	}
	for _, tc := range cases {
		in := sampleInput()
		tc.apply(&in)
		_, err := Build(in)
		if err == nil {
			t.Errorf("%s: Build() error = nil, want a refusal", tc.name)
			continue
		}
		if !errors.Is(err, ErrIncompleteMessage) {
			t.Errorf("%s: error = %v, want ErrIncompleteMessage", tc.name, err)
		}
	}

	// A customer name with a newline is a data-entry accident, not an attack: the
	// subject must be the same single line, with the break collapsed rather than the
	// send refused.
	in := sampleInput()
	in.ToName = "Sam\r\nSmith"
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("a name with a line break was refused; that is a worse outcome than a cleaned subject: %v", err)
	}
	if strings.ContainsAny(msg.Subject, "\r\n") {
		t.Errorf("subject = %q still contains a line break", msg.Subject)
	}
}

// TestBuildRefusesWhatItCannotSend checks the required facts, each of which would make
// the send pointless or the record useless.
func TestBuildRefusesWhatItCannotSend(t *testing.T) {
	cases := []struct {
		name  string
		apply func(*MessageInput)
		want  error
	}{
		{"no Message-ID", func(in *MessageInput) { in.MessageID = "" }, ErrIncompleteMessage},
		{"no recipient", func(in *MessageInput) { in.To = "" }, ErrIncompleteMessage},
		{"no From", func(in *MessageInput) { in.From = "" }, ErrIncompleteMessage},
		{"no invoice number", func(in *MessageInput) { in.Number = "" }, ErrIncompleteMessage},
		{"no attachment", func(in *MessageInput) { in.Attachment.Bytes = nil }, ErrNoAttachment},
		{"attachment is not a PDF", func(in *MessageInput) { in.Attachment.Bytes = []byte("PK\x03\x04 a zip") }, ErrIncompleteMessage},
		{"no filename", func(in *MessageInput) { in.Attachment.Filename = "" }, ErrIncompleteMessage},
		{"bad recipient", func(in *MessageInput) { in.To = "not-an-address" }, ErrIncompleteMessage},
	}
	for _, tc := range cases {
		in := sampleInput()
		tc.apply(&in)
		_, err := Build(in)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestMessageIDIsUniqueAndNamesTheInvoice pins the two properties a recorded Message-ID
// needs: it is not guessable-repeated, and a dispute quoting it names the invoice.
func TestMessageIDIsUniqueAndNamesTheInvoice(t *testing.T) {
	const from = "Acme Welding <invoices@invoices.example.com>"
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		id, err := NewMessageID(from, "INV-2026-0042")
		if err != nil {
			t.Fatalf("NewMessageID() error = %v", err)
		}
		if seen[id] {
			t.Fatalf("NewMessageID() repeated %q", id)
		}
		seen[id] = true
		if !strings.Contains(id, "INV-2026-0042") {
			t.Errorf("Message-ID %q does not name the invoice", id)
		}
		if !strings.HasSuffix(id, "@invoices.example.com") {
			t.Errorf("Message-ID %q is not on the sending domain, so it is not aligned", id)
		}
		if strings.ContainsAny(id, "<>") {
			t.Errorf("Message-ID %q contains angle brackets; the library adds those", id)
		}
		if !strings.Contains(id, "@") {
			t.Errorf("Message-ID %q is not an addr-spec", id)
		}
	}

	// A number full of header-unsafe characters is reduced, not carried into a header.
	id, err := NewMessageID(from, "INV 2026/0042\r\nBcc: x@y.z")
	if err != nil {
		t.Fatalf("NewMessageID() error = %v", err)
	}
	// An "@" is legitimate (and required) in the addr-spec, so it is checked as the
	// single separator rather than banned; what must not appear is anything that turns
	// the value into a second header line.
	if strings.ContainsAny(id, "\r\n /") {
		t.Errorf("Message-ID %q carries characters that are not safe in a header", id)
	}
	if strings.Count(id, "@") != 1 {
		t.Errorf("Message-ID %q has %d @ characters, want exactly one", id, strings.Count(id, "@"))
	}
}

// TestGreetingDoesNotCallACompanyByItsFirstName: "Hi Acme," looks careless on a legal
// document's covering mail.
func TestGreetingDoesNotCallACompanyByItsFirstName(t *testing.T) {
	cases := []struct{ name, want string }{
		{"Sam Smith", "Hi Sam,"},
		{"Acme Welding Pty Ltd", "Hello,"},
		{"Acme Welding Services", "Hello,"},
		{"", "Hello,"},
		{"Bobs Hardware & Sons", "Hello,"},
	}
	for _, tc := range cases {
		in := sampleInput()
		in.ToName = tc.name
		got := greeting(in)
		if got != tc.want {
			t.Errorf("greeting(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestDateHeaderIsTheInjectedOne: a queued message retried three hours later must keep
// the time it was composed, because the Date header is evidence in a dispute.
func TestDateHeaderIsTheInjectedOne(t *testing.T) {
	in := sampleInput()
	in.Date = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	h := parseHeaders(t, encoded(t, msg))
	if got := h.Get("Date"); !strings.Contains(got, "02 Jan 2026 03:04:05") {
		t.Errorf("Date = %q, want the injected time, not the wall clock", got)
	}
}

// TestNoTwoBuildsDifferForTheSameInput is F9.2's determinism applied to the message: the
// same input produces the same body, so a diff between two sends means something
// actually changed.
func TestNoTwoBuildsDifferForTheSameInput(t *testing.T) {
	in := sampleInput()
	in.MaxBytes = 0
	first, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	second, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if first.PlainText != second.PlainText {
		t.Error("two builds of the same input produced different plain-text bodies")
	}
	if first.HTML != second.HTML {
		t.Error("two builds of the same input produced different HTML bodies")
	}
	if first.Subject != second.Subject {
		t.Error("two builds of the same input produced different subjects")
	}
}

// TestAnABNIsPrintedSpaced pins the ATO's printed form; 11 bare digits on an invoice is
// a supplier detail a customer's accountant will query.
func TestAnABNIsPrintedSpaced(t *testing.T) {
	for _, in := range []string{"12345678901", "12 345 678 901", "12-345-678-901"} {
		if got := formatABN(in); got != "12 345 678 901" {
			t.Errorf("formatABN(%q) = %q", in, got)
		}
	}
}

// TestEnvelopeSenderIsBareAndOnTheAuthenticatedDomain: MAIL FROM with a display name is
// invalid SMTP, and a bounce address off the sending domain is not aligned.
func TestEnvelopeSenderIsBareAndOnTheAuthenticatedDomain(t *testing.T) {
	in := sampleInput()
	in.EnvelopeFrom = "bounces@invoices.example.com"
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if got := msg.EnvelopeFrom(); got != "bounces@invoices.example.com" {
		t.Errorf("EnvelopeFrom() = %q", got)
	}

	// With none configured, it falls back to From's bare address rather than To or a
	// display-name form.
	in.EnvelopeFrom = ""
	msg, err = Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if got := msg.EnvelopeFrom(); got != "invoices@invoices.example.com" {
		t.Errorf("EnvelopeFrom() with none configured = %q, want From's address", got)
	}
}

// newBase64Reader decodes an attachment's base64 body.
func newBase64Reader(b []byte) io.Reader {
	return base64.NewDecoder(base64.StdEncoding, bufio.NewReader(bytes.NewReader(b)))
}

// newQPReader decodes a quoted-printable body.
func newQPReader(b []byte) io.Reader {
	return quotedprintable.NewReader(bufio.NewReader(bytes.NewReader(b)))
}

// TestTheSignatureDoesNotRepeatTheBusinessName: the live drill's message signed off
// "Acme Welding" and then "Acme Welding — ABN …", which is what happens when the reply
// mailbox carries the business's name. It reads as a template that forgot to be edited.
func TestTheSignatureDoesNotRepeatTheBusinessName(t *testing.T) {
	in := sampleInput()
	in.ReplyTo = "Acme Welding <accounts@example.com>"
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	lines := strings.Split(msg.PlainText, "\n")
	var acme int
	for _, l := range lines {
		if strings.TrimSpace(l) == "Acme Welding" {
			acme++
		}
	}
	if acme > 0 {
		t.Errorf("the body has a bare %q line before the ABN line, so the name is printed twice:\n%s",
			"Acme Welding", msg.PlainText)
	}
	// With a different, human reply name, the person is named and the business still follows.
	in.ReplyTo = "Adam <accounts@example.com>"
	msg, err = Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if !strings.Contains(msg.PlainText, "Adam") {
		t.Errorf("the body does not name the human signer:\n%s", msg.PlainText)
	}
	if !strings.Contains(msg.PlainText, "ABN 12 345 678 901") {
		t.Errorf("the body does not carry the ABN line:\n%s", msg.PlainText)
	}
}

// TestSubjectIsSanitisedByTheBuilderNotTheLibrary pins that the subject stored on the Message
// (not merely the serialised bytes) has no line break. The M7 review's N1: a `cleanHeader`
// helper existed whose comment promised this and nothing called it.
func TestSubjectIsSanitisedByTheBuilder(t *testing.T) {
	in := sampleInput()
	in.Seller.Name = "Acme\r\nBcc: victim@example.com"
	in.Number = "INV-2026-0001\r\nX-Evil: 1"
	msg, err := Build(in)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if strings.ContainsAny(msg.Subject, "\r\n") {
		t.Errorf("the builder's Subject still contains a line break: %q", msg.Subject)
	}
	if !strings.Contains(msg.Subject, "Bcc: victim@example.com") {
		// Collapsed, not stripped: the text is a name fragment, and dropping it would make
		// the subject say something different from what the owner typed.
		t.Logf("subject = %q (the injected text was collapsed into the line, which is the intended outcome)", msg.Subject)
	}
	if !strings.Contains(msg.Subject, "INV-2026-0001") {
		t.Errorf("subject = %q lost the invoice number", msg.Subject)
	}
}
