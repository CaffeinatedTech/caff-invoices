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
	model.Notes = in.Notes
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
	s.renderPartial(w, r, "invoice_lines_editor", model)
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

	switch r.URL.Query().Get("msg") {
	case "issued":
		if n := r.URL.Query().Get("number"); n != "" {
			model.Message = fmt.Sprintf("Invoice issued as %s. It is now immutable; a correction is a void and a new invoice.", n)
		} else {
			model.Message = "Invoice issued."
		}
	case "updated":
		model.Message = "Draft saved."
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
	}
	s.renderPage(w, r, "invoice_detail.html", http.StatusOK, model)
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
