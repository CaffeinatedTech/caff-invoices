package web

// Bank statement screens (M9, F7): upload and import, the matching list, and the
// actions on a line.
//
// Four rules shape this file, and each one is a way an invoicing system gets a wrong
// number into the ledger or nags its owner about groceries:
//
//  1. **A failed parse writes nothing** (F7.3). The handler parses and verifies in
//     memory, and only calls the store when both pass. A refusal shows the problems the
//     parser found and keeps the uploaded file so it can be inspected — and offers an
//     explicit discard.
//  2. **The file is transient** (F7.9, ADR-011). A successful import deletes it in the
//     same request that committed the rows. Nothing here keeps a statement "for
//     convenience".
//  3. **This is matching, not reconciliation** (ADR-010). There is no unreconciled
//     count, no progress bar, no completion percentage, and no "statement is closed"
//     state anywhere on these screens. Business lines are surfaced to the top; the rest
//     are a list, not a task.
//  4. **A bulk classification is one POST** (F7.6.3), so marking twenty lines not
//     business is one commit and one keystroke's worth of interaction.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/banking"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// Statement upload limits. A statement is a few hundred kilobytes; 8 MiB is generous
// for a multi-page PDF. That bound covers bytes on the wire and *nothing else* — a
// decompression bomb is not blocked by it, because the deflate ratio, not the upload
// size, is the amplifier: measured in docs/reviews/M14-review.md P-F2, a 2.6 MB upload
// inflated to 1 GiB and cost 15.7 GB before the old bound fired. The work per document
// is bounded inside internal/banking instead: maxPageContentBytes refuses a page whose
// decoded content is larger than a statement page can hold (before the library inflates
// it), maxPageGlyphs and maxPageTextBytes bound what a page may produce, and maxPDFPages
// / maxParseTime bound the walk. `Pages /Count` is an uploader-chosen integer, so the
// page walk is driven by the real leaves — see docs/reviews/M9-statements.md F1.
const (
	maxStatementBytes = 8 << 20
)

// statementsPage is the upload/import screen.
type statementsPage struct {
	page
	Accounts   []accountOption
	Statements []statementRow
	Message    string
	Error      string
	// Problems is a refused parse's findings, shown verbatim so the owner can see
	// what did not add up rather than a generic failure.
	Problems []string
	// QuarantineID names the kept file after a refused import, so the discard action
	// has a target.
	QuarantineID string
	// CSVNeedsBalances, UploadedName and UploadedFmt describe the file being imported.
	//
	// ponytail: the template does not currently render them — the two balance fields are
	// always shown, marked "(CSV only)" — so they are carried rather than displayed. They
	// used to cost a *second parse of the upload*, because the only way to know the format
	// was to parse the file again; the format now comes from the parse that already
	// happened (see renderStatementConfirm), so they are free.
	CSVNeedsBalances bool
	UploadedName     string
	UploadedFmt      string
	// ConfirmedOpening / ConfirmedClosing echo the typed balances on a refusal.
	ConfirmedOpening string
	ConfirmedClosing string
	// SelectedAccount is the account the import targets.
	SelectedAccount int64
	// Quarantined is the list of kept files from refused imports.
	Quarantined []quarantineRow
}

// accountOption is one bank account in a select.
type accountOption struct {
	ID       int64
	Label    string
	Selected bool
}

// statementRow is one imported statement in the list.
type statementRow struct {
	ID             int64
	Account        string
	Period         string
	Format         string
	BalancesSource string
	RowCount       int
	Opening        string
	Closing        string
	ImportedAt     string
	FileGone       bool
}

// quarantineRow is a kept file from a refused import.
type quarantineRow struct {
	ID        string
	FileName  string
	CreatedAt string
	Problems  string
}

