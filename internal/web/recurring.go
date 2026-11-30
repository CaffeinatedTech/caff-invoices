package web

// Recurring invoice screens (M12, F11): the template list, the create/edit form, pause and
// resume, and the next-run prediction.
//
// Three rules shape this file:
//
//  1. **The next run is computed, never stored** (AGENTS.md: derive, don't store). The list
//     asks internal/invoice's schedule what the next issue date is, from the stored cursor
//     and the anchor day, so a template cannot display a date that disagrees with the
//     scheduler's arithmetic.
//  2. **A template's lines go through the invoice editor's parser.** A template that could
//     accept "1,50" as a $0.00 line while an invoice refuses it would generate exactly the
//     defect the M5 review found, once a month, unattended.
//  3. **Pausing is a POST with a CSRF token**, because it changes whether money will be
//     asked for. Nothing about billing is a GET.
//
// Auto-issue and auto-email are on by default (F11.7, an owner decision), so the form says
// so plainly and the draft-only option is the one that needs choosing.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// recurringPage is the template list.
type recurringPage struct {
	page
	Templates []recurringRow
	// NextRun is the earliest predicted issue date across the active templates, so the
	// page answers "when will something next be raised" without opening each one.
	NextRun string
	// SenderConfigured warns that an auto-sending template cannot send.
	SenderConfigured bool
	// Unsent is F11.7's dashboard list: generated invoices nobody was told about. It lives
	// here rather than on the invoice list because "an invoice that exists but was not
	// delivered must never look delivered" needs a place the owner checks, and the recurring
	// screen is where they would look after setting a template to send itself.
	Unsent []unsentRow
	// CaughtUp is F11.5's visible warning: passes that generated more than one period, so the
	// owner knows a customer has just received several months at once. It is derived from the
	// written rows rather than reported by the worker, because the worker is a different
	// process (M14).
	CaughtUp []caughtUpRow
	Message  string
	Error    string
}

// caughtUpRow is one multi-period catch-up pass.
type caughtUpRow struct {
	Reference    string
	CustomerName string
	Periods      int
	From         string
	To           string
	GeneratedAt  string
}

// unsentRow is one generated-but-unsent invoice.
type unsentRow struct {
	ID           int64
	Number       string
	CustomerName string
	IssueDate    string
	Total        string
	Reason       string
}

// recurringRow is one template as the list renders it.
type recurringRow struct {
	ID           int64
	Reference    string
	CustomerID   int64
	CustomerName string
	Frequency    string
	NextIssue    string
	// Ends is the end date, or "Never".
	Ends string
	// Total is what the next generated invoice will come to, from the template's own
	// lines, so the owner sees the amount without opening it.
	Total     string
	LineCount int
	Active    bool
	AutoSend  bool
	// SendPolicy is a sentence, because on/off plus a delay is not self-explanatory.
	SendPolicy string
}

// recurringFormPage is the create/edit form.
type recurringFormPage struct {
	page
	IsEdit      bool
	ID          int64
	Errors      map[string]string
	Customers   []store.Customer
	Frequencies []filterOption
	// AnchorDays offers 1-31 with the reason for the clamp beside it.
	AnchorDays []filterOption
	// Items feeds the line rows' code picker (M15). Active items only.
	Items []store.Item
	// Totals is what the lines as typed come to — the same arithmetic the generated invoice
	// will use (F11.2), so the figure on this form is a promise the worker keeps.
	Totals editorTotals
	// LinesError is a problem with the rows as a whole (a total that cannot be computed),
	// as opposed to one field.
	LinesError string
	// FocusField and FocusIndex restore the caret after the rows block is swapped (the same
	// mechanism the invoice editor uses): the swap destroys the focused element.
	FocusField string
	FocusIndex int
	// Generated is what this template has actually raised, newest first. It answers "does
	// this show the generated invoices?" — which it did not, so a template's history was
	// discoverable only by searching the invoice list for the customer and guessing.
	Generated []generatedRow
	Form      recurringForm
	Message   string
	Error     string
	Valid     bool
}

