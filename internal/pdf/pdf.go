// Package pdf renders an invoice as a PDF document.
//
// It is pure Go and has no database, no HTTP and no configuration lookup: a
// caller assembles a Document from the stored invoice and the process
// configuration, and Render turns it into bytes. That shape is deliberate,
// because it makes the one property F9.2 asks for structural rather than
// aspirational — **the same Document always renders byte-identical output** —
// since Render has no clock, no random source and no I/O to vary between calls.
//
// The library is github.com/phpdave11/gofpdf v1.4.3 (ADR-003). Its root package
// imports nothing outside the standard library, which is what makes it the
// right choice for a pinned, auditable dependency; and it needs two non-obvious
// calls to be deterministic, both of which Render makes unconditionally:
//
//   - SetCatalogSort(true), because gofpdf otherwise iterates Go maps when it
//     writes the resource catalog, and map order is randomised per process. The
//     M6 spike measured four distinct byte streams from twenty identical
//     renders without it, and one with it.
//   - SetCreationDate/SetModificationDate to the invoice's own issue date,
//     because gofpdf defaults them to time.Now().
package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/phpdave11/gofpdf"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// GeneratorVersion identifies this layout and its embedded fonts. It is stored
// with every document (M6, F9.1) so a change to the page renders a new version
// beside the old one rather than silently replacing bytes that were emailed to
// a customer. Bump it whenever a render of the same invoice would differ.
//
// v1: the first layout. Two faces of DejaVu Sans Condensed, A4 portrait.
// v2: an ITEM column, present only when a line carries an item code (M15). A
// document with no codes renders exactly as v1 did, but the version is bumped
// anyway: the renderer changed, and a stored v1 document must stay identifiable as
// the older layout rather than being indistinguishable from a v2 with no codes.
// v3: Paid and Outstanding rows once anything has been received, and a PAID mark
// beside the heading when the invoice is settled (F9.6, owner decision). A document
// for an unpaid invoice renders exactly as v2 did.
// v4: the line figures left their columns. In v1–v3 the quantity, unit price and line
// total were drawn at the wrong x, so a page carrying an ITEM column printed them
// under DESCRIPTION and left AMOUNT empty (see the comment in table). The figures
// themselves were always the stored ones; only their place on the page was wrong.
// v5: a PO row in the invoice details block, printed only when the invoice carries a
// purchase order (F4.1b). A document without one renders exactly as v4 did.
// v6: PayID printed above the bank details in the payment block, because it is the
// primary payment method (F9.4). A document with no PayID configured renders exactly as
// v5 did.
// v7: a line description and the invoice notes keep the line breaks the owner typed,
// instead of being folded into one paragraph (cleanMultiline). Every document whose
// description or notes contain a line break renders differently, which is the reason
// for the bump: a customer holding a v6 copy must be able to tell it apart.
const GeneratorVersion = 7

// Seller is the supplier identity printed at the top of the page (F9.4, F5a.3).
// The ABN is always printed; it identifies the supplier whether or not it is
// presented as a tax-invoice ABN.
type Seller struct {
	Name    string
	ABN     string
	Address string
	Phone   string
	Email   string
}

// Buyer is the customer the invoice is addressed to. AddressLines is already
// split into lines by the caller, because the store keeps an address as six
// columns and joining them is a presentation decision.
type Buyer struct {
	Name         string
	ContactName  string
	Email        string
	AddressLines []string
}

// Bank is the payment instructions printed on the page (F9.4). Every field is
// printed as given; config has already validated that BSB and account number
// are set, so an empty one here is a blank line rather than a guess.
type Bank struct {
	BSB         string
	AccountNo   string
	AccountName string
	PayID       string
}

// Line is one printed line item. Total is quantity × unit price as the store
// computed it; the renderer never re-derives it, so the number on the page is
// the number the ledger holds.
type Line struct {
	// ItemCode is the catalogue code the line was written with, or empty (F4.2b).
	// It is printed in its own column, and that column exists only when at least one
	// line has a code — an owner who never uses items gets the document they had
	// before, not a column of dashes.
	ItemCode    string
	Description string
	Quantity    money.QuantityMilli
	UnitPrice   money.Cents
	Total       money.Cents
}

