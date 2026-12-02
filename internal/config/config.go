// Package config loads and validates the process configuration.
//
// Configuration is environment variables only — there is no config file
// (F12.1). Every problem is reported by naming the offending variable, and a
// bad value fails startup rather than surfacing later on a request.
package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Environment variable names. This is the whole configuration surface; keep it
// in step with AGENTS.md and README.md.
const (
	envDataDir        = "CAFF_DATA_DIR"
	envDBKey          = "CAFF_DB_KEY"
	envListenAddr     = "CAFF_LISTEN_ADDR"
	envBaseURL        = "CAFF_BASE_URL"
	envTrustProxy     = "CAFF_TRUST_PROXY"
	envSessionTTL     = "CAFF_SESSION_TTL"
	envStatementGrace = "CAFF_STATEMENT_GRACE"

	envSMTPHost         = "CAFF_SMTP_HOST"
	envSMTPPort         = "CAFF_SMTP_PORT"
	envSMTPUser         = "CAFF_SMTP_USER"
	envSMTPPass         = "CAFF_SMTP_PASS"
	envSMTPFrom         = "CAFF_SMTP_FROM"
	envSMTPEnvelopeFrom = "CAFF_SMTP_ENVELOPE_FROM"
	envSMTPReplyTo      = "CAFF_SMTP_REPLY_TO"

	envBounceIMAPHost    = "CAFF_BOUNCE_IMAP_HOST"
	envBounceIMAPPort    = "CAFF_BOUNCE_IMAP_PORT"
	envBounceIMAPUser    = "CAFF_BOUNCE_IMAP_USER"
	envBounceIMAPPass    = "CAFF_BOUNCE_IMAP_PASS"
	envBounceIMAPMailbox = "CAFF_BOUNCE_IMAP_MAILBOX"

	envBusinessName    = "CAFF_BUSINESS_NAME"
	envBusinessABN     = "CAFF_BUSINESS_ABN"
	envBusinessAddress = "CAFF_BUSINESS_ADDRESS"
	envBusinessEmail   = "CAFF_BUSINESS_EMAIL"
	envBusinessPhone   = "CAFF_BUSINESS_PHONE"

	envBSB         = "CAFF_BSB"
	envAccountNo   = "CAFF_ACCOUNT_NO"
	envAccountName = "CAFF_ACCOUNT_NAME"
	envPayID       = "CAFF_PAYID"

	envInvoiceTemplate = "CAFF_INVOICE_TEMPLATE"
	envInvoiceStart    = "CAFF_INVOICE_START"
	envGSTRegistered   = "CAFF_GST_REGISTERED"

	envTurnstileSiteKey = "CAFF_TURNSTILE_SITE_KEY"
	envTurnstileSecret  = "CAFF_TURNSTILE_SECRET"

	envDisable2FA = "CAFF_DISABLE_2FA"

	// envLogLevel is S3's requirement that debug logging is available, and M13's log
	// redaction test is the reason it exists: the drill runs the real process at debug
	// through a login, an issue and an email send, then greps the output for every secret
	// type. Without a way to turn debug on, that test would silently check nothing — which
	// it did, on the first attempt (0 debug lines, a green "PASS").
	envLogLevel = "CAFF_LOG_LEVEL"

	envArgonMemory = "CAFF_ARGON2_MEMORY_KIB"
	envArgonTime   = "CAFF_ARGON2_TIME"
	envArgonPar    = "CAFF_ARGON2_PARALLELISM"
)

// Defaults for optional configuration.
const (
	defaultListenAddr = ":8080"
	defaultSessionTTL = 720 * time.Hour
	// defaultStatementGrace is a week: long enough to investigate a refused parse and
	// retry it, short enough that a forgotten personal bank statement does not become a
	// permanent file on the volume (F12.8).
	defaultStatementGrace  = 7 * 24 * time.Hour
	defaultBounceMailbox   = "INBOX"
	defaultInvoiceTemplate = "INV-{year}-{seq}"
	defaultInvoiceStart    = 1
	// maxPayIDLen bounds CAFF_PAYID. A PayID is short by definition — an email address, a
	// phone number or an 11-digit ABN — so a long value is a paste accident, and it would
	// wrap the field row it is printed in on both the PDF and the email.
	maxPayIDLen = 64
)

