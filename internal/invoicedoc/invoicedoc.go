// Package invoicedoc is the one place a stored invoice becomes printable PDF bytes.
//
// It exists as its own package for one reason the M12 review made concrete: rendering has to
// happen in two places that must not import each other. The web layer renders when an owner
// issues an invoice or presses Re-render; the worker renders a generated recurring invoice
// **inside the transaction that issues it and queues its email** (F11.7), because a queue row
// with no stored document fails permanently on its first drain and then hides the invoice from
// the "issued but not emailed" list — the compensating control, defeated by the happy path.
//
// The layering that makes this work: this package imports internal/pdf, internal/invoice and
// internal/store (for the types only), and neither internal/web nor internal/worker imports
// the other. internal/store still does not import internal/pdf — a renderer that can read the
// database can print a figure the caller did not intend to print — so the bytes are produced
// here and handed to StoreDocumentIn.
package invoicedoc

import (
	"fmt"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/pdf"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// Identity is the seller details printed on the document. It mirrors the web layer's
// BusinessIdentity rather than importing it, so this package does not depend on the HTTP
// layer for a struct of strings.
type Identity struct {
	Name        string
	ABN         string
	Address     string
	Email       string
	Phone       string
	BSB         string
	AccountNo   string
	AccountName string
	PayID       string
}

// Render produces the invoice's PDF bytes and the filename it should be stored and sent under.
//
// Nothing is looked up: every figure and every name comes from inv, which is what makes the
// document a record of the invoice rather than a second opinion about it.
func Render(inv store.Invoice, id Identity, gstRegistered bool) ([]byte, string, error) {
	lines := make([]pdf.Line, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		lines = append(lines, pdf.Line{
			ItemCode:    l.ItemCode,
			Description: l.Description,
			Quantity:    l.Quantity,
			UnitPrice:   l.UnitPrice,
			Total:       l.Total,
		})
	}

	data, err := pdf.Render(pdf.Document{
		Heading:       invoice.Heading(gstRegistered),
		Number:        inv.Number,
		PurchaseOrder: inv.PurchaseOrder,
		IssueDate:     inv.IssueDate,
		DueDate:       inv.DueDate,
		Seller: pdf.Seller{
			Name:    id.Name,
			ABN:     id.ABN,
			Address: id.Address,
			Phone:   id.Phone,
			Email:   id.Email,
		},
		Buyer:            Buyer(inv.Customer),
		ShowBuyerAddress: inv.BuyerDetailsRequired,
		Lines:            lines,
		Totals:           inv.Totals,
		// F9.6: what has been received, and whether that settles the invoice. Both are the
		// store's derived figures (F4.4/F4.5), passed through rather than recomputed here, so
		// the printed page and the invoice screen cannot disagree.
		AmountPaid:  inv.AmountPaid,
		Outstanding: inv.Outstanding(),
		PaidInFull:  inv.Status == invoice.StatusPaid,
		GSTLabel:    invoice.GSTLabel(gstRegistered),
		Bank: pdf.Bank{
			BSB:         id.BSB,
			AccountNo:   id.AccountNo,
			AccountName: id.AccountName,
			PayID:       id.PayID,
		},
		Notes: inv.Notes,
	})
	if err != nil {
		return nil, "", fmt.Errorf("render the document: %w", err)
	}
	return data, pdf.Filename(inv.Number, inv.Customer.Name), nil
}

// Buyer maps the customer's address columns to the lines a printed address uses. The join is
// here rather than in the PDF layout so an address that only half exists (a suburb and no
// street) still prints sensibly.
func Buyer(c store.Customer) pdf.Buyer {
	b := pdf.Buyer{
		Name:        c.Name,
		ContactName: c.ContactName,
		Email:       c.EmailDisplay,
	}
	if b.Email == "" {
		b.Email = c.Email
	}

	if street := strings.Join(nonEmpty(c.AddressLine1, c.AddressLine2), ", "); street != "" {
		b.AddressLines = append(b.AddressLines, street)
	}
	if locality := strings.Join(nonEmpty(c.Suburb, c.State, c.Postcode), " "); locality != "" {
		b.AddressLines = append(b.AddressLines, locality)
	}
	// Only print a country that is not the default: an Australian customer's invoice does not
	// need "AU" under their address, and printing it on every document trains the reader to
	// ignore the line.
	if c.Country != "" && !strings.EqualFold(c.Country, "AU") {
		b.AddressLines = append(b.AddressLines, c.Country)
	}
	return b
}

// nonEmpty returns the values that are not blank, in order.
func nonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			out = append(out, t)
		}
	}
	return out
}
