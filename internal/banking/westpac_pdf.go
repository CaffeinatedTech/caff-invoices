package banking

// Westpac AU eStatement PDF parsing (F7.1, F7.2, F7.3).
//
// This is a port of prototype/westpac_parser.py, which was proven against a real
// "Westpac Business One" eStatement. The rules that matter are in that prototype's
// docstring and in docs/research/bank-statement-parsing.md §6; the short version,
// because each one is a real failure a naive parser has:
//
//  1. **Glyph coordinates, not character offsets.** The font is not monospace, so
//     slicing rendered text by column position drifts. Coordinates are what the
//     bank drew.
//  2. **An amount belongs to a column only if its right edge sits on that column's
//     header right edge.** Money is right-aligned exactly. A description containing
//     "Usd 9.99" is then unclaimed, because 9.99's right edge is nowhere near a
//     money column's. This single rule defeats the decoys.
//  3. **The summary is labelled, not laid out.** Westpac prints
//     "Opening Balance $0.00" above the table, decorated with `$`/`+`/`-`. Parse by
//     label and take the last money token on the line.
//  4. **The table header may appear once, on page 1.** Never assume one per page,
//     but do accept one if present (pages 2-3 of the real document are boilerplate).
//  5. **Dated pseudo-rows are not transactions.**
//     "01/10/26  STATEMENT OPENING BALANCE  0.00" sits inside the table and must be
//     skipped, or the balance check fails by exactly the opening balance.
//  6. **Before the header, figures are not money.** An interest-rate table prints
//     "0.00 %" before any transaction header; any token scan must be gated on
//     having seen a header.
//  7. **An entry spans several lines, its money on the last, and may straddle a page
//     break.** A row with a date but no money opens an entry; a later row with money
//     closes it.
//
// The library is github.com/dslipak/pdf, a maintained stdlib-only fork of rsc.io/pdf.
// That is not a preference: rsc.io/pdf v0.1.1 *panics* on a real Westpac eStatement
// ("stream not present"), and javascript-free PDF parsing has no stdlib option — the
// justification AGENTS.md rule 11 asks for. Glyph widths are only available when the
// document carries a /Widths table, which every real statement does (measured; see
// internal/banking/pdfdoc.go).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dslipak/pdf"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// westpacPDF parses a Westpac AU eStatement.
type westpacPDF struct{}

func (westpacPDF) Institution() string { return "westpac" }
func (westpacPDF) Format() Format      { return FormatPDF }

// Matches recognises a PDF by its magic bytes. The layout itself is not checked
// here: the fingerprint is "a PDF", and the parse either finds the Westpac header
// and summary or reports that it cannot. That is deliberate — a fingerprint that
// demanded the header would reject a statement whose header moved, and the whole
// point of learning columns from the header is to survive that.
func (westpacPDF) Matches(raw []byte) bool { return looksLikePDF(raw) }

// westpacDateLayout is "01/10/26": day, month, two-digit year. The research file is
// explicit that this is NOT the Ubank "01 Oct 2026" format and that assuming one
// across institutions is a defect.
const westpacDateLayout = "02/01/06"

// summaryLabels are the labelled figures the summary block prints, lowercased. They
// are matched as a prefix of a row's text because the value sits on the same row
// (after a page-break the culprit row prints its value under its label).
var summaryLabels = []string{"opening balance", "total credits", "total debits", "closing balance"}