// Config is the validated process configuration.
type Config struct {
	DataDir    string
	DBKey      Secret
	ListenAddr string

	BaseURL    string
	TrustProxy bool
	SessionTTL time.Duration
	// StatementGrace is how long a refused statement import's file is kept before the
	// startup sweep removes it (F7.9, F12.8, ADR-011). It is configuration because the
	// requirement says "a configurable grace period (default 7 days)" and the first version
	// hardcoded a week, which is a default that cannot be changed without a rebuild.
	StatementGrace time.Duration

	SMTP   SMTP
	Bounce BounceIMAP

	Business Business
	Bank     Bank

	InvoiceTemplate string
	InvoiceStart    int64
	GSTRegistered   bool

	Turnstile Turnstile

	Disable2FA bool

	// LogLevel is "info" (the default) or "debug". It is validated here rather than passed
	// through, because slog's own level parsing accepts names this app does not intend to
	// support and a typo would silently mean "info".
	LogLevel string

	// Argon2 is the password-hashing cost (F1.2). It lives in configuration
	// rather than in a constant because a hash records its own parameters and
	// raising these is how an existing hash gets upgraded; the minimums are
	// enforced here so a weaker value fails startup instead of being accepted
	// quietly.
	Argon2 Argon2
}

// Argon2 is the Argon2id cost configuration.
type Argon2 struct {
	MemoryKiB   uint32
	Time        uint32
	Parallelism uint8
}

// SMTP is the outbound mail configuration. An empty Host means mail is not
// configured; otherwise all of Host, Port, User, Pass and From are required.
type SMTP struct {
	Host string
	Port int
	User string
	Pass Secret
	// From is the full RFC 5322 mailbox, display name included, because F10.4
	// requires the business display name on every message. It is kept as the
	// operator wrote it in CAFF_SMTP_FROM rather than reduced to a bare
	// address; config.Business.Name is *not* a substitute, since the mail From
	// and the invoice header are allowed to differ.
	From string
	// EnvelopeFrom is the bare bounce address for MAIL FROM, or empty to let
	// the transport use From's address. A display name in MAIL FROM is invalid
	// SMTP, so this one is deliberately reduced.
	EnvelopeFrom string
	// ReplyTo is the monitored mailbox a customer's reply goes to (F10.4). It is a
	// full mailbox with the business display name, because a reply addressed to a
	// person reads better than a bare address. It defaults to the business email,
	// which is the address the owner already reads.
	ReplyTo string
}

// BounceIMAP is the mailbox polled for delivery-status notifications. Empty
// Host means bounce polling is off.
type BounceIMAP struct {
	Host    string
	Port    int
	User    string
	Pass    Secret
	Mailbox string
}

// Business is the identity printed on invoices.
type Business struct {
	Name    string
	ABN     string
	Address string
	Email   string
	Phone   string
}

// Bank holds the payment details printed on invoices and in email bodies.
type Bank struct {
	BSB         string
	AccountNo   string
	AccountName string
	PayID       string
}

// Turnstile is the optional bot mitigation on the login form. Both fields are
// required or neither, because a site key without a secret cannot verify.
type Turnstile struct {
	SiteKey string
	Secret  Secret
}

// Secret is a configuration value that must never appear in a log line, an
// error, or a rendered page. String and LogValue both render a fixed marker so
// an accidental fmt verb or slog call cannot leak it.
type Secret string

// String implements fmt.Stringer.
func (Secret) String() string { return "[redacted]" }

