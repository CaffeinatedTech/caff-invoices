package invoice

import (
	"fmt"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// Totals are the three figures an invoice prints (F4.4). Subtotal is ex GST;
// GST and Total are the GST component and the GST-inclusive amount.
//
//	Subtotal + GST == Total
//
// always holds, by construction: Subtotal is accumulated as Total - GST per
// line rather than as an independent rounding of the document, so the printed
// lines add up to the printed subtotal exactly. AmountPaid and Outstanding are
// deliberately absent: they are derived from the payment rows at read time
// (F4.4), never stored here.
type Totals struct {
	Subtotal money.Cents // ex GST
	GST      money.Cents
	Total    money.Cents // inc GST
}

// ComputeTotals sums the lines. GST is computed per line and then summed
// (ADR-006): a document-level 1/11 of the total can differ by a cent from the
// sum of the printed line GSTs, and the lines on the page are what a human
// checks.
//
// gstRegistered is injected rather than read from a global so both modes are
// computed and tested (F5a.4). While unregistered, GST stays exactly zero and
// the subtotal equals the total (F5a.2).
func ComputeTotals(lines []Line, gstRegistered bool) (Totals, error) {
	var t Totals
	for _, l := range lines {
		line, err := l.Amounts(gstRegistered)
		if err != nil {
			return Totals{}, err
		}
		t.Subtotal = t.Subtotal.Add(line.Subtotal)
		t.GST = t.GST.Add(line.GST)
		t.Total = t.Total.Add(line.Total)
	}
	if err := t.Check(); err != nil {
		return Totals{}, err
	}
	return t, nil
}

// Check asserts the document identity Subtotal + GST == Total and returns an
// error naming the figures if it does not hold. It is a guard for the render
// path and for tests, not a repair: an invoice whose own lines do not add up
// must not be issued.
func (t Totals) Check() error {
	if t.Subtotal.Add(t.GST) != t.Total {
		return fmt.Errorf("invoice: subtotal %s + GST %s != total %s",
			t.Subtotal.Format(), t.GST.Format(), t.Total.Format())
	}
	return nil
}

// GSTNotCollected is the note printed beside a zero GST line while the business
// is not registered (F5a.2, F5a.5). The line is printed rather than omitted: an
// absent line reads as an omission, a zero line reads as a statement.
const GSTNotCollected = "GST not collected"

// TaxInvoice is the heading for a registered business, and InvoiceHeading the
// heading for one that is not (F4.10, F5a.3). A document must never claim to be
// a tax invoice while unregistered.
const (
	TaxInvoiceHeading = "Tax invoice"
	InvoiceHeading    = "Invoice"
)

// Heading returns the document heading for the registration status.
func Heading(gstRegistered bool) string {
	if gstRegistered {
		return TaxInvoiceHeading
	}
	return InvoiceHeading
}

// BuyerDetailsRequired reports the $1,000 buyer-detail rule (F4.10): a tax
// invoice totalling $1,000 or more must show the buyer's identity and address.
// It only applies to a registered business; an "Invoice" has no such
// requirement, so the PDF and the UI must not nag about it.
func BuyerDetailsRequired(t Totals, gstRegistered bool) bool {
	return gstRegistered && t.Total.Compare(money.FromDollars(1000)) >= 0
}

// GSTLabel returns the caption for the GST line. Registered: the rate.
// Unregistered: the note, which is what the customer reads.
func GSTLabel(gstRegistered bool) string {
	if gstRegistered {
		return "GST (" + money.GSTRateLabel + ")"
	}
	return GSTNotCollected
}