// handleStatements renders the upload screen and the imported statements.
func (s *Server) handleStatements(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accounts, err := store.ListBankAccounts(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "list bank accounts", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	summaries, err := store.ListStatementSummaries(ctx, s.st.DB(), 20)
	if err != nil {
		s.logger.ErrorContext(ctx, "list statements", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := statementsPage{
		page:     s.shell(r, "Bank statements"),
		Accounts: accountOptions(accounts, 0),
	}
	for _, sm := range summaries {
		model.Statements = append(model.Statements, statementRow{
			ID:             sm.ID,
			Account:        sm.AccountName,
			Period:         sm.PeriodStart.Format("2 Jan") + " – " + sm.PeriodEnd.Format("2 Jan 2006"),
			Format:         strings.ToUpper(string(sm.SourceFormat)),
			BalancesSource: balancesSourceLabel(sm.BalancesSource),
			RowCount:       sm.RowCount,
			Opening:        sm.Opening.Format(),
			Closing:        sm.Closing.Format(),
			ImportedAt:     sm.ImportedAt.In(time.Local).Format("2 Jan 2006 15:04"),
			FileGone:       sm.FileDeleted(),
		})
	}
	model.Quarantined = s.listQuarantine()

	switch r.URL.Query().Get("msg") {
	case "imported":
		model.Message = "Statement imported. The file has been deleted; the transactions are the record now."
	case "discarded":
		model.Message = "Kept file discarded."
	}
	if e := r.URL.Query().Get("err"); e != "" {
		model.Error = e
	}
	s.renderPage(w, r, "statements.html", http.StatusOK, model)
}

// handleStatementUpload accepts a file and either imports it or explains why not.
//
// The whole import is parsed, verified and written in this one request. That is
// deliberate: a two-step "upload then confirm" for a PDF would keep a personal
// financial document on disk for longer than it takes to read it, which is the opposite
// of F7.9. The CSV confirmation step is different — it is part of the same POST, with
// the balances typed on the form — so even the CSV never parks a file between requests.
func (s *Server) handleStatementUpload(w http.ResponseWriter, r *http.Request) {
	// The body is already capped by authMiddleware (maxRequestBody), which is the only
	// place the cap can work: the CSRF check reads the form before any handler runs.
	if err := r.ParseMultipartForm(maxStatementBytes); err != nil {
		s.renderStatementsError(w, r, "That upload could not be read. The file is probably larger than 8 MB.", nil)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll() // spooled temp files are never wanted
		}
	}()

	accountID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("account")), 10, 64)
	file, header, err := r.FormFile("statement")
	if err != nil {
		s.renderStatementsError(w, r, "Choose the statement file to import.", nil)
		return
	}
	defer file.Close()

	raw, err := readLimited(file, maxStatementBytes)
	if err != nil {
		s.renderStatementsError(w, r, "That file could not be read, or is larger than 8 MB.", nil)
		return
	}

	// Confirmed balances, for a CSV. They are parsed before the file so a typo in a
	// number is caught without parsing the file first.
	opts, confirmErr := confirmedBalances(r)
	if confirmErr != nil {
		s.renderStatementConfirm(w, r, "", header.Filename, accountID, confirmErr.Error())
		return
	}

	if accountID <= 0 {
		s.renderStatementConfirm(w, r, "", header.Filename, accountID, "Choose the account this statement belongs to.")
		return
	}

	st, err := banking.Parse(raw)
	if err != nil {
		s.renderStatementConfirm(w, r, "", header.Filename, accountID, err.Error())
		return
	}
	// A CSV must have the two confirmed numbers; a PDF must not be asked for them.
	if st.Format == banking.FormatCSV && !balancesProvided(r) {
		s.renderStatementConfirm(w, r, st.Format, header.Filename, accountID, "")
		return
	}

	if verr := st.Verify(opts); verr != nil {
		var ie *banking.IntegrityError
		if errors.As(verr, &ie) {
			s.quarantineAndExplain(w, r, raw, st.Format, header.Filename, accountID, ie)
			return
		}
		s.renderStatementConfirm(w, r, st.Format, header.Filename, accountID, verr.Error())
		return
	}

	// Verified. Build the rows, number their occurrences, and write them.
	rows := make([]store.BankTransactionInput, 0, len(st.Rows))
	for _, br := range st.Rows {
		rows = append(rows, store.BankTransactionInput{
			Seq:         br.Seq,
			Date:        br.Date,
			Description: br.Description,
			Amount:      br.Amount,
			Balance:     br.Balance,
			HasBalance:  br.HasBalance,
		})
	}
	rows = store.NumberOccurrences(rows)

	res, err := store.ImportStatement(r.Context(), s.st.DB(), store.StatementImport{
		BankAccountID:  accountID,
		Format:         st.Format,
		BalancesSource: st.BalancesSource,
		PeriodStart:    st.PeriodStart,
		PeriodEnd:      st.PeriodEnd,
		Opening:        st.Opening,
		Closing:        st.Closing,
		SourceFileName: header.Filename,
		Rows:           rows,
	})
	if err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			s.renderStatementConfirm(w, r, st.Format, header.Filename, accountID, ve.Message)
			return
		}
		s.logger.ErrorContext(r.Context(), "import statement", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// The rows are committed. Record the file as deleted; the file itself was never on
	// disk beyond the multipart spool, which RemoveAll cleared. The metadata is what
	// survives (ADR-011).
	if err := store.MarkStatementFileDeleted(r.Context(), s.st.DB(), res.StatementID); err != nil {
		// The import succeeded; a failure to annotate is logged, not surfaced as a failure
		// of the import.
		s.logger.WarnContext(r.Context(), "record statement file deletion", "statement", res.StatementID, "err", err)
	}
	if aerr := store.Audited(r.Context(), s.st.DB(), "statement", res.StatementID, "imported",
		fmt.Sprintf("%d rows, %d new", len(rows), res.Inserted)); aerr != nil {
		s.logger.WarnContext(r.Context(), "audit the statement import", "statement", res.StatementID, "err", aerr)
	}

	http.Redirect(w, r, "/statements?msg=imported", http.StatusSeeOther)
}