// generatedRow is one invoice a template produced, as the template page lists it.
type generatedRow struct {
	ID      int64
	Number  string
	Period  string
	Issue   string
	Total   string
	Status  string
	Overdue bool
}

// recurringForm is the typed values, restated on a validation failure.
type recurringForm struct {
	CustomerID int64
	Reference  string
	Frequency  string
	AnchorDay  string
	EndDate    string
	Active     bool
	AutoSend   bool
	SendAfterH string
	// PurchaseOrder is the buyer's reference copied onto each generated invoice (F4.1b).
	PurchaseOrder string
	Notes         string
	Lines         []lineRow
}

// handleRecurringList renders every template.
func (s *Server) handleRecurringList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	templates, err := store.ListRecurringTemplates(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "list recurring templates", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := recurringPage{
		page: s.shell(r, "Recurring invoices"),
		// True only when a sender exists AND it is configured. The first version wrote
		// `s.sender == nil || …`, which reported "configured" in exactly the configuration
		// where the warning matters most, so the banner was suppressed whenever there was no
		// mail setup at all — found by the M12 review, P2.
		SenderConfigured: s.sender != nil && s.sender.SMTPConfigured(),
	}
	var nextRun time.Time
	for _, t := range templates {
		row := recurringRow{
			ID: t.ID, Reference: t.Reference, CustomerID: t.CustomerID,
			CustomerName: t.CustomerName, Frequency: string(t.Frequency),
			Active: t.Active, AutoSend: t.AutoSend, LineCount: len(t.Lines),
			Ends: "Never",
		}
		// The issue date for the period the cursor points at, computed by the same
		// schedule the scheduler uses (M12's derive-don't-store rule).
		schedule := t.Schedule()
		predicted := schedule.IssueDateFor(t.NextIssueDate)
		row.NextIssue = predicted.Format("2 Jan 2006")
		if t.Active && (nextRun.IsZero() || predicted.Before(nextRun)) && !schedule.Ended(t.NextIssueDate) {
			nextRun = predicted
		}
		if !t.EndDate.IsZero() {
			row.Ends = t.EndDate.Format("2 Jan 2006")
		}
		row.Total = templateTotal(t, s.cfg.GSTRegistered)
		row.SendPolicy = sendPolicySentence(t)
		model.Templates = append(model.Templates, row)
	}
	if !nextRun.IsZero() {
		model.NextRun = nextRun.Format("2 Jan 2006")
	}

	// F11.7's held invoices. The reason comes from each invoice's own audit row, so the list
	// says why rather than only that something went wrong.
	unsent, err := store.UnsentInvoices(ctx, s.st.DB(), 20, s.cfg.GSTRegistered)
	if err != nil {
		s.logger.ErrorContext(ctx, "list unsent generated invoices", "err", err)
	} else {
		for _, inv := range unsent {
			row := unsentRow{
				ID: inv.ID, Number: inv.Number, CustomerName: inv.Customer.Name,
				IssueDate: inv.IssueDate.Format("2 Jan 2006"), Total: inv.Totals.Total.Format(),
			}
			if reason, rerr := store.UnsentReason(ctx, s.st.DB(), inv.ID); rerr == nil {
				row.Reason = reason
			}
			model.Unsent = append(model.Unsent, row)
		}
	}

	// F11.5's warning. A failure here is logged and leaves the list empty: losing the warning
	// must not take the whole screen with it, and the invoices themselves are correct either
	// way.
	if batches, cerr := store.CaughtUpPasses(ctx, s.st.DB(), 10); cerr != nil {
		s.logger.WarnContext(ctx, "read caught-up passes", "err", cerr)
	} else {
		for _, b := range batches {
			model.CaughtUp = append(model.CaughtUp, caughtUpRow{
				Reference:    b.Reference,
				CustomerName: b.CustomerName,
				Periods:      b.Periods,
				From:         b.From.Format("Jan 2006"),
				To:           b.To.Format("Jan 2006"),
				GeneratedAt:  b.GeneratedAt.In(time.Local).Format("2 Jan 2006 15:04"),
			})
		}
	}

	switch r.URL.Query().Get("msg") {
	case "created":
		model.Message = "Recurring invoice created. It will issue and email itself on its next date."
	case "updated":
		model.Message = "Recurring invoice saved. Invoices it has already generated are unchanged."
	case "paused":
		model.Message = "Paused. Nothing will be issued from this template until it is resumed."
	case "resumed":
		model.Message = "Resumed. Its next period will be generated on the next worker run."
	}
	// There is deliberately no "deleted" message. The M14 review found one here with no route
	// or button that could produce it, and the correct reading is not "build a delete" — a
	// template is paused, not destroyed, because the invoices it already generated point at it
	// (`invoices.recurring_template_id` is `ON DELETE RESTRICT`) and because deleting it would
	// lose the record of which periods it owes. Emails are evidence and are never deleted
	// either (F10.1). A message for an action the app does not offer is the defect; the action
	// is not missing.
	if err := r.URL.Query().Get("err"); err != "" {
		model.Error = err
	}
	s.renderPage(w, r, "recurring.html", http.StatusOK, model)
}

