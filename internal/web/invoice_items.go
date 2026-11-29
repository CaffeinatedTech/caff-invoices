package web

// Creating a catalogue item from inside the invoice editor (F3a.4, M15).
//
// This exists because of a specific, common moment: the owner is writing an invoice, types
// a code into a line, and discovers the item is not in the catalogue yet. The alternative
// flows are all bad — leave the draft (losing it), open /items, create, come back, re-open
// the draft, remember the code, type it — and a catalogue that costs that much to extend is
// a catalogue that will not be extended. So the editor carries a collapsed "add a new item"
// form and this handler closes the loop in one round trip.
//
// The mechanics that make one round trip possible without JavaScript or a modal:
//
//  1. The draft's current state is posted inside the quick-create form as hidden fields
//     (`draft_*`), which this handler reads back into an invoiceEditor.
//  2. It creates the item.
//  3. It rebuilds the editor from those fields, puts the new code in the row the owner was
//     working on (`next_line`), and re-numbers that row's description and price from the
//     catalogue — so the owner sees a filled-in line, not just a code.
//
// Nothing is saved to an invoice here. Creating a draft behind the owner's back would
// allocate a row (and, if they then abandoned the page, an orphan they never saw), and the
// invoice has not been through its own validation. The editor is re-rendered with the item
// in place, and the owner saves it as usual.

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// handleInvoiceAddItem creates a catalogue item and returns to the editor with it filled in.
//
// It is a POST because it writes a row that outlives the request, and it is CSRF-checked by
// the same middleware as every other unsafe method.
func (s *Server) handleInvoiceAddItem(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	// The lines are already in the posted form (their names are the editor's own), so the
	// editor model is rebuilt exactly the way a refused save builds it — one parse, one
	// model, no second dialect.
	_, model := s.editorInput(r)
	s.loadPicker(r, &model)
	model.IsEdit = r.FormValue("draft_is_edit") == "1"
	model.ID, _ = strconv.ParseInt(r.FormValue("draft_id"), 10, 64)
	model.NextLine, _ = strconv.Atoi(r.FormValue("next_line"))

	itemIn, priceErr := itemInputFromValues(r.FormValue("new_item_code"), r.FormValue("new_item_description"), r.FormValue("new_item_unit_price"))
	// The expander's fields are prefixed so they cannot collide with a line's own
	// `unit_price` — which the lines table also posts, once per row.
	form := itemForm{
		page:        model.page,
		Code:        r.FormValue("new_item_code"),
		Description: r.FormValue("new_item_description"),
		UnitPrice:   r.FormValue("new_item_unit_price"),
		Errors:      map[string]string{},
	}
	if priceErr != "" {
		form.Errors["unit_price"] = priceErr
		model.NewItem = form
		s.renderPage(w, r, "invoice_form.html", http.StatusUnprocessableEntity, model)
		return
	}
	id, err := store.CreateItem(r.Context(), s.st.DB(), itemIn)

	model.NextLine = clampRowIndex(model.NextLine, len(model.Lines))

	switch {
	case errors.Is(err, store.ErrItemExists):
		// Not a dead end: the item they wanted already exists, so say so and fill the row
		// from it. This is the one refusal where the useful answer is "carry on".
		form.Errors["code"] = "That code is already in the catalogue — it has been filled in for you."
		model.NewItem = form
		if it, ferr := store.FindItem(r.Context(), s.st.DB(), itemIn.Code); ferr == nil {
			// The existing entry wins: the owner asked for a code that is already taken, so
			// the catalogue's description and price are what the line should show.
			s.fillRowFrom(&model, it.Code, it.Description, it.UnitPrice)
		}
		s.renderPage(w, r, "invoice_form.html", http.StatusOK, model)
		return
	case err != nil:
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form.Errors[ve.Field] = ve.Message
			model.NewItem = form
			s.renderPage(w, r, "invoice_form.html", http.StatusUnprocessableEntity, model)
			return
		}
		s.logger.ErrorContext(r.Context(), "create item from the invoice editor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if err := store.Audited(r.Context(), s.st.DB(), "item", id, "created", itemIn.Code); err != nil {
		s.logger.WarnContext(r.Context(), "audit item create", "err", err)
	}

	it, err := store.GetItem(r.Context(), s.st.DB(), id)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read the item just created", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	model.Items = s.itemPicks(r)
	model.NewItem = itemForm{page: model.page, Errors: map[string]string{}}
	s.fillRowFrom(&model, it.Code, it.Description, it.UnitPrice)
	model.Message = "Item " + it.Code + " added to the catalogue and filled into the line."
	s.renderPage(w, r, "invoice_form.html", http.StatusOK, model)
}

// fillRowFrom puts a catalogue entry into the editor and recomputes the totals, so the page
// they get back is a filled-in line rather than a code that needs a second edit.
//
// It fills the row the owner was working on **only when that row is empty**, and appends a
// new row otherwise. Overwriting a description or a price they had already typed would
// silently discard work — the same rule the page's JavaScript follows, and the reason this is
// a condition rather than an assignment.
func (s *Server) fillRowFrom(model *invoiceEditor, code, description string, price money.Cents) {
	idx := clampRowIndex(model.NextLine, len(model.Lines))
	if idx >= len(model.Lines) || !rowIsEmpty(model.Lines[idx]) {
		model.Lines = append(model.Lines, blankLine(len(model.Lines)))
		idx = len(model.Lines) - 1
	}
	model.Lines[idx].ItemCode = code
	model.Lines[idx].Description = description
	model.Lines[idx].UnitPrice = price.FormatInput()
	s.finishEditor(model)
}

// rowIsEmpty reports whether a row carries nothing an owner typed. The quantity and the GST
// treatment do not count: every row starts with them.
func rowIsEmpty(r lineRow) bool {
	return strings.TrimSpace(r.ItemCode) == "" &&
		strings.TrimSpace(r.Description) == "" &&
		strings.TrimSpace(r.UnitPrice) == ""
}

// clampRowIndex keeps a posted row index inside the rows that exist. A negative or absurd
// index is a form value like any other, and appending on the strength of one would add a row
// per submission.
func clampRowIndex(idx, n int) int {
	if idx < 0 {
		return 0
	}
	if n > 0 && idx > n {
		// One past the end is legal (that is "append"), further is nonsense.
		return n
	}
	return idx
}
