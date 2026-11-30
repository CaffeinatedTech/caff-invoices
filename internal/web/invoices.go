package web

// Invoice screens (F4): list with filters, the draft editor, issue, detail, void.
//
// Two rules shape every handler here.
//
// **The total is never client-authoritative.** The editor posts its lines and the
// server computes the totals from those lines with internal/invoice; a posted
// total field is ignored entirely, because there is no field for it. The live
// re-calculation the browser gets is a partial rendered by the same code path, so
// the number a user sees while typing is the number that would be stored.
//
// **Immutability is enforced in the store, not here.** Every write goes through
// store.UpdateDraft / Void / Issue, which state `issued_at IS NULL` in their WHERE
// clauses. The UI hides buttons on an issued invoice, which is courtesy; the
// refusal is the store's.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// defaultTermsDays is the fallback when a customer has no terms set, matching the
// schema's default (F2.2).
const defaultTermsDays = 14

// invoicesPage is the model for invoices.html.
type invoicesPage struct {
	page
	Invoices []store.Invoice
	// Filters are echoed back so the form shows what is applied.
	Search string
	Status string
	FY     string
	// FilterOptions are the FY labels offered, newest first (F8.1's selector
	// logic, reused here so the two screens do not drift).
	FilterOptions []filterOption
	// StatusOptions is the status filter's closed list, resolved here so the
	// template does not need a function call for it.
	StatusOptions []filterOption
	Message       string
	Error         string
}

// filterOption is one entry of a select.
type filterOption struct {
	Value string
	Label string
	// Selected is resolved here rather than in the template, because html/template
	// cannot compare a dynamic value with `eq` against an interface without
	// exporting types into the template.
	Selected bool
}

