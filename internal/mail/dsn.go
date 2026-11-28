package mail

// Delivery-status notifications (DSNs) parsed into bounces (F10.8).
//
// The whole point of this file is that "SMTP accepted it" is not "it arrived", and the
// only evidence about arrival we can get without tracking is a bounce (deliverability
// doc §7). So the bounce mailbox is read, each message is parsed, and a hard bounce
// becomes a fact in the database that the next send warns about.
//
// Two design choices worth stating, because both are deliberate contrary choices:
//
//   - **A DSN is parsed from the message it arrives in, not from an HTTP webhook.** A
//     webhook is a URL a third party can POST to, so a forgotten endpoint is a way to
//     mark any invoice undelivered (the lesson `brygen-2` recorded). A mailbox behind
//     our own credentials is not forgeable the same way, and the DSN still has to name
//     a Message-ID we generated.
//   - **The parser is strict about classification and generous about everything else.**
//     Getting "hard" versus "soft" wrong is the costly mistake: retrying a hard bounce
//     damages reputation, and marking a soft bounce permanent loses an invoice that
//     would have arrived. Everything else (a missing diagnostic, an odd status text)
//     is recorded as best we can rather than rejecting the bounce.
//
// The parser takes a message's bytes rather than an IMAP connection, so it is testable
// against committed fixtures with no mailbox at all.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	netmail "net/mail"
	"regexp"
	"strings"
)

// Bounce classifications, matching the schema's CHECK set.
const (
	BounceHard = "hard"
	BounceSoft = "soft"
)

// ParsedDSN is what one bounce message tells us.
type ParsedDSN struct {
	// MessageID is the Message-ID of the original message, extracted from the
	// human-readable part or the report's original-message section. Empty when we
	// cannot find it, which is honest: the bounce still carries a recipient.
	MessageID string
	// Recipients are the addresses that failed, lowercased.
	Recipients []string
	// Classification is "hard" or "soft".
	Classification string
	// StatusCode is the RFC 3463 status, e.g. "5.1.1", when the report gives one.
	StatusCode string
	// Diagnostic is the receiving server's own words, trimmed for a page row.
	Diagnostic string
}

// ErrNotABounce means the message is not a DSN. The poller ignores such messages: a
// mailbox may also contain replies, and a reply is not a bounce.
var ErrNotABounce = errors.New("mail: the message is not a delivery-status notification")

// maxDSNBody bounds how much of a bounce we will read. A DSN is small; a multi-megabyte
// "bounce" is either not one or an attempt to make us hold a large body in memory on
// the poll path. The generator never needs the original message, only the report.
const maxDSNBody = 256 << 10

// reportStatus is one "Status: 5.1.1" line group in a message/delivery-status part.
type reportStatus struct {
	status string
	action string
}