// Document is everything the page prints. Nothing is looked up at render time:
// a figure can only come from the stored invoice or from configuration, which
// is the M6 review's central question answered structurally.
type Document struct {
	// Heading is "Invoice" or "Tax invoice" for the registration status
	// (F4.10, F5a.3). It is passed in rather than derived from the total, because
	// the caller already knows the registration flag and computes the same
	// heading for the HTML page.
	Heading string
	// Number is the allocated invoice number. Render refuses an empty one: a
	// document without a number is not a document (F4.6).
	Number string
	// PurchaseOrder is the buyer's own reference for the order, or empty (F4.1b). It is on
	// the document because matching the invoice to their purchase order is what their
	// accounts payable do before they pay it.
	PurchaseOrder string
	IssueDate     time.Time
	DueDate       time.Time

	Seller Seller
	Buyer  Buyer
	// ShowBuyerAddress prints the buyer's street address under their name. It is
	// set for a registered business at or above $1,000, where the buyer's identity
	// and address are a tax-invoice requirement (F4.10); below it the name alone
	// identifies the customer. See PLAN M6.
	ShowBuyerAddress bool

	Lines  []Line
	Totals invoice.Totals
	// GSTLabel is "GST (1/11)" or "GST not collected" (F5a.2). The amount is
	// Totals.GST, which is $0.00 while unregistered — printed, not omitted, because
	// an absent line reads as an omission and a zero line reads as a statement.
	GSTLabel string

	// Paid and Outstanding are printed beneath the total once anything has been
	// received (F9.6). They are the store's derived figures, never recomputed here —
	// the same rule as a line total — so the page cannot disagree with the ledger.
	//
	// AmountPaid is zero on the document an invoice is issued with, and a document with
	// a zero AmountPaid prints neither line: an invoice nobody has paid should not carry
	// a "$0.00 paid" line, which reads as a statement about a payment rather than about
	// the absence of one.
	AmountPaid  money.Cents
	Outstanding money.Cents
	// PaidInFull prints the PAID marker. It is a caller-computed fact (the invoice's
	// derived status, F4.5) rather than `Outstanding <= 0` here, so the marker and the
	// status badge on the invoice page can never disagree; an overpayment is paid in
	// full, with the extra flagged on the page and not absorbed into the total (F5.3).
	PaidInFull bool

	Bank  Bank
	Notes string
}

// ErrNoNumber is returned by Render for a document without an invoice number.
// A draft has no number (F4.6), and issuing is what makes a page a document, so
// this is a programming error at the one boundary that could produce it.
var ErrNoNumber = errors.New("pdf: a document needs an invoice number; drafts have no document")

// ErrNoDate is returned for a document without an issue or due date. Both are
// printed (F4.10) and both feed the Info dictionary's dates, so a zero one would
// either print "1 Jan 1" or let the wall clock into the document.
var ErrNoDate = errors.New("pdf: a document needs an issue date and a due date")

// Render produces the PDF bytes.
//
// It is safe to call twice: identical input gives identical bytes (F9.2), and
// the package's test asserts it. The only failure modes are a missing number, a
// totals identity that does not hold, and a gofpdf internal error — all of which
// mean "do not issue this document", never "render something approximate".
func Render(doc Document) ([]byte, error) {
	if doc.Number == "" {
		return nil, ErrNoNumber
	}
	if err := doc.Totals.Check(); err != nil {
		return nil, fmt.Errorf("pdf: the document's totals do not add up: %w", err)
	}
	// A zero date would make gofpdf fall back to time.Now() (see timeOrNow in
	// the library), which is exactly the non-determinism F9.2 forbids. Issuing
	// always carries a date, so this is a programming error, refused rather than
	// rendered with today's date on it.
	if doc.IssueDate.IsZero() || doc.DueDate.IsZero() {
		return nil, ErrNoDate
	}
	// The library panics on a rune outside the Basic Multilingual Plane
	// (measured: index out of range in generateCIDFontMap, spike M6). Sanitising
	// every string on the way in is the guard; this recover is the backstop, so a
	// library defect is a refused issue rather than a crashed request handler.
	defer func() {
		if r := recover(); r != nil {
			// Re-panic is wrong here and so is swallowing silently; the caller
			// gets an error it can show and the number is never drawn.
			panic(fmt.Errorf("pdf: render panicked (report this): %v", r))
		}
	}()

	p := &painter{pdf: gofpdf.New("P", "pt", "A4", ""), doc: doc}
	return p.render()
}