// quarantineAndExplain keeps the refused file and shows the findings.
//
// The file is written under an opaque, generated name — never the uploaded filename,
// which is attacker-controlled. It is kept only so the owner can inspect or retry the
// parse; the discard action removes it (F7.9).
func (s *Server) quarantineAndExplain(w http.ResponseWriter, r *http.Request, raw []byte, format banking.Format, fileName string, accountID int64, ie *banking.IntegrityError) {
	keepName, err := s.writeQuarantine(raw, fileName, ie)
	if err != nil {
		// A quarantine that cannot be written must not turn a parse refusal into a 500;
		// the problems are still shown, just without a retained file.
		s.logger.WarnContext(r.Context(), "keep a quarantined statement", "err", err)
	}

	model := s.statementConfirmModel(r, format, fileName, accountID, "")
	model.Error = "This statement was not imported: it did not prove itself complete."
	for _, p := range ie.Problems {
		model.Problems = append(model.Problems, p.Detail)
	}
	model.Problems = append(model.Problems,
		fmt.Sprintf("Nothing was written. %d transactions were read and all of them were discarded.", ie.Rows))
	model.QuarantineID = keepName
	s.renderPage(w, r, "statements.html", http.StatusUnprocessableEntity, model)
}

// writeQuarantine stores a refused statement and returns its opaque key.
func (s *Server) writeQuarantine(raw []byte, fileName string, ie *banking.IntegrityError) (string, error) {
	key, err := randomKey()
	if err != nil {
		return "", err
	}
	dir, err := s.quarantineDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, key+".bin")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return "", err
	}
	problems := make([]string, 0, len(ie.Problems))
	for _, p := range ie.Problems {
		problems = append(problems, p.Detail)
	}
	meta := quarantineMeta{
		Key:          key,
		OriginalName: filepath.Base(fileName),
		CreatedAt:    time.Now().UTC(),
		Problems:     strings.Join(problems, "\n"),
	}
	if err := writeQuarantineMeta(dir, meta); err != nil {
		// The bytes are there; a missing sidecar only costs the name in the list.
		return key, nil
	}
	return key, nil
}