// GoString implements fmt.GoStringer, covering %#v.
func (Secret) GoString() string { return "config.Secret([redacted])" }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// Reveal returns the secret's value. It is deliberately ugly and deliberately
// named so that every call site is a review target: this is the only way to get a
// secret out of a config.Secret, so `grep Reveal` is the complete list of places a
// credential leaves the configuration object.
func (s Secret) Reveal() string { return string(s) }

// KeyBytes decodes DBKey into the raw key the store needs. Load has already
// validated it, so a failure here is a programming error, not operator input.
func (c Config) KeyBytes() ([]byte, error) { return decodeKey(string(c.DBKey)) }

// Load reads and validates the process environment.
func Load() (Config, error) { return LoadFrom(os.LookupEnv) }

// LoadFrom validates configuration from lookup instead of the process
// environment, so tests never mutate global state. All problems found are
// reported together, each naming its variable.
func LoadFrom(lookup func(string) (string, bool)) (Config, error) {
	l := &loader{lookup: lookup}

	cfg := Config{
		DataDir:         l.absoluteDir(envDataDir),
		DBKey:           l.dbKey(),
		ListenAddr:      l.listenAddr(),
		BaseURL:         l.baseURL(),
		TrustProxy:      l.boolean(envTrustProxy, false),
		SessionTTL:      l.duration(envSessionTTL, defaultSessionTTL),
		StatementGrace:  l.duration(envStatementGrace, defaultStatementGrace),
		SMTP:            l.smtp(),
		Bounce:          l.bounceIMAP(),
		Business:        l.business(),
		Bank:            l.bank(),
		InvoiceTemplate: l.invoiceTemplate(),
		InvoiceStart:    l.invoiceStart(),
		GSTRegistered:   l.boolean(envGSTRegistered, false),
		Turnstile:       l.turnstile(),
		Disable2FA:      l.boolean(envDisable2FA, false),
		LogLevel:        l.logLevel(),
		Argon2:          l.argon2(),
	}

	if err := errors.Join(l.errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// loader accumulates validation errors so one bad environment reports every
// problem at once instead of one per deploy attempt.
type loader struct {
	lookup func(string) (string, bool)
	errs   []error
}

func (l *loader) failf(name, format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, args...)))
}

// get returns a set value, trimmed. An empty value counts as unset so a blank
// variable fails required-variable validation rather than being treated as a
// real value.
//
// Trimming is right for paths, URLs, addresses and enums, and it is right for
// the common accident of a trailing newline from a YAML block scalar or an
// env file. It is NOT right for an opaque credential: a leading or trailing
// space can be part of a password, and silently removing it produces an
// authentication failure at send time against a config that looks correct (M7).
// `secret()` and `dbKey()` therefore read the raw value.
func (l *loader) get(name string) (string, bool) {
	v, ok := l.lookup(name)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	return v, true
}

func (l *loader) required(name string) string {
	v, ok := l.get(name)
	if !ok {
		l.failf(name, "required but not set")
		return ""
	}
	return v
}

// absoluteDir requires a variable to be an absolute path.
//
// It exists because the store builds a `file:` DSN from this value (internal/store.dsn), and
// SQLite resolves a relative path in that DSN against the filesystem root rather than the
// working directory: `CAFF_DATA_DIR=data` silently addresses `/data`, which on a dev machine
// is someone else's directory and on a container happens to look right — until it does not.
// A relative path is a configuration mistake, so it is refused by name at startup (F12.1)
// rather than becoming a confusing "no database" or, worse, a database in the wrong place.
func (l *loader) absoluteDir(name string) string {
	v := l.required(name)
	if v == "" {
		return v // already reported as missing
	}
	if !filepath.IsAbs(v) {
		l.failf(name, "must be an absolute path, got %q (a relative path is resolved against / by the database driver)", v)
	}
	return v
}

func (l *loader) optional(name, def string) string {
	if v, ok := l.get(name); ok {
		return v
	}
	return def
}