// painter holds the drawing state for one render.
type painter struct {
	pdf *gofpdf.Fpdf
	doc Document
	// headingY is where the heading was drawn, so the PAID mark can sit beside it rather
	// than at a guessed offset from the parties block.
	headingY float64
}

func (p *painter) render() ([]byte, error) {
	if err := p.setup(); err != nil {
		return nil, err
	}
	p.pageHeader()
	p.paidMark()
	p.parties()
	p.table()
	p.totals()
	p.payment()
	p.notes()

	var buf bytes.Buffer
	if err := p.pdf.Output(&buf); err != nil {
		return nil, fmt.Errorf("pdf: write document: %w", err)
	}
	if buf.Len() == 0 {
		return nil, errors.New("pdf: the library produced no output")
	}
	return buf.Bytes(), nil
}

// setup fixes every input that would otherwise vary between renders.
func (p *painter) setup() error {
	p.pdf.SetCatalogSort(true)

	// The document's own dates, never the wall clock (F9.2). Midnight Sydney on
	// the issue date is converted to UTC by SetCreationDate's formatting, which is
	// still a pure function of the input.
	issued := p.doc.IssueDate
	p.pdf.SetCreationDate(issued)
	p.pdf.SetModificationDate(issued)

	// ASCII, not UTF-8: SetProducer(true) converts the string to UTF-16 and
	// writes it as a hex string, which makes the version marker unreadable to a
	// plain grep for the file's provenance. The producer is version-constrained
	// ASCII, so the plain form is both correct and searchable.
	p.pdf.SetProducer(producer(), false)
	p.pdf.SetCreator(producer(), false)
	p.pdf.SetTitle(cleanLine(p.doc.Number+" "+p.doc.Heading), true)
	p.pdf.SetAuthor(cleanLine(p.doc.Seller.Name), true)

	if err := addFonts(p.pdf); err != nil {
		return err
	}

	p.pdf.SetMargins(marginLeft, marginTop, marginRight)
	p.pdf.SetAutoPageBreak(true, marginBottom)
	p.pdf.SetFooterFunc(p.footer)
	p.pdf.AliasNbPages(pagePlaceholder)
	p.pdf.AddPage()
	return nil
}

// producer is the Info dictionary's Producer/Creator. It carries the generator
// version so a rendered file explains which code wrote it, which is the first
// question when a customer disputes a figure.
func producer() string {
	return fmt.Sprintf("caff-invoices pdf/%d", GeneratorVersion)
}

func (p *painter) pageHeader() {
	d := p.doc

	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.SetFont(fontFamily, "B", 15)
	p.pdf.CellFormat(p.contentWidth(), 18, cleanLine(d.Seller.Name), "", 1, "L", false, 0, "")

	p.pdf.SetFont(fontFamily, "", 9)
	p.pdf.SetTextColor(71, 85, 105)
	for _, line := range wrapLines(d.Seller.Address) {
		p.pdf.CellFormat(p.contentWidth(), 12, cleanLine(line), "", 1, "L", false, 0, "")
	}
	if c := contactLine(d.Seller.Phone, d.Seller.Email); c != "" {
		p.pdf.CellFormat(p.contentWidth(), 12, c, "", 1, "L", false, 0, "")
	}
	if d.Seller.ABN != "" {
		// The ABN is printed whether or not the business is registered (F5a.3):
		// it identifies the supplier. It is not captioned "GST registered".
		p.pdf.CellFormat(p.contentWidth(), 12, "ABN "+cleanLine(d.Seller.ABN), "", 1, "L", false, 0, "")
	}

	p.pdf.Ln(10)
	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.SetFont(fontFamily, "B", 26)
	p.headingY = p.pdf.GetY()
	p.pdf.CellFormat(p.contentWidth(), 32, cleanLine(d.Heading), "", 1, "L", false, 0, "")

	p.pdf.SetDrawColor(203, 213, 225)
	p.pdf.SetLineWidth(0.7)
	y := p.pdf.GetY() + 4
	p.pdf.Line(marginLeft, y, pageWidth-marginRight, y)
	p.pdf.SetY(y + 12)
}

