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
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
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
	Counts        map[string]int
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

	invoices, err := store.ListInvoices(r.Context(), s.st.DB(), opts, s.cfg.GSTRegistered)
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			// A hand-edited query string is a bad request, not a 500.
			opts.FY = ""
			opts.Status = ""
			invoices, err = store.ListInvoices(r.Context(), s.st.DB(), opts, s.cfg.GSTRegistered)
		}
		if err != nil {
			s.logger.ErrorContext(r.Context(), "list invoices", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	counts, err := store.CountInvoicesByStatus(r.Context(), s.st.DB(), s.cfg.GSTRegistered)
	if err != nil {
		s.logger.WarnContext(r.Context(), "count invoices", "err", err)
	}

	model := invoicesPage{
		page:          s.shell(r, "Invoices"),
		Invoices:      invoices,
		Search:        opts.Search,
		Status:        opts.Status,
		FY:            opts.FY,
		FilterOptions: s.fyOptions(opts.FY),
		StatusOptions: statusOptions(opts.Status),
		Counts:        counts,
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

// invoiceEditor is the model for invoice_form.html and the totals partial.
type invoiceEditor struct {
	page
	// IsEdit distinguishes the POST target and the heading.
	IsEdit bool
	ID     int64
	// Number is empty for a draft (F4.6).
	Number string

	CustomerID int64
	IssueDate  string
	DueDate    string
	Notes      string
	// Lines are the rows the editor renders; at least one always exists so the
	// form is usable without JavaScript (Q1).
	Lines []lineRow
	// Customers is the picker: active customers only (F2.4).
	Customers []store.Customer
	// Customer is the selected customer, so the detail panel can show their terms.
	Customer store.Customer

	// Errors maps a field name to its message.
	Errors  map[string]string
	Message string
	Error   string

	// Totals are computed server-side from Lines, never posted (F4.4).
	Totals editorTotals
	// GSTRegistered drives the GST caption (F5a).
	GSTRegistered bool
	// CanIssue reports whether the draft is complete enough to offer the button.
	CanIssue bool
}

// lineRow is one line of the editor, as a form row.
type lineRow struct {
	Description string
	Quantity    string
	UnitPrice   string
	Treatment   string
	// Total is the computed figure, rendered in the row.
	Total string
	// Index is the field-name suffix, so an error can point at the right row.
	Index int
	// Treatments is the closed list for this row's select (F4.2).
	Treatments []filterOption
	// RowError is the message for this row, already resolved: line_3_quantity is
	// "That is not a quantity", and the template cannot index a map with a
	// computed key without a function.
	RowError string
}

// editorTotals are the formatted figures the editor shows.
type editorTotals struct {
	Subtotal string
	GST      string
	Total    string
	GSTLabel string
	// Valid reports that the lines all parsed and the totals are real. When it is
	// false the figures are dashes, because showing a "total" of the rows that did
	// parse would be a wrong number in the place a user looks first.
	Valid bool
}

// treatmentOptions is the closed list in F4.2.
func treatmentOptions(selected string) []filterOption {
	return []filterOption{
		{Value: string(invoice.TreatmentGST), Label: "GST", Selected: selected == string(invoice.TreatmentGST)},
		{Value: string(invoice.TreatmentGSTFree), Label: "GST-free", Selected: selected == string(invoice.TreatmentGSTFree)},
		{Value: string(invoice.TreatmentInputTaxed), Label: "Input taxed", Selected: selected == string(invoice.TreatmentInputTaxed)},
	}
}

// blankLine is the row a fresh editor starts with.
func blankLine(index int) lineRow {
	return lineRow{
		Quantity:   "1",
		Treatment:  string(invoice.TreatmentGST),
		Index:      index,
		Treatments: treatmentOptions(string(invoice.TreatmentGST)),
	}
}

// blankEditor builds an empty editor with one line and today's dates.
func (s *Server) blankEditor(r *http.Request, customerID int64) invoiceEditor {
	now := time.Now().In(invoice.Location())
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, invoice.Location())
	terms := defaultTermsDays
	if customerID > 0 {
		if c, err := store.GetCustomer(r.Context(), s.st.DB(), customerID); err == nil {
			terms = c.PaymentTermsDays
		}
	}
	return invoiceEditor{
		page:          s.shell(r, "New invoice"),
		CustomerID:    customerID,
		IssueDate:     today.Format("2006-01-02"),
		DueDate:       today.AddDate(0, 0, terms).Format("2006-01-02"),
		Lines:         []lineRow{blankLine(0)},
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
	}
}

// loadPicker fills the customer select with active customers.
func (s *Server) loadPicker(r *http.Request, model *invoiceEditor) {
	customers, err := store.ListCustomers(r.Context(), s.st.DB(), store.ListCustomersOptions{})
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list customers for picker", "err", err)
		return
	}
	model.Customers = customers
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

// editorFromInvoice maps a stored draft into the editor model.
func (s *Server) editorFromInvoice(r *http.Request, inv store.Invoice) invoiceEditor {
	model := invoiceEditor{
		page:          s.shell(r, "Edit invoice"),
		IsEdit:        true,
		ID:            inv.ID,
		Number:        inv.Number,
		CustomerID:    inv.CustomerID,
		IssueDate:     inv.IssueDate.Format("2006-01-02"),
		DueDate:       inv.DueDate.Format("2006-01-02"),
		Notes:         inv.Notes,
		Customer:      inv.Customer,
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
	}
	for i, l := range inv.Lines {
		model.Lines = append(model.Lines, lineRow{
			Description: l.Description,
			Quantity:    l.Quantity.Format(),
			UnitPrice:   l.UnitPrice.Format(),
			Treatment:   string(l.Treatment),
			Treatments:  treatmentOptions(string(l.Treatment)),
			Index:       i,
		})
	}
	if len(model.Lines) == 0 {
		model.Lines = []lineRow{blankLine(0)}
	}
	return model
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
	resolveRowErrors(&model)
	s.renderPage(w, r, "invoice_form.html", http.StatusUnprocessableEntity, model)
	return true
}

// editorInput reads the form into a store input and an editor model, parsing the
// line rows. It is deliberately forgiving about a row that is entirely blank: a
// user who added a row and did not fill it in meant to leave it out, not to be
// told "every line needs a description".
func (s *Server) editorInput(r *http.Request) (store.InvoiceDraftInput, invoiceEditor) {
	model := invoiceEditor{
		page:          s.shell(r, "Invoice"),
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
	}

	in := store.InvoiceDraftInput{Notes: r.FormValue("notes")}
	if v, err := strconv.ParseInt(r.FormValue("customer_id"), 10, 64); err == nil {
		in.CustomerID = v
	}
	if d, err := parseFormDate(r.FormValue("issue_date")); err == nil {
		in.IssueDate = d
	}
	if d, err := parseFormDate(r.FormValue("due_date")); err == nil {
		in.DueDate = d
	}
	// The dates are echoed as typed even when they do not parse, so a typo is not
	// silently replaced by today's date.
	model.IssueDate = r.FormValue("issue_date")
	model.DueDate = r.FormValue("due_date")
	model.CustomerID = in.CustomerID
	model.Notes = in.Notes

	// "Add a line" is a live recalculation with one more empty row, so the same
	// handler that computes totals also grows the table. It writes nothing, which
	// is why it is safe for it to be a POST that any state of the form can send.
	extraRows := 0
	if r.Form.Has("add_line") {
		extraRows = 1
	}

	descriptions := r.Form["line_description"]
	quantities := r.Form["line_quantity"]
	prices := r.Form["line_unit_price"]
	treatments := r.Form["line_treatment"]
	for i := range descriptions {
		row := lineRow{Index: len(model.Lines)}
		row.Description = at(descriptions, i)
		row.Quantity = at(quantities, i)
		row.UnitPrice = at(prices, i)
		row.Treatment = at(treatments, i)
		if row.Treatment == "" {
			row.Treatment = string(invoice.TreatmentGST)
		}
		row.Treatments = treatmentOptions(row.Treatment)
		model.Lines = append(model.Lines, row)

		if strings.TrimSpace(row.Description) == "" && strings.TrimSpace(row.UnitPrice) == "" {
			continue // a blank row the user added and left alone
		}
		line := store.InvoiceLineInput{Description: row.Description, Treatment: invoice.Treatment(row.Treatment)}
		if q, err := money.ParseQuantity(row.Quantity); err == nil {
			line.Quantity = q
		} else {
			model.Errors[fmt.Sprintf("line_%d_quantity", i+1)] = "That is not a quantity."
		}
		if p, err := money.Parse(row.UnitPrice); err == nil {
			line.UnitPrice = p
		} else {
			model.Errors[fmt.Sprintf("line_%d_unit_price", i+1)] = "That is not an amount."
		}
		in.Lines = append(in.Lines, line)
	}
	for i := 0; i < extraRows; i++ {
		model.Lines = append(model.Lines, blankLine(len(model.Lines)))
	}
	if len(model.Lines) == 0 {
		model.Lines = []lineRow{blankLine(0)}
	}
	model.CanIssue = len(in.Lines) > 0 && in.CustomerID > 0
	model.Number = "" // a draft has no number; an issued invoice never reaches the editor
	s.finishEditor(&model)
	return in, model
}

// resolveRowErrors copies the per-row messages out of the field map onto the rows
// themselves. The template cannot index a map with a computed key without a
// helper function, and threading one helper per field name is worse than this.
func resolveRowErrors(model *invoiceEditor) {
	for i := range model.Lines {
		n := model.Lines[i].Index + 1
		for _, suffix := range []string{"description", "quantity", "unit_price", "treatment"} {
			if msg, ok := model.Errors[fmt.Sprintf("line_%d_%s", n, suffix)]; ok {
				model.Lines[i].RowError = msg
				break
			}
		}
	}
}

// finishEditor computes the totals from the rows as typed, marking the model
// invalid if any row did not parse. The parse errors are already in Errors; this
// only decides whether the totals may be shown.
func (s *Server) finishEditor(model *invoiceEditor) {
	lines := make([]invoice.Line, 0, len(model.Lines))
	for _, row := range model.Lines {
		// A row the user added and never filled in is not part of the invoice, so
		// it contributes nothing rather than making the totals unshowable.
		if strings.TrimSpace(row.Description) == "" && strings.TrimSpace(row.UnitPrice) == "" {
			continue
		}
		q, qerr := money.ParseQuantity(row.Quantity)
		p, perr := money.Parse(row.UnitPrice)
		treatment := invoice.Treatment(row.Treatment)
		if qerr != nil || perr != nil || treatment.Valid() != nil {
			continue
		}
		lines = append(lines, invoice.Line{Description: row.Description, Quantity: q, UnitPrice: p, Treatment: treatment})
	}
	totals, err := invoice.ComputeTotals(lines, s.cfg.GSTRegistered)
	if err != nil {
		// An overflow or an over-cap line: the figures are not showable, and the
		// refusal is the field error the store would give anyway.
		model.Totals = editorTotals{GSTLabel: invoice.GSTLabel(s.cfg.GSTRegistered)}
		return
	}
	model.Totals = editorTotals{
		Subtotal: totals.Subtotal.Format(),
		GST:      totals.GST.Format(),
		Total:    totals.Total.Format(),
		GSTLabel: invoice.GSTLabel(s.cfg.GSTRegistered),
		Valid:    len(lines) > 0,
	}
	resolveRowErrors(model)
	// Per-row totals, so the page shows the same arithmetic the document will.
	for i := range model.Lines {
		q, qerr := money.ParseQuantity(model.Lines[i].Quantity)
		p, perr := money.Parse(model.Lines[i].UnitPrice)
		if qerr != nil || perr != nil {
			continue
		}
		if total, err := p.MulQty(q); err == nil {
			model.Lines[i].Total = total.Format()
		}
	}
}

// at returns s[i], or "" when the slice is shorter — a browser omits trailing
// empty inputs, so the parallel arrays can differ in length.
func at(s []string, i int) string {
	if i < 0 || i >= len(s) {
		return ""
	}
	return s[i]
}

// parseFormDate reads a <input type="date"> value as midnight Sydney. The browser
// sends YYYY-MM-DD; anything else is a bad form and becomes a field error through
// the store's validation (a zero date is refused).
func parseFormDate(s string) (time.Time, error) {
	return time.ParseInLocation("2006-01-02", strings.TrimSpace(s), invoice.Location())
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
			// A missing reason: back to the page, which shows the field error.
			s.redirectInvoiceError(w, r, id, "noreason")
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