func (l *loader) boolean(name string, def bool) bool {
	v, ok := l.get(name)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.failf(name, "must be a boolean such as true or false, got %q", v)
		return def
	}
	return b
}

// logLevel validates CAFF_LOG_LEVEL. The closed list is deliberate: the value drives what is
// *written down*, so an unexpected value must be a startup error rather than a level nobody
// anticipated.
func (l *loader) logLevel() string {
	v, ok := l.get(envLogLevel)
	if !ok || v == "" {
		return "info"
	}
	switch strings.ToLower(v) {
	case "debug":
		return "debug"
	case "info":
		return "info"
	}
	l.failf(envLogLevel, "must be \"info\" or \"debug\", got %q", v)
	return "info"
}

func (l *loader) integer(name string) (int64, bool) {
	v, ok := l.get(name)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		l.failf(name, "must be a whole number, got %q", v)
		return 0, false
	}
	return n, true
}

func (l *loader) duration(name string, def time.Duration) time.Duration {
	v, ok := l.get(name)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		l.failf(name, "must be a positive duration such as 720h, got %q", v)
		return def
	}
	return d
}

func (l *loader) port(name string) int {
	v, ok := l.get(name)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		l.failf(name, "must be a port between 1 and 65535, got %q", v)
		return 0
	}
	return n
}

// dbKey validates the key without ever echoing it: an error message that
// quoted the key would put it in a container log.
func (l *loader) dbKey() Secret {
	v, ok := l.rawKey(envDBKey)
	if !ok {
		l.failf(envDBKey, "required but not set (a 32-byte key, hex or base64; losing it is permanent data loss)")
		return ""
	}
	if _, err := decodeKey(v); err != nil {
		l.failf(envDBKey, "%v", err)
		return ""
	}
	return Secret(v)
}

func decodeKey(s string) ([]byte, error) {
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("must be a 32-byte key: 64 hex characters or 44 base64 characters")
}

func (l *loader) listenAddr() string {
	const name = envListenAddr
	v := l.optional(name, defaultListenAddr)
	_, port, err := net.SplitHostPort(v)
	// A numeric port only: net.Listen would also accept a service name, which
	// is a nasty surprise when the resolver differs between host and container.
	if n, convErr := strconv.Atoi(port); err != nil || convErr != nil || n < 1 || n > 65535 {
		l.failf(name, "must be host:port such as %q, got %q", defaultListenAddr, v)
		return defaultListenAddr
	}
	return v
}

func (l *loader) baseURL() string {
	const name = envBaseURL
	v := l.required(name)
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		l.failf(name, "must be an absolute http or https URL such as https://invoices.example.com, got %q", v)
		return ""
	}
	// Normalise from the parsed URL rather than returning the operator's string.
	// url.Parse lowercases the scheme, so `HTTPS://...` validates; returning the
	// original would then defeat the case-sensitive `https://` prefix test that
	// decides whether HSTS is sent, silently dropping a security header for a
	// value this function declared valid. Only the origin is kept: a BaseURL with
	// a path or a query would be a different bug, and rejecting it here is clearer
	// than letting it reach cookie-origin comparisons later.
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		l.failf(name, "must be an origin only, with no path, query, fragment or credentials, got %q", v)
		return ""
	}
	// Host names are case-insensitive and a browser puts the lowercased form in
	// its Origin header, so lowercase here too; otherwise the CSRF origin
	// comparison at M2 fails for an operator who typed the host in capitals.
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