// ParseDSN parses a raw bounce message.
//
// It walks the MIME tree rather than regexing the whole message, because that is what
// makes it work against the different shapes real servers emit: a multipart/report with
// a message/delivery-status part (Exchange, Postfix, Stalwart), a single
// message/delivery-status, or a plain-text bounce from an old MTA. The status codes are
// read from the delivery-status part when there is one; otherwise the text is scanned
// for an "x.y.z" code, which is the fallback that keeps an odd server from losing data.
func ParseDSN(raw []byte) (ParsedDSN, error) {
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ParsedDSN{}, fmt.Errorf("%w: unreadable message: %v", ErrNotABounce, err)
	}

	contentType := msg.Header.Get("Content-Type")
	isDSN := false
	if mt, params, err := mime.ParseMediaType(contentType); err == nil {
		switch mt {
		case "multipart/report":
			if strings.EqualFold(params["report-type"], "delivery-status") {
				isDSN = true
			}
		case "message/delivery-status":
			isDSN = true
		}
	}
	// A bounce from a server that does not do MIME arrives as text/plain with a
	// Subject of "Undelivered Mail Returned to Sender" and the report inline. Those
	// exist in enough places to be worth recognising, and the risk of a false positive
	// is low: a non-bounce message that mentions "delivery-status" is not a reply we
	// care about.
	if !isDSN {
		if !looksLikeTextBounce(msg.Header, contentType) {
			return ParsedDSN{}, ErrNotABounce
		}
	}

	body, err := io.ReadAll(io.LimitReader(msg.Body, maxDSNBody))
	if err != nil {
		return ParsedDSN{}, fmt.Errorf("%w: read the body: %v", ErrNotABounce, err)
	}

	scan := newDSNScan()
	scan.subject = msg.Header.Get("Subject")
	scan.failedRecipientFromHeader = strings.TrimSpace(msg.Header.Get("X-Failed-Recipients"))
	if scan.failedRecipientFromHeader == "" {
		scan.failedRecipientFromHeader = strings.TrimSpace(msg.Header.Get("X-Failed-Recipient"))
	}
	_ = scan.walk(contentType, body)

	// result() folds in the header-named recipient, so the check happens on the
	// assembled answer rather than on the partial one: a plain-text bounce names its
	// recipient in X-Failed-Recipients and nowhere else.
	dsn := scan.result()
	if len(dsn.Recipients) == 0 {
		// The DSN names no failed recipient, which means either it is not a bounce or
		// the report is malformed. Either way there is nothing to record against an
		// address, so it is not a bounce we can use.
		return ParsedDSN{}, fmt.Errorf("%w: it names no failed recipient", ErrNotABounce)
	}
	return dsn, nil
}

// looksLikeTextBounce recognises a non-MIME bounce by its subject and headers.
func looksLikeTextBounce(h netmail.Header, contentType string) bool {
	if h.Get("Diagnostic-Code") != "" || h.Get("X-Failed-Recipients") != "" {
		return true
	}
	subject := strings.ToLower(h.Get("Subject"))
	for _, phrase := range []string{"undelivered mail", "delivery status notification", "delivery failure", "mail delivery failed", "returned mail"} {
		if strings.Contains(subject, phrase) {
			return true
		}
	}
	// A plain-text bounce from a strict MTA may only say so in the body, which is
	// scanned later; admission here is cheap and the classification below still has to
	// find a status code.
	return false
}

// dsnScan accumulates what a bounce message says, across however many parts it has and
// in whatever order they arrive.
type dsnScan struct {
	// headerMessageID is a Message-ID found on a "Message-ID:" line, which is the
	// authoritative place: the first generic angle-bracketed value in a bounce is often
	// the envelope Return-Path of the DSN itself, not the message that failed.
	headerMessageID string
	// anyMessageID is the first anonymous <...> value seen, used only when no
	// Message-ID line was found.
	anyMessageID string
	subject      string
	recipients   []string
	statuses     []reportStatus
	diagnostic   string
	// textCodes are "x.y.z" codes found in free text, used only when the structured
	// part gives none.
	textCodes []string
	// failedRecipientFromHeader is X-Failed-Recipients, the one bounce header that
	// names a recipient directly.
	failedRecipientFromHeader string
}

func newDSNScan() *dsnScan { return &dsnScan{} }

// walk descends the MIME tree, handing each leaf to a text scan and each
// message/delivery-status part to the structured reader.
func (s *dsnScan) walk(contentType string, body []byte) error {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		// No usable content type: treat the body as text. A bounce with a broken
		// Content-Type is still a bounce.
		s.scanText(string(body))
		return nil
	}

	switch {
	case strings.HasPrefix(mt, "multipart/"):
		boundary := params["boundary"]
		if boundary == "" {
			s.scanText(string(body))
			return nil
		}
		mr := multipart.NewReader(bytes.NewReader(body), boundary)
		for {
			p, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				// A truncated part is the last part. Anything before it was already
				// accumulated, and a bounce we can half-read is better than none.
				return nil
			}
			partBody, err := io.ReadAll(io.LimitReader(p, maxDSNBody))
			if err != nil {
				return nil
			}
			if err := s.walk(p.Header.Get("Content-Type"), partBody); err != nil {
				return err
			}
			_ = p.Close()
		}
	case mt == "message/delivery-status":
		s.parseDeliveryStatus(body)
	default:
		// text/plain, message/rfc822 (the original message, which is where the
		// Message-ID we generated appears) and anything else textual.
		s.scanText(string(body))
		// The original message's headers are the most reliable source of our
		// Message-ID, so they are parsed as headers rather than scanned as text.
		if strings.HasPrefix(mt, "message/") || bytes.Contains(body, []byte("Message-ID:")) {
			s.scanEmbeddedHeaders(body)
		}
	}
	return nil
}