// Parse reads the PDF into a Statement.
//
// A parse error is a refusal, and untrusted bytes reach a third-party library, so
// every path that touches the document is behind a recover: dslipak pdf panics on
// an unsupported filter (`panic("unknown filter " + name)` in read.go), which
// would otherwise surface as a 500 from the request's panic middleware instead of
// the 422 "cannot be proven complete" the screen promises, and would take the
// goroutine with it (docs/reviews/M9-statements.md F2). Recovering here keeps the
// refusal vocabulary — an *IntegrityError with a problem code — the only way a bad
// document can come out.
func (westpacPDF) Parse(raw []byte) (st *Statement, err error) {
	defer func() {
		if r := recover(); r != nil {
			st, err = nil, unreadableRefusal()
		}
	}()
	doc, err := openPDF(raw)
	if err != nil {
		return nil, fmt.Errorf("banking: read the Westpac PDF: %w", err)
	}
	pages, err := doc.pages()
	if err != nil {
		// A page the parser refused on purpose already says which page and why; wrapping
		// it would bury the sentence the owner reads under "read the Westpac PDF text".
		var ie *IntegrityError
		if errors.As(err, &ie) {
			return nil, ie
		}
		return nil, fmt.Errorf("banking: read the Westpac PDF text: %w", err)
	}

	var (
		rows      []Row
		notes     []string
		summary   = map[string]money.Cents{}
		columns   moneyColumns
		inTable   bool
		entry     *openEntry
		account   string
		periodStr string
	)

	flush := func() {
		if entry == nil {
			return
		}
		// An entry that never found a money line is a parse problem, not a
		// transaction with a zero amount: say so and keep the text so the owner can
		// see which line confused the parser.
		notes = append(notes, fmt.Sprintf("An entry dated %s never got an amount and was skipped: %s",
			entry.date.Format("2 Jan 2006"), entry.description))
		entry = nil
	}

	for pageIdx, page := range pages {
		// A page that repeats the table header has its masthead above it: page number,
		// account name, the owner's name and address, BSB, statement period. Those are
		// furniture, not transactions, and must not be glued onto an entry that straddled
		// the page break. A page WITHOUT a header (the real statement prints it once)
		// keeps the sticky column geometry from page 1, so its rows are read normally and
		// only the recognised furniture patterns are dropped.
		headerIdx := -1
		for i, row := range page.rows {
			if _, ok := moneyColumnsFromRow(row); ok {
				headerIdx = i
				break
			}
		}
		for i, row := range page.rows {
			if pageIdx > 0 && headerIdx >= 0 && i < headerIdx {
				// Above the header on a continuation page: masthead furniture. On page 1
				// these rows are the summary and the account header, which have their own
				// matchers and must be read.
				continue
			}
			text := row.text()
			if strings.TrimSpace(text) == "" {
				continue
			}

			// The account/period header, which the owner sees on the import screen to
			// confirm the right statement. It is printed once but a second page may
			// repeat it; last one wins and they agree.
			if label, value, ok := headerField(text); ok {
				switch label {
				case "bsb", "account number":
					if account == "" {
						account = value
					}
				case "statement period":
					periodStr = value
				}
				// Keep scanning this row: the header line also carries other fields.
			}

			// A money header can appear on any page and re-defines the geometry. It must
			// NOT flush an open entry: the whole point of accepting a header per page is
			// that an entry can straddle a page break, and its money is printed under the
			// repeated header on the next page. Flushing here would lose exactly the rows
			// this layout rule exists to keep.
			if cols, ok := moneyColumnsFromRow(row); ok {
				columns, inTable = cols, true
				continue
			}

			// The summary block is labelled, not in columns, and must be read before any
			// money-token handling — it prints "$0.00" figures with decorations.
			if label, amount, ok := summaryRow(text); ok {
				summary[label] = amount
				continue
			}

			if !inTable || columns.tol == 0 {
				continue // marketing, interest rates, disclaimers
			}
			if pageFooterPattern(text) {
				continue
			}

			// A dated pseudo-row inside the table is not a transaction.
			if isDatedPseudoRow(text) {
				continue
			}

			date, hasDate := row.date()
			if hasDate && entry != nil {
				// A new dated row before the previous entry found its money: the previous
				// entry was a single-line entry that already got its money (the common
				// case), so there is nothing dangling. If it did not, the next row would
				// not have a date; flush handles the never-had-money case.
			}

			byColumn := columns.classify(row)
			desc := row.description(columns, hasDate)

			if hasDate && entry != nil && entry.hasAmount {
				// Single-line entry: it got its date and money on the same row, and the
				// previous entry is complete.
				entry = nil
			}

			if hasDate {
				if entry != nil {
					flush() // previous entry never closed; record that, then start fresh
				}
				entry = &openEntry{date: date, description: strings.TrimSpace(desc)}
			} else if entry == nil {
				// Text before any entry, or after the table's last entry: not a row.
				continue
			} else if d := strings.TrimSpace(desc); d != "" {
				entry.description = strings.TrimSpace(entry.description + " " + d)
			}

			if len(byColumn) == 0 {
				continue // this line carries description only; the money is on a later line
			}

			// The balance is the running total after this row, printed on the same line
			// as the amount. A line carrying only a balance is a parse problem.
			if bal, ok := byColumn["balance"]; ok {
				b, err := parseStatementMoney(bal)
				if err != nil {
					return nil, fmt.Errorf("banking: Westpac PDF: unreadable balance %q: %w", bal, err)
				}
				entry.balance, entry.hasBalance = b, true
			}
			amtWord, isCredit := byColumn["credit"], true
			if amtWord == "" {
				amtWord, isCredit = byColumn["debit"], false
			}
			if amtWord == "" {
				notes = append(notes, fmt.Sprintf("A money line for the entry dated %s carried only a balance.",
					entry.date.Format("2 Jan 2006")))
				continue
			}
			magnitude, err := parseStatementMoney(amtWord)
			if err != nil {
				return nil, fmt.Errorf("banking: Westpac PDF: unreadable amount %q: %w", amtWord, err)
			}
			if !isCredit {
				magnitude = magnitude.Neg()
			}
			entry.amount, entry.hasAmount = magnitude, true
			rows = append(rows, Row{
				Date:        entry.date,
				Description: entry.description,
				Amount:      entry.amount,
				Balance:     entry.balance,
				HasBalance:  entry.hasBalance,
			})
			entry = nil
		}
	}
	flush()

	if len(rows) == 0 {
		return nil, fmt.Errorf("banking: Westpac PDF: no transactions found; this does not look like a Westpac eStatement")
	}
	// Number the rows in document order before sorting, so a straddling entry keeps
	// its place.
	for i := range rows {
		rows[i].Seq = i + 1
	}
	sortRows(rows)

	st = &Statement{
		BalancesSource: BalancesPrinted,
		Rows:           rows,
		Notes:          notes,
		AccountLabel:   account,
	}
	st.PeriodStart, st.PeriodEnd = rows[0].Date, rows[len(rows)-1].Date
	if ps, pe, ok := parsePeriod(periodStr); ok {
		// The printed period is authoritative when present: it describes the billing
		// window, which can be wider than the dated rows (a period with no transactions
		// for a day). A CSV has none and falls back to the rows.
		st.PeriodStart, st.PeriodEnd = ps, pe
	}

	if v, ok := summary["opening balance"]; ok {
		st.Opening = v
	}
	if v, ok := summary["closing balance"]; ok {
		st.Closing = v
	}
	cr, hasCr := summary["total credits"]
	db, hasDb := summary["total debits"]
	if hasCr && hasDb {
		st.CreditsPrinted, st.DebitsPrinted, st.HasPrintedTotals = cr, db, true
	}
	return st, nil
}