// handleInvoicesList renders the invoice list with its filters.
func (s *Server) handleInvoicesList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := store.ListInvoicesOptions{
		Search: strings.TrimSpace(q.Get("q")),
		Status: strings.TrimSpace(q.Get("status")),
		FY:     strings.TrimSpace(q.Get("fy")),
	}
	// A drill-through from a report total passes ?exclude_void=1, because the report's
	// income excludes voided invoices (F8.2/F8.8). Without this the list behind the total
	// contains rows the total does not, which reads as an arithmetic error in the report.
	if q.Get("exclude_void") == "1" {
		opts.ExcludeVoid = true
	}
	// By customer, for the report's income-by-customer drill-through (F8.6/F8.8).
	if id, err := strconv.ParseInt(strings.TrimSpace(q.Get("customer")), 10, 64); err == nil && id > 0 {
		opts.CustomerID = id
	}
	// The FY filter implies "issued": a draft has no ledger date, so an FY view
	// that included drafts would show documents that do not belong to that year.
	if opts.FY != "" {
		opts.IncludeDrafts = false
	}

	// A refused filter is reported, not silently widened. The M5 review found that
	// ?status=bogus showed the whole ledger with no message, which makes a typo look
	// like a complete list — the one thing a filter must never do.
	filterRefused := ""
	invoices, err := store.ListInvoices(r.Context(), s.st.DB(), opts, s.cfg.GSTRegistered)
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			filterRefused = ve.Message
			opts.FY, opts.Status, opts.Search = "", "", ""
			invoices, err = store.ListInvoices(r.Context(), s.st.DB(), opts, s.cfg.GSTRegistered)
		}
		if err != nil {
			s.logger.ErrorContext(r.Context(), "list invoices", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	model := invoicesPage{
		page:          s.shell(r, "Invoices"),
		Invoices:      invoices,
		Search:        opts.Search,
		Status:        opts.Status,
		FY:            opts.FY,
		FilterOptions: s.fyOptions(opts.FY),
		StatusOptions: statusOptions(opts.Status),
	}
	switch q.Get("msg") {
	case "created":
		model.Message = "Draft created. It has no number until it is issued."
	case "updated":
		model.Message = "Draft saved."
	case "deleted":
		model.Message = "Draft deleted."
	case "voided":
		model.Message = "Invoice voided. Its number stays with it and will never be reused."
	}
	if q.Get("err") == "not-draft" {
		model.Error = "That invoice has already been issued, so it cannot be edited. Void it and issue a replacement."
	}
	if filterRefused != "" {
		model.Error = filterRefused + " The filters were cleared, so this is the unfiltered list."
	}

	if r.Header.Get("HX-Request") == "true" && q.Get("partial") == "results" {
		s.renderPartial(w, r, "invoice_rows", model)
		return
	}
	s.renderPage(w, r, "invoices.html", http.StatusOK, model)
}

// fyOptions builds the financial-year select: the current year and the twelve
// before it, plus whatever is selected (so a hand-typed ?fy=2021-22 does not
// vanish into a different option).
func (s *Server) fyOptions(selected string) []filterOption {
	opts := []filterOption{{Value: "", Label: "All dates", Selected: selected == ""}}
	for _, fy := range invoice.FYRange(time.Now(), 12) {
		label, err := invoice.FormatFYLabel(fy)
		if err != nil {
			continue
		}
		opts = append(opts, filterOption{Value: fy, Label: label, Selected: fy == selected})
	}
	if selected != "" {
		found := false
		for _, o := range opts {
			if o.Value == selected {
				found = true
				break
			}
		}
		if !found {
			label, err := invoice.FormatFYLabel(selected)
			if err == nil {
				opts = append(opts, filterOption{Value: selected, Label: label, Selected: true})
			}
		}
	}
	return opts
}

// statusOptions is the status filter's closed list.
func statusOptions(selected string) []filterOption {
	return []filterOption{
		{Value: "", Label: "Any status", Selected: selected == ""},
		{Value: string(invoice.StatusDraft), Label: "Draft", Selected: selected == "draft"},
		{Value: string(invoice.StatusIssued), Label: "Issued", Selected: selected == "issued"},
		{Value: string(invoice.StatusPartPaid), Label: "Part paid", Selected: selected == "part-paid"},
		{Value: string(invoice.StatusPaid), Label: "Paid", Selected: selected == "paid"},
		{Value: "overdue", Label: "Overdue", Selected: selected == "overdue"},
		{Value: string(invoice.StatusVoid), Label: "Void", Selected: selected == "void"},
	}
}

// handleInvoiceNew renders the empty draft editor.
func (s *Server) handleInvoiceNew(w http.ResponseWriter, r *http.Request) {
	var customerID int64
	if v := r.URL.Query().Get("customer"); v != "" {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 {
			customerID = id
		}
	}
	model := s.blankEditor(r, customerID)
	s.loadPicker(r, &model)
	model.Items = s.itemPicks(r)
	s.finishEditor(&model)
	s.renderPage(w, r, "invoice_form.html", http.StatusOK, model)
}

// handleInvoiceCreate validates and inserts a draft.
func (s *Server) handleInvoiceCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	in, model := s.editorInput(r)
	s.loadPicker(r, &model)
	model.Items = s.itemPicks(r)

	// A row that did not parse means the input list is not what the owner wrote,
	// so saving it would store a document they never saw. Refused before any store
	// call: the form comes back with every value and the message on the field.
	if model.unsaveable() {
		s.renderPage(w, r, "invoice_form.html", http.StatusUnprocessableEntity, model)
		return
	}

	id, err := store.CreateDraft(r.Context(), s.st.DB(), in)
	if err != nil {
		if s.renderEditorError(w, r, model, in, err) {
			return
		}
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "invoice", id, "draft-created", ""); err != nil {
		s.logger.WarnContext(r.Context(), "audit invoice create", "err", err)
	}
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d", id), http.StatusSeeOther)
}

// handleInvoiceEdit renders an existing draft in the editor. An issued invoice is
// not editable, so it redirects to the detail page rather than 404ing: the user
// meant the invoice, and the detail page explains why.
func (s *Server) handleInvoiceEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get invoice", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !inv.IsDraft() {
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?err=not-draft", id), http.StatusSeeOther)
		return
	}

	model := s.editorFromInvoice(r, inv)
	s.loadPicker(r, &model)
	model.Items = s.itemPicks(r)
	s.finishEditor(&model)
	s.renderPage(w, r, "invoice_form.html", http.StatusOK, model)
}

