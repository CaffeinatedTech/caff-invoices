package web

// The draft editor: its model, its form parsing, and the one place a total is
// computed for the screen (F4.2, F4.4).
//
// This is deliberately separate from invoices.go. Everything here is arithmetic and
// parsing — no store calls except the two reads that fill the editor — so the file a
// reviewer reads to answer "can a client-supplied total be trusted?" is one screen
// long and has no handlers interleaved. The handlers that call into it are in
// invoices.go.
//
// The rule this file exists to keep: a line is parsed from the form into
// money.QuantityMilli and money.Cents, and the totals are computed by
// internal/invoice from those integers. There is no field on any form for a total,
// and if one is posted it is ignored, because nothing here reads it.

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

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
	// PurchaseOrder is the buyer's reference, optional (F4.1b).
	PurchaseOrder string
	Notes         string
	// Lines are the rows the editor renders; at least one always exists so the
	// form is usable without JavaScript (Q1).
	Lines []lineRow
	// Customers is the picker: active customers only (F2.4).
	Customers []store.Customer
	// Customer is the selected customer, so the detail panel can show their terms.
	Customer store.Customer
	// Items is the catalogue picker (F3a): active items only. It feeds the datalist on
	// every row, so a code can be typed or browsed without a second screen.
	Items []store.Item
	// NewItem is the "add a new item" expander's form, pre-filled by the quick-create
	// round trip when it refuses so the owner does not retype what they just entered.
	NewItem itemForm
	// NextLine is the index a newly created item's code goes into, sent with the
	// quick-create form and echoed back, so the round trip fills the row the owner was
	// working on rather than the last one.
	NextLine int
	// FocusField is the name of the input the recalculation should put the caret back in.
	// Empty on a full-page render: there is nothing to restore until the page swaps itself.
	FocusField string
	// FocusIndex selects the nth input with that name (-1 for the first). A line field
	// repeats once per row, so a bare name would always restore the first row's caret.
	FocusIndex int

	// Errors maps a field name to its message.
	Errors  map[string]string
	Message string
	Error   string

	// Invalid reports that at least one submitted row did not parse. The handler
	// must refuse to save while it is set, because the parsed line list is then
	// incomplete — saving it would store a document the owner did not write.
	Invalid bool
	// LinesError is a problem with the line items as a whole (a total that cannot
	// be computed), as opposed to one field. It is rendered above the table, because
	// an error a page does not show is the same as no error.
	LinesError string

	// Totals are computed server-side from Lines, never posted (F4.4).
	Totals editorTotals
	// GSTRegistered drives the GST caption (F5a).
	GSTRegistered bool
	// CanIssue reports whether the draft is complete enough to offer the button.
	CanIssue bool
}

