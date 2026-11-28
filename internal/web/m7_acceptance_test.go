package web

// M7 acceptance: the email panel, the send path, and the refusal rules at the screens
// (PLAN M7, F10.1/F10.8/F10.10).
//
// The message construction and the queue's crash-safety are proven in internal/mail and
// internal/store. What is proven here is that the screens cannot be made to send to a
// suppressed address, cannot present a queue row as delivery, and cannot queue a send that
// the send path will reject for a reason the page could have shown.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/mail"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// withSender installs a real sender over the test store with a recording transport.
func withSender(transport *mail.FakeTransport) func(*Deps) {
	return func(d *Deps) {
		sender, err := mail.NewSender(mail.SenderConfig{
			Store:     d.Store,
			Transport: transport,
			SMTP: mail.SMTPConfig{
				Host:    "smtp.example.com",
				Port:    587,
				User:    "invoices@invoices.example.com",
				Pass:    "placeholder-smtp-password", // synthetic test value
				From:    "Acme Welding <invoices@invoices.example.com>",
				ReplyTo: "Acme Welding <accounts@example.com>",
				Timeout: 5 * time.Second,
			},
			Identity: mail.Identity{
				Seller: mail.Seller{Name: "Acme Welding", ABN: "12345678901", Email: "invoices@example.com"},
				Payment: mail.PaymentDetails{
					BSB: "000-000", AccountNo: "000000", AccountName: "Acme Welding", PayID: "acme@example.com",
				},
			},
			GSTRegistered: d.Config.GSTRegistered,
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			panic(err)
		}
		d.Sender = sender
	}
}

// envWithSender is an env with an account, a session and a mail sender.
func envWithSender(t *testing.T, transport *mail.FakeTransport) (*testEnv, []*http.Cookie) {
	t.Helper()
	env := newEnv(t, withSender(transport))
	env.createAccount()
	cookies := env.login()
	return env, cookies
}

// customerWithEmail seeds a customer with a billing address and returns its id.
func (e *testEnv) customerWithEmail(name, email string) int64 {
	e.t.Helper()
	id, err := store.CreateCustomer(context.Background(), e.store.DB(), store.CustomerInput{
		Name:  name,
		Email: email,
	})
	if err != nil {
		e.t.Fatalf("CreateCustomer(%q) error = %v", name, err)
	}
	return id
}

// issuedInvoice creates and issues an invoice through the real handlers.
func issuedInvoice(t *testing.T, env *testEnv, cookies []*http.Cookie, customerID int64) (int64, store.Invoice) {
	t.Helper()
	rec := env.createDraftThroughTheForm(cookies, customerID, "Welding", "1", "1210.00")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("creating a draft: status = %d (%s)", rec.Code, rec.Body.String())
	}
	id := lastPathID(t, rec.Header().Get("Location"))
	rec = env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("issuing: status = %d (%s)", rec.Code, rec.Body.String())
	}
	inv, err := store.GetInvoice(context.Background(), env.store.DB(), id, env.cfg.GSTRegistered)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	return id, inv
}

// TestTheEmailPanelReportsTheRecipientAndRefusesWithout_ADocument: the page must say what
// will happen, and the button that cannot work must not be offered.
func TestTheEmailPanelReportsTheRecipientAndOffersASend(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)

	rec := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the invoice = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"sam@example.com",
		"Queue email",
		"Preview the message",
		// F10.8's wording: the panel must not offer "delivered" for an accepted message.
		"An accepted message is not a delivered",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the invoice page does not mention %q", want)
		}
	}
	// The panel must not claim a delivery guarantee.
	for _, banned := range []string{">Delivered<", "delivered to the inbox"} {
		if strings.Contains(body, banned) {
			t.Errorf("the page contains %q, which overstates SMTP acceptance (F10.8)", banned)
		}
	}
}

