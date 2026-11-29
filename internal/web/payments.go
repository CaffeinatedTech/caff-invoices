package web

// Payment screens (M8, F5): record against an invoice, list them, delete one.
//
// Three things this file must not do, and each has a test:
//
//   - **It must not write a status.** Recording a payment changes the invoice's
//     derived status because the status is a function of the payment sum (F4.5).
//     There is no `UPDATE invoices SET status = ...` here, and there could not be:
//     the column does not exist.
//   - **It must not offer a payment the store will refuse.** A draft and a voided
//     invoice both say why in a sentence instead of showing a form that 422s.
//   - **It must not present an overpayment as an error.** F5.3 says an overpayment
//     is allowed and flagged, so the page shows the flag and keeps the invoice's
//     total untouched.
//
// Deletion is a POST with a confirmation and a CSRF token, because it changes
// what the customer owes (F5.5). It is never a GET.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// paymentMethods is the select for the method field, in the order a person would
// look for them: the way almost every payment arrives first.
func paymentMethodOptions(selected string) []filterOption {
	methods := []store.PaymentMethod{
		store.PaymentMethodBankTransfer,
		store.PaymentMethodCash,
		store.PaymentMethodCard,
		store.PaymentMethodOther,
	}
	opts := make([]filterOption, 0, len(methods))
	for _, m := range methods {
		opts = append(opts, filterOption{Value: string(m), Label: m.Label(), Selected: string(m) == selected})
	}
	return opts
}

// paymentForm is the record-a-payment form's model, rendered inside the invoice
// detail page and re-rendered on a validation failure with the values kept (Q5).
type paymentForm struct {
	InvoiceID int64
	// Amount, PaidOn, Reference, Notes and Method are what the owner typed, echoed
	// back. Amount is a string because it is echoed as typed rather than reformatted
	// — a rejected "1,50" must not come back as "$1.50".
	Amount    string
	PaidOn    string
	Method    string
	Reference string
	Notes     string
	// Errors maps field name to message, the same shape every other form uses.
	Errors map[string]string
	// Methods is the select's closed list.
	Methods []filterOption
}

// paymentRow is one payment as the invoice page renders it.
type paymentRow struct {
	ID          int64
	PaidOn      string
	Amount      string
	Method      string
	Reference   string
	Notes       string
	Deleted     bool
	DeletedWhen string
	// Matched is true when the payment is linked to a bank statement line (M9).
	// The delete button is disabled then, with the reason shown, because the store
	// refuses it and a button that always fails is worse than no button.
	Matched bool
}

// paymentsPage is the model for payments.html: every payment received.
type paymentsPage struct {
	page
	Payments []store.PaymentRow
	Total    string
	Search   string
	FY       string
	// FilterOptions is the FY select, shared with the invoice list so the two
	// screens cannot disagree about which years exist.
	FilterOptions []filterOption
	Message       string
	Error         string
}