// templateTotal computes what the template's lines come to, through the invoice arithmetic
// so the figure matches what generation will produce.
func templateTotal(t store.RecurringTemplate, gstRegistered bool) string {
	arith := make([]invoice.Line, 0, len(t.Lines))
	for _, l := range t.Lines {
		arith = append(arith, invoice.Line{
			Description: l.Description, Quantity: l.Quantity,
			UnitPrice: l.UnitPrice, Treatment: l.Treatment,
		})
	}
	totals, err := invoice.ComputeTotals(arith, gstRegistered)
	if err != nil {
		// A template whose own lines cannot be totalled is visible as such rather than
		// rendering a wrong number that the scheduler would refuse to generate.
		return "—"
	}
	return totals.Total.Format()
}

// sendPolicySentence explains the delivery policy in words.
func sendPolicySentence(t store.RecurringTemplate) string {
	switch {
	case !t.AutoSend:
		return "Draft only — you issue and send it yourself"
	case t.SendAfter == 0:
		return "Issued and emailed automatically"
	default:
		return "Issued and emailed " + humanDelay(t.SendAfter) + " later"
	}
}

// humanDelay renders a send delay in the unit a person would say.
func humanDelay(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}

// handleRecurringNew renders the empty form.
func (s *Server) handleRecurringNew(w http.ResponseWriter, r *http.Request) {
	model := recurringFormPage{
		page:   s.shell(r, "New recurring invoice"),
		Errors: map[string]string{},
		Form: recurringForm{
			Frequency: string(invoice.FrequencyMonthly),
			AnchorDay: "1",
			Active:    true,
			// F11.7: on by default. The owner decision is recorded in PLAN and ADR-012.
			AutoSend: true,
			Lines:    []lineRow{blankLine(0)},
		},
	}
	if id, err := strconv.ParseInt(r.URL.Query().Get("customer"), 10, 64); err == nil && id > 0 {
		model.Form.CustomerID = id
	}
	s.finishRecurringForm(&model)
	s.renderPage(w, r, "recurring_form.html", http.StatusOK, model)
}

