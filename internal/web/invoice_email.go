package web

// The invoice screen's email section (M7, F10.1).
//
// The design constraint that shapes this file: an invoice email goes to a real customer,
// so the page must show what will be sent *before* it is sent, must refuse to pretend a
// send happened when it did not, and must never present "queued" as "delivered". F10.8's
// whole point is that SMTP acceptance is not delivery, and this is the screen where the
// difference is visible or lost.
//
// Everything here is a form POST or a link that changes nothing. The send itself happens in
// the worker, not in the request (F10.7), so no browser interaction can take 30 seconds
// waiting for an SMTP server.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/mail"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// mailer is the narrow seam the web layer needs from internal/mail. It exists so the
// handlers can be built without an SMTP transport, and because an invoice page should not
// be able to call DrainQueue.
type mailer interface {
	QueueSend(ctx context.Context, opts mail.QueueOptions) (mail.QueueResult, error)
}

// emailSection is the view of the invoice page's email panel.
type emailSection struct {
	// Configured is false when SMTP or the sender is unavailable, which the panel says
	// plainly rather than offering a button that will fail.
	Configured bool
	// Missing names the unset variables, so the operator knows what to set.
	Missing []string
	// Recipient is the address a send would go to (the customer's billing email).
	Recipient string
	// NoAddress is true when the customer has no billing email.
	NoAddress bool
	// Blocking is a hard refusal's reason (no address, suppressed, unconfigured).
	Blocking string
	// WarnBounce is a hard-bounce warning that requires an explicit override (F10.8).
	WarnBounce string
	// HasDocument is false when there is no stored PDF to attach (F9.1).
	HasDocument bool
	// Sent records every attempt, newest first, so "did they get it?" is answerable.
	Sent []emailRow
	// Queued is the count waiting, if any, so the panel can say "sending…" honestly.
	Queued int64
	// VariantOptions is the variant select, resolved here so the template stays dumb.
	VariantOptions []filterOption
}

// emailRow is one attempt, formatted for the page.
type emailRow struct {
	ID int64
	// When is the acceptance time if accepted, else the last update.
	When string
	// Variant is the send type.
	Variant string
	// Recipient is the address it went to.
	Recipient string
	// Status is the human wording: "sent", "queued", "retrying", "failed".
	Status string
	// Detail is the failure reason or the Message-ID, whichever explains the row.
	Detail string
	// MessageID is ours, kept so a dispute can be traced in the mail server's log.
	MessageID string
	// Accepted marks a row the server accepted (not "delivered": F10.8's distinction is
	// stated in the panel text).
	Accepted bool
	// Retrying marks a row that will be attempted again.
	Retrying bool
	// Failed marks a terminal failure.
	Failed bool
}

// loadEmailSection builds the panel's model for an invoice.
func (s *Server) loadEmailSection(r *http.Request, inv store.Invoice, model *invoiceDetailPage) {
	sec := emailSection{
		Configured:     s.mailer != nil && s.sender.SMTPConfigured(),
		Missing:        s.mailerConfigMissing(),
		Recipient:      recipientOf(inv),
		VariantOptions: variantOptions("initial"),
	}
	if _, _, err := store.CurrentDocument(r.Context(), s.st.DB(), inv.ID); err == nil {
		sec.HasDocument = true
	}
	readiness, err := store.ReadinessFor(r.Context(), s.st.DB(), sec.Recipient, sec.Configured, sec.Missing)
	if err != nil {
		s.logger.WarnContext(r.Context(), "read email readiness", "invoice", inv.ID, "err", err)
	} else {
		sec.NoAddress = readiness.NoAddress
		sec.Blocking = readiness.Blocking()
		if readiness.HasHardBounce {
			sec.WarnBounce = readiness.LastBounceReason
			if sec.WarnBounce == "" {
				sec.WarnBounce = "the address rejected a previous message"
			}
		}
	}

	rows, err := store.ListEmailsForInvoice(r.Context(), s.st.DB(), inv.ID)
	if err != nil {
		s.logger.WarnContext(r.Context(), "list invoice emails", "invoice", inv.ID, "err", err)
	}
	for _, e := range rows {
		if e.State == store.EmailQueued || e.State == store.EmailSending {
			sec.Queued++
		}
		sec.Sent = append(sec.Sent, emailRowFor(e))
	}
	model.Email = &sec
}

// emailRowFor formats one queue row.
func emailRowFor(e store.EmailLog) emailRow {
	row := emailRow{
		ID:        e.ID,
		Variant:   e.Variant,
		Recipient: e.Recipient,
		MessageID: e.MessageID,
	}
	switch {
	case e.State == store.EmailSent:
		row.Accepted = true
		row.Status = "accepted by the mail server"
		row.When = formatDisplay(e.SentAt)
	case e.State == store.EmailQueued || e.State == store.EmailSending:
		row.Retrying = true
		row.Status = "queued"
		row.When = formatDisplay(e.NextAttempt)
		if e.Attempts > 0 {
			row.Status = fmt.Sprintf("queued, %d attempt(s) so far", e.Attempts)
		}
	case e.Retriable:
		row.Retrying = true
		row.Status = "will retry"
		row.When = formatDisplay(e.NextAttempt)
	default:
		row.Failed = true
		row.Status = "failed"
		row.When = formatDisplay(e.UpdatedAt)
	}
	// A stale error on an accepted row must not be shown as the row's detail: the third
	// attempt succeeding does not make the first attempt's failure relevant, and a page that
	// shows "accepted by the mail server" and a 550 side by side reads as a contradiction.
	// The drill produced exactly that pair.
	if e.LastError != "" && !row.Accepted {
		row.Detail = e.LastError
	}
	return row
}