// lineRow is one line of the editor, as a form row.
type lineRow struct {
	// ItemCode is the catalogue code for this row, optional (F4.2b). It is the value the
	// datalist completes and the key the autofill listens for.
	ItemCode    string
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
	// RowFields carries the per-field messages for a row that has more than one field
	// capable of being refused, so the item-code error can sit under the item code rather
	// than under the description. RowError stays for the single-message case because two
	// forms already render it.
	RowFields map[string]string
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
		FocusIndex:    -1,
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
		PurchaseOrder: inv.PurchaseOrder,
		Notes:         inv.Notes,
		Customer:      inv.Customer,
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
		FocusIndex:    -1,
	}
	for i, l := range inv.Lines {
		model.Lines = append(model.Lines, lineRow{
			ItemCode:    l.ItemCode,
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

// editorInput reads the form into a store input and an editor model, parsing the
// line rows. It is deliberately forgiving about a row that is entirely blank: a
// user who added a row and did not fill it in meant to leave it out, not to be
// told "every line needs a description".
func (s *Server) editorInput(r *http.Request) (store.InvoiceDraftInput, invoiceEditor) {
	model := invoiceEditor{
		page:          s.shell(r, "Invoice"),
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
		FocusIndex:    -1,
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
	in.PurchaseOrder = strings.TrimSpace(r.FormValue("purchase_order"))
	// The dates are echoed as typed even when they do not parse, so a typo is not
	// silently replaced by today's date.
	model.IssueDate = r.FormValue("issue_date")
	model.DueDate = r.FormValue("due_date")
	model.CustomerID = in.CustomerID
	model.PurchaseOrder = in.PurchaseOrder
	model.Notes = in.Notes

	// "Add a line" is a live recalculation with one more empty row, so the same
	// handler that computes totals also grows the table. It writes nothing, which
	// is why it is safe for it to be a POST that any state of the form can send.
	extraRows := 0
	if r.Form.Has("add_line") {
		extraRows = 1
	}

	// The catalogue lookup is passed here and only here: an invoice is where a code is
	// meant to fill in a description and a price (the JavaScript-off path), while a
	// recurring template's rows are edited wholesale and must stay as typed.
	rows, lines, invalid := parseLineRowsWith(r, model.Errors, func(ctx context.Context, code string) (store.Item, error) {
		return store.FindItem(ctx, s.st.DB(), code)
	})
	model.Lines = append(model.Lines, rows...)
	in.Lines = append(in.Lines, lines...)
	if invalid {
		model.Invalid = true
	}
	for i := 0; i < extraRows; i++ {
		model.Lines = append(model.Lines, blankLine(len(model.Lines)))
	}
	if len(model.Lines) == 0 {
		model.Lines = []lineRow{blankLine(0)}
	}
	// The add-item expander's target row defaults to a fresh line: the owner is normally
	// adding an item precisely because the row they are on has nothing they want in it.
	model.NextLine = len(model.Lines) - 1
	if model.NextLine < 0 {
		model.NextLine = 0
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
	resolveRowErrorsForRows(model.Lines, model.Errors)
}

// resolveRowErrorsForRows is the same resolution over a plain slice, so the recurring-template
// form (M12) can use it: its rows are lineRows, not an invoiceEditor. One implementation means
// a row error cannot render on one form and vanish on the other.
func resolveRowErrorsForRows(rows []lineRow, errors map[string]string) {
	for i := range rows {
		n := rows[i].Index + 1
		// One map per row, built from the field-name convention, so a template can put a
		// message under the input it belongs to (the item code and the description are two
		// different cells in the same row).
		fields := map[string]string{}
		for _, suffix := range []string{"item_code", "description", "quantity", "unit_price", "treatment"} {
			if msg, ok := errors[fmt.Sprintf("line_%d_%s", n, suffix)]; ok {
				fields[suffix] = msg
				if rows[i].RowError == "" {
					rows[i].RowError = msg
				}
			}
		}
		rows[i].RowFields = fields
	}
}

// rowTotals totals a set of editor rows through internal/invoice, skipping the rows that do
// not parse and the blank row a user added and left alone.
//
// It is the one place the editor's rows become arithmetic, shared by the invoice editor and
// the recurring-template form so a template's "Total" is computed by the same code that
// computes an invoice's. Two implementations would mean a template could show a figure the
// generated invoice disagrees with — the defect the M5 review found for a mis-typed price,
// once a month and unattended.
func (s *Server) rowTotals(rows []lineRow) (invoice.Totals, error) {
	lines := make([]invoice.Line, 0, len(rows))
	for _, row := range rows {
		if !rowContributes(row) {
			continue
		}
		q, qerr := money.ParseQuantity(row.Quantity)
		p, perr := money.Parse(row.UnitPrice)
		treatment := invoice.Treatment(row.Treatment)
		if qerr != nil || perr != nil || treatment.Valid() != nil {
			continue
		}
		// invoice.Line carries no item code: the code is a label on the document, not an
		// input to the arithmetic (F4.2b).
		lines = append(lines, invoice.Line{
			Description: row.Description, Quantity: q, UnitPrice: p, Treatment: treatment,
		})
	}
	return invoice.ComputeTotals(lines, s.cfg.GSTRegistered)
}

// rowContributes reports whether a row is part of the arithmetic. A row added and left
// entirely blank is not; a row the owner has started filling in is, even if it does not parse
// yet (in which case rowTotals skips it and rowsTotalUp says the figures are provisional).
func rowContributes(row lineRow) bool {
	return strings.TrimSpace(row.Description) != "" ||
		strings.TrimSpace(row.UnitPrice) != "" ||
		strings.TrimSpace(row.ItemCode) != ""
}

// rowsTotalUp reports whether every contributing row parsed, so a caller can present the
// figures as final or as provisional. A half-typed price is the normal state of a form being
// filled in, and "—" is the honest thing to show rather than a total that omits it silently.
func rowsTotalUp(rows []lineRow) bool {
	n := 0
	for _, row := range rows {
		if !rowContributes(row) {
			continue
		}
		if _, err := money.ParseQuantity(row.Quantity); err != nil {
			return false
		}
		if _, err := money.Parse(row.UnitPrice); err != nil {
			return false
		}
		if invoice.Treatment(row.Treatment).Valid() != nil {
			return false
		}
		n++
	}
	return n > 0
}

// unsaveable reports whether the editor may be saved. It is the single place the
// rule lives, so create, update and the live recalculation cannot disagree.
func (m invoiceEditor) unsaveable() bool {
	// LinesError is advisory only: the store produces the authoritative, per-field
	// message when the draft is saved, and it is a better sentence than this one.
	return m.Invalid || len(m.Errors) > 0
}

// finishEditor computes the totals from the rows as typed, marking the model
// invalid if any row did not parse. The parse errors are already in Errors; this
// only decides whether the totals may be shown.
func (s *Server) finishEditor(model *invoiceEditor) {
	totals, err := s.rowTotals(model.Lines)
	if err != nil {
		// An overflow or an over-cap line: the figures are not showable. This is the
		// *live* recalculation's guard, so it must be quiet about the raw error —
		// a user typing a price should read "that is over the limit for one line",
		// not "money: $10,000,000,000.01 is beyond the …". The store's message is the
		// human one, and it is reached on save; here the row is simply marked.
		// Invalid is deliberately NOT set: the store re-checks on save and its
		// message names the line and the limit, which is better than this sentence.
		// Setting it here would refuse before the store could explain itself.
		model.LinesError = "One of these lines is too large to total. Check the quantities and prices."
		model.Totals = editorTotals{GSTLabel: invoice.GSTLabel(s.cfg.GSTRegistered)}
		return
	}
	model.Totals = editorTotals{
		Subtotal: totals.Subtotal.Format(),
		GST:      totals.GST.Format(),
		Total:    totals.Total.Format(),
		GSTLabel: invoice.GSTLabel(s.cfg.GSTRegistered),
		Valid:    rowsTotalUp(model.Lines),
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

// parseLineRows reads the repeated line fields into both the rows the template renders and
// the typed line inputs the store takes, reporting whether any row failed to parse.
//
// It is shared by the invoice editor and the recurring-template form (M12) so a template's
// lines go through exactly the same parse as an invoice's. The alternative — a second reader
// in the template handler — is how a template ends up accepting "1,50" as a $0.00 line while
// an invoice refuses it.
//
// A row that does not parse is neither added nor silently dropped: the error is recorded
// against the row, the caller is told the submission is invalid, and it must refuse to
// save. Appending the zero value was a real defect (found by the M5 review): a mis-typed
// price became a legal $0.00 line and could be issued. money.Parse refuses the value; the
// only correct response to a refusal is to stop.
// findItemFunc is the lookup parseLineRows uses to fill a row from a code. It is a func
// value rather than a direct store call so a test can drive the JavaScript-off fallback
// without a database; production passes the store.
type findItemFunc func(ctx context.Context, code string) (store.Item, error)

// parseLineRows parses the posted rows with no catalogue lookup: a code is kept as typed
// and nothing is filled in. It is the signature the recurring-template form keeps, because
// a template's rows are edited wholesale and a filled-in description that the owner did not
// type would be a surprise on every later invoice.
func parseLineRows(r *http.Request, errors map[string]string) (rows []lineRow, lines []store.InvoiceLineInput, invalid bool) {
	return parseLineRowsWith(r, errors, nil)
}

func parseLineRowsWith(r *http.Request, errors map[string]string, find findItemFunc) (rows []lineRow, lines []store.InvoiceLineInput, invalid bool) {
	codes := r.Form["line_item_code"]
	descriptions := r.Form["line_description"]
	quantities := r.Form["line_quantity"]
	prices := r.Form["line_unit_price"]
	treatments := r.Form["line_treatment"]
	// remove_line carries the *index* of the row the owner pressed Remove on: a submit button
	// contributes only its own name and value, so no per-row hidden field is needed, and a row
	// with no Remove button (the last one) cannot leave a stale flag behind. Removal is
	// positional, so it is applied before the blank-row rule below can drop anything, or the
	// indexes would shift under it.
	removedIdx := -1
	if v := strings.TrimSpace(r.FormValue("remove_line")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			removedIdx = n
		}
	}
	// A browser omits trailing empty inputs, and the code column is first — so a form with
	// no items at all posts no line_item_code key and the loop must key off the count that
	// is always present. Descriptions and quantities are required fields; codes are not.
	n := len(descriptions)
	if len(codes) > n {
		n = len(codes)
	}
	// reindex renumbers the rendered rows after a removal, so the field names the page
	// re-renders (line_2_quantity, and the ids) match the row's new position. A stale index
	// would point an error message at the row above.
	reindex := func(list []lineRow) {
		for i := range list {
			list[i].Index = i
		}
	}

	for i := 0; i < n; i++ {
		if i == removedIdx {
			continue
		}
		row := lineRow{Index: i}
		row.ItemCode = strings.TrimSpace(at(codes, i))
		row.Description = at(descriptions, i)
		row.Quantity = at(quantities, i)
		row.UnitPrice = at(prices, i)
		row.Treatment = at(treatments, i)
		if row.Treatment == "" {
			row.Treatment = string(invoice.TreatmentGST)
		}
		row.Treatments = treatmentOptions(row.Treatment)

		// The JavaScript-off path for picking an item: a code with no description or price
		// fills them from the catalogue. Doing this on the server is not a nicety — without
		// it, a code and nothing else would be stored as an empty line, or refused, and the
		// owner would see no reason why.
		//
		// A code that is NOT in the catalogue is kept as typed: a line may legitimately
		// carry a code from another system, and refusing it would make a migration
		// impossible. Only an existing entry fills anything in.
		if find != nil && row.ItemCode != "" &&
			strings.TrimSpace(row.Description) == "" && strings.TrimSpace(row.UnitPrice) == "" {
			if it, err := find(r.Context(), row.ItemCode); err == nil {
				row.Description = it.Description
				row.UnitPrice = it.UnitPrice.FormatInput()
			}
		}

		rows = append(rows, row)

		if strings.TrimSpace(row.Description) == "" && strings.TrimSpace(row.UnitPrice) == "" &&
			strings.TrimSpace(row.ItemCode) == "" {
			continue // a blank row the user added and left alone
		}
		line := store.InvoiceLineInput{
			ItemCode:    row.ItemCode,
			Description: row.Description,
			Treatment:   invoice.Treatment(row.Treatment),
		}
		parsed := true
		if q, err := money.ParseQuantity(row.Quantity); err == nil {
			line.Quantity = q
		} else {
			errors[fmt.Sprintf("line_%d_quantity", i+1)] = "That is not a quantity."
			parsed = false
		}
		if p, err := money.Parse(row.UnitPrice); err == nil {
			line.UnitPrice = p
		} else {
			errors[fmt.Sprintf("line_%d_unit_price", i+1)] = "That is not an amount. Write it like 110.00 or 1,234.56."
			parsed = false
		}
		if !parsed {
			invalid = true
			continue
		}
		lines = append(lines, line)
	}
	if removedIdx >= 0 {
		reindex(rows)
	}
	return rows, lines, invalid
}
