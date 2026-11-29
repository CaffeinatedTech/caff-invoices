package web

// Expense screens (M10, F6): the list with its filters, the create/edit form, and the
// receipt upload and download.
//
// Four rules shape this file:
//
//  1. **GST follows the configuration, and the form says so.** When the business is not
//     registered the GST field is not offered at all, and the page states why (F6.2,
//     F5a.5): a field that can only ever hold zero invites the owner to type a number that
//     would then be silently discarded.
//  2. **A receipt is validated by content before it reaches the store** (S10). The type
//     comes from the bytes, never from the browser's Content-Type or the filename.
//  3. **A receipt download is an attachment, never inline, never without auth** (S10),
//     and the filename it is served under is derived from the stored key, not from the
//     uploaded name.
//  4. **The FY totals are the sum of the rows shown**, computed by the same query the list
//     uses, so the header cannot disagree with the table under it.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// maxReceiptUpload bounds the multipart read; the store applies the same cap again.
const maxReceiptUpload = 10 << 20

// maxRequestBody is the largest request body any route accepts. It is installed by
// authMiddleware, not by each handler, because the CSRF check reads the form and
// therefore parses the body before any handler runs — a handler-level cap cannot stop a
// read that already happened.
//
// 12 MiB: a receipt is 10 MiB and a statement 8 MiB, plus multipart framing and the other
// form fields. Raising this raises it for every route, which is why it is one named
// constant with the reason beside it rather than a literal in two places.
const maxRequestBody = 12 << 20

// expensesPage is the list.
type expensesPage struct {
	page
	Expenses       []expenseRow
	Totals         store.ExpenseTotals
	Categories     []store.CategoryTotal
	CategoryTotals string
	FilterOptions  []filterOption
	Vendors        []filterOption
	CategoryOpts   []filterOption
	FY             string
	Category       string
	VendorID       int64
	Search         string
	Message        string
	Error          string
	GSTRegistered  bool
}

// expenseRow is one row of the list.
type expenseRow struct {
	ID          int64
	Date        string
	Description string
	Category    string
	Vendor      string
	Amount      string
	GST         string
	HasReceipt  bool
	ReceiptKey  string
}

// expenseFormPage is the create/edit form.
type expenseFormPage struct {
	page
	IsEdit        bool
	ID            int64
	Form          expenseForm
	Errors        map[string]string
	GSTRegistered bool
	// DefaultGST is what the GST field pre-fills with when registered: the 1/11 of the
	// amount, so the common case is a glance rather than an edit.
	DefaultGST string
	Vendors    []filterOption
	Categories []string
	// MatchTransactionID is set when this form was reached from a bank debit
	// (F7.6.2): on success the expense is linked to that line in the same action.
	MatchTransactionID int64
	MatchAmount        string
	MatchDate          string
	MatchDescription   string
	Message            string
	Error              string
}

// expenseForm is the typed values, restated on a validation failure.
type expenseForm struct {
	VendorID    int64
	SpentOn     string
	Amount      string
	GST         string
	Category    string
	Description string
	Reference   string
	Notes       string
	ReceiptKey  string
	// MatchTransactionID and the three display fields carry the "created from this bank
	// line" context through a refused submit, so the retry still links (F7.6.2).
	MatchTransactionID int64
	MatchAmount        string
	MatchDate          string
	MatchDescription   string
}

// ------------------------------------------------------------------ list

func (s *Server) handleExpenses(w http.ResponseWriter, r *http.Request) {
	ctx, q := r.Context(), r.URL.Query()
	filters := store.ExpenseFilters{
		FY:       strings.TrimSpace(q.Get("fy")),
		Category: strings.TrimSpace(q.Get("category")),
		Search:   strings.TrimSpace(q.Get("q")),
	}
	if id, err := strconv.ParseInt(strings.TrimSpace(q.Get("vendor")), 10, 64); err == nil && id > 0 {
		filters.VendorID = id
	}

	expenses, err := store.ListExpenses(ctx, s.st.DB(), filters)
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			// A malformed FY or an over-long search is a filter problem, not a 500: show
			// everything with the message rather than nothing.
			filters.FY, filters.Search, filters.Category, filters.VendorID = "", "", "", 0
			expenses, err = store.ListExpenses(ctx, s.st.DB(), filters)
			if err == nil {
				s.renderExpenses(w, r, filters, expenses, ve.Message, "")
				return
			}
		}
		s.logger.ErrorContext(ctx, "list expenses", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.renderExpenses(w, r, filters, expenses, "", "")
}