func (l *loader) smtp() SMTP {
	var s SMTP
	s.Host, _ = l.get(envSMTPHost)
	s.Port = l.port(envSMTPPort)
	s.User, _ = l.get(envSMTPUser)
	s.Pass = l.secret(envSMTPPass)
	s.From = l.mailbox(envSMTPFrom)
	s.EnvelopeFrom = l.address(envSMTPEnvelopeFrom)
	// ReplyTo defaults to the business email: the invoice's sender address is a
	// send-only mailbox, and a customer replying to it would otherwise go nowhere.
	// It is read even when SMTP is unconfigured so the value is available to a
	// preview.
	s.ReplyTo = l.optional(envSMTPReplyTo, "")
	if s.Host == "" {
		return SMTP{}
	}
	if s.Port == 0 {
		l.failf(envSMTPPort, "required when %s is set", envSMTPHost)
	}
	if s.User == "" {
		l.failf(envSMTPUser, "required when %s is set", envSMTPHost)
	}
	if s.Pass == "" {
		l.failf(envSMTPPass, "required when %s is set", envSMTPHost)
	}
	if s.From == "" {
		l.failf(envSMTPFrom, "required when %s is set", envSMTPHost)
	}
	return s
}

// ReplyToMailbox resolves the Reply-To, defaulting to the business email. It is a
// method rather than a field assignment in Load because the default depends on which
// of two optional values the operator set, and computing it in one place keeps the
// mail path from having the same fallback twice.
func (c Config) ReplyToMailbox() string {
	if r := strings.TrimSpace(c.SMTP.ReplyTo); r != "" {
		return r
	}
	if e := strings.TrimSpace(c.Business.Email); e != "" {
		// Prefer the business name as the display name, since the business email is a
		// bare address.
		if name := strings.TrimSpace(c.Business.Name); name != "" && !strings.ContainsAny(name, `"<>,;:\`) {
			return `"` + name + `" <` + e + `>`
		}
		return e
	}
	return ""
}

func (l *loader) bounceIMAP() BounceIMAP {
	var b BounceIMAP
	b.Host, _ = l.get(envBounceIMAPHost)
	b.Port = l.port(envBounceIMAPPort)
	b.User, _ = l.get(envBounceIMAPUser)
	b.Pass = l.secret(envBounceIMAPPass)
	b.Mailbox = l.optional(envBounceIMAPMailbox, defaultBounceMailbox)
	if b.Host == "" {
		return BounceIMAP{}
	}
	if b.Port == 0 {
		l.failf(envBounceIMAPPort, "required when %s is set", envBounceIMAPHost)
	}
	if b.User == "" {
		l.failf(envBounceIMAPUser, "required when %s is set", envBounceIMAPHost)
	}
	if b.Pass == "" {
		l.failf(envBounceIMAPPass, "required when %s is set", envBounceIMAPHost)
	}
	return b
}

// raw returns a set value exactly as given, for opaque credentials.
//
// A whitespace-only value still counts as unset, so a "required" secret cannot
// be satisfied by a stray space; anything else is preserved byte for byte.
func (l *loader) raw(name string) (string, bool) {
	v, ok := l.lookup(name)
	if !ok || strings.TrimSpace(v) == "" {
		return "", false
	}
	return v, true
}

// rawKey is raw for a value whose format has no meaningful whitespace: the
// database key. A trailing newline from a docker env file or a YAML block
// scalar is a packaging accident, never part of a hex or base64 key, so it is
// stripped — but interior characters are preserved so a genuinely malformed key
// still fails rather than being quietly repaired.
func (l *loader) rawKey(name string) (string, bool) {
	v, ok := l.raw(name)
	if !ok {
		return "", false
	}
	return strings.TrimRight(v, "\r\n"), true
}

// secret reads an optional secret. An unset value stays empty, which callers
// treat as "not configured" rather than as a credential.
func (l *loader) secret(name string) Secret {
	v, _ := l.raw(name)
	return Secret(v)
}

// address validates an optional RFC 5322 mailbox and returns the bare address,
// for values that end up in SMTP envelopes where a display name is invalid.
func (l *loader) address(name string) string {
	v, ok := l.get(name)
	if !ok {
		return ""
	}
	addr, err := mail.ParseAddress(v)
	if err != nil {
		l.failf(name, "must be an email address such as Acme Welding <invoices@example.com>, got %q", v)
		return ""
	}
	return addr.Address
}

// mailbox validates an optional RFC 5322 mailbox but returns it as written,
// display name included, for values rendered as a message header (F10.4: the
// business display name must survive to the From header).
//
// Validation uses ParseAddress, which rejects a list and, importantly, rejects
// CR/LF in either the display name or the address — the header-injection shape.
// The explicit CR/LF/NUL check behind it is belt-and-braces: a header value is
// exactly the wrong place to trust one parser's tolerance. The value is not
// re-serialised through addr.String(), because that would silently change the
// operator's formatting (Go quotes any phrase containing a space).
func (l *loader) mailbox(name string) string {
	v, ok := l.get(name)
	if !ok {
		return ""
	}
	if strings.ContainsAny(v, "\r\n\x00") {
		l.failf(name, "must be a single email address with no control characters")
		return ""
	}
	if _, err := mail.ParseAddress(v); err != nil {
		l.failf(name, "must be an email address such as Acme Welding <invoices@example.com>, got %q", v)
		return ""
	}
	return v
}

func (l *loader) business() Business {
	b := Business{
		Name:    l.required(envBusinessName),
		ABN:     l.abn(envBusinessABN),
		Address: l.required(envBusinessAddress),
		Email:   l.address(envBusinessEmail),
		Phone:   l.required(envBusinessPhone),
	}
	if b.Email == "" {
		l.failf(envBusinessEmail, "required but not set")
	}
	return b
}

// abn accepts the printed form ("12 345 678 901") and stores the digits. The
// ATO checksum is not verified here; that belongs with invoice rendering (M5).
func (l *loader) abn(name string) string {
	v := l.required(name)
	if v == "" {
		return ""
	}
	digits := strings.NewReplacer(" ", "", "-", "").Replace(v)
	if len(digits) != 11 || strings.Trim(digits, "0123456789") != "" {
		l.failf(name, "must be the 11-digit ABN, got %q", v)
		return ""
	}
	return digits
}

func (l *loader) bank() Bank {
	return Bank{
		BSB:         l.bsb(),
		AccountNo:   l.accountNo(),
		AccountName: l.required(envAccountName),
		PayID:       l.payID(),
	}
}

// payID validates an optional PayID.
//
// Deliberately shape-only: a PayID is an email address, a phone number or an ABN, and the
// addressable namespace is not worth re-implementing here. What is checked is that the value
// is one printable token and cannot break the field it is printed in — a newline or a second
// space would misalign the email table and a control character would corrupt the PDF line.
// It is never echoed in an error: a PayID is a payment identifier, and AGENTS.md
// non-negotiable 6 treats bank identifiers the same way.
func (l *loader) payID() string {
	v := l.optional(envPayID, "")
	if v == "" {
		return ""
	}
	if len(v) > maxPayIDLen {
		l.failf(envPayID, "must be %d characters or fewer (got %d)", maxPayIDLen, len(v))
		return ""
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			l.failf(envPayID, "must not contain control characters")
			return ""
		}
	}
	if strings.Contains(v, "  ") {
		l.failf(envPayID, "must not contain runs of spaces")
		return ""
	}
	return v
}

// bsb accepts "000-000" or "000000" and stores the printed form.
func (l *loader) bsb() string {
	v := l.required(envBSB)
	if v == "" {
		return ""
	}
	digits := strings.ReplaceAll(v, "-", "")
	if len(digits) != 6 || strings.Trim(digits, "0123456789") != "" {
		// Never quote the value: a BSB is half of a bank account identifier
		// (AGENTS.md non-negotiable 6). Report its shape instead.
		l.failf(envBSB, "must be a 6-digit BSB such as 000-000 (got %d characters)", len(digits))
		return ""
	}
	return digits[:3] + "-" + digits[3:]
}

func (l *loader) accountNo() string {
	v := l.required(envAccountNo)
	if v == "" {
		return ""
	}
	// Australian account numbers are 5-10 digits and are not uniform in length
	// across institutions.
	if len(v) < 5 || len(v) > 10 || strings.Trim(v, "0123456789") != "" {
		// The value must not be echoed, even though it is invalid: the realistic
		// trigger is an operator who mistyped their own account number, and this
		// message goes to stderr and therefore to the container log. AGENTS.md
		// non-negotiable 6 forbids the full account number in a log, and a wrong
		// account number is still a real one.
		l.failf(envAccountNo, "must be 5 to 10 digits (got %d characters)", len(v))
		return ""
	}
	return v
}

func (l *loader) invoiceTemplate() string {
	const name = envInvoiceTemplate
	v := l.optional(name, defaultInvoiceTemplate)
	if !strings.Contains(v, "{seq}") {
		l.failf(name, "must contain the {seq} placeholder, got %q", v)
		return defaultInvoiceTemplate
	}
	// An unknown placeholder would render literally into a legal invoice
	// number, so only the two documented ones are allowed (ADR-007).
	rest := strings.NewReplacer("{year}", "", "{seq}", "").Replace(v)
	if strings.ContainsAny(rest, "{}") {
		l.failf(name, "may only use the {year} and {seq} placeholders, got %q", v)
		return defaultInvoiceTemplate
	}
	return v
}

func (l *loader) invoiceStart() int64 {
	n, ok := l.integer(envInvoiceStart)
	if !ok {
		return defaultInvoiceStart
	}
	if n < 1 {
		l.failf(envInvoiceStart, "must be 1 or greater, got %d", n)
		return defaultInvoiceStart
	}
	return n
}

// argon2 reads the password-hashing cost. Defaults match internal/auth, and the
// floors are duplicated deliberately: config cannot import auth (auth imports
// config's neighbours, and a cycle here would be worse than a repeated constant
// with a comment). The numbers are the RFC 9106 minimums.
func (l *loader) argon2() Argon2 {
	const (
		minMemory = 19 * 1024
		minTime   = 2
		minPar    = 1
	)
	a := Argon2{MemoryKiB: 64 * 1024, Time: 3, Parallelism: 2}

	if n, ok := l.integer(envArgonMemory); ok {
		switch {
		case n < minMemory:
			l.failf(envArgonMemory, "must be at least %d KiB, got %d", minMemory, n)
		case n > 4*1024*1024:
			// A login has to fit in the container's memory alongside the
			// database; a value this large is a typo, not a hardening step.
			l.failf(envArgonMemory, "must be at most %d KiB, got %d", 4*1024*1024, n)
		default:
			a.MemoryKiB = uint32(n)
		}
	}
	if n, ok := l.integer(envArgonTime); ok {
		switch {
		case n < minTime:
			l.failf(envArgonTime, "must be at least %d, got %d", minTime, n)
		case n > 32:
			l.failf(envArgonTime, "must be at most 32, got %d", n)
		default:
			a.Time = uint32(n)
		}
	}
	if n, ok := l.integer(envArgonPar); ok {
		switch {
		case n < minPar:
			l.failf(envArgonPar, "must be at least %d, got %d", minPar, n)
		case n > 64:
			l.failf(envArgonPar, "must be at most 64, got %d", n)
		default:
			a.Parallelism = uint8(n)
		}
	}
	return a
}

func (l *loader) turnstile() Turnstile {
	siteKey, _ := l.get(envTurnstileSiteKey)
	secret := l.secret(envTurnstileSecret)
	switch {
	case siteKey == "" && secret == "":
		return Turnstile{}
	case siteKey == "":
		l.failf(envTurnstileSiteKey, "required when %s is set", envTurnstileSecret)
		return Turnstile{}
	case secret == "":
		l.failf(envTurnstileSecret, "required when %s is set", envTurnstileSiteKey)
		return Turnstile{}
	}
	return Turnstile{SiteKey: siteKey, Secret: secret}
}