// handleRecurringEdit renders the form for an existing template.
func (s *Server) handleRecurringEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	t, err := store.GetRecurringTemplate(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrTemplateNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read recurring template", "template", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	rows := make([]lineRow, 0, len(t.Lines))
	for i, l := range t.Lines {
		row := lineRow{
			Index:       i,
			Description: l.Description,
			Quantity:    l.Quantity.Format(),
			UnitPrice:   l.UnitPrice.Format(),
			Treatment:   string(l.Treatment),
			Treatments:  treatmentOptions(string(l.Treatment)),
			Total:       l.Total.Format(),
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		rows = []lineRow{blankLine(0)}
	}
	sendAfter := ""
	if t.SendAfter > 0 {
		sendAfter = strconv.Itoa(int(t.SendAfter.Minutes()))
	}
	model := recurringFormPage{
		page:   s.shell(r, "Edit recurring invoice"),
		IsEdit: true,
		ID:     id,
		Errors: map[string]string{},
		Form: recurringForm{
			CustomerID:    t.CustomerID,
			Reference:     t.Reference,
			Frequency:     string(t.Frequency),
			AnchorDay:     strconv.Itoa(t.AnchorDay),
			EndDate:       dateOrEmpty(t.EndDate),
			Active:        t.Active,
			AutoSend:      t.AutoSend,
			SendAfterH:    sendAfter,
			PurchaseOrder: t.PurchaseOrder,
			Notes:         t.Notes,
			Lines:         rows,
		},
	}
	s.finishRecurringForm(&model)
	model.Generated = s.generatedInvoices(r, id)
	s.renderPage(w, r, "recurring_form.html", http.StatusOK, model)
}

// generatedInvoices lists what a template has raised. A failure is logged and the table is
// left empty rather than failing the form: the template itself is readable and editable, and
// a read-only panel that cannot load is not a reason to refuse the page.
func (s *Server) generatedInvoices(r *http.Request, templateID int64) []generatedRow {
	rows, err := store.ListGeneratedInvoices(r.Context(), s.st.DB(), templateID, s.cfg.GSTRegistered)
	if err != nil {
		s.logger.WarnContext(r.Context(), "list the invoices a template generated", "template", templateID, "err", err)
		return nil
	}
	out := make([]generatedRow, 0, len(rows))
	for _, g := range rows {
		out = append(out, generatedRow{
			ID:      g.ID,
			Number:  g.Number,
			Period:  g.PeriodStart.Format("Jan 2006"),
			Issue:   g.IssueDate.Format("2 Jan 2006"),
			Total:   g.Total.Format(),
			Status:  string(g.Status),
			Overdue: g.Overdue,
		})
	}
	return out
}

// dateOrEmpty renders a date for a form field.
func dateOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

// fillRecurringForm adds the selects.
func (s *Server) fillRecurringForm(model *recurringFormPage) {
	customers, err := store.ListCustomers(context.Background(), s.st.DB(), store.ListCustomersOptions{})
	if err == nil {
		model.Customers = customers
	}
	model.Frequencies = []filterOption{
		{Value: string(invoice.FrequencyMonthly), Label: "Monthly", Selected: model.Form.Frequency == string(invoice.FrequencyMonthly)},
		{Value: string(invoice.FrequencyYearly), Label: "Yearly", Selected: model.Form.Frequency == string(invoice.FrequencyYearly)},
	}
	for day := 1; day <= 31; day++ {
		model.AnchorDays = append(model.AnchorDays, filterOption{
			Value: strconv.Itoa(day), Label: strconv.Itoa(day), Selected: model.Form.AnchorDay == strconv.Itoa(day),
		})
	}
	if len(model.Form.Lines) == 0 {
		model.Form.Lines = []lineRow{blankLine(0)}
	}
	model.Items = s.itemPicksFromContext(context.Background())
}

// handleRecurringCreate stores a new template.
func (s *Server) handleRecurringCreate(w http.ResponseWriter, r *http.Request) {
	s.saveRecurring(w, r, 0)
}

// handleRecurringUpdate replaces an existing template.
func (s *Server) handleRecurringUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.saveRecurring(w, r, id)
}

// handleRecurringTotals is the form's live line editor: the same rows and totals, from the
// posted form, without saving anything.
//
// This is what "Add another line" calls, and it exists because the button used to submit the
// whole form: adding a row saved the template and redirected to the list, so adding a line
// mid-edit threw the owner out of the page they were working on (owner report, 2026-11-29).
//
// It is a POST because it carries the lines, and it is CSRF-checked like every other
// mutation by the middleware — even though it writes nothing, because the middleware's rule
// is "every unsafe method", and an exception list is a list that grows.
func (s *Server) handleRecurringTotals(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	model := s.recurringFormFromRequest(r)
	s.renderPartial(w, r, "recurring_lines_editor", model)
}