// handleStatementDiscard removes a kept file.
func (s *Server) handleStatementDiscard(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	key := strings.TrimSpace(r.FormValue("key"))
	if !validQuarantineKey(key) {
		s.renderStatementsError(w, r, "That is not a kept file.", nil)
		return
	}
	dir, err := s.quarantineDir()
	if err != nil {
		s.logger.ErrorContext(r.Context(), "locate quarantine", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := discardQuarantine(dir, key); err != nil {
		s.logger.ErrorContext(r.Context(), "discard a kept file", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/statements?msg=discarded", http.StatusSeeOther)
}

// renderStatementConfirm re-renders the screen with a message, e.g. a missing
// confirmed balance or a chosen account.
//
// format is the format the parser detected, or "" when the file has not been parsed (or
// could not be): the screen then simply does not claim to know what it is. It is passed
// in rather than re-derived, because re-deriving it means parsing the upload a second
// time — on a refused document that doubles what a refusal costs, and before the content
// guard existed it doubled the leaked work too.
func (s *Server) renderStatementConfirm(w http.ResponseWriter, r *http.Request, format banking.Format, fileName string, accountID int64, errMsg string) {
	model := s.statementConfirmModel(r, format, fileName, accountID, errMsg)
	s.renderPage(w, r, "statements.html", http.StatusUnprocessableEntity, model)
}

// statementConfirmModel builds the screen with the state needed to finish a CSV import.
// It never parses the upload: see renderStatementConfirm.
func (s *Server) statementConfirmModel(r *http.Request, format banking.Format, fileName string, accountID int64, errMsg string) statementsPage {
	accounts, _ := store.ListBankAccounts(r.Context(), s.st.DB())
	model := statementsPage{
		page:            s.shell(r, "Bank statements"),
		Accounts:        accountOptions(accounts, accountID),
		SelectedAccount: accountID,
		UploadedName:    filepath.Base(fileName),
		UploadedFmt:     strings.ToUpper(string(format)),
		Error:           errMsg,
	}
	// Tell the form it is looking at a CSV so the two balance fields appear.
	model.CSVNeedsBalances = format == banking.FormatCSV
	return model
}

// renderStatementsError re-renders the screen with one error line.
func (s *Server) renderStatementsError(w http.ResponseWriter, r *http.Request, msg string, problems []string) {
	accounts, _ := store.ListBankAccounts(r.Context(), s.st.DB())
	model := statementsPage{
		page:     s.shell(r, "Bank statements"),
		Accounts: accountOptions(accounts, 0),
		Error:    msg,
		Problems: problems,
	}
	s.renderPage(w, r, "statements.html", http.StatusUnprocessableEntity, model)
}

// ------------------------------------------------------------- matching screen

// matchPage is the matching list (F7.6, F7.7). It is deliberately small.
type matchPage struct {
	page
	Accounts  []accountOption
	AccountID int64
	// Business surfaces the classified-as-business lines; the rest are below.
	Business []transactionRow
	// Others is every other line, in date order. It is a list, not a queue: the
	// template says so and nothing counts it as a task (ADR-010).
	Others  []transactionRow
	Message string
	Error   string
	// Filter is the classification filter: "", "yes", "no".
	Filter string
}

// transactionRow is one line as the matching screen shows it.
type transactionRow struct {
	ID          int64
	Date        string
	Description string
	Amount      string
	Credit      bool
	Business    string // "", "Business", "Not business"
	Matched     bool
	// Remaining is how much of the line is still unallocated. It is shown only on a
	// credit that can still be matched: it is information about one line, never a
	// countdown for the screen (ADR-010).
	Remaining string
	// Matches are the links already made on this line, each with its own small form so
	// a wrong match can be undone without leaving the screen.
	Matches []matchRow
	// Suggested is the best payment candidates for a credit line (F7.7).
	Suggested []suggestedRow
	// CanMatch is true for a credit that still has room for a payment.
	CanMatch bool
	// CanExpense is true for a debit: F7.6.2's one-action create-and-match.
	CanExpense bool
	// SuggestedAmount is the amount a match form pre-fills with: what is left of the line.
	SuggestedAmount string
	// NextLineID is the line the screen should put the keyboard on after this one is
	// matched: the next credit that still has room (Q2). Zero means there is none, and the
	// form omits the field rather than posting a zero the handler has to special-case.
	NextLineID int64
	// KeyboardTarget marks the one line whose amount field takes focus on load, so the
	// flow "type an amount, press Enter, advance" needs no mouse and no pointer. It is
	// rendered as `autofocus` on that line's amount input.
	KeyboardTarget bool
}

// matchRow is one existing link on a line, with the form that removes it.
type matchRow struct {
	ID          int64
	Amount      string
	Description string
	CanUnmatch  bool
}

// suggestedRow is one candidate payment.
type suggestedRow struct {
	PaymentID     int64
	InvoiceID     int64
	InvoiceNumber string
	CustomerName  string
	PaidOn        string
	Amount        string
	Exact         bool
}

// handleMatch renders the matching list.
func (s *Server) handleMatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	filter := q.Get("filter")

	accounts, err := store.ListBankAccounts(ctx, s.st.DB())
	if err != nil {
		s.logger.ErrorContext(ctx, "list bank accounts", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	accountID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("account")), 10, 64)

	opts := store.ListTransactionsOptions{AccountID: accountID}
	switch filter {
	case "yes", "no":
		opts.Business = filter
	}
	lines, err := store.ListBankTransactions(ctx, s.st.DB(), opts)
	if err != nil {
		s.logger.ErrorContext(ctx, "list bank transactions", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := matchPage{
		page:      s.shell(r, "Match statements"),
		Accounts:  accountOptions(accounts, accountID),
		AccountID: accountID,
		Filter:    filter,
	}
	for _, l := range lines {
		row := transactionRow{
			ID:          l.ID,
			Date:        l.Date.Format("2 Jan"),
			Description: l.Description,
			Amount:      l.Amount.FormatSigned(),
			Credit:      l.Amount.IsPositive(),
			Matched:     l.Matched,
		}
		switch {
		case l.Business == nil:
			row.Business = ""
		case *l.Business:
			row.Business = "Business"
		default:
			row.Business = "Not business"
		}
		// Business lines are surfaced to the top. A line that is *already matched* goes
		// with them regardless of classification: it is the one thing on this screen the
		// owner has already decided about, and its un-match form has to be reachable
		// (docs/reviews/M9-statements.md F4 — the handler existed with nothing to reach it).
		if row.Business == "Business" || (l.Business == nil && row.Credit) || l.Matched {
			model.Business = append(model.Business, row)
		} else {
			model.Others = append(model.Others, row)
		}
	}

	// Fill the per-line detail: matches already made, and — for a credit with room left —
	// the payments that could account for it (F7.7). The suggestion list is computed only
	// for the lines shown, and a failure to compute one line's suggestions is logged and
	// leaves that line usable rather than failing the screen.
	for i := range model.Business {
		s.fillLineDetail(ctx, &model.Business[i], model.CSRF)
	}
	for i := range model.Others {
		s.fillLineDetail(ctx, &model.Others[i], model.CSRF)
	}
	// Q2: wire each matchable line to the next one and pick the line that takes focus.
	// Business lines come first on the screen, so the walk follows the rendered order — a
	// "next" that points at a line further up would send the caret backwards, which is
	// worse than not moving it.
	//
	// ?focus=<id> is how a completed match hands the caret on: the previous line is now
	// done, so without it every match would send the owner back to the top of the list.
	focusID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("focus")), 10, 64)
	s.wireKeyboardMatching(&model, focusID)

	switch q.Get("msg") {
	case "business":
		model.Message = "Marked as business."
	case "not-business":
		model.Message = "Marked as not business. It will not be counted again."
	case "matched":
		model.Message = "The payment is matched to that line."
	case "unmatched":
		model.Message = "The match has been removed. The payment and the line both still exist."
	}
	if e := q.Get("err"); e != "" {
		model.Error = e
	}
	s.renderPage(w, r, "match.html", http.StatusOK, model)
}

// wireKeyboardMatching makes F7.7's/Q2's keyboard flow possible: each matchable line
// carries the id of the next one, and one line takes focus on load — the line named by
// focusID if it is still a candidate, otherwise the first one.
//
// The flow is "type an amount, press Enter, advance". Enter submits the form; the handler
// then redirects back to this screen with that line's successor focused, which is why the
// handler needs the `next` field rather than the screen needing to remember anything. No
// script is involved in the submit path, so it works with JavaScript off — Q1 — and the
// only client-side behaviour is a focus move, which is an enhancement.
//
// A line is a candidate when it can still be matched (a credit with room left). Lines that
// are done, or that are debits, are skipped: advancing onto a line with nothing to type
// would be a dead stop in the middle of a batch.
func (s *Server) wireKeyboardMatching(model *matchPage, focusID int64) {
	// Business lines render above the others, so the visual order is Business then Others.
	all := make([]*transactionRow, 0, len(model.Business)+len(model.Others))
	for i := range model.Business {
		all = append(all, &model.Business[i])
	}
	for i := range model.Others {
		all = append(all, &model.Others[i])
	}

	var candidates []*transactionRow
	for _, row := range all {
		if row.CanMatch {
			candidates = append(candidates, row)
		}
	}
	for i, row := range candidates {
		if i+1 < len(candidates) {
			row.NextLineID = candidates[i+1].ID
		}
	}
	// Prefer the requested line, but only if it is still a candidate: after a match it is
	// not, and focusing a line with nothing to type would be a dead stop.
	if focusID != 0 {
		for _, row := range candidates {
			if row.ID == focusID {
				row.KeyboardTarget = true
				return
			}
		}
	}
	if len(candidates) > 0 {
		candidates[0].KeyboardTarget = true
	}
}

// fillLineDetail adds the links and suggestions one line needs to be actionable.
//
// This is the F4 fix: the store functions were all written and tested, and nothing on
// any screen called them, so a match could be created only by a test and removed only by
// a URL nobody could reach. Each failure here is per-line and logged, so one unreadable
// suggestion query leaves the rest of the screen working.
func (s *Server) fillLineDetail(ctx context.Context, row *transactionRow, csrf string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	matches, err := store.MatchesForTransaction(ctx, s.st.DB(), row.ID)
	if err != nil {
		s.logger.WarnContext(ctx, "read a line's matches", "line", row.ID, "err", err)
		return
	}
	var allocated money.Cents
	for _, m := range matches {
		desc := m.ExpenseDesc
		if m.PaymentID > 0 {
			desc = "Invoice " + m.InvoiceNumber
			if m.CustomerName != "" {
				desc += " — " + m.CustomerName
			}
		}
		row.Matches = append(row.Matches, matchRow{
			ID: m.ID, Amount: m.Amount.Format(), Description: desc, CanUnmatch: true,
		})
		allocated = allocated.Add(m.Amount)
	}

	line, err := store.GetBankTransaction(ctx, s.st.DB(), row.ID)
	if err != nil {
		s.logger.WarnContext(ctx, "read a line's amount", "line", row.ID, "err", err)
		return
	}
	if line.Amount.IsNegative() {
		// A debit's only action is "create an expense" (F7.6.2), offered once and only
		// while nothing is linked yet. A second expense for one debit would double-count
		// the spending, and the store refuses the allocation anyway.
		row.CanExpense = len(matches) == 0
		return
	}
	remaining := line.Amount.Sub(allocated)
	if remaining.IsNegative() {
		remaining = 0
	}
	row.Remaining = remaining.Format()
	row.CanMatch = remaining.IsPositive()
	row.SuggestedAmount = remaining.Format()
	if !row.CanMatch {
		return
	}
	// F7.7: rank by amount, then date proximity; the reference is never required.
	candidates, err := store.PaymentMatchCandidates(ctx, s.st.DB(), row.ID, 5)
	if err != nil {
		// A validation error here means the line has no candidates to suggest, which is a
		// normal state, not a failure worth logging as one.
		var ve *store.ValidationError
		if !errors.As(err, &ve) {
			s.logger.WarnContext(ctx, "suggest payments for a line", "line", row.ID, "err", err)
		}
		return
	}
	for _, c := range candidates {
		row.Suggested = append(row.Suggested, suggestedRow{
			PaymentID:     c.ID,
			InvoiceID:     c.InvoiceID,
			InvoiceNumber: c.InvoiceNumber,
			CustomerName:  c.CustomerName,
			PaidOn:        c.PaidOn.Format("2 Jan 2006"),
			Amount:        c.Amount.Format(),
			Exact:         c.Amount == remaining,
		})
	}
}

// handleMatchPayment links a bank credit to an invoice payment (F7.6.1).
//
// The amount comes from the form and is re-validated by the store on both axes: it cannot
// exceed what is left of the line, and it cannot exceed what is left of the payment. The
// second check is F5 of the M9 review, and it is the reason this handler could not be
// wired before that fix landed.
func (s *Server) handleMatchPayment(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	lineID, ok := intFormValue(r, "line")
	if !ok {
		s.redirectMatch(w, r, "", "That is not a bank line.")
		return
	}
	paymentID, ok := intFormValue(r, "payment")
	if !ok {
		s.redirectMatch(w, r, "", "Choose a payment to match.")
		return
	}
	amount, err := formMoney(r, "amount")
	if err != nil {
		s.redirectMatch(w, r, "", err.Error())
		return
	}
	if err := store.MatchToPayment(r.Context(), s.st.DB(), lineID, paymentID, amount); err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			s.redirectMatch(w, r, "", ve.Message)
			return
		}
		s.logger.ErrorContext(r.Context(), "match a payment to a line", "line", lineID, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// Q2: carry on to the next line that still has room, so the flow is "type, Enter,
	// advance" rather than "type, Enter, find the next field with the mouse". The id comes
	// from the form the screen rendered; an absent or stale one simply lands on the top of
	// the list, which is a usable place to be.
	s.redirectMatchNext(w, r, "matched", "", r.FormValue("next"))
}

// handleMarkBusiness classifies selected lines in bulk (F7.6.3).
func (s *Server) handleMarkBusiness(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ids := formIDs(r.Form["lines"])
	// The classification is a closed list, and an absent value is a refusal rather than
	// "not business". The template always sends the button's value, so this is not
	// reachable from the UI — but defaulting a bulk action to its destructive direction is
	// one stray request away from clearing classifications the owner made deliberately
	// (docs/reviews/M9-statements.md N4).
	var business bool
	switch r.FormValue("business") {
	case "yes":
		business = true
	case "no":
		business = false
	default:
		s.redirectMatch(w, r, "", "Choose whether to mark the selected lines business or not business.")
		return
	}
	if len(ids) == 0 {
		s.redirectMatch(w, r, "", "Select at least one line first.")
		return
	}
	if _, err := store.SetBusiness(r.Context(), s.st.DB(), ids, business); err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			s.redirectMatch(w, r, "", ve.Message)
			return
		}
		s.logger.ErrorContext(r.Context(), "mark lines business", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	msg := "not-business"
	if business {
		msg = "business"
	}
	http.Redirect(w, r, "/statements/match?msg="+msg, http.StatusSeeOther)
}

// handleUnmatch removes a match link.
func (s *Server) handleUnmatch(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("match")), 10, 64)
	if err != nil || id <= 0 {
		s.redirectMatch(w, r, "", "That is not a match.")
		return
	}
	if err := store.Unmatch(r.Context(), s.st.DB(), id); err != nil {
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			s.redirectMatch(w, r, "", ve.Message)
			return
		}
		s.logger.ErrorContext(r.Context(), "remove a match", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/statements/match?msg=unmatched", http.StatusSeeOther)
}

// redirectMatch sends back to the matching list with an error, rather than a 500 for a
// recoverable input problem.
func (s *Server) redirectMatch(w http.ResponseWriter, r *http.Request, msg, errMsg string) {
	s.redirectMatchNext(w, r, msg, errMsg, "")
}

// redirectMatchNext is redirectMatch plus the line to focus on arrival (Q2).
func (s *Server) redirectMatchNext(w http.ResponseWriter, r *http.Request, msg, errMsg, focus string) {
	q := r.URL.Query()
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	if focus != "" {
		q.Set("focus", focus)
	}
	target := "/statements/match"
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// ----------------------------------------------------------------- helpers

// accountOptions builds the account select.
func accountOptions(accounts []store.BankAccount, selected int64) []accountOption {
	out := make([]accountOption, 0, len(accounts))
	for _, a := range accounts {
		label := a.Name
		if a.Institution != "" {
			label = a.Name + " (" + a.Institution + ")"
		}
		if a.Archived() {
			label += " — archived"
		}
		out = append(out, accountOption{ID: a.ID, Label: label, Selected: a.ID == selected})
	}
	return out
}

// balancesSourceLabel is what the list shows for F7.1a.
func balancesSourceLabel(src banking.BalancesSource) string {
	if src == banking.BalancesPrinted {
		return "Printed on the statement"
	}
	return "Confirmed by you"
}

// balancesProvided reports whether the CSV confirmation fields were posted at all.
func balancesProvided(r *http.Request) bool {
	return strings.TrimSpace(r.FormValue("opening")) != "" || strings.TrimSpace(r.FormValue("closing")) != ""
}

// confirmedBalances reads the two CSV confirmation amounts (F7.3a). It returns an error
// naming the field when a value is present and unreadable, and zero Options when neither
// is provided — the CSV import then asks for them rather than defaulting from the file.
func confirmedBalances(r *http.Request) (banking.Options, error) {
	var opts banking.Options
	openRaw := strings.TrimSpace(r.FormValue("opening"))
	closeRaw := strings.TrimSpace(r.FormValue("closing"))
	if openRaw == "" || closeRaw == "" {
		return opts, nil
	}
	opening, err := money.Parse(openRaw)
	if err != nil {
		return opts, fmt.Errorf("The opening balance is not an amount. Write it like 272.13.")
	}
	closing, err := money.Parse(closeRaw)
	if err != nil {
		return opts, fmt.Errorf("The closing balance is not an amount. Write it like 804.44.")
	}
	opts.ConfirmedOpening, opts.ConfirmedClosing = opening, closing
	return opts, nil
}

// formIDs parses a repeated form field of ids, dropping anything that is not a positive
// integer. A malformed id is not an error here: the store refuses a batch that contains
// one, and dropping it keeps a stray empty field from failing the whole action.
func formIDs(vals []string) []int64 {
	out := make([]int64, 0, len(vals))
	for _, v := range vals {
		if id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && id > 0 {
			out = append(out, id)
		}
	}
	return out
}

// readLimited reads a multipart file up to limit bytes, refusing a larger one rather
// than truncating it.
func readLimited(f multipart.File, limit int64) ([]byte, error) {
	buf := make([]byte, 0, 64<<10)
	chunk := make([]byte, 32<<10)
	var total int64
	for {
		n, err := f.Read(chunk)
		if n > 0 {
			total += int64(n)
			if total > limit {
				return nil, fmt.Errorf("banking: file exceeds %d bytes", limit)
			}
			buf = append(buf, chunk[:n]...)
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// randomKey returns a 16-byte hex key for a quarantine file.
func randomKey() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// intFormValue reads a positive integer form field.
func intFormValue(r *http.Request, field string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(r.FormValue(field)), 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// formMoney reads a money field, returning a message safe to show.
func formMoney(r *http.Request, field string) (money.Cents, error) {
	raw := strings.TrimSpace(r.FormValue(field))
	c, err := money.Parse(raw)
	if err != nil {
		return 0, errors.New("Enter the amount as dollars and cents, for example 129.95.")
	}
	return c, nil
}