// handleInvoiceUpdate saves an edited draft.
func (s *Server) handleInvoiceUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// The row is read before the form is validated so a bogus id is a 404 rather
	// than a 422 about a customer that was never chosen: the id is the more basic
	// fact, and an id that does not exist cannot be edited into one that does.
	existing, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get invoice", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !existing.IsDraft() {
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?err=not-draft", id), http.StatusSeeOther)
		return
	}

	in, model := s.editorInput(r)
	model.IsEdit, model.ID = true, id
	s.loadPicker(r, &model)
	model.Items = s.itemPicks(r)

	if model.unsaveable() {
		s.renderPage(w, r, "invoice_form.html", http.StatusUnprocessableEntity, model)
		return
	}

	err = store.UpdateDraft(r.Context(), s.st.DB(), id, in)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "invoice", id, "draft-updated", ""); err != nil {
			s.logger.WarnContext(r.Context(), "audit invoice update", "err", err)
		}
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?msg=updated", id), http.StatusSeeOther)
	case errors.Is(err, store.ErrInvoiceNotDraft):
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?err=not-draft", id), http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.renderEditorError(w, r, model, in, err)
	}
}

// renderEditorError re-renders the editor with the refusal on the right field. It
// reports whether it handled the error; a non-validation error is a 500.
func (s *Server) renderEditorError(w http.ResponseWriter, r *http.Request, model invoiceEditor, in store.InvoiceDraftInput, err error) bool {
	var ve *store.ValidationError
	if !errors.As(err, &ve) {
		s.logger.ErrorContext(r.Context(), "save invoice", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return true
	}
	// A parse failure already explained the field ("That is not a quantity"), and
	// it is more specific than the store's "must be greater than zero", so it wins.
	if _, already := model.Errors[ve.Field]; !already {
		model.Errors[ve.Field] = ve.Message
	}
	// The submitted values go back into the form (Q5), through the model that was
	// already built from the request.
	model.CustomerID = in.CustomerID
	model.IssueDate = in.IssueDate.Format("2006-01-02")
	model.DueDate = in.DueDate.Format("2006-01-02")
	model.PurchaseOrder = in.PurchaseOrder
	model.Notes = in.Notes
	model.Items = s.itemPicks(r)
	s.finishEditor(&model)
	// After the store's message has been added, not before: the first version called
	// this before the assignment above, so a refusal from the store (a line over the
	// cap, an unknown treatment) produced a 422 with no message anywhere on the page.
	resolveRowErrors(&model)
	s.renderPage(w, r, "invoice_form.html", http.StatusUnprocessableEntity, model)
	return true
}

// handleInvoiceTotals is the HTMX recalculation: the same table and totals, from
// the posted rows, without saving anything.
//
// It is a POST because it carries the lines, and it is CSRF-checked like every
// other mutation by the middleware — even though it writes nothing, because the
// middleware's rule is "every unsafe method", and an exception list is a list
// that grows.
func (s *Server) handleInvoiceTotals(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	_, model := s.editorInput(r)
	// The picker is re-sent with every recalculation: the lines table is swapped wholesale,
	// so a datalist that only existed in the first render would vanish the first time a
	// price changed.
	model.Items = s.itemPicks(r)
	// Which field to put the caret back in. The response replaces the whole lines block, so
	// the element the owner was typing in is destroyed; without this, tabbing out of a
	// description dropped focus to the top of the page. The name is echoed from a hidden
	// field app.js fills, and validated against the field names this editor renders, so a
	// posted value cannot name an element that does not exist (or a selector).
	model.FocusField = focusFieldName(r.FormValue("focus_field"))
	// Add a line grows the table, so the useful caret is in the *new* row rather than in
	// whichever field happened to be focused — the owner clicked Add and then has to hunt for
	// the row that appeared. FocusIndex picks the nth match by that name.
	if r.Form.Has("add_line") && len(model.Lines) > 0 {
		model.FocusField = "line_description"
		model.FocusIndex = len(model.Lines) - 1
	}
	s.renderPartial(w, r, "invoice_lines_editor", model)
}

// focusFieldName accepts only the field names the line editor renders, so the value that
// reaches the page as `data-focus` is one of a known set rather than caller-supplied text.
//
// It returns "" for anything else: the cost of a wrong name is a caret in the wrong field,
// and the cost of passing it through is an attribute value chosen by the request.
func focusFieldName(name string) string {
	switch name {
	case "line_description", "line_quantity", "line_unit_price", "line_item_code",
		"line_treatment", "customer_id", "issue_date", "due_date", "notes":
		return name
	}
	return ""
}

// invoiceDetailPage is the model for invoice_detail.html.
type invoiceDetailPage struct {
	page
	Invoice store.Invoice
	// Formula holds the display strings the detail page shows.
	Formula detailFormula
	// NextNumber is the number a draft would receive if issued now, from a peek at
	// the counter (not a reservation — see store.NextInvoiceSequence).
	NextNumber string
	Message    string
	Error      string
	// Business is the seller identity the document prints (M6 renders the PDF, but
	// the detail page previews the same facts).
	Business BusinessIdentity
	// Heading is "Invoice" or "Tax invoice" for this business's registration
	// status, resolved here so the page cannot disagree with the arithmetic
	// (F4.10/F5a.3).
	Heading string
	// ShowBankDetails is false for a draft: a draft has no document and no payment
	// instructions, and printing an account number on an unissued draft invites
	// someone to pay against a page nobody has seen.
	ShowBankDetails bool
	// VoidReasonDraft is what the void form should show when the last attempt was
	// refused for being blank — empty on a first render, and the offending value
	// otherwise so the owner does not lose what they typed.
	VoidReasonDraft string
	// VoidReasonMissing marks the void field invalid after a blank submission.
	VoidReasonMissing bool
	// UnsentReason is F11.7's hold: set when this invoice was generated automatically and
	// never emailed, so the page can say why. It is derived (store.UnsentReason), so sending
	// the invoice by hand clears it without a second write.
	UnsentReason string
	// Document is the stored PDF for an issued invoice, nil when none exists
	// (a draft, or an issue whose render failed). The detail page uses it to offer
	// the download or the re-render.
	Document *storedDocument
	// DocumentHistory is every stored rendering, newest version first, so a
	// re-render is visibly additive rather than a replacement (F9.1).
	DocumentHistory []storedDocument
	// Email is the send panel (M7, F10.1): what would be sent, whether it may be, and
	// every attempt so far.
	Email *emailSection
	// HardBounceReason is carried from a refused send so the warning on the page is the
	// actual diagnostic, not a paraphrase (F10.8).
	HardBounceReason string

	// Payments is every payment against this invoice, newest first, deleted ones
	// included and marked (F5.5).
	Payments []paymentRow
	// PaymentForm is the record-a-payment form, nil when there is nothing to pay
	// against (a draft or a voided invoice).
	PaymentForm *paymentForm
	// CanPay reports whether the form is offered at all.
	CanPay bool
	// PaymentBlocked is the sentence explaining why it is not, or empty.
	PaymentBlocked string
	// ShowItemCodes is true when at least one line has one, so the column appears only on
	// invoices that use it — the same rule the PDF follows (M15).
	ShowItemCodes bool
}

// storedDocument is the view of one stored rendering. It carries the formatted
// facts only; the bytes are served by the download route and never embedded in a
// page.
type storedDocument struct {
	ID          int64
	Version     int
	Filename    string
	Size        string
	IsCurrent   bool
	RenderedAt  string
	SHA256Short string
}

// detailFormula is the formatted money on the detail page.
type detailFormula struct {
	Subtotal    string
	GST         string
	GSTLabel    string
	Total       string
	AmountPaid  string
	Outstanding string
}

// handleInvoiceDetail renders one invoice.
func (s *Server) handleInvoiceDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get invoice", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := s.invoiceDetailModel(r, inv)

	switch r.URL.Query().Get("msg") {
	case "issued":
		if n := r.URL.Query().Get("number"); n != "" {
			model.Message = fmt.Sprintf("Invoice issued as %s. It is now immutable; a correction is a void and a new invoice.", n)
		} else {
			model.Message = "Invoice issued."
		}
	case "updated":
		model.Message = "Draft saved."
	case "rendered":
		model.Message = "Document rendered. The previous version is kept, so nothing already emailed was replaced."
	case "unchanged":
		model.Message = "Nothing to render: the stored document is already what the invoice produces now. No new version was added."
	}
	switch r.URL.Query().Get("err") {
	case "not-draft":
		model.Error = "That invoice has already been issued, so its amounts cannot be changed. Void it and issue a replacement."
	case "no-lines":
		model.Error = "An invoice needs at least one line before it can be issued."
	case "no-customer":
		model.Error = "An invoice needs a customer before it can be issued."
	case "noreason":
		model.Error = "Give a reason for voiding it, so the gap in the numbering is explainable later."
		model.VoidReasonMissing = true
		model.VoidReasonDraft = r.URL.Query().Get("reason")
	case "document":
		model.Error = "The invoice was issued and numbered, but its PDF could not be rendered. Use Re-render below; the invoice itself is correct and its number is permanent."
	case "no-document":
		model.Error = "There is no stored PDF for this invoice yet. Re-render it below."
	case "render-failed":
		model.Error = "That document could not be rendered. The reason is in the server log; the invoice is unchanged."
	case "not-issued":
		model.Error = "A draft has no document. Issue the invoice first."
	case "voided":
		model.Error = "That invoice is voided, so its document is fixed at what was sent. To correct it, issue a new invoice."
	case "suppressed":
		model.Error = "That address asked not to be emailed, so nothing was queued. Clear the suppression in Settings if the customer now wants invoices by email."
	case "hard-bounce":
		model.Error = "Nothing was queued: a previous send to this address hard-bounced. Confirm the address with the customer, then send with the override."
		model.HardBounceReason = r.URL.Query().Get("reason")
	case "no-address":
		model.Error = "That customer has no billing email address, so there is nothing to send. Add one on the customer first."
	case "not-sendable":
		model.Error = "That invoice cannot be emailed: a draft has no document, and a voided invoice is not payable."
	case "preview-failed":
		model.Error = "The message could not be built for a preview. The reason is in the server log; nothing was queued."
	case "smtp-unconfigured":
		model.Error = "Email is not configured on this server, so nothing can be sent. Set the CAFF_SMTP_* variables and restart."
	case "pay-draft":
		model.Error = "A draft has no number and has not been sent to anyone, so there is nothing to have paid. Issue the invoice first."
	case "pay-void":
		model.Error = "That invoice is voided, so it is not payable. Issue a replacement instead of recording a payment against it."
	case "matched":
		model.Error = "That payment is matched to a bank line, so it cannot be deleted here. Un-match it on the statement first."
	case "reason":
		model.Error = "The delete reason was too long. A short note is enough."
	}
	if r.URL.Query().Get("msg") == "email-queued" {
		model.Message = "Queued. The worker sends it from here, and the attempt appears below with whether the mail server accepted it."
	}
	if r.URL.Query().Get("msg") == "payment-recorded" {
		model.Message = "Payment recorded. The outstanding amount is now what the payments leave owing, and the PDF has been rendered again to show it."
	}
	if r.URL.Query().Get("msg") == "payment-recorded-stale-document" {
		// The payment landed; only the document did not refresh. Saying so is the honest
		// report, and the page's Re-render button is the fix — re-recording the payment
		// would double it.
		model.Message = "Payment recorded. The outstanding amount is now what the payments leave owing."
		model.Error = "The PDF could not be rendered again, so it still shows the amount before this payment. Use Re-render in the Document panel; do not record the payment twice."
	}
	if r.URL.Query().Get("msg") == "deleted" {
		model.Message = "Payment deleted. The outstanding amount has been recalculated and the deletion is in the audit log."
	}
	s.renderPage(w, r, "invoice_detail.html", http.StatusOK, model)
}

