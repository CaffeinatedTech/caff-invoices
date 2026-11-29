package web

// Vendor screens (F3). The same shape as customers with the address and payment
// terms removed, because nothing is ever sent to a vendor — they only appear on an
// expense. Reusing the customer pattern is deliberate: the plan calls for one CRUD
// idiom in this app, not two.

import (
	"errors"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

type vendorsPage struct {
	page
	Vendors         []store.Vendor
	Search          string
	IncludeArchived bool
	Message         string
	Error           string
}

func (s *Server) handleVendorsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("q"))
	includeArchived := q.Get("archived") == "1"

	vendors, err := store.ListVendors(r.Context(), s.st.DB(), store.ListVendorsOptions{
		Search:          search,
		IncludeArchived: includeArchived,
	})
	// Same mapping as /customers: a refused search shows the full list with a sentence rather
	// than a 500 (the M13 review's F1).
	refused := ""
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			refused = ve.Message
			search = ""
			vendors, err = store.ListVendors(r.Context(), s.st.DB(), store.ListVendorsOptions{
				IncludeArchived: includeArchived,
			})
		}
		if err != nil {
			s.logger.ErrorContext(r.Context(), "list vendors", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	model := vendorsPage{
		page:            s.shell(r, "Vendors"),
		Vendors:         vendors,
		Search:          search,
		IncludeArchived: includeArchived,
	}
	switch q.Get("msg") {
	case "created":
		model.Message = "Vendor created."
	case "updated":
		model.Message = "Vendor updated."
	case "archived":
		model.Message = "Vendor archived."
	case "restored":
		model.Message = "Vendor restored."
	case "deleted":
		model.Message = "Vendor deleted."
	}
	if q.Get("err") == "referenced" {
		model.Error = "That vendor has expenses and cannot be deleted. Archive it instead."
	}
	if refused != "" {
		model.Error = refused + " The search was cleared, so this is the full list."
	}

	if r.Header.Get("HX-Request") == "true" && q.Get("partial") == "results" {
		s.renderPartial(w, r, "vendor_rows", model)
		return
	}
	s.renderPage(w, r, "vendors.html", http.StatusOK, model)
}

type vendorForm struct {
	page
	IsEdit bool
	ID     int64
	Input  store.VendorInput
	Errors map[string]string
}

func vendorInputFromRequest(r *http.Request) store.VendorInput {
	return store.VendorInput{
		Name:  r.FormValue("name"),
		Email: r.FormValue("email"),
		Phone: r.FormValue("phone"),
		ABN:   r.FormValue("abn"),
		Notes: r.FormValue("notes"),
	}
}

func (s *Server) handleVendorNew(w http.ResponseWriter, r *http.Request) {
	form := vendorForm{page: s.shell(r, "New vendor"), Errors: map[string]string{}}
	s.renderPage(w, r, "vendor_form.html", http.StatusOK, form)
}

func (s *Server) handleVendorCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	in := vendorInputFromRequest(r)
	id, err := store.CreateVendor(r.Context(), s.st.DB(), in)
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form := vendorForm{page: s.shell(r, "New vendor"), Input: in, Errors: map[string]string{ve.Field: ve.Message}}
			s.renderPage(w, r, "vendor_form.html", http.StatusUnprocessableEntity, form)
			return
		}
		s.logger.ErrorContext(r.Context(), "create vendor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "vendor", id, "created", in.Name); err != nil {
		s.logger.WarnContext(r.Context(), "audit vendor create", "err", err)
	}
	http.Redirect(w, r, "/vendors?msg=created", http.StatusSeeOther)
}

func (s *Server) handleVendorEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	v, err := store.GetVendor(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get vendor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	form := vendorForm{
		page:   s.shell(r, "Edit vendor"),
		IsEdit: true,
		ID:     v.ID,
		Input:  store.VendorInput{Name: v.Name, Email: v.EmailDisplay, Phone: v.Phone, ABN: v.ABN, Notes: v.Notes},
		Errors: map[string]string{},
	}
	s.renderPage(w, r, "vendor_form.html", http.StatusOK, form)
}

func (s *Server) handleVendorUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	in := vendorInputFromRequest(r)
	err := store.UpdateVendor(r.Context(), s.st.DB(), id, in)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "vendor", id, "updated", in.Name); err != nil {
			s.logger.WarnContext(r.Context(), "audit vendor update", "err", err)
		}
		http.Redirect(w, r, "/vendors?msg=updated", http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			form := vendorForm{page: s.shell(r, "Edit vendor"), IsEdit: true, ID: id, Input: in, Errors: map[string]string{ve.Field: ve.Message}}
			s.renderPage(w, r, "vendor_form.html", http.StatusUnprocessableEntity, form)
			return
		}
		s.logger.ErrorContext(r.Context(), "update vendor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func (s *Server) handleVendorArchive(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := store.ArchiveVendor(r.Context(), s.st.DB(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "archive vendor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.Audited(r.Context(), s.st.DB(), "vendor", id, "archived", ""); err != nil {
		s.logger.WarnContext(r.Context(), "audit vendor archive", "err", err)
	}
	http.Redirect(w, r, "/vendors?msg=archived", http.StatusSeeOther)
}

func (s *Server) handleVendorRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := store.UnarchiveVendor(r.Context(), s.st.DB(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "restore vendor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/vendors?msg=restored&archived=1", http.StatusSeeOther)
}

func (s *Server) handleVendorDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	err := store.DeleteVendor(r.Context(), s.st.DB(), id)
	switch {
	case err == nil:
		if err := store.Audited(r.Context(), s.st.DB(), "vendor", id, "deleted", ""); err != nil {
			s.logger.WarnContext(r.Context(), "audit vendor delete", "err", err)
		}
		http.Redirect(w, r, "/vendors?msg=deleted", http.StatusSeeOther)
	case errors.Is(err, store.ErrVendorReferenced):
		http.Redirect(w, r, "/vendors?err=referenced", http.StatusSeeOther)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.logger.ErrorContext(r.Context(), "delete vendor", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}