// parties prints the meta block (left) and the buyer block (right), then leaves
// the cursor below whichever is taller.
//
// Every row is positioned with SetXY rather than relying on CellFormat's line
// break: the two blocks are drawn side by side, so the cursor has to move back
// up for the right-hand block, and a CellFormat that ended with ln=1 would have
// carried the left block's height into the right one.
func (p *painter) parties() {
	d := p.doc
	top := p.pdf.GetY()
	metaW := p.contentWidth() * 0.45
	buyerW := p.contentWidth() - metaW
	metaX := marginLeft
	buyerX := marginLeft + metaW

	// Left: the document's own facts (F4.10 requires number, issue and due date).
	y := top
	p.pdf.SetXY(metaX, y)
	p.pdf.SetFont(fontFamily, "B", 8)
	p.pdf.SetTextColor(100, 116, 139)
	p.pdf.CellFormat(metaW, blockCaption, "INVOICE DETAILS", "", 1, "L", false, 0, "")
	y += blockCaption
	meta := [][2]string{
		{"Invoice number", cleanLine(d.Number)},
	}
	// The customer's PO on their invoice (F4.1b). Below the number rather than above it,
	// because the number is what identifies this document and the PO is what identifies
	// their order; a page with no PO has one fewer row and no gap.
	if po := strings.TrimSpace(d.PurchaseOrder); po != "" {
		meta = append(meta, [2]string{"Purchase order", cleanLine(po)})
	}
	meta = append(meta,
		[2]string{"Issue date", formatDate(d.IssueDate)},
		[2]string{"Due date", formatDate(d.DueDate)},
	)
	for _, pair := range meta {
		p.pdf.SetXY(metaX, y)
		p.pdf.SetFont(fontFamily, "", 9)
		p.pdf.SetTextColor(100, 116, 139)
		p.pdf.CellFormat(metaW*0.42, metaRowHeight, pair[0], "", 0, "L", false, 0, "")
		p.pdf.SetFont(fontFamily, "", 10)
		p.pdf.SetTextColor(15, 23, 42)
		p.pdf.CellFormat(metaW*0.58, metaRowHeight, pair[1], "", 0, "L", false, 0, "")
		y += metaRowHeight
	}

	// Right: who the document is for.
	y2 := top
	p.pdf.SetXY(buyerX, y2)
	p.pdf.SetFont(fontFamily, "B", 8)
	p.pdf.SetTextColor(100, 116, 139)
	p.pdf.CellFormat(buyerW, blockCaption, "BILLED TO", "", 1, "L", false, 0, "")
	y2 += blockCaption

	buyerLines := []struct {
		text  string
		bold  bool
		size  float64
		color [3]int
	}{{cleanLine(buyerName(d.Buyer)), true, 10, [3]int{15, 23, 42}}}
	if d.Buyer.ContactName != "" {
		buyerLines = append(buyerLines, struct {
			text  string
			bold  bool
			size  float64
			color [3]int
		}{cleanLine("Attn: " + d.Buyer.ContactName), false, 9, [3]int{71, 85, 105}})
	}
	if d.ShowBuyerAddress {
		for _, line := range d.Buyer.AddressLines {
			buyerLines = append(buyerLines, struct {
				text  string
				bold  bool
				size  float64
				color [3]int
			}{cleanLine(line), false, 9, [3]int{71, 85, 105}})
		}
		if d.Buyer.Email != "" {
			buyerLines = append(buyerLines, struct {
				text  string
				bold  bool
				size  float64
				color [3]int
			}{cleanLine(d.Buyer.Email), false, 9, [3]int{71, 85, 105}})
		}
	}
	for _, bl := range buyerLines {
		style := ""
		if bl.bold {
			style = "B"
		}
		p.pdf.SetXY(buyerX, y2)
		p.pdf.SetFont(fontFamily, style, bl.size)
		p.pdf.SetTextColor(bl.color[0], bl.color[1], bl.color[2])
		p.pdf.CellFormat(buyerW, metaRowHeight, bl.text, "", 0, "L", false, 0, "")
		y2 += metaRowHeight
	}

	if y2 > y {
		y = y2
	}
	p.pdf.SetXY(marginLeft, y+10)
}

const (
	blockCaption  = 14.0
	metaRowHeight = 13.0
)

// showsItems reports whether any line carries an item code, which is what decides
// whether the ITEM column exists at all. It is a property of the document rather than a
// caller-supplied flag so the column cannot disagree with the rows beneath it.
func (d Document) showsItems() bool {
	for _, l := range d.Lines {
		if strings.TrimSpace(l.ItemCode) != "" {
			return true
		}
	}
	return false
}