// openEntry is a transaction being assembled across lines.
type openEntry struct {
	date        time.Time
	description string
	amount      money.Cents
	hasAmount   bool
	balance     money.Cents
	hasBalance  bool
}

// parseStatementMoney reads a statement money token: "1,234.56", "$0.00",
// "+ $100.00", "-$0.00", and a trailing currency mark that some PDFs append. The
// decoration is stripped, then internal/money does the one decimal parse in the app.
func parseStatementMoney(s string) (money.Cents, error) {
	// Statement tokens can carry a trailing non-breaking space or a glyph from the
	// bank's font that is not a digit; keep only characters that can be money.
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r == '.', r == ',', r == '$', r == '+', r == '-', r == ' ':
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return 0, fmt.Errorf("%q has no digits", s)
	}
	return money.Parse(cleaned)
}

// summaryRow matches a labelled summary line and returns its amount: the last money
// token on the row, with `$`/`+`/`-` decoration stripped. It returns ok only when a
// label was found AND a figure followed it.
func summaryRow(text string) (label string, amount money.Cents, ok bool) {
	lower := strings.ToLower(text)
	for _, want := range summaryLabels {
		idx := strings.Index(lower, want)
		if idx < 0 {
			continue
		}
		// A summary line is the label followed by money. Anything else (a sentence
		// mentioning "closing balance" in prose) has no trailing figure and is skipped.
		rest := text[idx+len(want):]
		tokens := moneyTokens(rest)
		if len(tokens) == 0 {
			continue
		}
		amt, err := parseStatementMoney(tokens[len(tokens)-1])
		if err != nil {
			continue
		}
		return want, amt, true
	}
	return "", 0, false
}

