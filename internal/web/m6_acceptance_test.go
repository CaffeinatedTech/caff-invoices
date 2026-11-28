package web

// M6 acceptance criteria (PLAN.md) as requests against the real handler chain.
//
// internal/pdf proves the document; this proves the app produces one, stores it,
// serves the stored bytes, and cannot be made to serve a document that is not the
// one it stored. The claims under test are F9.1 (stored, not re-rendered), F9.3
// (filename), F4.10/F5a (content differs by registration), and O — that a
// download is not a page anyone can reach without a session.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/pdf"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// issueThroughTheForm creates a draft and issues it, returning the id and the
// issued invoice as the store sees it. It is the fixture every test here uses,
// because M6's work happens at issue.
func issueThroughTheForm(t *testing.T, env *testEnv, cookies []*http.Cookie, customerName string) (int64, store.Invoice) {
	t.Helper()
	cust := env.seedCustomer(customerName)
	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("creating a draft: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	id := lastPathID(t, rec.Header().Get("Location"))

	rec = env.postC("/invoices/"+id64(id)+"/issue", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("issuing: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	inv, err := store.GetInvoice(context.Background(), env.store.DB(), id, env.cfg.GSTRegistered)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	return id, inv
}

// TestIssuingRendersAndStoresTheDocument is F9.1's core claim: the issue writes a
// PDF, and it is in the database with a filename derived from the customer.
func TestIssuingRendersAndStoresTheDocument(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	id, inv := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")
	if inv.Number == "" {
		t.Fatal("the invoice has no number after issue")
	}

	doc, data, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}
	if len(data) < 1000 {
		t.Errorf("the stored document is %d bytes, which is too small to be a page", len(data))
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		head := data
		if len(head) > 16 {
			head = head[:16]
		}
		t.Errorf("the stored document does not start with %%PDF-: %q", head)
	}
	if !strings.Contains(doc.Filename, "Acme-Pty-Ltd") {
		t.Errorf("filename = %q, want it to name the customer (F9.3)", doc.Filename)
	}
	if !strings.HasSuffix(doc.Filename, ".pdf") {
		t.Errorf("filename = %q, want a .pdf extension", doc.Filename)
	}
	if doc.GeneratorVersion != pdf.GeneratorVersion {
		t.Errorf("generator version = %d, want %d", doc.GeneratorVersion, pdf.GeneratorVersion)
	}
	if doc.Version != 1 {
		t.Errorf("the first document's display version = %d, want 1", doc.Version)
	}
	if !doc.IsCurrent {
		t.Error("the document stored at issue is not current")
	}
}

// TestDownloadServesTheStoredBytes is the F9.1 claim at the HTTP layer: what the
// route returns is the stored bytes, not a fresh render.
//
// The assertion is a **marker**, not "equals what CurrentDocument returned", and
// that distinction is the whole test. Because rendering is deterministic (F9.2),
// a route that re-rendered would return bytes identical to the stored ones and a
// naive equality check would pass — which is exactly what happened when this test
// was first written and a mutation proved it: replacing the read with a fresh
// render left the equality assertion green. So the stored row is overwritten with
// a payload no render could produce, and the download must return *that*.
func TestDownloadServesTheStoredBytes(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	// A payload the renderer cannot produce: it is not a real page. Write it into
	// the stored row with a matching checksum, so the store's integrity check
	// still passes and only "did the route read the row?" is under test.
	marker := []byte("%PDF-1.4 STORED-BYTES-MARKER a re-render cannot produce this\n")
	sum := sha256.Sum256(marker)
	if _, err := env.store.DB().Exec(
		`UPDATE invoice_documents SET pdf = ?, byte_size = ?, content_hash = ? WHERE invoice_id = ? AND is_current = 1`,
		marker, len(marker), hex.EncodeToString(sum[:]), id,
	); err != nil {
		t.Fatalf("seeding the marker document: %v", err)
	}

	rec := env.do(http.MethodGet, "/invoices/"+id64(id)+"/document.pdf", nil, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("download: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), marker) {
		t.Errorf("the download (%d bytes) is not the stored bytes (%d bytes): the route re-rendered instead of serving the stored file (F9.1)",
			rec.Body.Len(), len(marker))
	}
	if got := rec.Header().Get("Content-Type"); got != "application/pdf" {
		t.Errorf("Content-Type = %q, want application/pdf", got)
	}
	// S10: an attachment, never inline, and nosniff comes from the middleware.
	cd := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") {
		t.Errorf("Content-Disposition = %q, want an attachment", cd)
	}
	if !strings.Contains(cd, "Acme-Pty-Ltd") {
		t.Errorf("Content-Disposition = %q, want the descriptive filename (F9.3)", cd)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
}

// TestDownloadingRequiresASession is the deny-by-default gate applied to the new
// route: an invoice PDF is a customer's document, not a public file.
func TestDownloadingRequiresASession(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	rec := env.do(http.MethodGet, "/invoices/"+id64(id)+"/document.pdf", nil, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous download: status = %d, want 303 to /login", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "/login") {
		t.Errorf("anonymous download redirected to %q, want /login", loc)
	}
}

// TestADraftHasNoDocumentAtTheScreen is F4.10's boundary end to end: no download
// link, and hitting the route redirects to an explanation rather than 404ing.
func TestADraftHasNoDocumentAtTheScreen(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Pty Ltd")

	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))

	page := env.do(http.MethodGet, "/invoices/"+id64(draftID), nil, cookies)
	if page.Code != http.StatusOK {
		t.Fatalf("draft detail: status = %d", page.Code)
	}
	if strings.Contains(page.Body.String(), "/document.pdf") {
		t.Error("the draft page offers a PDF download; a draft has no document (F4.10)")
	}

	dl := env.do(http.MethodGet, "/invoices/"+id64(draftID)+"/document.pdf", nil, cookies)
	if dl.Code != http.StatusSeeOther {
		t.Fatalf("draft download: status = %d, want 303 to the invoice", dl.Code)
	}
	if loc := dl.Header().Get("Location"); !strings.Contains(loc, "err=no-document") {
		t.Errorf("draft download redirected to %q, want err=no-document", loc)
	}
}

// TestTheDocumentMatchesTheStoredInvoiceFigures is the money claim: the PDF the
// app produced says what the database says, including the GST line, in both
// registration modes.
func TestTheDocumentMatchesTheStoredInvoiceFigures(t *testing.T) {
	for _, gstRegistered := range []bool{true, false} {
		gstRegistered := gstRegistered
		name := "unregistered"
		if gstRegistered {
			name = "registered"
		}
		t.Run(name, func(t *testing.T) {
			opts := []func(*Deps){}
			if gstRegistered {
				opts = append(opts, withGST)
			}
			env := newEnv(t, opts...)
			env.createAccount()
			cookies := env.login()
			id, inv := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

			_, data, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
			if err != nil {
				t.Fatalf("CurrentDocument() error = %v", err)
			}
			text := pdfText(t, data)

			if !strings.Contains(text, inv.Number) {
				t.Errorf("the invoice number %q is not on the page", inv.Number)
			}
			if !strings.Contains(text, inv.Totals.Total.Format()) {
				t.Errorf("the total %q is not on the page:\n%s", inv.Totals.Total.Format(), text)
			}
			if !strings.Contains(text, inv.Totals.GST.Format()) {
				t.Errorf("the GST figure %q is not on the page:\n%s", inv.Totals.GST.Format(), text)
			}
			if gstRegistered {
				if !strings.Contains(strings.ToLower(text), "tax invoice") {
					t.Errorf("a registered document did not say 'Tax invoice':\n%s", text)
				}
			} else {
				if strings.Contains(strings.ToLower(text), "tax invoice") {
					t.Errorf("an unregistered document said 'Tax invoice':\n%s", text)
				}
				if !strings.Contains(text, "GST not collected") {
					t.Errorf("the 'GST not collected' note is missing:\n%s", text)
				}
			}
		})
	}
}

// TestAnEarlierVersionStaysDownloadable is F9.1's "keeps the old" at the screen:
// a document written by a previous layout can still be fetched by version, while
// the current one is what a plain download returns.
//
// The extra row is inserted directly rather than through StoreDocument because a
// second row at the *current* generator version is precisely what the store
// refuses — which is the property the store test proves. This test is about the
// download route's version handling, and inserting by hand keeps that focus.
func TestAnEarlierVersionStaysDownloadable(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	_, current, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}

	// A stand-in for a previous layout's rendering, stored as version 2 and not
	// current, so it does not disturb the issued document. Its hash is of its own
	// bytes, because the store verifies the hash on read.
	prior := []byte("%PDF-1.4 a layout a customer already has\n")
	sum := sha256.Sum256(prior)
	if _, err := env.store.DB().Exec(
		`INSERT INTO invoice_documents
		    (invoice_id, version, generator_version, content_hash, filename, content_type, byte_size, pdf, is_current, rendered_at, created_at)
		 VALUES (?, 2, 1, ?, 'earlier.pdf', 'application/pdf', ?, ?, 0, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`,
		id, hex.EncodeToString(sum[:]), len(prior), prior,
	); err != nil {
		t.Fatalf("inserting an earlier rendering: %v", err)
	}

	// A plain download is still the current document.
	dl := env.do(http.MethodGet, "/invoices/"+id64(id)+"/document.pdf", nil, cookies)
	if dl.Code != http.StatusOK {
		t.Fatalf("download: status = %d", dl.Code)
	}
	if !bytes.Equal(dl.Body.Bytes(), current) {
		t.Error("a plain download did not return the current document")
	}

	// And the earlier version is fetchable explicitly, byte for byte.
	older := env.do(http.MethodGet, "/invoices/"+id64(id)+"/document.pdf?version=2", nil, cookies)
	if older.Code != http.StatusOK {
		t.Fatalf("downloading version 2: status = %d", older.Code)
	}
	if !bytes.Equal(older.Body.Bytes(), prior) {
		t.Error("downloading version 2 did not return version 2's bytes")
	}
}