// renderExpenses builds and renders the list page.
func (s *Server) renderExpenses(w http.ResponseWriter, r *http.Request, filters store.ExpenseFilters, expenses []store.Expense, errMsg, msg string) {
	ctx := r.Context()
	// One pass over the rows the list already fetched, rather than SumExpenses and
	// ExpenseTotalsByCategory each re-running the same query (the M10 review's N-11).
	// The header and the breakdown therefore cannot disagree with the table under them
	// even in principle, because they are the same rows.
	//
	// The precondition is that `expenses` is the *whole* filtered set, not a page: this
	// computes "the total of the rows shown", and the day ListExpenses is called with a
	// Limit the header silently becomes the page's total. The M11 review's F6 named the
	// trap. It is closed structurally rather than by a check: the filter passed in here is
	// the same value the rows were fetched with, so zeroing the paging fields makes the
	// totals *the filter's* totals whatever the caller did — and it is one line rather than
	// a guard no test can reach.
	filters.Limit, filters.Offset = 0, 0
	totals, byCategory := store.TotalsForRows(expenses)
	vendors, err := store.ListVendors(ctx, s.st.DB(), store.ListVendorsOptions{IncludeArchived: true})
	if err != nil {
		s.logger.ErrorContext(ctx, "list vendors for the filter", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := expensesPage{
		page:          s.shell(r, "Expenses"),
		Totals:        totals,
		Categories:    byCategory,
		FilterOptions: s.fyOptions(filters.FY),
		CategoryOpts:  categoryOptions(filters.Category),
		FY:            filters.FY,
		Category:      filters.Category,
		VendorID:      filters.VendorID,
		Search:        filters.Search,
		Message:       msg,
		Error:         errMsg,
		GSTRegistered: s.cfg.GSTRegistered,
	}
	for _, v := range vendors {
		model.Vendors = append(model.Vendors, filterOption{
			Value: strconv.FormatInt(v.ID, 10), Label: v.Name, Selected: v.ID == filters.VendorID,
		})
	}
	for _, e := range expenses {
		row := expenseRow{
			ID:          e.ID,
			Date:        e.SpentOn.Format("2 Jan 2006"),
			Description: e.Description,
			Category:    e.Category,
			Vendor:      e.VendorName,
			Amount:      e.Amount.Format(),
			GST:         e.GST.Format(),
			HasReceipt:  e.HasReceipt(),
			ReceiptKey:  e.ReceiptKey,
		}
		model.Expenses = append(model.Expenses, row)
	}
	if msg == "" {
		switch r.URL.Query().Get("msg") {
		case "created":
			model.Message = "Expense recorded."
		case "updated":
			model.Message = "Expense updated."
		case "deleted":
			model.Message = "Expense deleted."
		case "matched":
			model.Message = "Expense recorded and matched to the bank line."
		}
	}
	if errMsg == "" {
		model.Error = r.URL.Query().Get("err")
	}
	s.renderPage(w, r, "expenses.html", http.StatusOK, model)
}

// ------------------------------------------------------------------ form

func (s *Server) handleExpenseNew(w http.ResponseWriter, r *http.Request) {
	model := expenseFormPage{
		page:          s.shell(r, "Record an expense"),
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
		Categories:    store.ExpenseCategories(),
		Form: expenseForm{
			SpentOn: time.Now().In(invoice.Location()).Format("2006-01-02"),
		},
	}
	// F7.6.2: from a bank debit, pre-filled with date, amount and description.
	if id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("from_transaction")), 10, 64); err == nil && id > 0 {
		line, gerr := store.GetBankTransaction(r.Context(), s.st.DB(), id)
		if gerr != nil {
			s.logger.WarnContext(r.Context(), "read the bank line for an expense", "transaction", id, "err", gerr)
		} else if !line.Amount.IsNegative() {
			// A credit is not an expense. Refusing here keeps the pre-fill from being used
			// to record income as spending (F7.6.1 vs F7.6.2).
			http.Redirect(w, r, "/statements/match?err=That+line+is+money+in,+not+spending.+Use+it+to+match+a+payment.", http.StatusSeeOther)
			return
		} else {
			model.MatchTransactionID = line.ID
			model.MatchAmount = line.Amount.Neg().Format()
			model.MatchDate = line.Date.Format("2 Jan 2006")
			model.MatchDescription = line.Description
			model.Form.SpentOn = line.Date.Format("2006-01-02")
			model.Form.Amount = line.Amount.Neg().Format()
			model.Form.Description = line.Description
		}
	}
	s.fillExpenseForm(&model)
	s.renderPage(w, r, "expense_form.html", http.StatusOK, model)
}