// recurringFormFromRequest rebuilds the form model from the posted fields, without saving.
// Both the refusal path and the live line editor use it, so the rows a user sees after an
// error are the rows the parser actually read.
func (s *Server) recurringFormFromRequest(r *http.Request) recurringFormPage {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	errors := map[string]string{}
	// The typed lines are not used here: the live editor writes nothing, and saveRecurring
	// parses the form again for the store's input. Parsing is still done, because it is what
	// reports a row that does not parse.
	rows, _, invalid := parseLineRows(r, errors)

	form := recurringForm{
		Reference:     r.FormValue("reference"),
		Frequency:     r.FormValue("frequency"),
		AnchorDay:     r.FormValue("anchor_day"),
		EndDate:       r.FormValue("end_date"),
		Active:        r.Form.Has("active"),
		AutoSend:      r.Form.Has("auto_send"),
		SendAfterH:    r.FormValue("send_after_minutes"),
		PurchaseOrder: r.FormValue("purchase_order"),
		Notes:         r.FormValue("notes"),
		Lines:         rows,
	}
	if v, err := strconv.ParseInt(r.FormValue("customer_id"), 10, 64); err == nil {
		form.CustomerID = v
	}
	if r.Form.Has("add_line") {
		form.Lines = append(form.Lines, blankLine(len(form.Lines)))
	}

	model := recurringFormPage{
		page:   s.shell(r, "Recurring invoice"),
		IsEdit: id > 0,
		ID:     id,
		Errors: errors,
		Form:   form,
	}
	if invalid {
		// The per-row messages are collected below; the figures are provisional either way,
		// which s.finishRecurringForm decides.
		model.Valid = false
	}
	// The caret: back to the field that changed, or to the new row when Add another line was
	// pressed — the same rule as the invoice editor, because the same swap destroys the same
	// focused element.
	model.FocusIndex = -1
	model.FocusField = focusFieldName(r.FormValue("focus_field"))
	if r.Form.Has("add_line") && len(model.Form.Lines) > 0 {
		model.FocusField = "line_description"
		model.FocusIndex = len(model.Form.Lines) - 1
	}
	s.finishRecurringForm(&model)
	return model
}

// finishRecurringForm computes the totals from the rows as typed and fills the selects.
func (s *Server) finishRecurringForm(model *recurringFormPage) {
	totals, err := s.rowTotals(model.Form.Lines)
	if err != nil {
		// A row over the per-line cap, or an overflow. The store's message on save is the
		// human one; here the figures are simply not showable.
		model.LinesError = "One of these lines is too large to total. Check the quantities and prices."
		model.Totals = editorTotals{GSTLabel: invoice.GSTLabel(s.cfg.GSTRegistered)}
	} else {
		model.Totals = editorTotals{
			Subtotal: totals.Subtotal.Format(),
			GST:      totals.GST.Format(),
			Total:    totals.Total.Format(),
			GSTLabel: invoice.GSTLabel(s.cfg.GSTRegistered),
			Valid:    rowsTotalUp(model.Form.Lines),
		}
	}
	resolveRowErrorsForRows(model.Form.Lines, model.Errors)
	// Per-row totals, so the page shows the same arithmetic the generated invoice will. This
	// was missing when the total was first added: the block computed the three summary
	// figures and left every row showing "—", which reads as a line that did not parse.
	for i := range model.Form.Lines {
		q, qerr := money.ParseQuantity(model.Form.Lines[i].Quantity)
		p, perr := money.Parse(model.Form.Lines[i].UnitPrice)
		if qerr != nil || perr != nil {
			continue
		}
		if total, err := p.MulQty(q); err == nil {
			model.Form.Lines[i].Total = total.Format()
		}
	}
	s.fillRecurringForm(model)
}

