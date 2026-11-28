package mail

// The transport seam (F10.2).
//
// F10.2 says the transport is "behind a narrow interface so one can be added" —
// Stalwart over SMTP now, an ESP's HTTP API is the deferred alternative in
// requirements §8. This interface is that seam, and it is deliberately one method:
// a transport that can only send is a transport that cannot grow a "check
// deliverability" call that lies about what SMTP acceptance means.
//
// The interface exists because it has two real implementations that both run in the
// suite: the SMTP one and the fake. It is not an abstraction for its own sake.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	gomail "github.com/wneessen/go-mail"
)

// Transport sends one built message. It reports an error only for a failure that
// means the message was not accepted.
//
// The contract the queue depends on:
//
//   - A nil error means the receiving server accepted the message (a 250 after
//     DATA). It does NOT mean delivered, and nothing in this app may present it as
//     delivery (F10.8, deliverability doc §7).
//   - A non-nil error means acceptance did not happen. Retriability is decided by
//     IsPermanentError, because "retry a hard bounce forever" damages reputation
//     and "never retry a greylist" loses an invoice.
type Transport interface {
	Send(ctx context.Context, m Message) error
}

// PermanentError marks a failure that will not succeed on retry: a 5xx at MAIL
// FROM/RCPT TO/DATA, an unrouteable domain, a rejected recipient. A hard bounce is
// the same class.
type PermanentError struct {
	// Reason is safe to show the owner. It is the SMTP enhanced status code and the
	// server's own text, which is what makes a bounce diagnosable.
	Reason string
	// Err is the underlying failure, kept for the log only.
	Err error
}

func (e *PermanentError) Error() string {
	if e.Err == nil {
		return "mail: permanent failure: " + e.Reason
	}
	return "mail: permanent failure: " + e.Reason + ": " + e.Err.Error()
}

func (e *PermanentError) Unwrap() error { return e.Err }