func (s *Server) handleExpenseEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	e, err := store.GetExpense(r.Context(), s.st.DB(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read the expense", "expense", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	model := expenseFormPage{
		page:          s.shell(r, "Edit expense"),
		IsEdit:        true,
		ID:            id,
		Errors:        map[string]string{},
		GSTRegistered: s.cfg.GSTRegistered,
		Categories:    store.ExpenseCategories(),
		Form: expenseForm{
			VendorID:    e.VendorID,
			SpentOn:     e.SpentOn.Format("2006-01-02"),
			Amount:      e.Amount.Format(),
			GST:         e.GST.Format(),
			Category:    e.Category,
			Description: e.Description,
			Reference:   e.Reference,
			Notes:       e.Notes,
			ReceiptKey:  e.ReceiptKey,
		},
	}
	s.fillExpenseForm(&model)
	s.renderPage(w, r, "expense_form.html", http.StatusOK, model)
}

// fillExpenseForm adds the selects and the GST hint.
func (s *Server) fillExpenseForm(model *expenseFormPage) {
	vendors, err := store.ListVendors(context.Background(), s.st.DB(), store.ListVendorsOptions{})
	if err == nil {
		for _, v := range vendors {
			model.Vendors = append(model.Vendors, filterOption{
				Value: strconv.FormatInt(v.ID, 10), Label: v.Name, Selected: v.ID == model.Form.VendorID,
			})
		}
	}
	// The GST pre-fill is a hint only: the field is what is stored if the owner keeps it,
	// and an explicit number always wins at the store.
	if model.Form.GST == "" {
		if amount, err := money.Parse(model.Form.Amount); err == nil && s.cfg.GSTRegistered {
			model.DefaultGST = money.GSTOfInclusive(amount).Format()
		} else if !s.cfg.GSTRegistered {
			model.DefaultGST = money.Cents(0).Format()
		}
	}
}

// parseExpenseForm reads either encoding.
//
// The form is multipart because of the file input, but a request without a file (a
// browser with no attachment still sends multipart, while a test or a non-JS client may
// send urlencoded) must not be rejected for the shape of its body. ParseMultipartForm
// alone returns ErrNotMultipart for the second case, which would turn a perfectly good
// expense into a 422.
func parseExpenseForm(r *http.Request) error {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		return r.ParseMultipartForm(maxReceiptUpload)
	}
	return r.ParseForm()
}