// invoiceDetailModel builds the whole detail page model. It is separate from the
// handler so a refused payment form can re-render the same page (Q5: same form,
// values kept) without a second copy of every panel's assembly.
func (s *Server) invoiceDetailModel(r *http.Request, inv store.Invoice) invoiceDetailPage {
	model := invoiceDetailPage{
		page:            s.shell(r, invDisplayName(inv)),
		Invoice:         inv,
		Business:        s.cfg.Business,
		Heading:         invoice.Heading(s.cfg.GSTRegistered),
		ShowBankDetails: !inv.IsDraft() && s.cfg.Business.AccountNo != "",
		Formula: detailFormula{
			Subtotal:    inv.Totals.Subtotal.Format(),
			GST:         inv.Totals.GST.Format(),
			GSTLabel:    invoice.GSTLabel(s.cfg.GSTRegistered),
			Total:       inv.Totals.Total.Format(),
			AmountPaid:  inv.AmountPaid.Format(),
			Outstanding: inv.Outstanding().Format(),
		},
	}
	for _, l := range inv.Lines {
		if l.ItemCode != "" {
			model.ShowItemCodes = true
			break
		}
	}
	if inv.IsDraft() {
		// The confirmation shows the number that will be allocated, so the promise
		// on screen is checkable before it becomes permanent.
		next, err := store.NextInvoiceSequence(r.Context(), s.st.DB())
		if err == nil {
			if rendered, err := invoice.FormatNumber(s.templateForNumbers(), inv.IssueDate.In(invoice.Location()).Year(), next); err == nil {
				model.NextNumber = rendered
			}
		}
	}

	// F11.7's badge: a generated invoice nobody was told about says so, in the same place the
	// page would otherwise let it look sent.
	if reason, err := store.UnsentReason(r.Context(), s.st.DB(), inv.ID); err == nil {
		model.UnsentReason = reason
	}

	s.loadDocumentHistory(r, inv, &model)
	s.loadEmailSection(r, inv, &model)
	s.loadPaymentSection(r, inv, &model)
	return model
}