// moneyTokens returns the whitespace-separated tokens of s that could be money.
func moneyTokens(s string) []string {
	var out []string
	for _, f := range strings.Fields(s) {
		if looksMoney(f) {
			out = append(out, f)
		}
	}
	return out
}

// headerField recognises the account/period header lines, returning a normalised
// label and its value. It is how the import screen shows a human "which account is
// this", not a verification step.
func headerField(text string) (label, value string, ok bool) {
	compact := strings.Join(strings.Fields(text), " ")
	lower := strings.ToLower(compact)
	switch {
	case strings.Contains(lower, "statement period"):
		if i := strings.Index(lower, "statement period"); i >= 0 {
			return "statement period", strings.TrimSpace(compact[i+len("statement period"):]), true
		}
	case strings.Contains(lower, "bsb") && strings.Contains(lower, "account number"):
		// "BSB 032-0001   ACCOUNT NUMBER 123456   STATEMENT NUMBER 42"
		return "bsb", compact, true
	}
	return "", "", false
}

// pageFooterPattern matches the boilerplate rows that appear inside the table area
// on the real statement.
func pageFooterPattern(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "please check all entries") ||
		strings.HasPrefix(lower, "page ") ||
		strings.Contains(lower, "westpac banking corporation")
}

// isDatedPseudoRow reports a dated row whose description is a balance statement
// rather than a transaction: "01/10/26 STATEMENT OPENING BALANCE 0.00",
// "CLOSING BALANCE", or an opening balance.
func isDatedPseudoRow(text string) bool {
	// Strip a leading date if present, then look at the words.
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	rest := text
	if _, ok := parseWestpacDate(fields[0]); ok {
		rest = strings.TrimSpace(text[len(fields[0]):])
	}
	up := strings.ToUpper(rest)
	for _, pseudo := range []string{"STATEMENT OPENING BALANCE", "OPENING BALANCE", "CLOSING BALANCE"} {
		if strings.HasPrefix(up, pseudo) {
			return true
		}
	}
	return false
}

// parseWestpacDate reads a DD/MM/YY token. Two-digit years are 20YY, which is the
// only sane reading for a bank statement in this century; the prototype does the
// same.
func parseWestpacDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 8 || s[2] != '/' || s[5] != '/' {
		return time.Time{}, false
	}
	for i, r := range s {
		if i == 2 || i == 5 {
			continue
		}
		if r < '0' || r > '9' {
			return time.Time{}, false
		}
	}
	t, err := time.Parse(westpacDateLayout, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// parsePeriod reads "01 August 2026 to 31 August 2026".
func parsePeriod(s string) (start, end time.Time, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, time.Time{}, false
	}
	parts := strings.SplitN(strings.ToLower(s), " to ", 2)
	if len(parts) != 2 {
		return time.Time{}, time.Time{}, false
	}
	ps, err1 := time.Parse("02 January 2006", strings.TrimSpace(parts[0]))
	pe, err2 := time.Parse("02 January 2006", strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil {
		return time.Time{}, time.Time{}, false
	}
	return ps, pe, true
}

// bytesReader keeps the pdf package's io.ReaderAt contract satisfied from a byte
// slice without writing a temp file: a statement is transient (F7.9) and must not
// touch the disk to be read.
type bytesReadAt struct{ b []byte }

func (r bytesReadAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.b)) {
		return 0, fmt.Errorf("banking: read past the end of the document")
	}
	n := copy(p, r.b[off:])
	if n < len(p) {
		return n, fmt.Errorf("banking: short read at %d", off)
	}
	return n, nil
}

// openPDF opens an in-memory PDF. It is a thin seam so a test can assert the bytes
// are never written to disk.
func openPDF(raw []byte) (*pdfDocument, error) {
	r, err := pdf.NewReader(bytesReadAt{b: raw}, int64(len(raw)))
	if err != nil {
		return nil, err
	}
	return &pdfDocument{r: r}, nil
}

// pdfDocument wraps the library's reader.
type pdfDocument struct{ r *pdf.Reader }

