package mail

// Body construction (F10.5, deliverability doc §5).
//
// This file is the deliverability mitigation, not decoration. The doc's finding is
// blunt: an invoice email whose body says "please find your invoice attached" is
// textually identical to the phishing template, content-free for a filter, and
// useless to a customer whose mail client cannot preview a PDF. So the body carries
// the invoice substance — number, amount, due date, what is owed, the payment
// reference and the bank details — and it repeats the amount and due date that are
// already in the subject.
//
// Both parts are built here, from one set of facts, and the HTML is assembled from
// the plain-text lines rather than written independently: two hand-maintained copies
// of the same invoice body is how a customer ends up reading one amount in a text
// client and a different one in Gmail.
//
// Nothing in this file emits a link, an image, a button, a tracking pixel, a
// preheader, or an exclamation mark. That is a rule of the doc, and the tests assert
// its absence rather than trusting the author.

import (
	"fmt"
	"html"
	"strings"
)

// builtBody is the pair of parts for one variant.
type builtBody struct {
	text string
	html string
}

// bodyFor builds both parts for the variant.
func bodyFor(in MessageInput, variant Variant) builtBody {
	lines := bodyLines(in, variant)
	return builtBody{text: renderPlainText(lines), html: renderHTML(lines, in)}
}

// bodyLine is one line of the plain-text body, tagged with how the HTML mirror
// should present it. Templating both parts from one list is what keeps them equal.
type bodyLine struct {
	kind bodyLineKind
	text string
}

type bodyLineKind int

const (
	lineProse bodyLineKind = iota // a paragraph of sentences
	lineField                     // "  Invoice   2026-0001", from label and value
	lineBlank                     // the blank line between paragraphs
	lineLabel                     // a short heading such as "Payment"
)

// bodyLines builds the content, variant by variant.
//
// The order is the doc's sample: greeting, what this is and what is owed, the fact
// table, the payment block, one sentence offering a resend, then the signature.
func bodyLines(in MessageInput, variant Variant) []bodyLine {
	lines := []bodyLine{{kind: lineProse, text: greeting(in)}}

	switch variant {
	case VariantReminder:
		lines = append(lines, bodyLine{kind: lineProse, text: reminderPreamble(in)})
	case VariantResend:
		lines = append(lines, bodyLine{kind: lineProse, text: resendPreamble(in)})
	default:
		lines = append(lines, bodyLine{kind: lineProse, text: initialPreamble(in)})
	}

	lines = append(lines,
		bodyLine{kind: lineBlank},
		bodyLine{kind: lineField, text: field("Invoice", in.Number)},
	)
	// The buyer's own reference, when they gave one (F4.1b). Printed only when set: an
	// empty row is noise in a message a customer reads, and the whole reason the field
	// exists is that their accounts payable match on it.
	if po := strings.TrimSpace(in.PurchaseOrder); po != "" {
		lines = append(lines, bodyLine{kind: lineField, text: field("PO", po)})
	}
	lines = append(lines,
		bodyLine{kind: lineField, text: field("Issued", formatDate(in.IssueDate))},
		bodyLine{kind: lineField, text: field("Due", formatDate(in.DueDate))},
		bodyLine{kind: lineField, text: field("Amount", amountLine(in))},
	)
	if in.AmountPaid.IsPositive() {
		// Only when something has been paid: a first send that says "$0.00 paid"
		// invites a question the invoice does not need to raise.
		lines = append(lines,
			bodyLine{kind: lineField, text: field("Received", in.AmountPaid.Format())},
			bodyLine{kind: lineField, text: field("Outstanding", in.Outstanding.Format())},
		)
	}
	lines = append(lines,
		bodyLine{kind: lineField, text: field("Reference", in.Number+"   (please use this as your payment reference)")},
	)

	lines = append(lines, bodyLine{kind: lineBlank})
	if payment := paymentLines(in.Payment); len(payment) > 0 {
		lines = append(lines, payment...)
		lines = append(lines, bodyLine{kind: lineBlank})
	}

	lines = append(lines,
		bodyLine{kind: lineProse, text: "The PDF is attached. If it does not open, reply and I will resend it."},
		bodyLine{kind: lineBlank},
		bodyLine{kind: lineProse, text: "Thanks,"},
	)
	// The signature is a real human being and a real reply address, because that is
	// what a legitimate invoice looks like and what its absence (redirection fraud)
	// exploits.
	lines = append(lines, bodyLine{kind: lineProse, text: signature(in.Seller, in.ReplyTo)})
	return lines
}

// initialPreamble states the invoice, the amount and the due date in prose. The
// amount and date repeat the subject on purpose (deliverability doc §5).
//
// The GST treatment is stated only when GST is collected. While the business is not
// registered the body says nothing about GST: the attached PDF already prints
// "$0.00 — GST not collected" (F5a.2), so repeating it in the email tells the customer
// something they can see one click away and makes the amount read as conditional. F10.5
// does not require the caption in the body; F5a governs the document and the P&L, and
// neither changed.
func initialPreamble(in MessageInput) string {
	if gstCollected(in) {
		return fmt.Sprintf(
			"Invoice %s for %s (incl. GST) is attached and due on %s.",
			in.Number, in.Total.Format(), formatDate(in.DueDate))
	}
	return fmt.Sprintf(
		"Invoice %s for %s is attached and due on %s.",
		in.Number, in.Total.Format(), formatDate(in.DueDate))
}

