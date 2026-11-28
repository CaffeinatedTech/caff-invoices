package web

// The suppression list and the SMTP preflight on Settings (F10.10, F10's startup warning).
//
// F10.10 is one sentence and it is absolute: "A suppression list honours explicit 'stop
// emailing me' requests immediately, and the UI refuses to send to a suppressed address
// until it is cleared." So there are exactly two operations here — add and clear — and the
// send path refuses on its own, not because this page hid a button.

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// suppressionsPage is the model for suppressions.html.
type suppressionsPage struct {
	page
	Suppressions []store.Suppression
	Message      string
	Error        string
	// Address is what the add form should show after a validation failure, so a typo is
	// correctable rather than retyped.
	Address string
}

// handleSuppressions lists the active suppressions.
func (s *Server) handleSuppressions(w http.ResponseWriter, r *http.Request) {
	rows, err := store.ListSuppressions(r.Context(), s.st.DB())
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list suppressions", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	model := suppressionsPage{
		page:         s.shell(r, "Suppressed addresses"),
		Suppressions: rows,
	}
	switch r.URL.Query().Get("msg") {
	case "added":
		model.Message = "Added. That address will not be emailed until the suppression is cleared, including by a recurring template."
	case "cleared":
		model.Message = "Cleared. That address can be emailed again."
	}
	if r.URL.Query().Get("err") == "address" {
		model.Error = "That does not look like an email address."
		model.Address = r.URL.Query().Get("address")
	}
	s.renderPage(w, r, "suppressions.html", http.StatusOK, model)
}

// handleSuppressionAdd adds an address. It requires no reason: "stop emailing me" is the
// whole reason, and demanding more would be a way to not honour it.
func (s *Server) handleSuppressionAdd(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	address := strings.TrimSpace(r.FormValue("address"))
	err := store.Suppress(r.Context(), s.st.DB(), address, r.FormValue("reason"))
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			q := url.Values{"err": {"address"}, "address": {address}}
			http.Redirect(w, r, "/settings/suppressions?"+q.Encode(), http.StatusSeeOther)
			return
		}
		s.logger.ErrorContext(r.Context(), "add a suppression", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if aerr := store.Audited(r.Context(), s.st.DB(), "suppression", 0, "added", strings.ToLower(address)); aerr != nil {
		s.logger.WarnContext(r.Context(), "audit the suppression", "err", aerr)
	}
	http.Redirect(w, r, "/settings/suppressions?msg=added", http.StatusSeeOther)
}

// handleSuppressionClear removes an active suppression by id.
func (s *Server) handleSuppressionClear(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	// The id addresses a row; the address it clears is read first so the audit row names
	// what was un-suppressed rather than an opaque id.
	rows, err := store.ListSuppressions(r.Context(), s.st.DB())
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list suppressions", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	var address string
	for _, row := range rows {
		if row.ID == id {
			address = row.Address
			break
		}
	}
	if address == "" {
		http.NotFound(w, r)
		return
	}
	if err := store.Unsuppress(r.Context(), s.st.DB(), address); err != nil {
		s.logger.ErrorContext(r.Context(), "clear a suppression", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if aerr := store.Audited(r.Context(), s.st.DB(), "suppression", id, "cleared", address); aerr != nil {
		s.logger.WarnContext(r.Context(), "audit the cleared suppression", "err", aerr)
	}
	http.Redirect(w, r, "/settings/suppressions?msg=cleared", http.StatusSeeOther)
}