// parseDeliveryStatus reads the per-recipient groups. Each group starts with
// "Recipient:" or "Original-Recipient:" and carries Action: and Status:.
func (s *dsnScan) parseDeliveryStatus(body []byte) {
	var current string
	var status reportStatus
	flush := func() {
		if current == "" {
			return
		}
		s.recipients = append(s.recipients, current)
		s.statuses = append(s.statuses, status)
	}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			flush()
			current, status = "", reportStatus{}
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "final-recipient", "original-recipient":
			// "Final-Recipient: rfc822; sam@example.com" — the address is after a
			// semicolon, and the local-part can contain one in theory, so only the first
			// is consumed.
			if addr := afterSemicolon(value); addr != "" && current == "" {
				current = strings.ToLower(addr)
			}
		case "action":
			status.action = strings.ToLower(value)
		case "status":
			if status.status == "" {
				status.status = value
			}
		case "diagnostic-code":
			// "Diagnostic-Code: smtp; 550 5.1.1 <sam@example.com>: user unknown"
			text := afterSemicolon(value)
			if text == "" {
				text = value
			}
			if s.diagnostic == "" {
				s.diagnostic = strings.TrimSpace(text)
			}
		}
	}
	flush()
}

// scanText pulls a status code and (as a fallback) our Message-ID out of free text.
func (s *dsnScan) scanText(text string) {
	for _, m := range statusCodeRE.FindAllStringSubmatch(text, 8) {
		if len(m) > 1 {
			s.textCodes = append(s.textCodes, m[1])
		}
	}
	// A plain-text bounce (and some MIME bounces that quote the original in the
	// notification body rather than a headers part) carries our Message-ID inline, so
	// the text is one of the places it has to be looked for.
	if m := messageIDHeaderRE.FindStringSubmatch(text); len(m) > 1 {
		s.recordMessageID(m[1], true)
	} else if id := ExtractMessageID(text); id != "" {
		s.recordMessageID(id, false)
	}
	if s.diagnostic == "" {
		if m := diagnosticRE.FindStringSubmatch(text); len(m) > 1 {
			s.diagnostic = strings.TrimSpace(m[1])
		}
	}
}

// scanEmbeddedHeaders reads a nested message's headers to find our Message-ID.
func (s *dsnScan) scanEmbeddedHeaders(body []byte) {
	if s.headerMessageID != "" {
		return
	}
	// Only the header block, which ends at the first blank line.
	headerEnd := bytes.Index(body, []byte("\n\n"))
	if headerEnd < 0 {
		headerEnd = len(body)
	}
	h, err := netmail.ReadMessage(bytes.NewReader(append(body[:headerEnd], '\n', '\n')))
	if err != nil {
		return
	}
	// ReadMessage needs a body; this fake one makes it happy and the value we want is
	// in the header anyway.
	_ = io.Reader(h.Body)
	if id := normaliseMessageID(h.Header.Get("Message-Id")); id != "" {
		s.recordMessageID(id, true)
	}
}

// recordMessageID keeps the first id of each kind.
func (s *dsnScan) recordMessageID(id string, fromHeader bool) {
	if fromHeader {
		if s.headerMessageID == "" {
			s.headerMessageID = id
		}
		return
	}
	if s.headerMessageID == "" && s.anyMessageID == "" {
		s.anyMessageID = id
	}
}

// MessageID returns the parsed original Message-ID, preferring one found on a Message-ID
// line over an anonymous angle-bracketed value.
func (s *dsnScan) MessageID() string {
	if s.headerMessageID != "" {
		return s.headerMessageID
	}
	return s.anyMessageID
}

