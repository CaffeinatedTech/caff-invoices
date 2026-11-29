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

	"github.com/CaffeinatedTech/caff-invoices/internal/invoicedoc"
	"github.com/CaffeinatedTech/caff-invoices/internal/pdf"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// renderAndStoreDocument renders the invoice's PDF and stores it as the current
// document.
func (s *Server) renderAndStoreDocument(ctx context.Context, inv store.Invoice) (store.InvoiceDocument, error) {
	data, filename, err := invoicedoc.Render(inv, s.invoiceIdentity(), s.cfg.GSTRegistered)
	if err != nil {
		return store.InvoiceDocument{}, err
	}
	stored, err := store.StoreDocument(ctx, s.st.DB(), store.DocumentInput{
		InvoiceID:        inv.ID,
		GeneratorVersion: pdf.GeneratorVersion,
		Filename:         filename,
		Bytes:            data,
	})
	if errors.Is(err, store.ErrDocumentExists) {
		// The identical rendering is already stored. The stored copy is the one to use, and
		// an error would invite a retried request to be treated as a failure. The sentinel is
		// returned to the caller rather than swallowed (the independent M6 review's F2).
		existing, _, rerr := store.CurrentDocument(ctx, s.st.DB(), inv.ID)
		if rerr != nil {
			return store.InvoiceDocument{}, rerr
		}
		return existing, fmt.Errorf("%w: document v%d is already current", store.ErrDocumentExists, existing.Version)
	}
	return stored, err
}

// invoiceIdentity maps the server's configuration to the seller details the renderer prints.
// It is the one place the two structs meet, so the document and the email cannot disagree
// about which account number a customer should pay into.
func (s *Server) invoiceIdentity() invoicedoc.Identity {
	return invoicedoc.Identity{
		Name:        s.cfg.Business.Name,
		ABN:         s.cfg.Business.ABN,
		Address:     s.cfg.Business.Address,
		Email:       s.cfg.Business.Email,
		Phone:       s.cfg.Business.Phone,
		BSB:         s.cfg.Business.BSB,
		AccountNo:   s.cfg.Business.AccountNo,
		AccountName: s.cfg.Business.AccountName,
		PayID:       s.cfg.Business.PayID,
	}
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
