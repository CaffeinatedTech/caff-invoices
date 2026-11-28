package web

// Invoice document assembly (M6). The renderer knows nothing about the store or
// the configuration, so this is the one place the two meet: a stored invoice plus
// the process configuration becomes a pdf.Document, and the bytes it produces are
// what gets stored and (in M7) emailed.
//
// Keeping this in web rather than pdf is deliberate: internal/pdf must not import
// internal/store (a renderer that can read the database is a renderer that can
// read a figure the caller did not intend to print), and the mapping from
// store.Customer's six address columns to printed lines is a presentation
// decision.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/pdf"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// documentFor turns a stored invoice into the printable document.
//
// gstRegistered and the business identity come from configuration; every figure
// and every name comes from inv. Nothing is looked up, which is what makes the
// document a record of the invoice rather than a second opinion about it.
func (s *Server) documentFor(inv store.Invoice) pdf.Document {
	lines := make([]pdf.Line, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		lines = append(lines, pdf.Line{
			Description: l.Description,
			Quantity:    l.Quantity,
			UnitPrice:   l.UnitPrice,
			Total:       l.Total,
		})
	}

	return pdf.Document{
		Heading:   invoice.Heading(s.cfg.GSTRegistered),
		Number:    inv.Number,
		IssueDate: inv.IssueDate,
		DueDate:   inv.DueDate,
		Seller: pdf.Seller{
			Name:    s.cfg.Business.Name,
			ABN:     s.cfg.Business.ABN,
			Address: s.cfg.Business.Address,
			Phone:   s.cfg.Business.Phone,
			Email:   s.cfg.Business.Email,
		},
		Buyer:            buyerFrom(inv.Customer),
		ShowBuyerAddress: inv.BuyerDetailsRequired,
		Lines:            lines,
		Totals:           inv.Totals,
		GSTLabel:         invoice.GSTLabel(s.cfg.GSTRegistered),
		Bank: pdf.Bank{
			BSB:         s.cfg.Business.BSB,
			AccountNo:   s.cfg.Business.AccountNo,
			AccountName: s.cfg.Business.AccountName,
			PayID:       s.cfg.Business.PayID,
		},
		Notes: inv.Notes,
	}
}

// buyerFrom maps the customer's address columns to the lines a printed address
// uses. The join is here rather than in the PDF layout so an address that only
// half exists (a suburb and no street) still prints sensibly.
func buyerFrom(c store.Customer) pdf.Buyer {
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
	locality := strings.Join(nonEmpty(c.Suburb, c.State, c.Postcode), " ")
	if locality != "" {
		b.AddressLines = append(b.AddressLines, locality)
	}
	// Only print a country that is not the default: an Australian customer's
	// invoice does not need "AU" under their address, and printing it on every
	// document trains the reader to ignore the line.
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

// renderAndStoreDocument renders the invoice's PDF and stores it as the current
// document. It is called from the issue handler, inside the request that made the
// invoice immutable, because F9.1's document belongs to the issued invoice.
//
// A rendering failure does **not** un-issue the invoice: the number is already
// allocated and the row is immutable, so rolling that back would either reuse the
// number or lose the document. The caller reports the failure and offers a
// re-render, which is exactly what the generator-version key is for.
func (s *Server) renderAndStoreDocument(ctx context.Context, inv store.Invoice) (store.InvoiceDocument, error) {
	doc := s.documentFor(inv)
	data, err := pdf.Render(doc)
	if err != nil {
		return store.InvoiceDocument{}, fmt.Errorf("render the document: %w", err)
	}
	stored, err := store.StoreDocument(ctx, s.st.DB(), store.DocumentInput{
		InvoiceID:        inv.ID,
		GeneratorVersion: pdf.GeneratorVersion,
		Filename:         pdf.Filename(inv.Number, inv.Customer.Name),
		Bytes:            data,
	})
	if errors.Is(err, store.ErrDocumentExists) {
		// The identical rendering is already stored. The stored copy is the one to use, and
		// an error would invite a retried request to be treated as a failure.
		//
		// The sentinel is returned to the caller rather than swallowed (the independent M6
		// review's F2). Swallowing it made `handleInvoiceRerender`'s ErrDocumentExists branch
		// unreachable, so two no-op re-renders wrote two audit rows saying a document was
		// rendered and told the user "nothing already emailed was replaced" — false for a
		// request that rendered nothing. The audit log is what settles "what did we send
		// when"; rows for renders that did not happen are worse than no rows.
		existing, _, rerr := store.CurrentDocument(ctx, s.st.DB(), inv.ID)
		if rerr != nil {
			return store.InvoiceDocument{}, rerr
		}
		return existing, fmt.Errorf("%w: document v%d is already current", store.ErrDocumentExists, existing.Version)
	}
	return stored, err
}

// loadDocumentHistory fills the detail page's document fields: the current PDF's
// facts and every stored rendering. A read failure is logged and leaves the
// section empty rather than failing the page, because the invoice details are the
// point of the page and the document list is a secondary fact about it.
func (s *Server) loadDocumentHistory(r *http.Request, inv store.Invoice, model *invoiceDetailPage) {
	if inv.IsDraft() {
		return
	}
	docs, err := store.ListDocuments(r.Context(), s.st.DB(), inv.ID)
	if err != nil {
		s.logger.WarnContext(r.Context(), "list invoice documents", "invoice", inv.ID, "err", err)
		return
	}
	for _, d := range docs {
		view := storedDocument{
			ID: d.ID,
			// Version is the display ordinal (1, 2, 3), not the generator
			// version. The first version of this page showed the generator
			// version in both slots, which read as "version 1" twice after a
			// re-render — visible in a live drill and fixed here.
			Version:     d.Version,
			Filename:    d.Filename,
			Size:        humanBytes(d.ByteSize),
			IsCurrent:   d.IsCurrent,
			RenderedAt:  d.RenderedAt.Format("2 Jan 2006 15:04"),
			SHA256Short: shortHash(d.SHA256),
		}
		model.DocumentHistory = append(model.DocumentHistory, view)
		if d.IsCurrent {
			current := view
			model.Document = &current
		}
	}
}

// humanBytes renders a small file size for a page. It is bytes/KB, not a general
// formatter: an invoice is tens of kilobytes and a page printing "31.03 KiB" for
// 31,803 bytes would be more precise than useful.
func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%.0f KB", float64(n)/1024)
}

// shortHash is the first eight hex characters, enough to tell two renderings apart
// on a page and not so much that it dominates a row.
func shortHash(hex string) string {
	if len(hex) <= 8 {
		return hex
	}
	return hex[:8]
}