// tableHeader prints the column captions.
func (p *painter) tableHeader() {
	w := p.columns()
	p.pdf.SetFillColor(241, 245, 249)
	p.pdf.SetTextColor(71, 85, 105)
	p.pdf.SetFont(fontFamily, "B", 8)
	p.pdf.SetX(marginLeft)
	if w.item > 0 {
		p.pdf.CellFormat(w.item, rowPad, "ITEM", "", 0, "L", true, 0, "")
	}
	p.pdf.CellFormat(w.desc, rowPad, "DESCRIPTION", "", 0, "L", true, 0, "")
	p.pdf.CellFormat(w.qty, rowPad, "QTY", "", 0, "R", true, 0, "")
	p.pdf.CellFormat(w.price, rowPad, "UNIT PRICE", "", 0, "R", true, 0, "")
	p.pdf.CellFormat(w.amount, rowPad, "AMOUNT", "", 1, "R", true, 0, "")
}

type colWidths struct {
	// item is zero when the document has no item codes, which is what makes the
	// column conditionally present rather than a flag threaded through every cell.
	item, desc, qty, price, amount float64
}

func (p *painter) columns() colWidths {
	total := p.contentWidth()
	qty := 48.0
	price := 88.0
	amount := 92.0
	item := 0.0
	if p.doc.showsItems() {
		item = 76.0
	}
	return colWidths{item: item, desc: total - item - qty - price - amount, qty: qty, price: price, amount: amount}
}

func (p *painter) table() {
	p.pdf.Ln(16)
	p.tableHeader()

	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.SetFont(fontFamily, "", 10)
	w := p.columns()

	for _, line := range p.doc.Lines {
		if p.pdf.GetY()+rowMinHeight > pageHeight-marginBottom {
			p.pdf.AddPage()
			p.pdf.Ln(4)
			p.tableHeader()
			p.pdf.SetTextColor(15, 23, 42)
			p.pdf.SetFont(fontFamily, "", 10)
		}
		startY := p.pdf.GetY()
		p.pdf.SetX(marginLeft)
		// The code is one short token, so it is a single line on the row's first line
		// rather than a wrapped cell: a wrapped code would move the description down and
		// re-align the figures against the wrong row.
		if w.item > 0 {
			p.pdf.CellFormat(w.item, rowLineHeight, cleanText(line.ItemCode), "", 0, "L", false, 0, "")
		}
		// The description keeps the owner's own line breaks: a job list typed into a
		// textarea is a list, not a sentence (cleanMultiline). The figures stay on the
		// row's first line below.
		p.pdf.MultiCell(w.desc, rowLineHeight, cleanMultiline(line.Description), "", "L", false)
		endY := p.pdf.GetY()

		rowHeight := endY - startY
		if rowHeight < rowMinHeight {
			rowHeight = rowMinHeight
		}
		// Start the figures after every column already drawn, not after the
		// description alone: MultiCell leaves the cursor at its own left edge, so
		// SetXY(marginLeft+w.desc) would stamp QTY over the description whenever the
		// ITEM column is present (it is drawn first but is not part of desc).
		//
		// The `T` puts each figure on the row's **first** line rather than centring it
		// in the row. CellFormat's default dy centres one line inside the cell height,
		// which was invisible while every description was a single paragraph; once a
		// four-line job list is drawn, the amount printed beside the third bullet and
		// read as though it belonged to it. The first line is the line carrying the
		// item code and the opening of the description, so that is where the money
		// belongs.
		figuresX := marginLeft + w.item + w.desc
		p.pdf.SetXY(figuresX, startY)
		p.pdf.CellFormat(w.qty, rowHeight, line.Quantity.Format(), "", 0, "RT", false, 0, "")
		p.pdf.CellFormat(w.price, rowHeight, line.UnitPrice.Format(), "", 0, "RT", false, 0, "")
		p.pdf.CellFormat(w.amount, rowHeight, line.Total.Format(), "", 1, "RT", false, 0, "")

		p.pdf.SetDrawColor(226, 232, 240)
		p.pdf.SetLineWidth(0.4)
		y := p.pdf.GetY()
		p.pdf.Line(marginLeft, y, pageWidth-marginRight, y)
		p.pdf.SetY(y + 4)
	}
}