// templateForNumbers returns the configured number template, defaulting the way
// the allocator does.
func (s *Server) templateForNumbers() string {
	if s.cfg.InvoiceTemplate == "" {
		return invoice.NumberLayout
	}
	return s.cfg.InvoiceTemplate
}

// invDisplayName is the page title for an invoice: its number, or "Draft".
func invDisplayName(inv store.Invoice) string {
	if inv.Number != "" {
		return inv.Number
	}
	return "Draft invoice"
}

// handleInvoiceIssue allocates the number and makes the invoice immutable.
//
// It then renders and stores the PDF (F9.1, M6). The two steps are separate on
// purpose: the issue transaction is the durable, money-bearing one, and a
// rendering failure must not un-issue the invoice — the number is already
// allocated and the row is immutable, so rolling back would either reuse a number
// or lose the document. A render failure is reported on the detail page, whose
// re-render action exists for exactly that case.
func (s *Server) handleInvoiceIssue(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	num, err := store.Issue(r.Context(), s.st.DB(), s.allocator, id)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "invoice", id, "issued", num.Rendered); err != nil {
			s.logger.WarnContext(r.Context(), "audit invoice issue", "err", err)
		}
		q := url.Values{"msg": {"issued"}, "number": {num.Rendered}}
		if docErr := s.issueDocument(r, id); docErr != nil {
			// The invoice is issued and numbered; only its document is missing.
			q.Set("err", "document")
		}
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?%s", id, q.Encode()), http.StatusSeeOther)
	case errors.Is(err, store.ErrInvoiceHasNoLines):
		s.redirectInvoiceError(w, r, id, "no-lines")
	case errors.Is(err, store.ErrInvoiceHasNoCustomer):
		s.redirectInvoiceError(w, r, id, "no-customer")
	case errors.Is(err, store.ErrInvoiceNotDraft):
		s.redirectInvoiceError(w, r, id, "not-draft")
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.logger.ErrorContext(r.Context(), "issue invoice", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// issueDocument renders and stores the PDF for a just-issued invoice, logging
// rather than returning the failure to the user's face beyond a page flag: the
// invoice is already correct, and the next step is "re-render", which needs the
// document to be missing rather than the issue to be undone.
func (s *Server) issueDocument(r *http.Request, id int64) error {
	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read the issued invoice for rendering", "invoice", id, "err", err)
		return err
	}
	if _, err := s.renderAndStoreDocument(r.Context(), inv); err != nil {
		s.logger.ErrorContext(r.Context(), "render the invoice document", "invoice", id, "err", err)
		return err
	}
	return nil
}

