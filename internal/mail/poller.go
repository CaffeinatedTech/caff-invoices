package mail

// Bounce polling over IMAP (F10.8).
//
// F10.8 says delivery is verified by monitoring the bounce mailbox, not by pretending
// SMTP acceptance means delivery. This file is that monitor: it reads the messages in a
// mailbox, parses the ones that are DSNs, records them, and marks an address suspect on
// a hard bounce.
//
// Why IMAP and not a webhook: a webhook endpoint is a URL anything on the internet can
// POST to, so a forgotten or guessed endpoint becomes a way to mark an invoice
// undelivered (the `brygen-2` lesson recorded in AGENTS.md and in the M7 review focus).
// A mailbox behind our own credentials is not forgeable that way, and every DSN still
// has to quote a Message-ID we generated before anything is believed.
//
// The polling state is the mailbox itself. A DSN that was processed is marked \Seen and
// skipped on the next pass, which means there is no cursor table to get out of step with
// the mailbox — and because store.RecordBounce dedupes on (Message-ID, recipient,
// classification), a message processed twice (a crash between the record and the flag)
// produces one row, not two.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// BounceIMAPConfig is the mailbox to poll. It mirrors config.BounceIMAP.
type BounceIMAPConfig struct {
	Host    string
	Port    int
	User    string
	Pass    string
	Mailbox string
	// TLS chooses implicit TLS (port 993) versus STARTTLS. Empty means "by port".
	TLS bool
	// Timeout bounds the whole poll, so a hung server cannot wedge the worker.
	Timeout time.Duration
}

// Configured reports whether the three required fields are present.
func (c BounceIMAPConfig) Configured() bool {
	return strings.TrimSpace(c.Host) != "" && c.Port > 0 &&
		strings.TrimSpace(c.User) != "" && c.Pass != ""
}

// Missing names what is absent, never including the password's value.
func (c BounceIMAPConfig) Missing() []string {
	var missing []string
	if strings.TrimSpace(c.Host) == "" {
		missing = append(missing, "CAFF_BOUNCE_IMAP_HOST")
	}
	if c.Port <= 0 {
		missing = append(missing, "CAFF_BOUNCE_IMAP_PORT")
	}
	if strings.TrimSpace(c.User) == "" {
		missing = append(missing, "CAFF_BOUNCE_IMAP_USER")
	}
	if c.Pass == "" {
		missing = append(missing, "CAFF_BOUNCE_IMAP_PASS")
	}
	return missing
}

// mailboxName normalises the configured mailbox. IMAP's INBOX is case-insensitive and
// special-cased; anything else is a literal name.
func (c BounceIMAPConfig) mailboxName() string {
	name := strings.TrimSpace(c.Mailbox)
	if name == "" {
		return "INBOX"
	}
	if strings.EqualFold(name, "INBOX") {
		return "INBOX"
	}
	return name
}

// bounceFetcher fetches unseen message bodies. It is the seam that lets the poller's
// decision logic be tested without an IMAP server: the protocol client is the only
// thing behind it.
//
// It exists because it has two implementations that both run (the real IMAP one and a
// fixture-backed fake) and because a poller tested only against a live server is a
// poller that is never tested.
type bounceFetcher interface {
	// Unseen returns the raw bytes of up to limit unseen messages, and a function to
	// mark a message seen by its opaque handle.
	Unseen(ctx context.Context, limit int) ([]fetchedMessage, error)
	Close() error
}

// fetchedMessage is one message from the mailbox.
type fetchedMessage struct {
	// handle is what MarkSeen needs: a UID for IMAP, an index for the fake.
	handle uint32
	raw    []byte
}

// BouncePoller drains DSNs into the database.
type BouncePoller struct {
	db      *store.Store
	cfg     BounceIMAPConfig
	logger  *slog.Logger
	fetcher bounceFetcher
	now     func() time.Time
}

// PollerConfig is what NewBouncePoller needs.
type PollerConfig struct {
	Store  *store.Store
	IMAP   BounceIMAPConfig
	Logger *slog.Logger
	// Fetcher overrides the IMAP client. Nil means build the real one; a test passes a
	// fake.
	Fetcher bounceFetcher
	// Now is optional; nil means time.Now.
	Now func() time.Time
}