// TestQueueingThroughTheFormSendsExactlyOneEmail is the end-to-end criterion at the screen:
// a POST queues, the worker sends, and one message goes out.
func TestQueueingThroughTheFormSendsExactlyOneEmail(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, inv := issuedInvoice(t, env, cookies, cust)

	rec := env.postC("/invoices/"+id64(id)+"/email", url.Values{"variant": {"initial"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("queueing: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=email-queued") {
		t.Errorf("Location = %q, want the queued flag", loc)
	}

	// The queue has one row, and nothing was sent from the request.
	emails, err := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("ListEmailsForInvoice() error = %v", err)
	}
	if len(emails) != 1 {
		t.Fatalf("queued %d emails, want 1", len(emails))
	}
	if emails[0].State != store.EmailQueued {
		t.Errorf("state = %q, want queued (the worker sends, not the request)", emails[0].State)
	}
	if transport.Count() != 0 {
		t.Fatalf("a request sent %d messages; a send must happen in the worker (F10.7)", transport.Count())
	}

	// The sender drains it.
	drained, err := env.Server.sender.DrainQueue(context.Background(), 10)
	if err != nil {
		t.Fatalf("DrainQueue() error = %v", err)
	}
	if drained.Sent != 1 || transport.Count() != 1 {
		t.Fatalf("drained %+v, transport saw %d", drained, transport.Count())
	}
	sent, _ := transport.Last()
	if !strings.Contains(sent.Subject, inv.Number) {
		t.Errorf("subject = %q does not name the invoice", sent.Subject)
	}

	// The page now reports the acceptance and the Message-ID.
	rec = env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the invoice after sending = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "accepted by the mail server") {
		t.Error("the page does not report the acceptance")
	}
	if !strings.Contains(body, emails[0].MessageID) {
		t.Errorf("the page does not show the Message-ID %q", emails[0].MessageID)
	}
}

// TestQueueingToOneAddressTwiceIsTwoAttemptsOnPurpose: a re-send is a legitimate action, and
// it must be a second row rather than a client-side guard. What must not happen is a
// duplicate send from one click.
func TestASecondClickQueuesASecondRowNotADuplicateSend(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)

	for i := 0; i < 2; i++ {
		rec := env.postC("/invoices/"+id64(id)+"/email", url.Values{"variant": {"resend"}}, cookies)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("click %d: status = %d", i+1, rec.Code)
		}
	}
	emails, err := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("ListEmailsForInvoice() error = %v", err)
	}
	if len(emails) != 2 {
		t.Fatalf("two clicks queued %d rows, want 2", len(emails))
	}
	// Each row has its own Message-ID: two sends of the same document are two messages, and
	// a receiving server dedupes on that id, not on the invoice number.
	if emails[0].MessageID == emails[1].MessageID {
		t.Error("two queued sends share a Message-ID")
	}
}

// TestASuppressedAddressIsRefusedAtTheScreen is F10.10 at the UI: the button can be clicked,
// and the result is a refusal with the reason, not a queued row.
func TestASuppressedAddressIsRefusedAtTheScreen(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)

	if err := store.Suppress(context.Background(), env.store.DB(), "sam@example.com", "asked to stop"); err != nil {
		t.Fatalf("Suppress() error = %v", err)
	}

	rec := env.postC("/invoices/"+id64(id)+"/email", url.Values{"variant": {"initial"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=suppressed") {
		t.Fatalf("Location = %q, want the suppressed refusal", loc)
	}
	emails, err := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("ListEmailsForInvoice() error = %v", err)
	}
	if len(emails) != 0 {
		t.Errorf("a refused send queued %d rows", len(emails))
	}

	// The page says why, and points at the only place that can change it.
	rec = env.do(http.MethodGet, "/invoices/"+id64(id)+"?err=suppressed", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "asked not to be emailed") {
		t.Error("the page does not explain the suppression")
	}
}

// TestAHardBounceWarnsAndNeedsTheOverride is F10.8's required override flow.
func TestAHardBounceWarnsAndNeedsTheOverride(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)

	if _, err := store.RecordBounce(context.Background(), env.store.DB(), store.Bounce{
		MessageID: "earlier@example.com", Recipient: "sam@example.com",
		Classification: store.BounceHard, Diagnostic: "550 5.1.1 user unknown",
	}); err != nil {
		t.Fatalf("RecordBounce() error = %v", err)
	}

	// Without the override: refused, and the reason names the bounce.
	rec := env.postC("/invoices/"+id64(id)+"/email", url.Values{"variant": {"initial"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=hard-bounce") {
		t.Fatalf("Location = %q, want the hard-bounce refusal", loc)
	}
	if emails, _ := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id); len(emails) != 0 {
		t.Errorf("a refused send queued %d rows", len(emails))
	}

	// The page carries the diagnostic from the bounce.
	rec = env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "hard-bounced") {
		t.Error("the page does not warn about the hard bounce")
	}
	if !strings.Contains(body, "550 5.1.1 user unknown") {
		t.Error("the page does not carry the bounce's own diagnostic")
	}
	if !strings.Contains(body, "override_bounce") {
		t.Error("the page offers no override checkbox")
	}

	// With the override: queued.
	rec = env.postC("/invoices/"+id64(id)+"/email", url.Values{
		"variant":         {"initial"},
		"override_bounce": {"1"},
	}, cookies)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=email-queued") {
		t.Fatalf("Location with the override = %q", loc)
	}
	if emails, _ := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id); len(emails) != 1 {
		t.Errorf("the overridden send queued %d rows, want 1", len(emails))
	}
}

// TestACustomerWithNoEmailSaysSoRatherThanFailingSilently.
func TestACustomerWithNoEmailSaysSo(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.seedCustomer("Acme Welding") // no email
	id, _ := issuedInvoice(t, env, cookies, cust)

	rec := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "no billing email") {
		t.Error("the page does not say the customer has no address")
	}

	rec = env.postC("/invoices/"+id64(id)+"/email", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if emails, _ := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id); len(emails) != 0 {
		t.Error("a send was queued for a customer with no address")
	}
}