// IsPermanentError reports whether err means "do not retry".
func IsPermanentError(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// ErrPreviewNotSendable is returned when a preview message reaches a transport. It means a
// caller bypassed QueueSend.
var ErrPreviewNotSendable = errors.New("mail: a preview message cannot be sent")

// ErrNotConfigured is returned when a send is attempted with no SMTP settings.
// It is a permanent failure: a retry loop against a blank configuration would
// hammer nothing forever while the queue grew.
var ErrNotConfigured = errors.New("mail: SMTP is not configured")

// SMTPConfig is the outbound server. It mirrors config.SMTP without importing it,
// so internal/mail can be tested without a config file and internal/config does not
// have to know about mail.
type SMTPConfig struct {
	Host string
	Port int
	User string
	Pass string
	// From is the full mailbox with display name; EnvelopeFrom is the bare bounce
	// address (empty means From's address).
	From         string
	EnvelopeFrom string
	ReplyTo      string
	// Timeout bounds the whole conversation, including the TLS handshake and DATA.
	// A hung send must not wedge the queue (deliverability doc §8).
	Timeout time.Duration
	// HELO is the name announced in EHLO. Empty lets the library use os.Hostname,
	// which is rarely the name the server's PTR record says; the runbook sets it.
	HELO string
}

// Configured reports whether the four required fields are present.
//
// This is the preflight F10 wants: an app that sends without authentication has its
// mail binned or rejected outright (Microsoft's 550 5.7.15), so "half configured" is
// treated as "not configured" and refused by name rather than discovered per send.
func (c SMTPConfig) Configured() bool {
	return strings.TrimSpace(c.Host) != "" &&
		c.Port > 0 &&
		strings.TrimSpace(c.User) != "" &&
		c.Pass != "" &&
		strings.TrimSpace(c.From) != ""
}

// Missing names what is absent, for the startup warning and the UI banner. It never
// names the password's value, only that a password is missing.
func (c SMTPConfig) Missing() []string {
	var missing []string
	if strings.TrimSpace(c.Host) == "" {
		missing = append(missing, "CAFF_SMTP_HOST")
	}
	if c.Port <= 0 {
		missing = append(missing, "CAFF_SMTP_PORT")
	}
	if strings.TrimSpace(c.User) == "" {
		missing = append(missing, "CAFF_SMTP_USER")
	}
	if c.Pass == "" {
		missing = append(missing, "CAFF_SMTP_PASS")
	}
	if strings.TrimSpace(c.From) == "" {
		missing = append(missing, "CAFF_SMTP_FROM")
	}
	return missing
}

// smtpTransport is the real transport: SMTP to Stalwart, STARTTLS or implicit TLS
// depending on the port.
type smtpTransport struct {
	cfg    SMTPConfig
	logger *slog.Logger
	// dialTimeout is the library's connection timeout. It is separate from the
	// per-send context because the library applies it to dialling only.
	dialTimeout time.Duration
}

// NewSMTPTransport builds the real transport. An incomplete configuration is a
// permanent failure on every send rather than a panic: the app must start with SMTP
// unconfigured (dev, and a deployment that has not been given credentials yet) and
// say so loudly in the UI.
func NewSMTPTransport(cfg SMTPConfig, logger *slog.Logger) Transport {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	return &smtpTransport{cfg: cfg, logger: logger, dialTimeout: 15 * time.Second}
}

// Send delivers the message.
//
// The TLS choice is by port, which is the only signal a plain SMTP configuration
// carries: 465 is implicit TLS, 587 is STARTTLS and is required to succeed, 25
// with no other option is opportunistic. `TLSMandatory` on 465 would be wrong
// because there is no STARTTLS to negotiate; `NoTLS` anywhere but a local relay
// would ship credentials in the clear, so it is never chosen here.
func (t *smtpTransport) Send(ctx context.Context, m Message) error {
	if m.PreviewOnly() {
		// A preview's sender is synthetic and undeliverable. Refusing here means the one
		// way a preview could reach a real send is closed in the transport, not only in the
		// handler that built it.
		return &PermanentError{
			Reason: "this message was built as a preview with a synthetic sender and cannot be sent",
			Err:    ErrPreviewNotSendable,
		}
	}
	if !t.cfg.Configured() {
		return &PermanentError{
			Reason: "SMTP is not configured (" + strings.Join(t.cfg.Missing(), ", ") + " is unset)",
			Err:    ErrNotConfigured,
		}
	}

	opts := []gomail.Option{
		gomail.WithPort(t.cfg.Port),
		gomail.WithTimeout(t.dialTimeout),
		gomail.WithSMTPAuth(gomail.SMTPAuthAutoDiscover),
	}
	if t.cfg.HELO != "" {
		opts = append(opts, gomail.WithHELO(t.cfg.HELO))
	}
	switch t.cfg.Port {
	case 465:
		opts = append(opts, gomail.WithSSL(), gomail.WithSSLPort(false))
	default:
		// STARTTLS is mandatory: an unauthenticated, unencrypted send is the shape
		// the provider rejects outright.
		opts = append(opts, gomail.WithTLSPortPolicy(gomail.TLSMandatory))
	}

	client, err := gomail.NewClient(t.cfg.Host, opts...)
	if err != nil {
		return &PermanentError{Reason: "the SMTP client could not be built", Err: err}
	}
	client.SetUsername(t.cfg.User)
	client.SetPassword(t.cfg.Pass)

	msg, err := m.toGoMail()
	if err != nil {
		// A message that cannot be built is our defect, not a transient condition.
		return &PermanentError{Reason: "the message could not be built for sending", Err: err}
	}

	// The context is the hard bound on the whole conversation. The library's own
	// timeout covers dialling; nothing bounds a server that accepts the connection
	// and then stalls, so the context does.
	sendCtx, cancel := context.WithTimeout(ctx, t.cfg.Timeout)
	defer cancel()
	if err := client.DialAndSendWithContext(sendCtx, msg); err != nil {
		return classifySendError(err)
	}
	return nil
}

// classifySendError turns a library error into "retry" or "do not retry".
//
// The rule comes from SMTP itself rather than from a list: a 5xx is permanent, a 4xx
// is temporary, and anything that is not an SMTP reply at all (a dial failure, a TLS
// failure, a timeout) is treated as temporary, because the next attempt may well
// succeed and losing an invoice to a five-second network blip is worse than a
// delayed retry. A 5xx is what a dead mailbox or a policy rejection looks like, and
// retrying it is what damages the sending reputation.
func classifySendError(err error) error {
	var sendErr *gomail.SendError
	if errors.As(err, &sendErr) {
		code := sendErr.ErrorCode()
		if code >= 500 && code < 600 {
			return &PermanentError{
				Reason: smtpReason(code, sendErr.EnhancedStatusCode(), sendErr.Error()),
				Err:    err,
			}
		}
		// 4xx, or no code: temporary.
		return err
	}
	// A dial or TLS failure carries no SendError. The next attempt can succeed, so
	// it is retriable, except for the two shapes that never will: an unrouteable
	// host and a certificate the server will keep failing.
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && !dnsErr.IsTimeout && !dnsErr.IsTemporary {
		return &PermanentError{Reason: "the mail server's hostname does not resolve", Err: err}
	}
	return err
}

// smtpReason is the one-line explanation the owner sees on the invoice and in the
// send log. It names the code and the server's own words, because "the server said
// 550 5.1.1 user unknown" is actionable and "send failed" is not.
func smtpReason(code int, enhanced, text string) string {
	var b strings.Builder
	b.WriteString("the mail server rejected it (")
	if enhanced != "" {
		b.WriteString(enhanced)
	} else {
		b.WriteString(strconv.Itoa(code))
	}
	b.WriteString(")")
	if t := strings.TrimSpace(text); t != "" {
		// The library's text already contains the code; keep it short so the page
		// row is readable and the log line is honest.
		if len(t) > 200 {
			t = t[:200] + "…"
		}
		b.WriteString(": " + t)
	}
	return b.String()
}

// FakeTransport is the recording transport the suite uses. It is exported because
// the acceptance tests live in internal/web and need the same fake: two fakes would
// drift, and the one the tests assert against should be the one that documents what
// a captured message looks like.
//
// It records the message it *would* have sent, in full, which is how a regression
// that drops the plain-text part or the Message-ID is caught: the test reads the
// same bytes SMTP would have carried.
type FakeTransport struct {
	mu       sync.Mutex
	sent     []Message
	failWith error
	// failRemaining decrements per send while positive, so a test can model "fails
	// twice then succeeds" without a closure.
	failRemaining int
	// permanentFail makes the injected failure a permanent one.
	permanentFail bool
}

// NewFakeTransport returns a recording transport that accepts everything.
func NewFakeTransport() *FakeTransport { return &FakeTransport{} }

// FailWith makes the next sends fail with err. n <= 0 means "every send".
func (f *FakeTransport) FailWith(err error, n int, permanent bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failWith = err
	f.failRemaining = n
	f.permanentFail = permanent
}

// Send records the message, or returns the injected failure.
func (f *FakeTransport) Send(_ context.Context, m Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil && f.failRemaining != 0 {
		if f.failRemaining > 0 {
			f.failRemaining--
		}
		if f.permanentFail {
			return &PermanentError{Reason: "injected permanent failure", Err: f.failWith}
		}
		return f.failWith
	}
	f.sent = append(f.sent, m)
	return nil
}

// Sent returns every recorded message, oldest first.
func (f *FakeTransport) Sent() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Message, len(f.sent))
	copy(out, f.sent)
	return out
}

// Count returns how many messages were accepted.
func (f *FakeTransport) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// Last returns the most recently recorded message.
func (f *FakeTransport) Last() (Message, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return Message{}, false
	}
	return f.sent[len(f.sent)-1], true
}

// String keeps a logged transport from dumping every recorded message (which would
// put a customer's email and an invoice's bank details in a log line).
func (f *FakeTransport) String() string { return fmt.Sprintf("mail.FakeTransport{%d sent}", f.Count()) }