// NewBouncePoller builds a poller.
func NewBouncePoller(cfg PollerConfig) (*BouncePoller, error) {
	if cfg.Store == nil {
		return nil, errors.New("mail: NewBouncePoller needs an open store")
	}
	p := &BouncePoller{db: cfg.Store, cfg: cfg.IMAP, fetcher: cfg.Fetcher, now: cfg.Now}
	if p.logger = cfg.Logger; p.logger == nil {
		p.logger = slog.New(slog.DiscardHandler)
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.cfg.Timeout <= 0 {
		p.cfg.Timeout = 60 * time.Second
	}
	return p, nil
}

// Configured reports whether bounce polling is configured at all.
func (p *BouncePoller) Configured() bool { return p.cfg.Configured() }

// Missing names the unset variables, so a startup warning says what to set. It never
// includes the password's value.
func (p *BouncePoller) Missing() []string { return p.cfg.Missing() }

// PollResult is what one poll did, for one honest log line.
type PollResult struct {
	Fetched int
	Parsed  int
	Hard    int
	Soft    int
	Ignored int
	Errors  int
}

// Poll reads the unseen messages, records the bounces, and marks what it handled.
//
// The order per message is: parse, record, then mark seen. A crash between record and
// mark-seen re-reads the message and is deduped by RecordBounce; the inverse order would
// lose a bounce entirely, which is the failure that matters.
func (p *BouncePoller) Poll(ctx context.Context, limit int) (PollResult, error) {
	var res PollResult
	if !p.cfg.Configured() {
		return res, fmt.Errorf("%w: bounce mailbox not configured (%s)", ErrNotConfigured, strings.Join(p.cfg.Missing(), ", "))
	}
	if limit <= 0 {
		limit = 50
	}

	// Open a connection per poll. A long-lived connection needs reconnect logic and
	// idle handling for a mailbox read once a minute; a fresh connection is a few
	// hundred milliseconds and has neither failure mode.
	f, err := p.fetcherFor(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = f.Close() }()

	msgs, err := f.Unseen(ctx, limit)
	if err != nil {
		return res, fmt.Errorf("mail: read the bounce mailbox: %w", err)
	}
	res.Fetched = len(msgs)

	for _, m := range msgs {
		dsn, err := ParseDSN(m.raw)
		if errors.Is(err, ErrNotABounce) {
			// Not a DSN: a reply, a newsletter, something a rule moved here. It is
			// marked seen so it is not re-read every poll, and counted so a mailbox
			// that is not a bounce mailbox is visible in the log.
			res.Ignored++
			p.markSeen(ctx, f, m)
			continue
		}
		if err != nil {
			res.Errors++
			p.logger.WarnContext(ctx, "unreadable message in the bounce mailbox", "err", err)
			p.markSeen(ctx, f, m)
			continue
		}
		res.Parsed++
		p.record(ctx, dsn, &res)
		p.markSeen(ctx, f, m)
	}
	return res, nil
}

// record writes one parsed DSN and applies a hard bounce to its queue row.
func (p *BouncePoller) record(ctx context.Context, dsn ParsedDSN, res *PollResult) {
	if len(dsn.Recipients) == 0 {
		// ParseDSN refuses this, but a caller could construct one; be explicit.
		return
	}
	for _, rcpt := range dsn.Recipients {
		id, err := store.RecordBounce(ctx, p.db.DB(), store.Bounce{
			MessageID:      dsn.MessageID,
			Recipient:      rcpt,
			Classification: dsn.Classification,
			StatusCode:     dsn.StatusCode,
			Diagnostic:     dsn.Diagnostic,
			ReceivedAt:     p.now(),
		})
		if err != nil {
			res.Errors++
			p.logger.ErrorContext(ctx, "record a bounce", "err", err)
			continue
		}
		switch dsn.Classification {
		case BounceHard:
			res.Hard++
			// The queue row is failed so it is never retried, and the audit row is
			// what makes "this never arrived" answerable later. The email_log id is read
			// back from the bounce row, because RecordBounce matched it by Message-ID and
			// the bounce's own id is not the queue row's id.
			// The recipient is passed through and matched by the store: a DSN may quote our
			// Message-ID while naming a different envelope recipient (a forwarding MTA does
			// exactly that), and failing the matched row on such a bounce would write off a
			// message the customer did receive. The M7 review reproduced that.
			err := store.MarkEmailBounced(ctx, p.db.DB(), p.emailLogIDFor(ctx, id), rcpt, dsn.Diagnostic, p.now())
			switch {
			case err == nil:
			case errors.Is(err, store.ErrBounceRecipientMismatch):
				p.logger.WarnContext(ctx, "bounce names a different recipient than the queued send; recorded but the send was left alone",
					"message_id", dsn.MessageID, "bounced_recipient", rcpt)
			default:
				res.Errors++
				p.logger.ErrorContext(ctx, "mark the email hard-bounced", "err", err)
			}
		default:
			res.Soft++
		}
	}
}

// emailLogIDFor reads back the queue row a stored bounce matched.
func (p *BouncePoller) emailLogIDFor(ctx context.Context, bounceID int64) int64 {
	var logID int64
	err := p.db.DB().QueryRowContext(ctx,
		`SELECT coalesce(email_log_id, 0) FROM email_bounces WHERE id = ?`, bounceID).Scan(&logID)
	if err != nil {
		return 0
	}
	return logID
}

// markSeen flags a processed message so the next poll skips it. A failure is logged and
// not fatal: the dedupe in RecordBounce means a re-read is harmless, and refusing to
// continue polling because a flag write failed would be worse.
func (p *BouncePoller) markSeen(ctx context.Context, f bounceFetcher, m fetchedMessage) {
	if marker, ok := f.(interface {
		MarkSeen(context.Context, uint32) error
	}); ok {
		if err := marker.MarkSeen(ctx, m.handle); err != nil {
			p.logger.WarnContext(ctx, "mark a bounce message seen", "err", err)
		}
	}
}

// fetcherFor opens the real IMAP client unless a fake was injected.
func (p *BouncePoller) fetcherFor(ctx context.Context) (bounceFetcher, error) {
	if p.fetcher != nil {
		return p.fetcher, nil
	}
	return dialIMAP(ctx, p.cfg)
}

// imapFetcher is the real implementation.
type imapFetcher struct {
	c       *imapclient.Client
	mailbox string
}

// dialIMAP connects, logs in and selects the mailbox.
func dialIMAP(ctx context.Context, cfg BounceIMAPConfig) (bounceFetcher, error) {
	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	opts := &imapclient.Options{
		// The dialer carries the timeout, so a server that accepts TCP and then does
		// nothing fails the poll rather than hanging it.
		Dialer: &net.Dialer{Timeout: cfg.Timeout},
	}
	var (
		c   *imapclient.Client
		err error
	)
	// Port 993 is implicit TLS; anything else is STARTTLS. Making TLS mandatory either
	// way is deliberate: sending a mailbox password in the clear is the one mistake here
	// that would be invisible and serious.
	if cfg.Port == 993 || cfg.TLS {
		c, err = imapclient.DialTLS(addr, opts)
	} else {
		c, err = imapclient.DialStartTLS(addr, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("mail: connect to the bounce mailbox at %s: %w", addr, err)
	}
	if err := c.Login(cfg.User, cfg.Pass).Wait(); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mail: log in to the bounce mailbox: %w", err)
	}
	mailbox := cfg.mailboxName()
	if _, err := c.Select(mailbox, nil).Wait(); err != nil {
		_ = c.Logout().Wait()
		_ = c.Close()
		return nil, fmt.Errorf("mail: select %q: %w", mailbox, err)
	}
	return &imapFetcher{c: c, mailbox: mailbox}, nil
}

// Unseen fetches the bodies of up to limit unseen messages.
func (f *imapFetcher) Unseen(ctx context.Context, limit int) ([]fetchedMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// UID SEARCH UNSEEN, so a message whose flags another client changed is not
	// confused with a new one.
	unseen := &imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}
	data, err := f.c.UIDSearch(unseen, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("search for unseen messages: %w", err)
	}
	uids, ok := data.All.(imap.UIDSet)
	if !ok || len(uids) == 0 {
		return nil, nil
	}
	// Bound the batch, taking the oldest messages first (UIDs ascend).
	if len(uids) > limit {
		uids = uids[:limit]
	}

	fetchOpts := &imap.FetchOptions{
		UID: true,
		BodySection: []*imap.FetchItemBodySection{
			// PEEK so fetching does not set \Seen for us: this code decides when a
			// message is handled, which is what makes the crash-safety argument hold.
			{Peek: true},
		},
	}
	cmd := f.c.Fetch(uids, fetchOpts)
	var out []fetchedMessage
	for {
		md := cmd.Next()
		if md == nil {
			break
		}
		// The UID arrives as its own fetch item, not as a field on the message data,
		// so it has to be collected from the item stream alongside the body.
		var uid uint32
		var raw []byte
		for {
			item := md.Next()
			if item == nil {
				break
			}
			switch v := item.(type) {
			case imapclient.FetchItemDataUID:
				uid = uint32(v.UID)
			case imapclient.FetchItemDataBodySection:
				if v.Literal == nil {
					continue
				}
				b, err := io.ReadAll(io.LimitReader(v.Literal, maxDSNBody))
				if err != nil {
					continue
				}
				raw = b
			}
		}
		if uid != 0 && len(raw) > 0 {
			out = append(out, fetchedMessage{handle: uid, raw: raw})
		}
	}
	if err := cmd.Close(); err != nil {
		return out, fmt.Errorf("fetch unseen messages: %w", err)
	}
	return out, nil
}

// MarkSeen sets \Seen on one message by UID.
func (f *imapFetcher) MarkSeen(_ context.Context, uid uint32) error {
	set := imap.UIDSetNum(imap.UID(uid))
	flags := &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen}, Silent: true}
	return f.c.Store(set, flags, nil).Close()
}

// Close logs out and closes the connection.
func (f *imapFetcher) Close() error {
	// Logout can fail if the server already dropped us; the close is what matters.
	_ = f.c.Logout().Wait()
	return f.c.Close()
}