// TestThePreviewShowsTheRealMessageWithoutSending is the review step for an automatic send.
func TestThePreviewShowsTheRealMessageWithoutSending(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, inv := issuedInvoice(t, env, cookies, cust)

	rec := env.do(http.MethodGet, "/invoices/"+id64(id)+"/email/preview", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Email preview",
		inv.Number,
		"$1,210.00",
		"000-000",               // the payment details are in the body (F10.5)
		"multipart/alternative", // the header facts are stated
		"application/pdf",
		"Message-ID",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the preview does not show %q", want)
		}
	}
	if transport.Count() != 0 {
		t.Error("the preview sent a message")
	}
	if emails, _ := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id); len(emails) != 0 {
		t.Error("the preview queued a row")
	}
}

// TestTheRoutesRequireAuthAndCSRF applies the M2 gate to the two new routes.
func TestEmailRoutesRequireAuthAndCSRF(t *testing.T) {
	transport := mail.NewFakeTransport()
	env, cookies := envWithSender(t, transport)
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)
	path := "/invoices/" + id64(id) + "/email"

	// Unauthenticated: a redirect to login for both.
	if rec := env.do(http.MethodGet, path+"/preview", nil, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("GET preview unauthenticated = %d, want a redirect", rec.Code)
	}
	if rec := env.do(http.MethodPost, path, nil, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("POST unauthenticated = %d, want a redirect", rec.Code)
	}
	// Authenticated but without a CSRF token: refused, and nothing queued.
	if rec := env.do(http.MethodPost, path, url.Values{"variant": {"initial"}}, cookies); rec.Code != http.StatusForbidden {
		t.Errorf("POST without CSRF = %d, want 403", rec.Code)
	}
	if emails, _ := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id); len(emails) != 0 {
		t.Errorf("a CSRF-less POST queued %d rows", len(emails))
	}
}

// TestAnUnconfiguredServerRefusesToQueueAndStillPreviews is the drill-found bug at the
// screen: the POST must not write a row it told the user it would not write, and the preview
// must still be readable.
func TestAnUnconfiguredServerRefusesToQueueAndStillPreviews(t *testing.T) {
	env := newEnv(t, func(d *Deps) {
		sender, err := mail.NewSender(mail.SenderConfig{
			Store:     d.Store,
			Transport: mail.NewFakeTransport(),
			SMTP:      mail.SMTPConfig{}, // nothing configured
			Identity: mail.Identity{
				Seller: mail.Seller{Name: "Acme Welding", ABN: "12345678901"},
			},
			GSTRegistered: d.Config.GSTRegistered,
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			panic(err)
		}
		d.Sender = sender
	})
	env.createAccount()
	cookies := env.login()
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)

	// The panel says it cannot send.
	rec := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Email is not configured on this server") {
		t.Error("the panel does not say email is unconfigured")
	}

	// The POST is refused and writes nothing.
	rec = env.postC("/invoices/"+id64(id)+"/email", url.Values{"variant": {"initial"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=smtp-unconfigured") {
		t.Fatalf("Location = %q, want the unconfigured refusal", loc)
	}
	if emails, _ := store.ListEmailsForInvoice(context.Background(), env.store.DB(), id); len(emails) != 0 {
		t.Errorf("an unconfigured server queued %d rows", len(emails))
	}

	// The preview still works, because it sends nothing.
	rec = env.do(http.MethodGet, "/invoices/"+id64(id)+"/email/preview", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview with no SMTP = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "example.invalid") {
		t.Error("the preview does not show the synthetic preview sender")
	}
}

// TestAnAcceptedRowDoesNotShowAStaleEarlierError is the drill-found cosmetic contradiction:
// a row that failed twice and then succeeded showed "accepted by the mail server" next to the
// first attempt's 550.
func TestAnAcceptedRowDoesNotShowAStaleEarlierError(t *testing.T) {
	env, cookies := envWithSender(t, mail.NewFakeTransport())
	cust := env.customerWithEmail("Acme Pty Ltd", "sam@example.com")
	id, _ := issuedInvoice(t, env, cookies, cust)

	if _, err := store.EnqueueEmail(context.Background(), env.store.DB(), store.EmailLog{
		InvoiceID: id, MessageID: "stale.INV@example.com", Recipient: "sam@example.com", Variant: "initial",
	}, time.Now()); err != nil {
		t.Fatalf("EnqueueEmail() error = %v", err)
	}
	claimed, err := store.ClaimEmail(context.Background(), env.store.DB(), time.Now())
	if err != nil {
		t.Fatalf("ClaimEmail() error = %v", err)
	}
	if _, err := store.FailEmail(context.Background(), env.store.DB(), claimed.ID,
		errors.New("dial failed: connection refused"), false, time.Now()); err != nil {
		t.Fatalf("FailEmail() error = %v", err)
	}
	if _, err := store.ClaimEmail(context.Background(), env.store.DB(), time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("second ClaimEmail() error = %v", err)
	}
	if err := store.MarkEmailAccepted(context.Background(), env.store.DB(), claimed.ID, time.Now()); err != nil {
		t.Fatalf("MarkEmailAccepted() error = %v", err)
	}

	rec := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "accepted by the mail server") {
		t.Fatal("the accepted row is not reported as accepted")
	}
	if strings.Contains(body, "connection refused") {
		t.Error("the page shows a stale earlier error next to the acceptance")
	}
}