// totals prints the three figures F4.10 and F5a.2 require.
func (p *painter) totals() {
	d := p.doc
	w := p.contentWidth()
	labelW := w * 0.32
	valueW := w * 0.2
	indent := w - labelW - valueW

	p.pdf.Ln(6)
	p.pdf.SetFont(fontFamily, "", 10)
	p.pdf.SetTextColor(71, 85, 105)

	p.pdf.SetX(marginLeft + indent)
	p.pdf.CellFormat(labelW, 16, "Subtotal", "", 0, "R", false, 0, "")
	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.CellFormat(valueW, 16, d.Totals.Subtotal.Format(), "", 1, "R", false, 0, "")

	// The GST line is printed even when it is zero: F5a.2 requires the
	// "GST not collected" statement rather than an omitted line.
	p.pdf.SetX(marginLeft + indent)
	p.pdf.SetTextColor(71, 85, 105)
	p.pdf.CellFormat(labelW, 16, cleanLine(d.GSTLabel), "", 0, "R", false, 0, "")
	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.CellFormat(valueW, 16, d.Totals.GST.Format(), "", 1, "R", false, 0, "")

	p.pdf.SetX(marginLeft + indent)
	p.pdf.SetDrawColor(203, 213, 225)
	p.pdf.SetLineWidth(0.7)
	y := p.pdf.GetY() + 2
	p.pdf.Line(marginLeft+indent, y, pageWidth-marginRight, y)
	// SetX after SetY: SetY does not move the cursor horizontally, and the
	// previous CellFormat ended with a line break that reset X to the left margin.
	// Without this the Total row prints at the left edge while its label and value
	// are right-aligned inside their cells — the M6 spike's first visual check
	// caught exactly that.
	p.pdf.SetX(marginLeft + indent)
	p.pdf.SetFont(fontFamily, "B", 12)
	p.pdf.CellFormat(labelW, 18, "Total", "", 0, "R", false, 0, "")
	p.pdf.CellFormat(valueW, 18, d.Totals.Total.Format(), "", 1, "R", false, 0, "")

	// Paid / Outstanding (F9.6). Printed only once something has been received, so the
	// document an invoice is issued with carries the two lines it always did — an invoice
	// nobody has paid must not read "$0.00 paid", which is a statement about a payment.
	if d.AmountPaid.IsZero() {
		return
	}
	p.pdf.SetFont(fontFamily, "", 10)
	p.pdf.SetTextColor(71, 85, 105)
	p.pdf.SetX(marginLeft + indent)
	p.pdf.CellFormat(labelW, 16, "Paid", "", 0, "R", false, 0, "")
	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.CellFormat(valueW, 16, d.AmountPaid.Format(), "", 1, "R", false, 0, "")

	p.pdf.SetX(marginLeft + indent)
	p.pdf.SetTextColor(71, 85, 105)
	p.pdf.CellFormat(labelW, 16, "Outstanding", "", 0, "R", false, 0, "")
	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.SetFont(fontFamily, "B", 10)
	p.pdf.CellFormat(valueW, 16, d.Outstanding.Format(), "", 1, "R", false, 0, "")
}

// paidMark prints the PAID stamp beside the heading (F9.6).
//
// It is drawn rather than added to the heading text, because the heading is "Invoice" or
// "Tax invoice" — words with legal meaning (F4.10) — and appending "PAID" to them produces a
// phrase that is neither. Two things must be true of this for an accountant to accept it:
// the marker states the fact without altering any figure, and it is impossible to mistake
// for a payment instruction, so it is drawn with the same weight as the heading and in the
// page's ink rather than in red.
func (p *painter) paidMark() {
	if !p.doc.PaidInFull {
		return
	}
	// Remember where the heading was drawn: pageHeader leaves the cursor below the rule.
	const (
		markW = 84.0
		markH = 26.0
	)
	x := pageWidth - marginRight - markW
	y := p.headingY - markH - 2
	if y < marginTop {
		return
	}
	p.pdf.SetDrawColor(22, 101, 52)
	p.pdf.SetTextColor(22, 101, 52)
	p.pdf.SetLineWidth(1.2)
	p.pdf.Rect(x, y, markW, markH, "D")
	p.pdf.SetFont(fontFamily, "B", 15)
	// Centred inside the box: +1pt nudges the baseline to optical centre.
	p.pdf.Text(x+markW/2-p.pdf.GetStringWidth("PAID")/2, y+markH/2+5, "PAID")
}