// resendPreamble is the same facts with the reason for the repeat stated, because a
// customer receiving a second copy should not have to guess why.
func resendPreamble(in MessageInput) string {
	return fmt.Sprintf(
		"Here is invoice %s again, for %s, due %s. It is the same document as before, so you only need to pay it once.",
		in.Number, in.Total.Format(), formatDate(in.DueDate))
}

// reminderPreamble names what is still owed rather than repeating the total, so the
// message is true after a partial payment.
func reminderPreamble(in MessageInput) string {
	if in.Outstanding.IsPositive() && in.AmountPaid.IsPositive() {
		return fmt.Sprintf(
			"Invoice %s was due on %s. %s of the %s has been received, so %s is still outstanding. The invoice is attached again for reference.",
			in.Number, formatDate(in.DueDate), in.AmountPaid.Format(), in.Total.Format(), in.Outstanding.Format())
	}
	return fmt.Sprintf(
		"Invoice %s for %s was due on %s and is attached again in case the original did not arrive.",
		in.Number, in.Total.Format(), formatDate(in.DueDate))
}

// amountLine is the amount, with its GST treatment when there is one to state (F5a).
// A total that includes GST says so, because that is a fact about what is being charged;
// a business that is not registered says nothing, because "GST not collected" on every
// invoice line reads as a disclaimer rather than a figure.
func amountLine(in MessageInput) string {
	if gstCollected(in) {
		return fmt.Sprintf("%s incl. %s", in.Total.Format(), in.GSTLine)
	}
	return in.Total.Format()
}

// gstCollected reports whether the body should state GST treatment at all.
//
// GSTLine is the caption the document uses (invoice.GSTLabel), so the two cannot disagree
// about registration. The one place they deliberately differ is that the body omits the
// "not collected" note.
func gstCollected(in MessageInput) bool {
	return !strings.Contains(strings.ToLower(in.GSTLine), "not collected")
}

// field renders one "  Label   value" row, aligned the way the doc's sample is.
// Alignment is cosmetic in plain text and becomes a definition list in HTML.
func field(label, value string) string {
	return label + "\x00" + value
}

// paymentLines is the payment block, PayID first (F9.4, F10.5).
//
// PayID leads because it is the faster method and the owner's primary instruction; the bank
// details follow because a customer may still prefer a transfer, and both are shown for
// exactly that reason (F9.4). The account name stays with the bank details it describes.
// The block returns nothing when the business has configured none of them, because a
// heading with nothing under it is worse than silence.
func paymentLines(p PaymentDetails) []bodyLine {
	if p.PayID == "" && p.AccountNo == "" && p.BSB == "" {
		return nil
	}
	lines := []bodyLine{{kind: lineLabel, text: "Payment"}}
	if id := strings.TrimSpace(p.PayID); id != "" {
		lines = append(lines, bodyLine{kind: lineField, text: field("PayID", id)})
	}
	if p.AccountNo != "" || p.BSB != "" {
		lines = append(lines, bodyLine{kind: lineField, text: field("Bank", bankLine(p))})
		if name := strings.TrimSpace(p.AccountName); name != "" {
			lines = append(lines, bodyLine{kind: lineField, text: field("Name", name)})
		}
	}
	return lines
}

// bankLine prints "BSB 000-000  Account 000000". The full account number is in an
// email the customer asked for, which is permitted; it is the *log* that must never
// carry it (AGENTS.md non-negotiable 6).
func bankLine(p PaymentDetails) string {
	var parts []string
	if p.BSB != "" {
		parts = append(parts, "BSB "+p.BSB)
	}
	if p.AccountNo != "" {
		parts = append(parts, "Account "+p.AccountNo)
	}
	return strings.Join(parts, "  ")
}

// signature is the human sign-off: a person, then the business with its ABN, then the
// reply address and phone.
//
// The signer's name comes from the Reply-To display name when it differs from the business
// name. When it does not — a small business whose reply mailbox is named after the business,
// which is the common case — printing both would produce "Acme Welding" twice on one
// signature, which the live drill caught.
func signature(s Seller, replyTo string) string {
	var lines []string
	business := strings.TrimSpace(s.Name)
	if business == "" {
		business = "the sender"
	}
	if name := senderName(replyTo); name != "" && !strings.EqualFold(name, business) {
		lines = append(lines, name)
	}
	line := business
	if abn := strings.TrimSpace(s.ABN); abn != "" {
		line += " — ABN " + formatABN(abn)
	}
	lines = append(lines, line)
	if e := strings.TrimSpace(s.Email); e != "" {
		lines = append(lines, e)
	}
	if p := strings.TrimSpace(s.Phone); p != "" {
		lines = append(lines, p)
	}
	return strings.Join(lines, "\n")
}

