package web

// Customer screens (F2): list, search, create, edit, archive, delete refusal.
//
// This is the first CRUD milestone, so the pattern it establishes is the one every
// later screen copies: a thin handler that parses, validates through the store, and
// renders; a form that works as a full-page submit with JavaScript off and is
// upgraded by HTMX for the live search only; and errors rendered back into the same
// form with the values preserved (Q5).

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// customersPage is the model for customers.html.
type customersPage struct {
	page
	Customers []store.Customer
	Search    string
	// IncludeArchived is the "show archived" toggle.
	IncludeArchived bool
	// Message and Error are the flash after a redirect.
	Message string
	Error   string
	// Total is the count shown in the heading, so an empty search result reads as
	// "no matches" rather than "no customers".
	Total int
}

// handleCustomersList renders the searchable list.
func (s *Server) handleCustomersList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("q"))
	includeArchived := q.Get("archived") == "1"

	customers, err := store.ListCustomers(r.Context(), s.st.DB(), store.ListCustomersOptions{
		Search:          search,
		IncludeArchived: includeArchived,
	})
	// A refused search is a filter problem, not a 500: show everything with the message rather
	// than an internal error. The M13 review found an oversized ?q= reached here as a driver
	// error because this handler, unlike the invoice list, mapped no ValidationError.
	refused := ""
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			refused = ve.Message
			search = ""
			customers, err = store.ListCustomers(r.Context(), s.st.DB(), store.ListCustomersOptions{
				IncludeArchived: includeArchived,
			})
		}
		if err != nil {
			s.logger.ErrorContext(r.Context(), "list customers", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	model := customersPage{
		page:            s.shell(r, "Customers"),
		Customers:       customers,
		Search:          search,
		IncludeArchived: includeArchived,
		Total:           len(customers),
	}
	switch q.Get("msg") {
	case "created":
		model.Message = "Customer created."
	case "updated":
		model.Message = "Customer updated."
	case "archived":
		model.Message = "Customer archived. Their invoices are unaffected."
	case "restored":
		model.Message = "Customer restored."
	case "deleted":
		model.Message = "Customer deleted."
	}
	if q.Get("err") == "referenced" {
		model.Error = "That customer has invoices and cannot be deleted. Archive it instead — archiving keeps the invoice and the PDF history intact."
	}
	if refused != "" {
		model.Error = refused + " The search was cleared, so this is the full list."
	}

	// An HTMX live-filter request gets only the results partial, so the search does
	// not replace the whole page while the user is typing.
	if r.Header.Get("HX-Request") == "true" && q.Get("partial") == "results" {
		s.renderPartial(w, r, "customer_rows", model)
		return
	}
	s.renderPage(w, r, "customers.html", http.StatusOK, model)
}

// customerForm is the model for the create/edit form.
type customerForm struct {
	page
	// IsEdit distinguishes POST targets and the heading.
	IsEdit bool
	ID     int64
	Input  store.CustomerInput
	// Errors maps a field name to its message, for {{template "field"}}.
	Errors map[string]string
	// Duplicates holds the customers whose name matches this one exactly (F2.5). When it is
	// non-empty the form is in its *confirm* state: the details are shown read-only, nothing
	// is written, and the owner either saves anyway or goes back to the form to correct the
	// name or copy the existing customer's details over. The requirement calls this advisory
	// and that is right — two customers may legitimately share a name — but "advisory" is a
	// statement about not blocking, not about not asking.
	Duplicates []store.Customer
	// Confirming is true while the form is asking. createDuplicate exists only on that path,
	// so a POST that merely re-renders a validation error cannot write a second record.
	Confirming bool
	// Defaults is copied into every field, so the confirm state can offer a checkbox per
	// field without the form losing what was typed.
	Defaults store.CustomerInput
}

func newCustomerForm(r *http.Request, title string) customerForm {
	return customerForm{page: page{Title: title}, Errors: map[string]string{}}
}

// inputFromRequest reads the form into a CustomerInput.
//
// payment_terms_days is parsed leniently: an unparseable value becomes the default
// rather than a 500, because a form field is user input and a blank one is normal.
func inputFromRequest(r *http.Request) (store.CustomerInput, string) {
	terms, termsErr := strconv.Atoi(strings.TrimSpace(r.FormValue("payment_terms_days")))
	if strings.TrimSpace(r.FormValue("payment_terms_days")) == "" {
		terms, termsErr = 14, nil
	}
	return store.CustomerInput{
		Name:             r.FormValue("name"),
		ContactName:      r.FormValue("contact_name"),
		Email:            r.FormValue("email"),
		Phone:            r.FormValue("phone"),
		ABN:              r.FormValue("abn"),
		AddressLine1:     r.FormValue("address_line1"),
		AddressLine2:     r.FormValue("address_line2"),
		Suburb:           r.FormValue("suburb"),
		State:            r.FormValue("state"),
		Postcode:         r.FormValue("postcode"),
		Country:          r.FormValue("country"),
		PaymentTermsDays: terms,
		Notes:            r.FormValue("notes"),
	}, func() string {
		if termsErr != nil {
			return "Payment terms must be a whole number of days."
		}
		return ""
	}()
}

// handleCustomerNew renders the empty form.
func (s *Server) handleCustomerNew(w http.ResponseWriter, r *http.Request) {
	form := newCustomerForm(r, "New customer")
	form.page = s.shell(r, "New customer")
	// The documented default, so the form shows what will be stored (F2.2).
	form.Input = store.CustomerInput{Country: "AU", PaymentTermsDays: 14}
	s.renderPage(w, r, "customer_form.html", http.StatusOK, form)
}

// handleCustomerCreate validates and inserts, re-rendering the form on a field error.
//
// The duplicate question (F2.5) is asked *before* anything is written, and it is a
// confirmation rather than a warning: the form is re-rendered with the matching customers and
// the details read-only, and the only way to proceed is to press "create it anyway". The old
// behaviour warned only on the validation-failure path, so the one case that matters — a
// valid form with a duplicate name — saved silently and told nobody.
func (s *Server) handleCustomerCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	in, termsErr := inputFromRequest(r)

	// Validation comes before the duplicate question, so the owner is never asked to confirm
	// a form that is still wrong. store.CheckCustomer runs the same validator CreateCustomer
	// does and writes nothing, which keeps "is this form valid?" and "is this name in use?"
	// two separate questions with two separate answers.
	if err := store.CheckCustomer(r.Context(), s.st.DB(), in); err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form := newCustomerForm(r, "New customer")
			form.page = s.shell(r, "New customer")
			form.Input = in
			form.Errors[ve.Field] = ve.Message
			if termsErr != "" {
				form.Errors["payment_terms_days"] = termsErr
			}
			// Show the duplicates here too: the owner is looking at the name they typed, and
			// it may be the field that is wrong.
			form.Duplicates = s.duplicateCustomers(r, in.Name, 0)
			form.Defaults = store.CustomerInput{Country: "AU", PaymentTermsDays: 14}
			s.renderPage(w, r, "customer_form.html", http.StatusUnprocessableEntity, form)
			return
		}
		s.logger.ErrorContext(r.Context(), "check customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if termsErr != "" {
		form := newCustomerForm(r, "New customer")
		form.page = s.shell(r, "New customer")
		form.Input = in
		form.Errors["payment_terms_days"] = termsErr
		form.Duplicates = s.duplicateCustomers(r, in.Name, 0)
		form.Defaults = store.CustomerInput{Country: "AU", PaymentTermsDays: 14}
		s.renderPage(w, r, "customer_form.html", http.StatusUnprocessableEntity, form)
		return
	}

	// A name that matches an existing customer stops here and asks. The explicit flag is the
	// only thing that authorises the write, because the confirm page is the same form and a
	// stray submit must not be read as consent.
	if r.FormValue("create_duplicate") != "yes" {
		if dupes := s.duplicateCustomers(r, in.Name, 0); len(dupes) > 0 {
			form := newCustomerForm(r, "New customer")
			form.page = s.shell(r, "New customer")
			form.Input = in
			form.Duplicates = dupes
			form.Confirming = true
			form.Defaults = store.CustomerInput{Country: "AU", PaymentTermsDays: 14}
			// 409 Conflict: nothing was written, and the request is valid except for the
			// decision it is asking the owner to make.
			s.renderPage(w, r, "customer_form.html", http.StatusConflict, form)
			return
		}
	}

	id, err := store.CreateCustomer(r.Context(), s.st.DB(), in)
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form := newCustomerForm(r, "New customer")
			form.page = s.shell(r, "New customer")
			form.Input = in
			form.Errors[ve.Field] = ve.Message
			if termsErr != "" {
				form.Errors["payment_terms_days"] = termsErr
			}
			// Still show the duplicates on a field error: the owner is looking at the name
			// they typed, and it may be the field that is wrong.
			form.Duplicates = s.duplicateCustomers(r, in.Name, 0)
			form.Defaults = store.CustomerInput{Country: "AU", PaymentTermsDays: 14}
			// Q5, and the acceptance criterion: the same form, values preserved, 422.
			s.renderPage(w, r, "customer_form.html", http.StatusUnprocessableEntity, form)
			return
		}
		s.logger.ErrorContext(r.Context(), "create customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if err := store.Audited(r.Context(), s.st.DB(), "customer", id, "created", in.Name); err != nil {
		s.logger.WarnContext(r.Context(), "audit customer create", "err", err)
	}
	http.Redirect(w, r, "/customers?msg=created", http.StatusSeeOther)
}