var (
	statusCodeRE = regexp.MustCompile(`(?m)\b([245]\.\d{1,3}\.\d{1,3})\b`)
	diagnosticRE = regexp.MustCompile(`(?m)^(?:Diagnostic-Code|Status|.*?:)?\s*((?:smtp|X[.-]?)?\s*[45]\d\d[^\n]{0,200})`)
	msgIDRE      = regexp.MustCompile(`(?i)<([^<>\s]+@[^<>\s]+)>`)

	// messageIDHeaderRE finds the value on a Message-ID line, which is the message the
	// bounce is about. It is tried before the generic pattern above because a bounce's own
	// Return-Path is an angle-bracketed address too.
	messageIDHeaderRE = regexp.MustCompile(`(?i)message-id:\s*<([^<>\s]+@[^<>\s]+)>`)
)

// normaliseMessageID strips angle brackets and surrounding text from a Message-ID.
func normaliseMessageID(s string) string {
	s = strings.TrimSpace(s)
	if m := msgIDRE.FindStringSubmatch(s); len(m) > 1 {
		return m[1]
	}
	return strings.Trim(s, "<> ")
}

// ExtractMessageID scans any text for a Message-ID we generated. It is used for the
// plain-text fallback and by the poller to answer "is this bounce about one of ours?".
func ExtractMessageID(text string) string {
	if m := msgIDRE.FindStringSubmatch(text); len(m) > 1 {
		return m[1]
	}
	return ""
}

// afterSemicolon returns the trimmed text after the first ";" in a report value.
func afterSemicolon(v string) string {
	if i := strings.Index(v, ";"); i >= 0 {
		return strings.TrimSpace(v[i+1:])
	}
	return strings.TrimSpace(v)
}

// result folds the accumulated facts into a ParsedDSN and decides the classification.
func (s *dsnScan) result() ParsedDSN {
	status := ""
	if len(s.statuses) > 0 && s.statuses[0].status != "" {
		status = s.statuses[0].status
	}
	if status == "" && len(s.textCodes) > 0 {
		status = s.textCodes[0]
	}

	// Classification, in order of authority:
	//   1. a 5.x.x status is hard, a 4.x.x is soft — the RFC 3463 class is the fact;
	//   2. failing that, Action: failed is hard, delayed is soft;
	//   3. failing that, look for a bare "550"/"554" style code in the diagnostic;
	//   4. failing everything, soft. The default is soft on purpose: treating an
	//      unclassifiable bounce as hard would permanently block a real customer, and
	//      the cost of a wrong "soft" is one extra retry that then fails for real.
	class := BounceSoft
	switch {
	case strings.HasPrefix(status, "5."):
		class = BounceHard
	case strings.HasPrefix(status, "4."):
		class = BounceSoft
	case len(s.statuses) > 0 && s.statuses[0].action == "failed":
		class = BounceHard
	case len(s.statuses) > 0 && s.statuses[0].action == "delayed":
		class = BounceSoft
	case diagnosticIsHard(s.diagnostic):
		class = BounceHard
	}

	msgID := s.MessageID()

	diag := strings.TrimSpace(s.diagnostic)
	if len(diag) > 500 {
		diag = diag[:500]
	}
	recipients := dedupeLower(s.recipients)
	if len(recipients) == 0 && s.failedRecipientFromHeader != "" {
		recipients = []string{strings.ToLower(s.failedRecipientFromHeader)}
	}
	return ParsedDSN{
		MessageID:      msgID,
		Recipients:     recipients,
		Classification: class,
		StatusCode:     status,
		Diagnostic:     diag,
	}
}

// diagnosticIsHard looks for an explicitly permanent SMTP code in a diagnostic.
func diagnosticIsHard(d string) bool {
	for _, code := range []string{"550", "551", "552", "553", "554", "555", "556", "557", "501", "502", "503", "504", "521", "525", "530"} {
		if strings.Contains(d, code) {
			return true
		}
	}
	return false
}

// dedupeLower returns the unique addresses, lowercased and in order.
func dedupeLower(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, a := range in {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}