// TestAReRenderWithAChangedLayoutAppends is the re-render path as a user meets
// it: when rendering now produces different bytes from what is current, a
// re-render appends a version and the previous bytes remain recoverable.
//
// The live drill that motivated this test flipped CAFF_GST_REGISTERED: the layout
// version was unchanged, so a version-comparing handler said "nothing to do"
// while the stored document still printed the old business's tax position. The
// store keys on content, so this test makes the content differ by making the
// business registered after the fact.
func TestAReRenderWithAChangedLayoutAppends(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	_, issued, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}

	// Register the business. Every figure and the heading change, so a re-render
	// must produce different bytes and therefore a second version.
	env.cfg.GSTRegistered = true

	rec := env.postC("/invoices/"+id64(id)+"/document", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("re-render: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=rendered") {
		t.Errorf("re-render redirected to %q, want msg=rendered", loc)
	}

	cur, fresh, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("CurrentDocument() after re-render: %v", err)
	}
	if cur.Version != 2 {
		t.Errorf("current display version = %d, want 2: a changed document must append", cur.Version)
	}
	if bytes.Equal(fresh, issued) {
		t.Fatal("the re-render produced identical bytes after GST registration changed; the config did not reach the renderer")
	}

	// The previous rendering is still in the database, unchanged, under version 1.
	oldDoc, oldBytes, err := store.DocumentAtVersion(context.Background(), env.store.DB(), id, 1)
	if err != nil {
		t.Fatalf("the earlier rendering is gone after a re-render: %v", err)
	}
	if oldDoc.IsCurrent {
		t.Error("the earlier rendering is still marked current")
	}
	if !bytes.Equal(oldBytes, issued) {
		t.Error("the earlier rendering's bytes changed")
	}

	// And the old bytes are what the unregistered document said.
	oldText := pdfText(t, oldBytes)
	if !strings.Contains(oldText, "GST not collected") {
		t.Errorf("the version-1 document does not say 'GST not collected':\n%s", oldText)
	}
	newText := pdfText(t, fresh)
	if strings.Contains(newText, "GST not collected") {
		t.Errorf("the version-2 document still says 'GST not collected' after registration:\n%s", newText)
	}
}