// handleCustomerEdit renders the form for an existing customer.
func (s *Server) handleCustomerEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := store.GetCustomer(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	form := customerForm{
		page:   s.shell(r, "Edit customer"),
		IsEdit: true,
		ID:     c.ID,
		Input:  inputFromCustomer(c),
		Errors: map[string]string{},
	}
	s.renderPage(w, r, "customer_form.html", http.StatusOK, form)
}

// duplicateCustomers returns the advisory exact-name matches for a name (F2.5).
//
// A lookup failure is logged and returns nothing rather than failing the form: the warning is
// advisory, and refusing to render a customer because a convenience query failed would be a
// worse trade than losing the warning.
func (s *Server) duplicateCustomers(r *http.Request, name string, excludeID int64) []store.Customer {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	dupes, err := store.DuplicateNames(r.Context(), s.st.DB(), name, excludeID)
	if err != nil {
		s.logger.WarnContext(r.Context(), "check for duplicate customers", "err", err)
		return nil
	}
	return dupes
}

// inputFromCustomer maps a stored customer back to the form's shape.
func inputFromCustomer(c store.Customer) store.CustomerInput {
	return store.CustomerInput{
		Name:             c.Name,
		ContactName:      c.ContactName,
		Email:            c.EmailDisplay,
		Phone:            c.Phone,
		ABN:              c.ABN,
		AddressLine1:     c.AddressLine1,
		AddressLine2:     c.AddressLine2,
		Suburb:           c.Suburb,
		State:            c.State,
		Postcode:         c.Postcode,
		Country:          c.Country,
		PaymentTermsDays: c.PaymentTermsDays,
		Notes:            c.Notes,
	}
}

