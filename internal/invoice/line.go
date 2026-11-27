package invoice

import (
	"fmt"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// Treatment is the GST treatment of a line item (F4.2):
//
//   - TreatmentGST: GST applies at 10%. The unit price is GST-inclusive, as
//     customers are quoted, so the line's GST component is 1/11 of its total.
//   - TreatmentGSTFree: no GST on this line (a GST-free supply), no GST credit.
//   - TreatmentInputTaxed: input-taxed supply — no GST charged, and also no GST
//     credit on the cost side. Arithmetically identical to GST-free; kept
//     distinct because the document and the BAS treatment differ.
type Treatment string

const (
	TreatmentGST        Treatment = "gst"
	TreatmentGSTFree    Treatment = "gst-free"
	TreatmentInputTaxed Treatment = "input-taxed"
)

// ParseTreatment validates a treatment at a trust boundary (a form value). An
// unknown treatment is an error, never a default, because defaulting to "gst"
// would silently add 1/11 to a GST-free line.
func ParseTreatment(s string) (Treatment, error) {
	switch t := Treatment(s); t {
	case TreatmentGST, TreatmentGSTFree, TreatmentInputTaxed:
		return t, nil
	default:
		return "", fmt.Errorf("invoice: unknown GST treatment %q", s)
	}
}

// Valid re-checks a treatment that came from storage rather than a form.
//
// It exists because ParseTreatment only guards the write path, and the read path
// is where a bad value would otherwise be treated as GST-free by the amounts
// switch below — silently under-declaring 1/11 of the invoice on a document that
// still says "Tax invoice". Both paths must refuse, so the rule lives here and
// is called from both.
func (t Treatment) Valid() error {
	switch t {
	case TreatmentGST, TreatmentGSTFree, TreatmentInputTaxed:
		return nil
	default:
		return fmt.Errorf("invoice: unknown GST treatment %q in stored line", string(t))
	}
}

// Line is one invoice line item (F4.2). Quantity is thousandths of a unit
// (money.QuantityMilli), so "1.5 hours" is 1500 and the line total is a pure
// integer multiplication. The unit price is GST-inclusive for TreatmentGST,
// which is how a price is quoted to a customer; Total and the split into ex-GST
// and GST happen in Amounts.
type Line struct {
	Description string
	Quantity    money.QuantityMilli
	UnitPrice   money.Cents
	Treatment   Treatment
}

// Total is the line total: quantity × unit price, rounded half-up to the cent
// by money.MulQty. Rounding happens per line and the rounded values are then
// summed, which is the documented point in ADR-006; rounding the document total
// instead would let the printed lines not add up to the printed total.
//
// The error is a range failure (an amount beyond int64 cents), which is
// reachable from a form value, so it is reported rather than rounded away.
func (l Line) Total() (money.Cents, error) {
	total, err := l.UnitPrice.MulQty(l.Quantity)
	if err != nil {
		return 0, fmt.Errorf("invoice: line %q: %w", l.Description, err)
	}
	return total, nil
}

// Amounts returns the line's three figures. Totals is the same shape at line
// scale as at document scale, so a line and an invoice are summed the same way.
//
// When gstRegistered is false the business is not registered (F5a.1), so no GST
// is charged or claimed on any line whatever its treatment: the line total is
// the ex-GST amount and GST is exactly zero. F5a.2 requires the document to
// print that zero rather than omit the line.
func (l Line) Amounts(gstRegistered bool) (Totals, error) {
	total, err := l.Total()
	if err != nil {
		return Totals{}, err
	}
	if err := l.Treatment.Valid(); err != nil {
		return Totals{}, err
	}
	if !gstRegistered || l.Treatment != TreatmentGST {
		return Totals{Subtotal: total, GST: 0, Total: total}, nil
	}
	gst := money.GSTOfInclusive(total)
	return Totals{Subtotal: total.Sub(gst), GST: gst, Total: total}, nil
}

// perLineCap is the ceiling F4.2's quantity and F4.3's arithmetic share with
// money.MaxLineTotalCents. It is enforced here, at the line, so an absurd price
// is refused wherever a line is built rather than only where one is rendered.
func (l Line) checkAmounts() error {
	total, err := l.Total()
	if err != nil {
		return err
	}
	return total.CheckLineTotal()
}
