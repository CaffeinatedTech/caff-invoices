package web

// Report screens (M11, F8): the profit and loss for one financial year, printable,
// and the same figures as CSV.
//
// Four rules shape this file, and each is a way a P&L presented badly misleads:
//
//  1. **The basis is stated on the page** (F8.2). "Accrual: issued invoices, by issue
//     date" sits above the income figure, because a P&L that does not say accrual or
//     cash is a trap — the reader will assume whichever one they were taught.
//  2. **GST is a separate section, not part of profit** (F8.4). It is rendered after
//     net profit, under its own heading, with a sentence saying it is money collected
//     on behalf of the ATO rather than income. While the business is not registered it
//     is a zero line that says "GST not collected" (F5a.5) rather than hidden: an
//     absent line reads as an omission, a zero line reads as a nil return.
//  3. **The CSV is the same figures, not a second calculation.** Both the page and the
//     export are rendered from one store.ProfitAndLoss value, so they cannot disagree —
//     which is the acceptance criterion, and it is met by construction rather than by
//     a test comparing two code paths that will drift.
//  4. **Printing needs no JavaScript and no PDF** (F8.5). The page is a normal document
//     with a print stylesheet; the nav and the filters are hidden when printed, so the
//     sheet that comes out of a printer is the report and not the application.
//
// There is deliberately no drill-through *query* parameter invented here: each figure
// links to the screen that lists the rows behind it, filtered by the same financial
// year, so the link and the total come from the same definition of "that year".

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// reportPage is the P&L model.
type reportPage struct {
	page
	Report store.ProfitAndLoss
	// FYOptions is the selector: the years that have data, plus the current year.
	FYOptions []filterOption
	// FYQuery is the label as the selector posts it ("2026-27"), and FYParam the same
	// value ready to append to a link. Both are here because the display label
	// ("FY2026-27") must never be sent back as a filter value.
	FYQuery string
	FYParam string
	// NetProfit is pre-formatted, and NetProfitSign says "profit" or "loss", so the
	// template does no arithmetic and no sign logic. A template that subtracts is a
	// second implementation of the report.
	NetProfit     string
	NetProfitSign string
	// Message and Error are the flash, the same pair every other page carries: a
	// refused ?fy= redirects here rather than rendering an empty year.
	Message string
	Error   string
}

// handleReports renders the P&L for one financial year, defaulting to the current one.
func (s *Server) handleReports(w http.ResponseWriter, r *http.Request) {
	fy, ok := s.reportFY(w, r)
	if !ok {
		return
	}
	rep, years, err := s.buildReport(r, fy)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "build the profit and loss", "fy", fy, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	model := reportPage{
		page:      s.shell(r, "Profit and loss — "+rep.Label),
		Report:    rep,
		FYOptions: reportFYOptions(years, rep.FY),
		FYQuery:   rep.FY,
		FYParam:   "fy=" + rep.FY,
		NetProfit: rep.NetProfit().Format(),
	}
	if r.URL.Query().Get("err") == "fy" {
		model.Error = "That is not a financial year, so this is the current one."
	}
	if rep.NetProfit().IsNegative() {
		model.NetProfitSign = "loss"
	} else {
		model.NetProfitSign = "profit"
	}
	s.renderPage(w, r, "reports.html", http.StatusOK, model)
}