// saveRecurring is the shared create/edit path: parse, validate, store, redirect. id == 0
// creates.
//
// A refused submit re-renders the form with the values and the line rows (Q5), including the
// delivery policy — which is where the M10 review's F3 lesson applies: a refusal that loses
// the "auto-send off" choice would quietly turn a draft-only template into an auto-sending
// one on the retry.
func (s *Server) saveRecurring(w http.ResponseWriter, r *http.Request, id int64) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	rows, lines, invalid := parseLineRows(r, map[string]string{})
	// "Add another line" on this form submits the whole form, so it must not save: the live
	// line editor handles it (handleRecurringTotals). This path is the Save button, which is
	// the only thing allowed to write. A submission that still carries add_line is treated as
	// a save of what was typed, with the extra row dropped, rather than as a new row — an
	// extra blank row is not a line, and refusing the save would lose the edits.
	in := store.RecurringInput{
		Reference:     strings.TrimSpace(r.FormValue("reference")),
		Frequency:     invoice.Frequency(r.FormValue("frequency")),
		Active:        r.Form.Has("active"),
		AutoSend:      r.Form.Has("auto_send"),
		PurchaseOrder: strings.TrimSpace(r.FormValue("purchase_order")),
		Notes:         strings.TrimSpace(r.FormValue("notes")),
		Lines:         lines,
	}
	if v, err := strconv.ParseInt(r.FormValue("customer_id"), 10, 64); err == nil {
		in.CustomerID = v
	}
	if v, err := strconv.Atoi(r.FormValue("anchor_day")); err == nil {
		in.AnchorDay = v
	}
	if d, err := parseFormDate(r.FormValue("end_date")); err == nil {
		in.EndDate = d
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("send_after_minutes")), 10, 64); err == nil && v > 0 {
		in.SendAfter = time.Duration(v) * time.Minute
	}

	// The form model, built from what was typed, so a refusal loses nothing. It carries the
	// totals as well, so a refused line shows the same arithmetic the live editor would.
	model := recurringFormPage{
		page:   s.shell(r, "Recurring invoice"),
		IsEdit: id > 0,
		ID:     id,
		Errors: map[string]string{},
		Form: recurringForm{
			CustomerID:    in.CustomerID,
			Reference:     r.FormValue("reference"),
			Frequency:     r.FormValue("frequency"),
			AnchorDay:     r.FormValue("anchor_day"),
			EndDate:       r.FormValue("end_date"),
			Active:        in.Active,
			AutoSend:      in.AutoSend,
			SendAfterH:    r.FormValue("send_after_minutes"),
			PurchaseOrder: r.FormValue("purchase_order"),
			Notes:         r.FormValue("notes"),
			Lines:         rows,
		},
	}

	if invalid {
		// The row errors were recorded against an empty map above; re-parse into the model's
		// map so they render, and resolve them onto the rows the template iterates.
		// (parseLineRows fills the map it is given.)
		model.Errors = map[string]string{}
		model.Form.Lines, _, _ = parseLineRows(r, model.Errors)
		s.finishRecurringForm(&model)
		s.renderPage(w, r, "recurring_form.html", http.StatusUnprocessableEntity, model)
		return
	}

	var err error
	if id > 0 {
		err = store.UpdateRecurringTemplate(ctx, s.st.DB(), time.Now(), id, in)
	} else {
		_, err = store.CreateRecurringTemplate(ctx, s.st.DB(), time.Now(), in)
	}
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			model.Errors[ve.Field] = ve.Message
			s.finishRecurringForm(&model)
			s.renderPage(w, r, "recurring_form.html", http.StatusUnprocessableEntity, model)
			return
		}
		if errors.Is(err, store.ErrTemplateNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(ctx, "save recurring template", "template", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if id > 0 {
		http.Redirect(w, r, "/recurring?msg=updated", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/recurring?msg=created", http.StatusSeeOther)
}

// handleRecurringToggle pauses or resumes a template.
func (s *Server) handleRecurringToggle(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	active := r.FormValue("action") == "resume" || r.Form.Has("active")
	if err := store.SetTemplateActive(r.Context(), s.st.DB(), id, active); err != nil {
		if errors.Is(err, store.ErrTemplateNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "pause or resume a recurring template", "template", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	msg := "paused"
	if active {
		msg = "resumed"
	}
	http.Redirect(w, r, "/recurring?msg="+msg, http.StatusSeeOther)
}

// sortedCustomers is a small helper the picker uses; kept here so the ordering rule
// (alphabetical, archived last) is one line in one place.
func sortedCustomers(cs []store.Customer) []store.Customer {
	out := make([]store.Customer, len(cs))
	copy(out, cs)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Archived() != out[j].Archived() {
			return !out[i].Archived()
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}