// handlePaymentsList renders every payment received, newest first. It is the
// answer to "what came in this financial year", which is why it filters on the
// payment date rather than the invoice's.
func (s *Server) handlePaymentsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := store.ListPaymentsOptions{
		FY:     strings.TrimSpace(q.Get("fy")),
		Search: strings.TrimSpace(q.Get("q")),
	}
	filterRefused := ""
	rows, err := store.ListPayments(r.Context(), s.st.DB(), opts)
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			filterRefused = ve.Message
			opts.FY, opts.Search = "", ""
			rows, err = store.ListPayments(r.Context(), s.st.DB(), opts)
		}
		if err != nil {
			s.logger.ErrorContext(r.Context(), "list payments", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	model := paymentsPage{
		page:          s.shell(r, "Payments"),
		Payments:      rows,
		Total:         store.PaymentTotal(rows).Format(),
		Search:        opts.Search,
		FY:            opts.FY,
		FilterOptions: s.fyOptions(opts.FY),
	}
	switch q.Get("msg") {
	case "deleted":
		model.Message = "Payment deleted. The invoice's balance has been recalculated."
	}
	if q.Get("err") == "matched" {
		model.Error = "That payment is matched to a bank line, so it cannot be deleted here. Un-match it on the statement first."
	}
	if filterRefused != "" {
		model.Error = filterRefused + " The filters were cleared, so this is the unfiltered list."
	}
	s.renderPage(w, r, "payments.html", http.StatusOK, model)
}

// blankPaymentForm is the form's starting state: today, and no amount.
func blankPaymentForm(invoiceID int64) paymentForm {
	return paymentForm{
		InvoiceID: invoiceID,
		PaidOn:    time.Now().In(invoice.Location()).Format("2006-01-02"),
		Method:    string(store.PaymentMethodBankTransfer),
		Errors:    map[string]string{},
		Methods:   paymentMethodOptions(string(store.PaymentMethodBankTransfer)),
	}
}

// handleInvoicePayment records a payment against an invoice, then returns to the
// invoice.
//
// A validation failure re-renders the whole invoice page with the form's error and
// the typed values kept, because that page is where the form lives and there is no
// separate URL to go back to. That is the Q5 rule applied to a panel rather than a
// page.
func (s *Server) handleInvoicePayment(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read invoice to pay", "invoice", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	form := paymentForm{
		InvoiceID: id,
		Amount:    strings.TrimSpace(r.FormValue("amount")),
		PaidOn:    strings.TrimSpace(r.FormValue("paid_on")),
		Method:    strings.TrimSpace(r.FormValue("method")),
		Reference: strings.TrimSpace(r.FormValue("reference")),
		Notes:     strings.TrimSpace(r.FormValue("notes")),
		Errors:    map[string]string{},
		Methods:   paymentMethodOptions(r.FormValue("method")),
	}

	in := store.PaymentInput{
		InvoiceID: id,
		Method:    form.Method,
		Reference: form.Reference,
		Notes:     form.Notes,
	}
	if form.PaidOn == "" {
		form.Errors["paid_on"] = "Enter the date the money arrived."
	} else if d, derr := parseFormDate(form.PaidOn); derr != nil {
		form.Errors["paid_on"] = "That is not a date."
	} else {
		in.PaidOn = d
	}
	if form.Amount == "" {
		form.Errors["amount"] = "Enter the amount that arrived."
	} else if amount, aerr := money.Parse(form.Amount); aerr != nil {
		form.Errors["amount"] = "That is not an amount. Write it like 110.00 or 1,234.56."
	} else {
		in.Amount = amount
	}

	if len(form.Errors) == 0 {
		_, err = store.RecordPayment(r.Context(), s.st.DB(), in)
		switch {
		case err == nil:
			if aerr := store.Audited(r.Context(), s.st.DB(), "invoice", id, "payment-recorded",
				in.Amount.Format()); aerr != nil {
				s.logger.WarnContext(r.Context(), "audit the payment", "invoice", id, "err", aerr)
			}
			// F9.6: a payment changes what the document says, so the document is rendered
			// again. It appends a version rather than replacing one (F9.1), which is what
			// keeps the copy the customer already holds reproducible.
			msg := "payment-recorded"
			if rerr := s.rerenderAfterPayment(r, id); rerr != nil {
				// The payment is recorded and the ledger is right; only the document is
				// stale. That is worth saying on the page rather than failing the request,
				// because re-recording the payment would be wrong.
				s.logger.ErrorContext(r.Context(), "re-render the document after a payment", "invoice", id, "err", rerr)
				msg = "payment-recorded-stale-document"
			}
			http.Redirect(w, r, fmt.Sprintf("/invoices/%d?msg=%s", id, msg), http.StatusSeeOther)
			return
		case errors.Is(err, store.ErrPaymentOnDraft):
			s.redirectInvoiceError(w, r, id, "pay-draft")
			return
		case errors.Is(err, store.ErrPaymentOnVoid):
			s.redirectInvoiceError(w, r, id, "pay-void")
			return
		case errors.Is(err, store.ErrNotFound):
			http.NotFound(w, r)
			return
		default:
			var ve *store.ValidationError
			if errors.As(err, &ve) {
				form.Errors[ve.Field] = ve.Message
				break
			}
			s.logger.ErrorContext(r.Context(), "record a payment", "invoice", id, "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	// Re-render the invoice page with the form's refusal in place. The invoice is
	// unchanged: no payment was written.
	s.renderInvoiceDetailWithPayment(w, r, inv, &form, http.StatusUnprocessableEntity)
}

// rerenderAfterPayment renders and stores the document again after money has been recorded
// (F9.6), so the PDF says what has been received and carries the PAID mark when it is settled.
//
// It reads the invoice back from the database rather than using the copy the handler loaded,
// because the payment has just been written and AmountPaid is derived from the payment rows
// (F4.4): the copy in hand has no idea the money arrived.
//
// A voided invoice is skipped. The store refuses a document for one, and a withdrawal is not
// a payment state — the correction for a voided invoice is a new invoice, never a re-render.
func (s *Server) rerenderAfterPayment(r *http.Request, id int64) error {
	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if err != nil {
		return err
	}
	if inv.IsDraft() || inv.IsVoid() {
		return nil
	}
	_, err = s.renderAndStoreDocument(r.Context(), inv)
	if errors.Is(err, store.ErrDocumentExists) {
		// The bytes did not change, so there is nothing to write. A document exists and is
		// current; this is the "nothing new" case, not a failure.
		return nil
	}
	return err
}

// renderInvoiceDetailWithPayment renders the invoice detail page with a payment
// form that has errors on it. It reuses handleInvoiceDetail's model-building by
// calling it through a small shim, so the page a refused payment shows is built by
// the same code as the page a successful one returns to.
func (s *Server) renderInvoiceDetailWithPayment(w http.ResponseWriter, r *http.Request, inv store.Invoice, form *paymentForm, status int) {
	model := s.invoiceDetailModel(r, inv)
	model.PaymentForm = form
	s.renderPage(w, r, "invoice_detail.html", status, model)
}

// handlePaymentDelete soft-deletes a payment and returns to wherever it came from.
//
// The return path is a small allow-list rather than a raw `next` parameter: an
// open redirect is a phishing primitive, and "back to the invoice or back to the
// payment list" covers both callers.
func (s *Server) handlePaymentDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	payment, err := store.GetPayment(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read payment to delete", "invoice", 0, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	back := returnedTo(r.FormValue("next"), payment.InvoiceID)
	err = store.DeletePayment(r.Context(), s.st.DB(), id, r.FormValue("reason"))
	switch {
	case err == nil:
		// Deleting a payment changes the outstanding amount, so the document says the wrong
		// thing until it is rendered again (F9.6). A failure here is logged and does not
		// undo the deletion: the ledger is the record, and the document can be re-rendered
		// from the invoice page.
		if rerr := s.rerenderAfterPayment(r, payment.InvoiceID); rerr != nil {
			s.logger.ErrorContext(r.Context(), "re-render the document after deleting a payment",
				"invoice", payment.InvoiceID, "err", rerr)
		}
		q := url.Values{"msg": {"deleted"}}
		http.Redirect(w, r, back.withQuery(q), http.StatusSeeOther)
	case errors.Is(err, store.ErrPaymentMatched):
		q := url.Values{"err": {"matched"}}
		http.Redirect(w, r, back.withQuery(q), http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			q := url.Values{"err": {"reason"}}
			http.Redirect(w, r, back.withQuery(q), http.StatusSeeOther)
			return
		}
		s.logger.ErrorContext(r.Context(), "delete a payment", "payment", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// returnTarget is a delete's redirect destination, decided from a form value.
type returnTarget struct {
	path  string
	query url.Values
}

func (t returnTarget) withQuery(extra url.Values) string {
	q := url.Values{}
	for k, vs := range t.query {
		q[k] = vs
	}
	for k, vs := range extra {
		q[k] = vs
	}
	if len(q) == 0 {
		return t.path
	}
	return t.path + "?" + q.Encode()
}

// returnedTo maps the `next` form value onto one of the two screens that can
// delete a payment. Anything else goes back to the invoice, which is always a
// valid destination and never an attacker's URL.
func returnedTo(raw string, invoiceID int64) returnTarget {
	switch raw {
	case "payments":
		return returnTarget{path: "/payments"}
	}
	return returnTarget{path: fmt.Sprintf("/invoices/%d", invoiceID)}
}

// loadPaymentSection fills the invoice detail page's payments panel: the stored
// payments, which of them are matched to a bank line, and the form.
func (s *Server) loadPaymentSection(r *http.Request, inv store.Invoice, model *invoiceDetailPage) {
	rows, err := store.ListPaymentsForInvoice(r.Context(), s.st.DB(), inv.ID)
	if err != nil {
		s.logger.WarnContext(r.Context(), "list the invoice's payments", "invoice", inv.ID, "err", err)
	}
	matched, err := store.MatchedPaymentIDs(r.Context(), s.st.DB(), inv.ID)
	if err != nil {
		s.logger.WarnContext(r.Context(), "read matched payments", "invoice", inv.ID, "err", err)
	}
	for _, p := range rows {
		row := paymentRow{
			ID:        p.ID,
			PaidOn:    p.PaidOn.Format("2 Jan 2006"),
			Amount:    p.Amount.Format(),
			Method:    p.Method.Label(),
			Reference: p.Reference,
			Notes:     p.Notes,
			Deleted:   p.Deleted(),
			Matched:   matched[p.ID],
		}
		if row.Deleted {
			row.DeletedWhen = formatDisplay(p.DeletedAt)
		}
		model.Payments = append(model.Payments, row)
	}
	// A payment form is only offered where the store would accept one, and only while there
	// is something left to pay (F5.6). Saying "not payable" in a sentence is better than a
	// form that refuses on submit; an empty form under a settled invoice is worse than both,
	// because it invites a payment nobody owes and then flags it as an overpayment.
	//
	// A partially paid invoice keeps the form: the next instalment is the normal case.
	model.CanPay = !inv.IsDraft() && !inv.IsVoid() && inv.Status != invoice.StatusPaid
	if model.CanPay && model.PaymentForm == nil {
		form := blankPaymentForm(inv.ID)
		model.PaymentForm = &form
	}
	if inv.IsDraft() {
		model.PaymentBlocked = "A draft has no number and has not been sent to anyone, so there is nothing to have paid. Issue the invoice first."
	} else if inv.IsVoid() {
		model.PaymentBlocked = "This invoice is voided, so it is not payable. Issue a replacement instead of recording a payment against it."
	}
}
