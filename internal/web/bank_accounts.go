package web

// Bank account screens (M9, F7.1b): the small set of personal accounts statements are
// imported against. There is no account balance shown anywhere, because this app never
// claims its figures equal the bank's (ADR-010).

import (
	"errors"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// bankAccountsPage is the accounts screen.
type bankAccountsPage struct {
	page
	Accounts []store.BankAccount
	Message  string
	Error    string
	// Form holds the typed values on a validation failure.
	Form bankAccountForm
}

// bankAccountForm is the add-account form.
type bankAccountForm struct {
	Institution string
	Name        string
	BSB         string
	AccountNo   string
	Errors      map[string]string
}

// handleBankAccounts renders the accounts and the add form.
func (s *Server) handleBankAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := store.ListBankAccounts(r.Context(), s.st.DB())
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list bank accounts", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	model := bankAccountsPage{
		page:     s.shell(r, "Bank accounts"),
		Accounts: accounts,
		Form:     bankAccountForm{Errors: map[string]string{}},
	}
	if r.URL.Query().Get("msg") == "created" {
		model.Message = "Account added."
	}
	s.renderPage(w, r, "bank_accounts.html", http.StatusOK, model)
}

// handleBankAccountCreate adds an account.
func (s *Server) handleBankAccountCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	form := bankAccountForm{
		Institution: strings.TrimSpace(r.FormValue("institution")),
		Name:        strings.TrimSpace(r.FormValue("name")),
		BSB:         strings.TrimSpace(r.FormValue("bsb")),
		AccountNo:   strings.TrimSpace(r.FormValue("account_number")),
		Errors:      map[string]string{},
	}
	_, err := store.CreateBankAccount(r.Context(), s.st.DB(), store.BankAccountInput{
		Institution: form.Institution,
		Name:        form.Name,
		BSB:         form.BSB,
		AccountNo:   form.AccountNo,
	})
	if err == nil {
		http.Redirect(w, r, "/statements/accounts?msg=created", http.StatusSeeOther)
		return
	}
	var ve *store.ValidationError
	if errors.As(err, &ve) {
		form.Errors[ve.Field] = ve.Message
		accounts, _ := store.ListBankAccounts(r.Context(), s.st.DB())
		model := bankAccountsPage{
			page:     s.shell(r, "Bank accounts"),
			Accounts: accounts,
			Form:     form,
			Error:    "The account was not added.",
		}
		s.renderPage(w, r, "bank_accounts.html", http.StatusUnprocessableEntity, model)
		return
	}
	s.logger.ErrorContext(r.Context(), "create bank account", "err", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}