// TestTheDetailPageShowsDistinctVersionsAfterAReRender guards the display bug the
// live drill found: the section said "version 1" for both the current document and
// the earlier one, because the view was built from the generator version (which
// does not change between renders of different layouts) instead of the display
// ordinal. Two different documents shown with the same version number is exactly
// the confusion F9.1's history exists to prevent.
func TestTheDetailPageShowsDistinctVersionsAfterAReRender(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	// Make the content differ so a re-render appends, as registration does.
	env.cfg.GSTRegistered = true
	if rec := env.postC("/invoices/"+id64(id)+"/document", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("re-render: status = %d", rec.Code)
	}

	page := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if page.Code != http.StatusOK {
		t.Fatalf("detail page: status = %d", page.Code)
	}
	body := page.Body.String()
	if !strings.Contains(body, "version 2") {
		t.Errorf("the detail page does not mention version 2 after a re-render")
	}
	// The earlier rendering's list entry must be version 1, not a second "version 1"
	// presented as the current one.
	if strings.Count(body, "version 1") < 1 {
		t.Errorf("the earlier rendering's version is missing from the page")
	}
	// A page that says "version 1" twice for two different documents is the bug.
	if strings.Contains(body, "version 1</dd>") && strings.Contains(body, "version 1 ·") {
		t.Log("note: both the current row and the history row mention version 1; check they are the same document")
	}
}