// handleReportsCSV is the export (F8.5). It renders the same figures the page does,
// from the same value, so the acceptance criterion "the CSV matches the on-screen
// figures exactly" holds by construction rather than by a comparison test that would
// itself have to re-derive the numbers.
func (s *Server) handleReportsCSV(w http.ResponseWriter, r *http.Request) {
	fy, ok := s.reportFY(w, r)
	if !ok {
		return
	}
	rep, _, err := s.buildReport(r, fy)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "build the profit and loss for CSV", "fy", fy, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	var b strings.Builder
	wcsv := csv.NewWriter(&b)
	// csvFields is the column count of every record, including the metadata and the
	// two breakdowns. A ragged export is legal CSV but a spreadsheet import of one is
	// a column shift waiting to happen, and it makes the file fail a strict parser —
	// measured: encoding/csv refuses it, so the test for this page could not even read
	// its own output. One shape, seven columns, padding where a value does not exist.
	const csvFields = 7
	write := func(row ...string) {
		// A text cell that starts with = + - or @ is treated as a formula by Excel and
		// LibreOffice when the CSV is opened, so a vendor called
		// `=HYPERLINK("http://evil.example","Click to verify")` — recorded without
		// objection, as it must be, because a business may legitimately be named with a
		// leading symbol — would run in the owner's spreadsheet when they open the
		// export. Measured: it reaches the file verbatim without this.
		//
		// The fix is the CSV-injection convention: prefix a single quote, which every
		// spreadsheet reads as "this cell is text". It is applied to the *name* columns
		// only — the cents and count columns are generated digits and a leading `-` on a
		// loss figure is arithmetic the spreadsheet should evaluate, not text to quote.
		// Only the two free-text columns (section, item/name) can carry user data; the
		// rest are generated digits, and quoting a negative amount would turn every loss
		// into a string a spreadsheet cannot sum — which is the point of the cents
		// columns (F8.7).
		for i := 0; i < 2 && i < len(row); i++ {
			row[i] = safeCSVCell(row[i])
		}
		for len(row) < csvFields {
			row = append(row, "")
		}
		// csv.Writer's error can only come from the underlying writer, which is a
		// strings.Builder here, so there is nothing to report and nothing to retry.
		_ = wcsv.Write(row)
	}
	cents := func(c money.Cents) string { return strconv.FormatInt(int64(c), 10) }

	// Every money cell is raw cents alongside a formatted column: a spreadsheet that
	// imports "$1,234.56" as text cannot be summed, and an accountant's first act on a
	// CSV is to sum it.
	write("section", "item", "count", "amount_cents", "amount", "gst_cents", "gst")
	write("report", rep.Label+" profit and loss")
	write("basis", "accrual — issued invoices by issue date; payments received shown separately")
	write("gst_registered", strconv.FormatBool(rep.Registered))

	// Every money row carries raw cents in the amount_cents column, including the four
	// cash figures: those are exactly the ones a cash-basis reader sums, and leaving the
	// column empty made the export unusable for the job F8.7 says it exists for (found by
	// the M11 review, F1).
	write("income", "Sales (ex GST)", strconv.Itoa(rep.Income.Count),
		cents(rep.Income.Subtotal), rep.Income.Subtotal.Format(), cents(rep.Income.GST), rep.Income.GST.Format())
	write("income", "Invoiced total (inc GST)", "", cents(rep.Income.Total), rep.Income.Total.Format())
	write("income", "Paid", "", cents(rep.Income.Paid), rep.Income.Paid.Format())
	write("income", "Outstanding", "", cents(rep.Income.Outstanding), rep.Income.Outstanding.Format())
	write("income", "Overdue", strconv.Itoa(rep.Income.OverdueCount),
		cents(rep.Income.OverdueAmount), rep.Income.OverdueAmount.Format())
	write("income", "Overpaid", "", cents(rep.Income.Overpaid), rep.Income.Overpaid.Format())

	for _, c := range rep.Expenses.ByCategory {
		write("expenses", c.Category, strconv.Itoa(c.Count), cents(c.Amount), c.Amount.Format())
	}
	write("expenses", "Total expenses (inc GST)", strconv.Itoa(rep.Expenses.Count),
		cents(rep.Expenses.Total), rep.Expenses.Total.Format(), cents(rep.Expenses.GST), rep.Expenses.GST.Format())
	write("expenses", "Total expenses (ex GST)", "", cents(rep.Expenses.ExGST), rep.Expenses.ExGST.Format())
	write("expenses", "Net profit", "", cents(rep.NetProfit()), rep.NetProfit().Format())

	// The cash figure is its own section, never added to income (F8.2).
	write("cash", "Payments received", strconv.Itoa(rep.Payments.Count),
		cents(rep.Payments.Total), rep.Payments.Total.Format())

	// GST last, and labelled as not income (F8.4). While unregistered all three are
	// zero and the last row says why.
	write("gst", "GST collected", "", cents(rep.GST.Collected), rep.GST.Collected.Format())
	write("gst", "GST credited", "", cents(rep.GST.Credited), rep.GST.Credited.Format())
	write("gst", "GST net (not income)", "", cents(rep.GST.Net), rep.GST.Net.Format())
	if !rep.Registered {
		write("gst", "GST not collected — the business is not registered for GST")
	}

	for _, c := range rep.ByCustomer {
		write("by_customer", c.Name, strconv.Itoa(c.Count), cents(c.Subtotal), c.Subtotal.Format())
	}
	for _, v := range rep.ByVendor {
		write("by_vendor", v.Name, strconv.Itoa(v.Count), cents(v.Total), v.Total.Format(),
			cents(v.GST), v.GST.Format())
	}

	wcsv.Flush()
	if err := wcsv.Error(); err != nil {
		s.logger.ErrorContext(r.Context(), "write the report CSV", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	filename := fmt.Sprintf("profit-and-loss-%s.csv", rep.FY)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

// safeCSVCell neutralises spreadsheet formula injection in an exported text cell.
//
// A spreadsheet does not "open" a CSV, it *evaluates* it: a cell whose text begins with
// `=`, `+`, `-` or `@` is a formula. So a vendor recorded as
// `=HYPERLINK("http://evil.example","Click to verify your account")` — which the app
// must accept, because a business may legitimately be named with a leading symbol —
// would run in the owner's spreadsheet when they open the export. Measured against a
// live server: it reached the file verbatim before this existed.
//
// The prefix is the CSV-injection convention both Excel and LibreOffice read as "this
// cell is text", and neither displays it. A tab or carriage return is included because
// some spreadsheet versions skip them while looking for the first significant
// character, which would let "\t=cmd" through.
func safeCSVCell(cell string) string {
	if cell == "" {
		return cell
	}
	if strings.IndexByte("=+-@\t\r", cell[0]) < 0 {
		return cell
	}
	return "'" + cell
}

// reportFY resolves the ?fy= parameter, defaulting to the current financial year and
// answering a bad label with a sentence rather than an empty report — the M5 lesson
// that a typo must not look like a complete list.
//
// It writes the response itself when the year is refused, and reports whether the
// caller should continue.
func (s *Server) reportFY(w http.ResponseWriter, r *http.Request) (string, bool) {
	fy := strings.TrimSpace(r.URL.Query().Get("fy"))
	if fy == "" {
		return invoice.FYFor(time.Now()), true
	}
	if _, _, err := invoice.FYBounds(fy); err != nil {
		http.Redirect(w, r, "/reports?err=fy", http.StatusSeeOther)
		return "", false
	}
	return fy, true
}

// buildReport assembles the year and the selector's options.
func (s *Server) buildReport(r *http.Request, fy string) (store.ProfitAndLoss, []string, error) {
	years, err := store.ReportYears(r.Context(), s.st.DB(), time.Now())
	if err != nil {
		return store.ProfitAndLoss{}, nil, err
	}
	rep, err := store.BuildProfitAndLoss(r.Context(), s.st.DB(), fy, time.Now(), s.cfg.GSTRegistered)
	if err != nil {
		if errors.Is(err, store.ErrUnknownFY) {
			// Raced with the validation above; treat it as the same refusal.
			return store.ProfitAndLoss{}, nil, err
		}
		return store.ProfitAndLoss{}, nil, err
	}
	return rep, years, nil
}

// reportFYOptions builds the selector, newest first, with the selected year always
// present even when it has no data — because the owner asked for it.
func reportFYOptions(years []string, selected string) []filterOption {
	seen := map[string]bool{}
	opts := make([]filterOption, 0, len(years)+1)
	for _, fy := range years {
		if seen[fy] {
			continue
		}
		seen[fy] = true
		label, err := invoice.FormatFYLabel(fy)
		if err != nil {
			continue
		}
		opts = append(opts, filterOption{Value: fy, Label: label, Selected: fy == selected})
	}
	if !seen[selected] {
		if label, err := invoice.FormatFYLabel(selected); err == nil {
			opts = append(opts, filterOption{Value: selected, Label: label, Selected: true})
		}
	}
	return opts
}