// variantOptions is the send-type select.
func variantOptions(selected string) []filterOption {
	return []filterOption{
		{Value: string(mail.VariantInitial), Label: "First send", Selected: selected == string(mail.VariantInitial)},
		{Value: string(mail.VariantResend), Label: "Re-send the same invoice", Selected: selected == string(mail.VariantResend)},
		{Value: string(mail.VariantReminder), Label: "Reminder", Selected: selected == string(mail.VariantReminder)},
	}
}

// mailerConfigMissing names the unset SMTP variables for the panel.
func (s *Server) mailerConfigMissing() []string {
	if s.sender == nil {
		return nil
	}
	return s.sender.MissingConfig()
}

// recipientOf is the customer's billing address, the one the panel names.
func recipientOf(inv store.Invoice) string {
	if a := strings.TrimSpace(inv.Customer.Email); a != "" {
		return a
	}
	return strings.TrimSpace(inv.Customer.EmailDisplay)
}

// handleInvoiceEmail enqueues a send. It is a POST because it creates a row that causes an
// outward action, and the CSRF token is checked by the middleware like every unsafe method.
func (s *Server) handleInvoiceEmail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if s.mailer == nil {
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?err=smtp-unconfigured", id), http.StatusSeeOther)
		return
	}

	opts := mail.QueueOptions{
		InvoiceID:          id,
		Variant:            mail.ParseVariant(r.FormValue("variant")),
		OverrideHardBounce: r.FormValue("override_bounce") == "1",
	}
	_, err := s.mailer.QueueSend(r.Context(), opts)
	switch {
	case err == nil:
		if aerr := store.Audited(r.Context(), s.st.DB(), "invoice", id, "email-requested",
			string(opts.Variant)); aerr != nil {
			s.logger.WarnContext(r.Context(), "audit the email request", "invoice", id, "err", aerr)
		}
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?msg=email-queued", id), http.StatusSeeOther)
	case errors.Is(err, store.ErrSuppressed):
		s.redirectInvoiceError(w, r, id, "suppressed")
	case errors.Is(err, mail.ErrHardBounceOnRecord):
		// The reason is carried so the warning the owner sees is the actual diagnostic.
		q := url.Values{"err": {"hard-bounce"}, "reason": {err.Error()}}
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?%s", id, q.Encode()), http.StatusSeeOther)
	case errors.Is(err, mail.ErrNoAttachment):
		s.redirectInvoiceError(w, r, id, "no-document")
	case errors.Is(err, mail.ErrNotConfigured):
		s.redirectInvoiceError(w, r, id, "smtp-unconfigured")
	case errors.Is(err, mail.ErrIncompleteMessage):
		s.redirectInvoiceError(w, r, id, "not-sendable")
	case errors.Is(err, store.ErrNoEmailQueued):
		s.redirectInvoiceError(w, r, id, "no-address")
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.logger.ErrorContext(r.Context(), "queue an invoice email", "invoice", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// handleInvoiceEmailPreview shows the message that would be sent, without sending it.
//
// This is the review step for an automatic send: F11.7's templates issue and email without
// anyone watching, so "what will it say?" must be answerable before the first one fires.
func (s *Server) handleInvoiceEmailPreview(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	// The preview is allowed with SMTP unconfigured: it sends nothing, and letting someone
	// read the body before configuring a mail server is the point of a preview.
	variant := mail.ParseVariant(r.URL.Query().Get("variant"))
	msg, err := s.previewEmail(r, id, variant)
	if err != nil {
		s.logger.WarnContext(r.Context(), "preview an invoice email", "invoice", id, "err", err)
		s.redirectInvoiceError(w, r, id, "preview-failed")
		return
	}
	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	model := emailPreviewPage{
		page:      s.shell(r, "Email preview"),
		Invoice:   inv,
		Subject:   msg.Subject,
		PlainText: msg.PlainText,
		From:      msg.From,
		To:        msg.To,
		ReplyTo:   msg.ReplyTo,
		Variant:   string(variant),
		Size:      humanBytes(msg.Size),
		Filename:  msg.Attachment.Filename,
		MessageID: "<" + msg.MessageID + ">",
		HasHTML:   msg.HTML != "",
		AutoSub:   msg.AutoSubmitted,
	}
	s.renderPage(w, r, "email_preview.html", http.StatusOK, model)
}

// emailPreviewPage is the model for email_preview.html.
type emailPreviewPage struct {
	page
	Invoice   store.Invoice
	Subject   string
	PlainText string
	From      string
	To        string
	ReplyTo   string
	Variant   string
	Size      string
	Filename  string
	MessageID string
	// HasHTML is reported rather than rendered: the plain text is the content the customer
	// reads in a text client, and showing the HTML here would be a second rendering to
	// keep in step.
	HasHTML bool
	AutoSub bool
}

// previewEmail builds the message through the sender, without sending it.
func (s *Server) previewEmail(r *http.Request, id int64, variant mail.Variant) (mail.Message, error) {
	return s.sender.BuildForInvoice(r.Context(), id, variant)
}