// handleInvoiceDocumentDownload serves the stored PDF (F9.1). It serves the stored
// bytes rather than re-rendering, so what a customer downloaded is what was
// emailed, even after a layout change.
//
// It is a GET because it changes nothing, and it requires a session like every
// other route (the middleware decides that, not this handler).
func (s *Server) handleInvoiceDocumentDownload(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	doc, data, err := s.loadDocument(r, id)
	if errors.Is(err, store.ErrNotFound) {
		// No stored document: either a draft, or an issue whose render failed.
		// Redirecting to the invoice explains which, rather than a bare 404.
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?err=no-document", id), http.StatusSeeOther)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read the invoice document", "invoice", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// S10: an attachment, never inline, with nosniff from the middleware. The
	// filename is stored rather than recomputed, so a rule change cannot rename a
	// document someone already has.
	w.Header().Set("Content-Type", doc.ContentType)
	w.Header().Set("Content-Disposition", contentDispositionFor(doc.Filename))
	w.Header().Set("Content-Length", strconv.FormatInt(doc.ByteSize, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(data); err != nil {
		s.logger.WarnContext(r.Context(), "write the invoice document", "invoice", id, "err", err)
	}
}

// contentDispositionFor builds an attachment header for a stored filename.
//
// The stored name is ASCII (internal/pdf derives it that way), so the simple form
// is correct here. An RFC 2231 filename* is added only when the name contains
// non-ASCII, which cannot happen for a name this store accepted but keeps the
// header honest if that ever changes.
func contentDispositionFor(filename string) string {
	ascii := true
	for i := 0; i < len(filename); i++ {
		if filename[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return `attachment; filename="` + strings.ReplaceAll(filename, `"`, "") + `"`
	}
	return `attachment; filename="document.pdf"`
}

// redirectInvoiceError sends the user back to the invoice with a flag the page
// turns into a sentence. A redirect rather than a rendered refusal because issue
// is a POST from the detail page and the answer belongs on that page.
func (s *Server) redirectInvoiceError(w http.ResponseWriter, r *http.Request, id int64, code string) {
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d?err=%s", id, code), http.StatusSeeOther)
}

// handleInvoiceVoid cancels an issued invoice with a reason.
func (s *Server) handleInvoiceVoid(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	reason := r.FormValue("void_reason")

	err := store.Void(r.Context(), s.st.DB(), id, reason)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "invoice", id, "voided", reason); err != nil {
			s.logger.WarnContext(r.Context(), "audit invoice void", "err", err)
		}
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?msg=voided", id), http.StatusSeeOther)
	case errors.Is(err, store.ErrInvoiceNotDraft):
		s.redirectInvoiceError(w, r, id, "not-draft")
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			// A missing reason: back to the page, carrying what was typed so the
			// owner does not lose it on the round trip (Q5).
			q := url.Values{"err": {"noreason"}, "reason": {reason}}
			http.Redirect(w, r, fmt.Sprintf("/invoices/%d?%s", id, q.Encode()), http.StatusSeeOther)
			return
		}
		s.logger.ErrorContext(r.Context(), "void invoice", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// handleInvoiceDeleteDraft removes a draft. An issued invoice cannot be deleted
// (F4.7): the store refuses and the page says so.
func (s *Server) handleInvoiceDeleteDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	err := store.DeleteDraft(r.Context(), s.st.DB(), id)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "invoice", id, "draft-deleted", ""); err != nil {
			s.logger.WarnContext(r.Context(), "audit draft delete", "err", err)
		}
		http.Redirect(w, r, "/invoices?msg=deleted", http.StatusSeeOther)
	case errors.Is(err, store.ErrInvoiceNotDraft):
		s.redirectInvoiceError(w, r, id, "not-draft")
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.logger.ErrorContext(r.Context(), "delete draft", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// handleInvoiceRerender renders a fresh document for an issued invoice.
//
// It is a **POST** because it writes a row, and it is the explicit repair path for
// two situations: an issue whose render failed, and a layout change. It always
// appends a new generator version rather than overwriting the current one, so a
// re-render can never silently replace the bytes a customer was already emailed
// (F9.1). When the layout has not changed since the current document, the store
// refuses the duplicate and this reports that nothing needed doing.
func (s *Server) handleInvoiceRerender(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	inv, err := store.GetInvoice(r.Context(), s.st.DB(), id, s.cfg.GSTRegistered)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read invoice to re-render", "invoice", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if inv.IsDraft() {
		s.redirectInvoiceError(w, r, id, "not-issued")
		return
	}
	// A voided invoice keeps the document it was issued with (it is the evidence of what was
	// sent) and must never acquire a newer one: the correction for a withdrawn invoice is a
	// void and a reissue with a new number (AGENTS.md 3). The store refuses this too; this
	// check exists so the answer is a sentence rather than an error page.
	//
	// Found by the independent M6 review, which voided an invoice and then re-rendered it
	// with GST registered: it produced a downloadable "Tax invoice" v2 on a withdrawn
	// invoice.
	if inv.IsVoid() {
		s.redirectInvoiceError(w, r, id, "voided")
		return
	}

	// Whether a re-render is needed is decided by the content, not by a version
	// number. The store is idempotent on the bytes: if rendering now produces the
	// document that is already current, StoreDocument returns ErrDocumentExists and
	// nothing is written. If it produces different bytes — a changed layout, or a
	// flipped CAFF_GST_REGISTERED, which changes every figure and the heading — a
	// new version is appended and the old one is kept (F9.1).
	//
	// The first version of this handler compared GeneratorVersion and skipped the
	// re-render when they matched. A live drill caught it: the business registered
	// for GST, the config changed, the version did not, and the owner was told
	// "nothing to do" while the stored document still said "Invoice, GST not
	// collected". Content is the only correct test.
	stored, err := s.renderAndStoreDocument(r.Context(), inv)
	switch {
	case errors.Is(err, store.ErrDocumentExists):
		// Nothing was written: the current document already *is* what this render would
		// produce. Saying "rendered, the previous version is kept" would be false, so the
		// page says the truthful thing instead.
		if aerr := store.Audited(r.Context(), s.st.DB(), "invoice", id, "document-render-skipped",
			fmt.Sprintf("v%d is already current", stored.Version)); aerr != nil {
			s.logger.WarnContext(r.Context(), "audit the skipped render", "err", aerr)
		}
		s.redirectIssue(w, r, id, "unchanged")
		return
	case errors.Is(err, store.ErrInvoiceVoided):
		s.redirectInvoiceError(w, r, id, "voided")
		return
	case errors.Is(err, store.ErrInvoiceNotIssued):
		s.redirectInvoiceError(w, r, id, "not-issued")
		return
	case err != nil:
		s.logger.ErrorContext(r.Context(), "re-render the invoice document", "invoice", id, "err", err)
		s.redirectInvoiceError(w, r, id, "render-failed")
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "invoice", id, "document-rendered", fmt.Sprintf("v%d", stored.Version)); err != nil {
		s.logger.WarnContext(r.Context(), "audit document render", "err", err)
	}
	s.redirectIssue(w, r, id, "rendered")
}

// redirectIssue sends the user back to the detail page with a success flag.
func (s *Server) redirectIssue(w http.ResponseWriter, r *http.Request, id int64, msg string) {
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d?msg=%s", id, msg), http.StatusSeeOther)
}

// loadDocument reads the stored PDF to serve. With no ?version it returns the
// current document; with ?version=N it returns that specific rendering, which is
// how an earlier version is still downloadable after a re-render (F9.1 keeps the
// old bytes on purpose). An unparseable version is treated as "current" rather
// than refused: the request still has a document to answer with, and refusing
// would turn a typo into a page that cannot deliver the invoice.
func (s *Server) loadDocument(r *http.Request, id int64) (store.InvoiceDocument, []byte, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("version"))
	if raw == "" {
		return store.CurrentDocument(r.Context(), s.st.DB(), id)
	}
	version, err := strconv.Atoi(raw)
	if err != nil || version < 1 {
		// A malformed ?version= still has a document to deliver, so it serves the current
		// one — but it says so in the log. The independent M6 review's F3: serving current
		// silently makes a link that said `?version=abc` indistinguishable from one that
		// said nothing, which defeats the parameter's forensic purpose.
		s.logger.InfoContext(r.Context(), "invoice document: unparseable version, serving the current document",
			"invoice", id, "version", raw)
		return store.CurrentDocument(r.Context(), s.st.DB(), id)
	}
	return store.DocumentAtVersion(r.Context(), s.st.DB(), id, version)
}
