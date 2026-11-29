package web

// Item catalogue screens (F3a, M15): list, search, create, edit, archive, restore,
// delete refusal.
//
// This is the vendors screen with a price on it, deliberately. The plan calls for one CRUD
// idiom in this app (customers.go established it), so the list/filter/archive shapes are
// copied rather than invented, and the only new thing is the money on the form.
//
// The one screen that is not a copy is the add-from-the-editor path (handleItemQuickCreate):
// it exists because the moment an owner discovers an item is missing is the moment they are
// typing it into an invoice, and sending them to another screen mid-draft is how the
// catalogue stops being used. It writes the item and then rebuilds the invoice editor with
// the item's code in the row the owner was working on.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// itemsPage is the model for items.html.
type itemsPage struct {
	page
	Items           []store.Item
	Search          string
	IncludeArchived bool
	Message         string
	Error           string
	Total           int
}

func (s *Server) handleItemsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("q"))
	includeArchived := q.Get("archived") == "1"

	items, err := store.ListItems(r.Context(), s.st.DB(), store.ListItemsOptions{
		Search:          search,
		IncludeArchived: includeArchived,
	})
	// A refused search shows the full list with the sentence rather than a 500, which is
	// the mapping every list screen learned in the M13 review.
	refused := ""
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			refused = ve.Message
			search = ""
			items, err = store.ListItems(r.Context(), s.st.DB(), store.ListItemsOptions{
				IncludeArchived: includeArchived,
			})
		}
		if err != nil {
			s.logger.ErrorContext(r.Context(), "list items", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	model := itemsPage{
		page:            s.shell(r, "Items"),
		Items:           items,
		Search:          search,
		IncludeArchived: includeArchived,
		Total:           len(items),
	}
	switch q.Get("msg") {
	case "created":
		model.Message = "Item created."
	case "updated":
		model.Message = "Item updated. Lines already written keep the code they were given, unless the code changed — then they were updated too."
	case "archived":
		model.Message = "Item archived. It no longer appears in the picker; invoices that use it are unaffected."
	case "restored":
		model.Message = "Item restored."
	case "deleted":
		model.Message = "Item deleted."
	}
	if q.Get("err") == "in-use" {
		model.Error = "That code is on an invoice or a recurring template, so it cannot be deleted. Archive it instead — archiving hides it from the picker and leaves every document alone."
	}
	if refused != "" {
		model.Error = refused + " The search was cleared, so this is the full list."
	}

	if r.Header.Get("HX-Request") == "true" && q.Get("partial") == "results" {
		s.renderPartial(w, r, "item_rows", model)
		return
	}
	s.renderPage(w, r, "items.html", http.StatusOK, model)
}

// itemForm is the model for item_form.html.
type itemForm struct {
	page
	IsEdit bool
	ID     int64
	// Code, Description and UnitPrice are the raw form strings, kept as strings so a
	// refused submit gives the owner back exactly what they typed (Q5). UnitPrice is
	// not a money.Cents here because "1,5o" must be shown as typed, not silently
	// replaced by the nearest thing that parses.
	Code        string
	Description string
	UnitPrice   string
	Errors      map[string]string
	// InUse is set on edit so the form can explain why Delete is not offered.
	InUse bool
}

// itemInputFromForm parses the catalogue form into a store input, reporting a price parse
// failure separately so the message can name that field.
func itemInputFromForm(r *http.Request) (store.ItemInput, string) {
	return itemInputFromValues(r.FormValue("code"), r.FormValue("description"), r.FormValue("unit_price"))
}

// itemInputFromValues is itemInputFromForm for a caller whose fields are named differently:
// the invoice editor's "add an item" expander lives inside the line table's form, so its
// fields are prefixed (`new_item_*`) to keep them away from it. One parser, two spellings —
// the alternative is a second money parse that drifts.
func itemInputFromValues(code, description, price string) (store.ItemInput, string) {
	in := store.ItemInput{
		Code:        strings.TrimSpace(code),
		Description: strings.TrimSpace(description),
	}
	raw := strings.TrimSpace(price)
	if raw == "" {
		// An empty price is zero, not an error: an item priced per job is still an item,
		// and forcing "0" on the owner to save one would be a puzzle, not a validation.
		return in, ""
	}
	amount, err := money.Parse(raw)
	if err != nil {
		return in, "That is not an amount. Write it like 110.00 or 1,234.56."
	}
	in.UnitPrice = amount
	return in, ""
}

func (s *Server) handleItemNew(w http.ResponseWriter, r *http.Request) {
	form := itemForm{
		page:   s.shell(r, "New item"),
		Errors: map[string]string{},
	}
	s.renderPage(w, r, "item_form.html", http.StatusOK, form)
}

func (s *Server) handleItemCreate(w http.ResponseWriter, r *http.Request) {
	s.saveItem(w, r, 0)
}

func (s *Server) handleItemUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.saveItem(w, r, id)
}