func (s *Server) handleExpenseCreate(w http.ResponseWriter, r *http.Request) {
	// Cap the body before anything reads it. ParseMultipartForm's argument is *memory*,
	// not total bytes: without this, a 40 MB body is fully read and spooled to $TMPDIR
	// before the store's 10 MiB check can refuse it, which on a read-only-root container
	// with only /data mounted is a way to fill the filesystem
	// (docs/reviews/M10-expenses.md F1).
	if err := parseExpenseForm(r); err != nil {
		s.renderExpenseFormError(w, r, 0, expenseForm{}, "That upload could not be read. A receipt must be 10 MB or smaller.")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	form, in, err := s.expenseInputFrom(r)
	if err != nil {
		s.renderExpenseFormError(w, r, 0, form, err.Error())
		return
	}
	blobs, err := store.NewBlobStore(s.cfg.DataDir)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "open the receipt store", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	id, err := store.CreateExpense(r.Context(), s.st.DB(), blobs, s.cfg.GSTRegistered, in)
	if err != nil {
		s.renderExpenseStoreError(w, r, 0, form, err)
		return
	}

	// F7.6.2: reached from a bank debit, create *and* link in one action. A failed link
	// does not undo the expense — the expense is real spending either way, and the owner
	// can match it from the matching screen — but it is reported rather than swallowed.
	if in.MatchTransactionID > 0 {
		if merr := store.MatchToExpense(r.Context(), s.st.DB(), in.MatchTransactionID, id, in.Amount); merr != nil {
			s.logger.WarnContext(r.Context(), "link a new expense to its bank line", "expense", id, "err", merr)
			http.Redirect(w, r, fmt.Sprintf("/expenses?msg=created&err=%s", urlQuery("The expense was saved, but it could not be matched to the bank line: "+merr.Error())), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/expenses?msg=matched", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/expenses?msg=created", http.StatusSeeOther)
}

func (s *Server) handleExpenseUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := parseExpenseForm(r); err != nil {
		s.renderExpenseFormError(w, r, id, expenseForm{}, "That upload could not be read. A receipt must be 10 MB or smaller.")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	form, in, err := s.expenseInputFrom(r)
	if err != nil {
		s.renderExpenseFormError(w, r, id, form, err.Error())
		return
	}
	in.RemoveReceipt = r.FormValue("remove_receipt") == "yes"
	blobs, berr := store.NewBlobStore(s.cfg.DataDir)
	if berr != nil {
		s.logger.ErrorContext(r.Context(), "open the receipt store", "err", berr)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.UpdateExpense(r.Context(), s.st.DB(), blobs, s.cfg.GSTRegistered, id, in); err != nil {
		s.renderExpenseStoreError(w, r, id, form, err)
		return
	}
	http.Redirect(w, r, "/expenses?msg=updated", http.StatusSeeOther)
}

func (s *Server) handleExpenseDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	blobs, err := store.NewBlobStore(s.cfg.DataDir)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "open the receipt store", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := store.DeleteExpense(r.Context(), s.st.DB(), blobs, id); err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			http.Redirect(w, r, "/expenses?err="+urlQuery(ve.Message), http.StatusSeeOther)
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.ErrorContext(r.Context(), "delete the expense", "expense", id, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/expenses?msg=deleted", http.StatusSeeOther)
}

// expenseInputFrom reads the form and validates the uploaded receipt by content.
func (s *Server) expenseInputFrom(r *http.Request) (expenseForm, store.ExpenseInput, error) {
	form := expenseForm{
		SpentOn:     strings.TrimSpace(r.FormValue("spent_on")),
		Amount:      strings.TrimSpace(r.FormValue("amount")),
		GST:         strings.TrimSpace(r.FormValue("gst")),
		Category:    strings.TrimSpace(r.FormValue("category")),
		Description: strings.TrimSpace(r.FormValue("description")),
		Reference:   strings.TrimSpace(r.FormValue("reference")),
		Notes:       strings.TrimSpace(r.FormValue("notes")),
		ReceiptKey:  strings.TrimSpace(r.FormValue("receipt_key")),
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("vendor")), 10, 64); err == nil && v > 0 {
		form.VendorID = v
	}
	in := store.ExpenseInput{
		VendorID:       form.VendorID,
		SpentOn:        form.SpentOn,
		Category:       form.Category,
		Description:    form.Description,
		Reference:      form.Reference,
		Notes:          form.Notes,
		KeepReceiptKey: form.ReceiptKey,
	}
	if tx, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("match_transaction")), 10, 64); err == nil && tx > 0 {
		in.MatchTransactionID = tx
		// Carried on the form so a refused submit re-renders with the link intact.
		form.MatchTransactionID = tx
		form.MatchAmount = strings.TrimSpace(r.FormValue("match_amount"))
		form.MatchDate = strings.TrimSpace(r.FormValue("match_date"))
		form.MatchDescription = strings.TrimSpace(r.FormValue("match_description"))
	}

	amount, err := money.Parse(form.Amount)
	if err != nil {
		return form, in, errors.New("Enter the amount as dollars and cents, for example 129.95.")
	}
	in.Amount = amount

	// GST: an empty field is "use the default", and a typed value is explicit. That
	// distinction is why the store takes a pointer.
	if form.GST != "" {
		gst, err := money.Parse(form.GST)
		if err != nil {
			return form, in, errors.New("Enter the GST as dollars and cents, or leave it blank to use the default.")
		}
		in.GST = &gst
	}

	receipt, err := receiptFromMultipart(r)
	if err != nil {
		return form, in, err
	}
	in.Receipt = receipt
	return form, in, nil
}

// receiptFromMultipart validates an uploaded receipt by its magic bytes (S10).
//
// The browser's Content-Type and the file's extension are both ignored: the type is
// decided by the bytes, and a file that is neither a PDF nor a supported image is
// refused. That is the whole control — an extension check would accept a renamed
// executable and a client header would accept whatever was claimed.
func receiptFromMultipart(r *http.Request) (*store.ReceiptUpload, error) {
	file, header, err := r.FormFile("receipt")
	if err != nil {
		return nil, nil // no attachment is the common case
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxReceiptUpload+1))
	if err != nil {
		return nil, errors.New("That file could not be read.")
	}
	if len(data) == 0 {
		// An empty file is a refusal, not "no attachment". Returning nil here made the
		// expense save without the receipt and say nothing, so an owner who believed they
		// had attached it lost it silently — the one failure they would never notice
		// (docs/reviews/M10-expenses.md N-7). A chosen-but-empty file is a mistake to
		// report, and a request with no file at all never reaches here.
		return nil, errors.New("That receipt file is empty.")
	}
	if len(data) > maxReceiptUpload {
		return nil, fmt.Errorf("A receipt must be %d MB or smaller.", maxReceiptUpload>>20)
	}
	contentType := sniffReceiptType(data)
	if contentType == "" {
		return nil, errors.New("A receipt must be a PDF or an image (JPEG, PNG, HEIC or WebP).")
	}
	return &store.ReceiptUpload{
		OriginalName: header.Filename,
		ContentType:  contentType,
		Bytes:        data,
	}, nil
}