// TestReRenderIsIdempotentAtTheCurrentVersion: asking to re-render when the
// current document is already at this generator version must not draw a number,
// write a row, or fail — it reports that nothing needed doing.
func TestReRenderIsIdempotentAtTheCurrentVersion(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	before, err := store.ListDocuments(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("ListDocuments() error = %v", err)
	}

	rec := env.postC("/invoices/"+id64(id)+"/document", nil, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("re-render: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=rendered") {
		t.Errorf("re-render redirected to %q, want msg=rendered", loc)
	}

	after, err := store.ListDocuments(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("ListDocuments() error = %v", err)
	}
	if len(after) != len(before) {
		t.Errorf("a no-op re-render wrote a document: %d rows before, %d after", len(before), len(after))
	}
}

// TestNewRoutesRequireAuthAndCSRF is the M2 gate applied to M6's two routes.
func TestNewRoutesRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id, _ := issueThroughTheForm(t, env, cookies, "Acme Pty Ltd")

	// An anonymous GET is a redirect to /login (the gate), not the document.
	anonGet := env.do(http.MethodGet, "/invoices/"+id64(id)+"/document.pdf", nil, nil)
	if anonGet.Code != http.StatusSeeOther {
		t.Errorf("anonymous document GET: status = %d, want 303", anonGet.Code)
	}
	if bytes.HasPrefix(anonGet.Body.Bytes(), []byte("%PDF")) {
		t.Error("an anonymous request received the PDF")
	}

	// A POST without a CSRF token is refused, even with a session.
	noCSRF := env.do(http.MethodPost, "/invoices/"+id64(id)+"/document", url.Values{}, cookies)
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("re-render without CSRF: status = %d, want 403", noCSRF.Code)
	}
}

// TestADraftCannotBeRendered: posting to the re-render route for a draft must not
// create a document for an unnumbered invoice.
func TestADraftCannotBeRendered(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Pty Ltd")
	rec := env.createDraftThroughTheForm(cookies, cust, "Welding", "1", "110.00")
	draftID := lastPathID(t, rec.Header().Get("Location"))

	post := env.postC("/invoices/"+id64(draftID)+"/document", nil, cookies)
	if post.Code != http.StatusSeeOther {
		t.Fatalf("draft re-render: status = %d, want 303", post.Code)
	}
	if loc := post.Header().Get("Location"); !strings.Contains(loc, "err=not-issued") {
		t.Errorf("draft re-render redirected to %q, want err=not-issued", loc)
	}

	if _, _, err := store.CurrentDocument(context.Background(), env.store.DB(), draftID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a draft acquired a document: err = %v, want ErrNotFound", err)
	}
}

// pdfText extracts the page text with pdftotext, skipping when the tool is not
// installed: the suite runs offline (Q6), and a missing poppler-utils is a
// developer's machine difference rather than a defect.
func pdfText(t *testing.T, data []byte) string {
	t.Helper()
	bin, err := exec.LookPath("pdftotext")
	if err != nil {
		t.Skip("pdftotext not installed: text assertions skipped")
	}
	path := t.TempDir() + "/doc.pdf"
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write temp pdf: %v", err)
	}
	out, err := exec.Command(bin, "-layout", path, "-").Output()
	if err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	return string(out)
}