// saveItem is the shared create/edit path. id == 0 creates.
func (s *Server) saveItem(w http.ResponseWriter, r *http.Request, id int64) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	in, priceErr := itemInputFromForm(r)
	isEdit := id > 0

	// The model is built from what was typed before anything can fail, so a refusal loses
	// nothing (Q5).
	form := itemForm{
		page:        s.shell(r, itemTitle(isEdit)),
		IsEdit:      isEdit,
		ID:          id,
		Code:        r.FormValue("code"),
		Description: r.FormValue("description"),
		UnitPrice:   r.FormValue("unit_price"),
		Errors:      map[string]string{},
	}
	if priceErr != "" {
		form.Errors["unit_price"] = priceErr
		s.renderPage(w, r, "item_form.html", http.StatusUnprocessableEntity, form)
		return
	}

	var err error
	if isEdit {
		err = store.UpdateItem(r.Context(), s.st.DB(), id, in)
	} else {
		var newID int64
		newID, err = store.CreateItem(r.Context(), s.st.DB(), in)
		if err == nil {
			if aerr := store.Audited(r.Context(), s.st.DB(), "item", newID, "created", in.Code); aerr != nil {
				s.logger.WarnContext(r.Context(), "audit item create", "err", aerr)
			}
		}
	}
	switch {
	case err == nil:
		if isEdit {
			if aerr := store.Audited(r.Context(), s.st.DB(), "item", id, "updated", in.Code); aerr != nil {
				s.logger.WarnContext(r.Context(), "audit item update", "err", aerr)
			}
		}
		msg := "created"
		if isEdit {
			msg = "updated"
		}
		http.Redirect(w, r, "/items?msg="+msg, http.StatusSeeOther)
	case errors.Is(err, store.ErrItemExists):
		form.Errors["code"] = "That code is already in the catalogue. Codes are compared ignoring case, so BLT-01 and blt-01 are the same item."
		s.renderPage(w, r, "item_form.html", http.StatusUnprocessableEntity, form)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form.Errors[ve.Field] = ve.Message
			s.renderPage(w, r, "item_form.html", http.StatusUnprocessableEntity, form)
			return
		}
		s.logger.ErrorContext(r.Context(), "save item", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func itemTitle(isEdit bool) string {
	if isEdit {
		return "Edit item"
	}
	return "New item"
}

func (s *Server) handleItemEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	it, err := store.GetItem(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get item", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	form := itemForm{
		page:        s.shell(r, "Edit item"),
		IsEdit:      true,
		ID:          it.ID,
		Code:        it.Code,
		Description: it.Description,
		UnitPrice:   it.UnitPrice.FormatInput(),
		Errors:      map[string]string{},
		InUse:       it.InUse,
	}
	s.renderPage(w, r, "item_form.html", http.StatusOK, form)
}

func (s *Server) handleItemArchive(w http.ResponseWriter, r *http.Request) {
	s.itemLifecycle(w, r, "archived", "archived", store.ArchiveItem)
}

func (s *Server) handleItemRestore(w http.ResponseWriter, r *http.Request) {
	s.itemLifecycle(w, r, "restored", "restored", store.UnarchiveItem)
}

// itemLifecycle is the archive/restore pair: both are a POST, both map ErrNotFound to a
// 404, and both redirect back to the list with the message the list understands.
func (s *Server) itemLifecycle(w http.ResponseWriter, r *http.Request, action string, msg string, fn func(ctx context.Context, db *sql.DB, id int64) error) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := fn(r.Context(), s.st.DB(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "item "+action, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "item", id, action, ""); err != nil {
		s.logger.WarnContext(r.Context(), "audit item "+action, "err", err)
	}
	http.Redirect(w, r, "/items?msg="+msg, http.StatusSeeOther)
}

func (s *Server) handleItemDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	err := store.DeleteItem(r.Context(), s.st.DB(), id)
	switch {
	case err == nil:
		if aerr := store.Audited(r.Context(), s.st.DB(), "item", id, "deleted", ""); aerr != nil {
			s.logger.WarnContext(r.Context(), "audit item delete", "err", aerr)
		}
		http.Redirect(w, r, "/items?msg=deleted", http.StatusSeeOther)
	case errors.Is(err, store.ErrItemInUse):
		http.Redirect(w, r, "/items?err=in-use", http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.logger.ErrorContext(r.Context(), "delete item", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// itemPicks loads the picker for an editor: active items only, because an archived item is
// one the owner has decided not to sell any more (F3a).
func (s *Server) itemPicks(r *http.Request) []store.Item {
	return s.itemPicksFromContext(r.Context())
}

// itemPicksFromContext is itemPicks for a caller that has a context but no request (the
// recurring form's filler, which predates this and takes only the model).
func (s *Server) itemPicksFromContext(ctx context.Context) []store.Item {
	items, err := store.ListItems(ctx, s.st.DB(), store.ListItemsOptions{})
	if err != nil {
		// A picker that fails to load is not worth failing the page over: the code field is
		// still a text input and the store still validates what it receives.
		s.logger.WarnContext(ctx, "list items for the picker", "err", err)
		return nil
	}
	return items
}