// maxPDFPages bounds the page walk.
//
// `Pages /Count` is a number the *uploader* writes, and the library returns it
// verbatim (dslipak pdf v0.0.2, page.go:58) with no cross-check against `/Kids`.
// `pages()` therefore allocates and walks whatever that integer says: a measured
// 618-byte upload declaring `Count 1000` cost 4.1 s, and `Count 1000000` did not
// finish in 300 s — one authenticated POST pinning a goroutine for as long as the
// uploader likes. The 8 MiB upload cap bounds bytes, not work, so it cannot catch
// this (docs/reviews/M9-statements.md F1).
//
// 200 is far above any real statement (the Westpac eStatement is 3 pages) and far
// below a size that costs noticeable work.
const maxPDFPages = 200

// maxParseTime bounds the whole page walk. A real statement parses in well under 200 ms
// (measured: 40 pages / 800 rows in 131 ms for parse and geometry together), so five
// seconds is twenty-five times the slowest legitimate document and small enough that a
// wedged parse is a refusal the owner sees rather than a request that never returns.
const maxParseTime = 5 * time.Second

// maxPDFPageTreeDepth bounds the page-tree walk's recursion. A real document nests
// two levels (/Pages → /Page); ten is generous and makes an adversarial (or circular)
// tree terminate rather than recurse.
const maxPDFPageTreeDepth = 10

// pages returns every page's geometry-clustered rows, bounded in *time* as well as in
// size, and never by the /Count claim.
//
// The walk is driven by the number of real page leaves in the object tree (see
// pageLeaves), so neither the work nor the answer can be inflated by an uploader-written
// integer: `/Count` is returned verbatim by the library (dslipak pdf v0.0.2, page.go:58)
// with no cross-check against `/Kids`, and a measured 618-byte upload declaring
// `Count 1000000` did not finish in 300 s (docs/reviews/M9-statements.md F1).
//
// The time bound is defence in depth and it is deliberately the *last* of four lines. The
// first three are contentStreams in pdfdoc.go, and each refuses a shape before the library
// gets to inflate or interpret it: the structural shape of /Contents, the filter, and the
// stream's own bytes (does it decode, does it leave a delimiter open). That is what stops
// the endless /Contents loop in docs/reviews/M14-review.md P-F1, and it is a refusal rather
// than a timeout. This wrapper exists because a structural check can only refuse the shapes
// someone thought of, so a page walk that cannot outlive a bounded time is the difference
// between one wedged request and a wedged process.
//
// ponytail: the goroutine below cannot be cancelled — the library's lexer loop has no
// cancellation point and no way to be stopped from outside — so on a timeout it is
// abandoned and keeps consuming CPU until the process exits. The time bound makes the
// *handler* return; it does not kill the loop.
//
// This is a real, still-open residual, and the honest statement of it is: **every stream the
// library interprets is a leak point unless it passes the same checks**, one spinning
// goroutine per stream per attempt. Today that set is exactly two things — each page's
// /Contents (guarded by contentStreams) and each font's /ToUnicode (guarded by
// guardFontStreams) — and both go through pageStreamGuard.check, so a stream of either kind
// that truncates, fails its filter or leaves a delimiter open is refused in milliseconds.
// The list is written out in the comment above pageStreamGuard for that reason: round 1 of
// docs/reviews/M14-review.md found /Contents, round 2 found the font's /ToUnicode hanging an
// 801-byte upload for 5 s, and each time the note here had claimed the class was closed. It
// is not closed; it is enumerated. A future stream device — anything this library starts
// handing to Interpret, or any new call into it — must be added to that list and routed
// through the same check, or this residual grows again silently.
//
// Two narrower truths worth keeping: an inline image's data is not lexed as a content stream
// (page.readContent ignores `Do`), but the library *does* tokenise the payload bytes, so an
// unbalanced `(` or `<<` inside an image is a third way in and is refused by name
// (unreadableInlineImage) rather than left to the deadline. And closing this residual fully
// means not calling the library's Content() at all: see the ponytail note on
// unbalancedDelimiter for that path.
func (d *pdfDocument) pages() ([]pdfPage, error) {
	type walk struct {
		pages []pdfPage
		err   error
	}
	// Buffered so an abandoned goroutine can finish its send (if it ever does) without
	// blocking for ever on a reader that has gone away.
	done := make(chan walk, 1)
	go func() {
		// The recover has to live in this goroutine: Parse's own recover covers the
		// caller's stack, and a panic on this one would take the whole process down
		// instead of refusing the document.
		defer func() {
			if r := recover(); r != nil {
				done <- walk{err: unreadableRefusal()}
			}
		}()
		pages, err := d.readPages()
		done <- walk{pages: pages, err: err}
	}()
	timer := time.NewTimer(maxParseTime)
	defer timer.Stop()
	select {
	case w := <-done:
		return w.pages, w.err
	case <-timer.C:
		return nil, &IntegrityError{Institution: "westpac", Problems: []Problem{{
			Code:   ProblemUnreadable,
			Detail: fmt.Sprintf("This PDF could not be read within %s, so it was not imported. Parts of it may be malformed.", maxParseTime),
		}}}
	}
}