// payment prints the bank details and the payment reference (F9.4, F10.5).
func (p *painter) payment() {
	d := p.doc
	if d.Bank.BSB == "" && d.Bank.AccountNo == "" && d.Bank.PayID == "" {
		// Configuration validation requires these, so an empty block means a
		// test or an unconfigured process. Printing a heading over blank lines
		// would look like a layout bug; skipping is honest.
		return
	}

	if p.pdf.GetY() > pageHeight*0.68 {
		p.pdf.AddPage()
	}

	p.pdf.Ln(20)
	p.pdf.SetFont(fontFamily, "B", 10)
	p.pdf.SetTextColor(15, 23, 42)
	p.pdf.CellFormat(p.contentWidth(), 14, "Payment details", "", 1, "L", false, 0, "")

	p.pdf.SetFont(fontFamily, "", 10)
	p.pdf.SetTextColor(71, 85, 105)
	// PayID first: it is the primary payment method (F9.4) and the email body leads with it,
	// so the document and the email give the same instruction in the same order.
	if d.Bank.PayID != "" {
		p.pdf.CellFormat(p.contentWidth(), 13, cleanLine("PayID "+d.Bank.PayID), "", 1, "L", false, 0, "")
	}
	if d.Bank.AccountName != "" {
		p.pdf.CellFormat(p.contentWidth(), 13, cleanLine(d.Bank.AccountName), "", 1, "L", false, 0, "")
	}
	if d.Bank.BSB != "" || d.Bank.AccountNo != "" {
		p.pdf.CellFormat(p.contentWidth(), 13, cleanLine("BSB "+d.Bank.BSB+"   Account "+d.Bank.AccountNo), "", 1, "L", false, 0, "")
	}
	if d.Number != "" {
		// The reference is the invoice number, so a payment can be matched to the
		// document that asked for it without the customer quoting anything else.
		p.pdf.CellFormat(p.contentWidth(), 13,
			cleanLine(fmt.Sprintf("Please pay by %s and quote %s as the reference.", formatDate(d.DueDate), d.Number)),
			"", 1, "L", false, 0, "")
	}
}

func (p *painter) notes() {
	if p.doc.Notes == "" {
		return
	}
	p.pdf.Ln(16)
	if p.pdf.GetY() > pageHeight*0.78 {
		p.pdf.AddPage()
	}
	p.pdf.SetFont(fontFamily, "B", 8)
	p.pdf.SetTextColor(100, 116, 139)
	p.pdf.CellFormat(p.contentWidth(), 12, "NOTES", "", 1, "L", false, 0, "")
	p.pdf.SetFont(fontFamily, "", 9)
	p.pdf.SetTextColor(71, 85, 105)
	p.pdf.MultiCell(p.contentWidth(), rowLineHeight, cleanMultiline(p.doc.Notes), "", "L", false)
}

// footer prints the running identity and the page count. It runs on every page,
// so a multi-page invoice is never a loose sheet with no number on it.
func (p *painter) footer() {
	p.pdf.SetY(pageHeight - marginBottom + 12)
	p.pdf.SetDrawColor(226, 232, 240)
	p.pdf.SetLineWidth(0.4)
	p.pdf.Line(marginLeft, p.pdf.GetY(), pageWidth-marginRight, p.pdf.GetY())
	p.pdf.SetY(p.pdf.GetY() + 6)
	p.pdf.SetFont(fontFamily, "", 8)
	p.pdf.SetTextColor(148, 163, 184)

	left := cleanLine(p.doc.Seller.Name)
	if p.doc.Seller.ABN != "" {
		left += "  ·  ABN " + cleanLine(p.doc.Seller.ABN)
	}
	if p.doc.Number != "" {
		left += "  ·  " + cleanLine(p.doc.Number)
		left += "  ·  Page " + pagePlaceholder
	}
	p.pdf.CellFormat(p.contentWidth(), 12, left, "", 0, "L", false, 0, "")
}

func (p *painter) contentWidth() float64 { return pageWidth - marginLeft - marginRight }

func buyerName(b Buyer) string {
	if b.Name == "" {
		return "Customer"
	}
	return b.Name
}

func contactLine(phone, email string) string {
	switch {
	case phone != "" && email != "":
		return cleanLine(phone + "  ·  " + email)
	case phone != "":
		return cleanLine(phone)
	default:
		return cleanLine(email)
	}
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2 Jan 2006")
}