// handleCustomerUpdate validates and saves.
func (s *Server) handleCustomerUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	in, termsErr := inputFromRequest(r)

	err := store.UpdateCustomer(r.Context(), s.st.DB(), id, in)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "customer", id, "updated", in.Name); err != nil {
			s.logger.WarnContext(r.Context(), "audit customer update", "err", err)
		}
		http.Redirect(w, r, "/customers?msg=updated", http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		// Archived or missing: both mean "you cannot edit this row right now".
		http.NotFound(w, r)
	default:
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form := customerForm{
				page:   s.shell(r, "Edit customer"),
				IsEdit: true,
				ID:     id,
				Input:  in,
				Errors: map[string]string{ve.Field: ve.Message},
			}
			if termsErr != "" {
				form.Errors["payment_terms_days"] = termsErr
			}
			// F2.5, excluding the row being edited so it does not warn about itself.
			form.Duplicates = s.duplicateCustomers(r, in.Name, id)
			s.renderPage(w, r, "customer_form.html", http.StatusUnprocessableEntity, form)
			return
		}
		s.logger.ErrorContext(r.Context(), "update customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// handleCustomerDetail renders one customer with the related panels. The payment
// panel is empty at M5 and is the seam M8 fills.
func (s *Server) handleCustomerDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := store.GetCustomer(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	invoices, err := store.ListInvoices(r.Context(), s.st.DB(), store.ListInvoicesOptions{CustomerID: id}, s.cfg.GSTRegistered)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list customer invoices", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := customerDetailPage{page: s.shell(r, c.Name), Customer: c, Invoices: invoices}
	switch r.URL.Query().Get("msg") {
	case "archived":
		model.Message = "Customer archived."
	case "restored":
		model.Message = "Customer restored."
	}
	s.renderPage(w, r, "customer_detail.html", http.StatusOK, model)
}

// customerDetailPage is the model for customer_detail.html.
type customerDetailPage struct {
	page
	Customer store.Customer
	// Invoices are this customer's invoices, drafts included, newest first. The
	// panel is empty until M5 and is filled from the same reader the invoice list
	// uses, so a total here cannot disagree with the one on /invoices.
	Invoices []store.Invoice
	Message  string
}

// handleCustomerArchive archives a customer after a confirmation POST.
func (s *Server) handleCustomerArchive(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := store.ArchiveCustomer(r.Context(), s.st.DB(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "archive customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "customer", id, "archived", ""); err != nil {
		s.logger.WarnContext(r.Context(), "audit customer archive", "err", err)
	}
	http.Redirect(w, r, "/customers?msg=archived", http.StatusSeeOther)
}

// handleCustomerRestore un-archives a customer.
func (s *Server) handleCustomerRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := store.UnarchiveCustomer(r.Context(), s.st.DB(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "restore customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "customer", id, "restored", ""); err != nil {
		s.logger.WarnContext(r.Context(), "audit customer restore", "err", err)
	}
	http.Redirect(w, r, "/customers?msg=restored&archived=1", http.StatusSeeOther)
}

// handleCustomerDelete attempts a hard delete. The store refuses while an invoice
// references the customer (F2.4), and the refusal is shown as a flash, not a 500.
func (s *Server) handleCustomerDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	err := store.DeleteCustomer(r.Context(), s.st.DB(), id)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "customer", id, "deleted", ""); err != nil {
			s.logger.WarnContext(r.Context(), "audit customer delete", "err", err)
		}
		http.Redirect(w, r, "/customers?msg=deleted", http.StatusSeeOther)
	case errors.Is(err, store.ErrCustomerReferenced):
		http.Redirect(w, r, "/customers?err=referenced", http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.logger.ErrorContext(r.Context(), "delete customer", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// pathID parses the {id} path value. It writes a 400 and returns false on anything
// that is not a positive integer, so no handler has to repeat the check.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// renderPartial renders a named partial template on its own, for an HTMX response.
// A partial is never wrapped in the layout, because HTMX swaps it into an element.
func (s *Server) renderPartial(w http.ResponseWriter, r *http.Request, template string, data any) {
	var buf strings.Builder
	if err := s.render.RenderPartial(&buf, template, data); err != nil {
		s.logger.ErrorContext(r.Context(), "render partial", "template", template, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(buf.String()))
}