// sniffReceiptType decides a receipt's type from its bytes.
func sniffReceiptType(data []byte) string {
	switch {
	case len(data) >= 5 && string(data[:5]) == "%PDF-":
		return store.ContentTypePDF
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return store.ContentTypeJPEG
	case len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return store.ContentTypePNG
	case len(data) >= 12 && string(data[4:8]) == "ftyp" && isHEICBrand(data[8:12]):
		return store.ContentTypeHEIC
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return store.ContentTypeWebP
	}
	return ""
}

// isHEICBrand accepts the HEIF brands an iPhone writes.
func isHEICBrand(b []byte) bool {
	switch string(b) {
	case "heic", "heix", "hevc", "heim", "heis", "mif1", "msf1":
		return true
	}
	return false
}

// ------------------------------------------------------- receipt download

// handleExpenseReceipt serves a stored receipt as an attachment (S10).
//
// Never inline: a PDF rendered inline is a scripting surface on the app's own origin, and
// receipts are exactly the attachments a stranger can influence (a supplier's emailed
// invoice). The filename comes from the key, not from the uploaded name.
func (s *Server) handleExpenseReceipt(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !store.ValidBlobKey(key) {
		http.NotFound(w, r)
		return
	}
	meta, err := store.ReceiptFor(r.Context(), s.st.DB(), key)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read the receipt details", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	blobs, err := store.NewBlobStore(s.cfg.DataDir)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "open the receipt store", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// ReadVerified, not Read: the recorded checksum is the whole reason a receipt is a
	// five-year record rather than a file. A mismatch is reported as a 500 with the
	// hashes logged, never served as if it were the attachment the owner kept
	// (docs/reviews/M10-expenses.md F2).
	data, _, err := blobs.ReadVerified(r.Context(), s.st.DB(), key)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "read the receipt", "receipt", key, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Disposition", contentDispositionFor(receiptDownloadName(key, meta.ContentType)))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// receiptDownloadName mirrors the store's naming rule so the served name never comes
// from the upload. It is duplicated here only because the header is the handler's job;
// the store's version is the one a test asserts.
func receiptDownloadName(key, contentType string) string {
	ext := ".bin"
	switch contentType {
	case store.ContentTypePDF:
		ext = ".pdf"
	case store.ContentTypeJPEG:
		ext = ".jpg"
	case store.ContentTypePNG:
		ext = ".png"
	case store.ContentTypeHEIC:
		ext = ".heic"
	case store.ContentTypeWebP:
		ext = ".webp"
	}
	if len(key) > 8 {
		key = key[:8]
	}
	return "receipt-" + key + ext
}

// ------------------------------------------------------------------ helpers

// renderExpenseFormError re-shows the form with a message that is not tied to a field.
//
// The bank-line context is re-established from the request, because losing it here was a
// real defect: after a refusal the re-shown form had no `match_transaction` field and a
// "Record the expense" label, so a retry recorded an UNMATCHED expense with no warning —
// the one-action promise of F7.6.2 silently degraded to a two-step that looked like one
// (docs/reviews/M10-expenses.md F3).
func (s *Server) renderExpenseFormError(w http.ResponseWriter, r *http.Request, id int64, form expenseForm, msg string) {
	model := expenseFormPage{
		page:          s.shell(r, "Record an expense"),
		IsEdit:        id > 0,
		ID:            id,
		Form:          form,
		Errors:        map[string]string{"form": msg},
		GSTRegistered: s.cfg.GSTRegistered,
		Categories:    store.ExpenseCategories(),
		Error:         msg,
	}
	s.restoreMatchContext(&model, form)
	s.fillExpenseForm(&model)
	s.renderPage(w, r, "expense_form.html", http.StatusUnprocessableEntity, model)
}

// restoreMatchContext re-attaches the "created from this bank line" facts to a re-shown
// form, so a refusal cannot quietly turn a one-action flow into a two-step one.
func (s *Server) restoreMatchContext(model *expenseFormPage, form expenseForm) {
	if form.MatchTransactionID <= 0 {
		return
	}
	model.MatchTransactionID = form.MatchTransactionID
	model.MatchAmount = form.MatchAmount
	model.MatchDate = form.MatchDate
	model.MatchDescription = form.MatchDescription
}

// renderExpenseStoreError maps a store refusal onto the right field, so a rejected form
// always says which input was wrong (the M8 review's F1 in a new place).
func (s *Server) renderExpenseStoreError(w http.ResponseWriter, r *http.Request, id int64, form expenseForm, err error) {
	var ve *store.ValidationError
	if errors.As(err, &ve) {
		model := expenseFormPage{
			page:          s.shell(r, "Record an expense"),
			IsEdit:        id > 0,
			ID:            id,
			Form:          form,
			Errors:        map[string]string{ve.Field: ve.Message},
			GSTRegistered: s.cfg.GSTRegistered,
			Categories:    store.ExpenseCategories(),
			Error:         ve.Message,
		}
		s.restoreMatchContext(&model, form)
		s.fillExpenseForm(&model)
		s.renderPage(w, r, "expense_form.html", http.StatusUnprocessableEntity, model)
		return
	}
	s.logger.ErrorContext(r.Context(), "save the expense", "err", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// categoryOptions builds the category select, including the free-text one.
func categoryOptions(selected string) []filterOption {
	out := []filterOption{{Value: "", Label: "All categories", Selected: selected == ""}}
	for _, c := range store.ExpenseCategories() {
		out = append(out, filterOption{Value: c, Label: c, Selected: c == selected})
	}
	return out
}

// urlQuery escapes a message for a query string.
func urlQuery(s string) string { return url.QueryEscape(s) }