// senderName extracts a human name from a Reply-To mailbox when one is written as a
// display name ("Acme Welding <accounts@…>" gives "Acme Welding"). A bare address
// yields nothing, and the signature then falls back to the business name alone,
// which is true.
func senderName(replyTo string) string {
	replyTo = strings.TrimSpace(replyTo)
	if replyTo == "" || !strings.Contains(replyTo, "<") {
		return ""
	}
	if i := strings.Index(replyTo, "<"); i > 0 {
		return strings.Trim(strings.TrimSpace(replyTo[:i]), `"`)
	}
	return ""
}

// formatABN prints "12 345 678 901" from either 11 digits or the spaced form. ABNs
// are stored as digits (config does that) and printed spaced, which is how the ATO
// writes them.
func formatABN(abn string) string {
	digits := strings.NewReplacer(" ", "", "-", "").Replace(abn)
	if len(digits) != 11 {
		return abn
	}
	return digits[:2] + " " + digits[2:5] + " " + digits[5:8] + " " + digits[8:]
}

// renderPlainText is the real content: the part a text client shows and the part a
// filter reads. Field rows are aligned in a fixed-width block, which is legible in a
// monospace client and harmless in a proportional one.
func renderPlainText(lines []bodyLine) string {
	var b strings.Builder
	blank := false
	for i, l := range lines {
		switch l.kind {
		case lineBlank:
			// One blank line, never two in a row: doubled blanks are one of the
			// shapes spam scoring looks at, and they read as padding.
			if i > 0 {
				blank = true
			}
		case lineField:
			if blank {
				b.WriteString("\n")
				blank = false
			}
			label, value, _ := strings.Cut(l.text, "\x00")
			fmt.Fprintf(&b, "  %-10s %s\n", label, value)
		default:
			if blank {
				b.WriteString("\n")
				blank = false
			}
			b.WriteString(l.text + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// renderHTML mirrors the plain text. It is deliberately plain: no images, no
// buttons, no links, no remote anything. The markup exists so a client that prefers
// HTML gets readable alignment, not so it gets a landing page.
func renderHTML(lines []bodyLine, in MessageInput) string {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html lang=\"en-AU\"><head><meta charset=\"utf-8\">")
	// A title is not a tracking device; it is what a client shows in a tab.
	fmt.Fprintf(&b, "<title>%s</title>", html.EscapeString(subjectFor(in)))
	b.WriteString("</head><body style=\"margin:0;padding:0\">")
	b.WriteString("<div style=\"font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;font-size:15px;line-height:1.5;color:#1f2937;max-width:36em\">")

	// Paragraphs and the fact table alternate; consecutive field rows are grouped
	// into one <dl> so the alignment survives in HTML.
	var paragraphs []string
	var fields []string
	flushFields := func() {
		if len(fields) == 0 {
			return
		}
		b.WriteString("<dl style=\"margin:0 0 1em;padding:0\">")
		for _, f := range fields {
			l, v, _ := strings.Cut(f, "\x00")
			fmt.Fprintf(&b, "<div style=\"display:flex;gap:1em\"><dt style=\"min-width:7em;color:#4b5563\">%s</dt><dd style=\"margin:0\">%s</dd></div>",
				html.EscapeString(l), html.EscapeString(v))
		}
		b.WriteString("</dl>")
		fields = nil
	}
	flushParagraphs := func() {
		if len(paragraphs) == 0 {
			return
		}
		// One <p> per run of prose lines joined by a line break, so a multi-line
		// signature does not become one long sentence.
		fmt.Fprintf(&b, "<p style=\"margin:0 0 1em\">%s</p>", strings.ReplaceAll(html.EscapeString(strings.Join(paragraphs, "\n")), "\n", "<br>"))
		paragraphs = nil
	}

	for _, l := range lines {
		switch l.kind {
		case lineField:
			flushParagraphs()
			fields = append(fields, l.text)
		case lineLabel:
			// The heading is written here, in order, rather than held until the next
			// prose line. Held, it was emitted *after* the block it introduces:
			// "Payment" followed by the bank fields rendered as the details first and
			// the bold heading last, which reads as a heading for whatever comes
			// next ("The PDF is attached…"). The plain-text part was always right,
			// so the two parts disagreed in the one place a customer compares them.
			flushFields()
			flushParagraphs()
			fmt.Fprintf(&b, "<p style=\"margin:0 0 0.5em;font-weight:600\">%s</p>", html.EscapeString(l.text))
		case lineBlank:
			// A blank line ends whichever run is open.
			flushFields()
			flushParagraphs()
		default:
			flushFields()
			paragraphs = append(paragraphs, l.text)
		}
	}
	flushFields()
	flushParagraphs()

	b.WriteString("</div></body></html>\n")
	return b.String()
}