// readPages is the walk itself, run under pages's deadline.
func (d *pdfDocument) readPages() ([]pdfPage, error) {
	leaves, err := d.pageLeaves()
	if err != nil {
		return nil, err
	}
	if len(leaves) > maxPDFPages {
		return nil, fmt.Errorf("banking: the PDF has %d pages, which is more than a statement can have (%d)", len(leaves), maxPDFPages)
	}

	// One budget for the whole document, shared by every page's guard. A per-page allowance
	// is not a document allowance: 200 pages of legal streams added up to 165 MiB of decode
	// before this existed (see decodeBudget).
	budget := &decodeBudget{}
	out := make([]pdfPage, 0, len(leaves))
	for _, n := range leaves {
		page := d.r.Page(n)
		if page.V.IsNull() {
			return nil, fmt.Errorf("banking: page %d of the PDF could not be read", n)
		}
		rows, err := glyphRows(page, n, budget)
		if err != nil {
			return nil, err
		}
		out = append(out, pdfPage{number: n, rows: rows})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("banking: the PDF has no readable pages")
	}
	return out, nil
}

// unreadableRefusal is the single refusal for a document the PDF library could not read
// at all. It is used by Parse's recover and by the recover inside the page walk's
// goroutine, so both paths speak the same vocabulary.
func unreadableRefusal() *IntegrityError {
	return &IntegrityError{Institution: "westpac", Problems: []Problem{{
		Code:   ProblemUnreadable,
		Detail: "This PDF could not be read: part of it uses a format this parser does not support.",
	}}}
}

// pageLeaves walks the /Pages tree and returns the 1-based index of each real page.
//
// It refuses a tree that is deeper or wider than a statement could be, which stops a
// nested /Pages loop from being an unbounded walk: every node is visited once and the
// count is capped, so both the recursion and the result are bounded by maxPDFPages.
func (d *pdfDocument) pageLeaves() ([]int, error) {
	var (
		leaves []int
		walk   func(v pdf.Value, depth int) error
	)
	walk = func(v pdf.Value, depth int) error {
		if depth > maxPDFPageTreeDepth {
			return fmt.Errorf("banking: the PDF's page tree is nested more than %d levels deep", maxPDFPageTreeDepth)
		}
		switch v.Key("Type").Name() {
		case "Page":
			leaves = append(leaves, len(leaves)+1)
			if len(leaves) > maxPDFPages {
				return fmt.Errorf("banking: the PDF has more than %d pages", maxPDFPages)
			}
			return nil
		case "Pages", "":
			kids := v.Key("Kids")
			for i := 0; i < kids.Len(); i++ {
				if err := walk(kids.Index(i), depth+1); err != nil {
					return err
				}
			}
			return nil
		default:
			return fmt.Errorf("banking: the PDF's page tree contains a %q node, which is not a page", v.Key("Type").Name())
		}
	}

	root := d.r.Trailer().Key("Root")
	if root.Key("Pages").Kind() != pdf.Dict && root.Key("Pages").Kind() != pdf.Stream {
		return nil, fmt.Errorf("banking: the PDF has no page tree")
	}
	if err := walk(root.Key("Pages"), 0); err != nil {
		return nil, err
	}
	if len(leaves) == 0 {
		return nil, fmt.Errorf("banking: the PDF has no readable pages")
	}
	return leaves, nil
}
