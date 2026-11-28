package store

// Stored-document tests (M6, F9.1). The obligations: the bytes come back exactly
// as they went in, a layout change appends rather than replaces, only one
// document per invoice is current, a draft has none, and a corrupted row is
// refused rather than returned.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"testing"
)

// issuedInvoice creates a customer, a draft and issues it, returning the invoice
// id. It is the minimal fixture for every test here.
func issuedInvoice(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	cust := insertCustomer(t, db)
	id := newDraft(t, db, cust)
	if _, err := Issue(context.Background(), db, newAllocator(t, db), id); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return id
}

// samplePDF is not a real PDF: the store only moves bytes, and a fake keeps the
// test independent of the renderer (which has its own tests).
func samplePDF(n int, fill byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = fill
	}
	return b
}

// TestStoredDocumentRoundTrips proves the bytes come back exactly, and that the
// stored checksum is of the bytes rather than of something else.
func TestStoredDocumentRoundTrips(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	want := samplePDF(1024, 0xAB)
	doc, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID:        id,
		GeneratorVersion: 1,
		Filename:         "2026-0001-Acme-Welding-INV.pdf",
		Bytes:            want,
	})
	if err != nil {
		t.Fatalf("StoreDocument() error = %v", err)
	}
	if doc.ByteSize != int64(len(want)) {
		t.Errorf("ByteSize = %d, want %d", doc.ByteSize, len(want))
	}
	sum := sha256.Sum256(want)
	if doc.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("SHA256 = %q, want %x", doc.SHA256, sum[:])
	}
	if !doc.IsCurrent {
		t.Error("the first stored document must be current")
	}

	got, stored, err := CurrentDocument(context.Background(), db, id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}
	if got.ID != doc.ID || got.Filename != doc.Filename || got.GeneratorVersion != doc.GeneratorVersion {
		t.Errorf("round trip lost metadata: %+v vs %+v", got, doc)
	}
	if !bytes.Equal(stored, want) {
		t.Errorf("the stored bytes differ from what was stored: %d bytes vs %d", len(stored), len(want))
	}
}

// TestAReissueAppendsRatherThanReplaces is F9.1's sharp edge: the emailed bytes
// are never silently replaced by a re-render with a newer layout.
func TestAReissueAppendsRatherThanReplaces(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	v1 := samplePDF(200, 0x01)
	v2 := samplePDF(300, 0x02)

	if _, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "doc-v1.pdf", Bytes: v1,
	}); err != nil {
		t.Fatalf("StoreDocument(v1) error = %v", err)
	}
	if _, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 2, Filename: "doc-v2.pdf", Bytes: v2,
	}); err != nil {
		t.Fatalf("StoreDocument(v2) error = %v", err)
	}

	// Both versions survive, and the old bytes are unchanged.
	oldDoc, oldBytes, err := DocumentAtVersion(context.Background(), db, id, 1)
	if err != nil {
		t.Fatalf("DocumentAtVersion(v1) error = %v", err)
	}
	if oldDoc.IsCurrent {
		t.Error("version 1 is still marked current after version 2 was stored")
	}
	if !bytes.Equal(oldBytes, v1) {
		t.Error("the v1 bytes were modified by storing v2; the emailed document is not recoverable")
	}

	cur, curBytes, err := CurrentDocument(context.Background(), db, id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}
	if cur.GeneratorVersion != 2 {
		t.Errorf("current generator version = %d, want 2", cur.GeneratorVersion)
	}
	if !bytes.Equal(curBytes, v2) {
		t.Error("the current bytes are not v2")
	}

	list, err := ListDocuments(context.Background(), db, id)
	if err != nil {
		t.Fatalf("ListDocuments() error = %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListDocuments() returned %d documents, want 2 (history must be kept)", len(list))
	}
	currents := 0
	for _, d := range list {
		if d.IsCurrent {
			currents++
		}
	}
	if currents != 1 {
		t.Errorf("%d current documents, want exactly 1", currents)
	}
}

// TestDifferentBytesAtTheSameGeneratorVersionAreBothStored is the defect a live
// drill found: the identity of a document is its **content**, not its layout
// version. Flipping CAFF_GST_REGISTERED changes every figure and the heading
// without changing the layout, so a version-keyed table would refuse the new
// document as a duplicate and leave the owner unable to reissue a correct one.
func TestDifferentBytesAtTheSameGeneratorVersionAreBothStored(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	unregistered := samplePDF(120, 0xAA)
	registered := samplePDF(130, 0xBB)

	first, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "doc.pdf", Bytes: unregistered,
	})
	if err != nil {
		t.Fatalf("StoreDocument(unregistered) error = %v", err)
	}
	second, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "doc.pdf", Bytes: registered,
	})
	if err != nil {
		t.Fatalf("StoreDocument(registered) at the same generator version error = %v", err)
	}
	if first.ID == second.ID {
		t.Fatal("different bytes at the same generator version produced the same row")
	}
	if second.Version != 2 {
		t.Errorf("the second document's display version = %d, want 2", second.Version)
	}

	// Both survive; the second is current.
	cur, _, err := CurrentDocument(context.Background(), db, id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}
	if cur.ID != second.ID {
		t.Errorf("current document id = %d, want the second (%d)", cur.ID, second.ID)
	}
	if _, _, err := DocumentAtVersion(context.Background(), db, id, 1); err != nil {
		t.Errorf("the first document is gone after a second was stored: %v", err)
	}
}

// TestTheSameVersionCannotBeStoredTwice covers the idempotency half: a retried
// issue after a crash must not create a second row for identical bytes, and the
// previous current flag must survive the rollback.
func TestTheSameVersionCannotBeStoredTwice(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	in := DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "2026-0001-Acme-INV.pdf", Bytes: samplePDF(64, 0x11),
	}
	first, err := StoreDocument(context.Background(), db, in)
	if err != nil {
		t.Fatalf("StoreDocument() error = %v", err)
	}
	if _, err := StoreDocument(context.Background(), db, in); !errors.Is(err, ErrDocumentExists) {
		t.Fatalf("second StoreDocument() = %v, want ErrDocumentExists", err)
	}

	list, err := ListDocuments(context.Background(), db, id)
	if err != nil {
		t.Fatalf("ListDocuments() error = %v", err)
	}
	if len(list) != 1 {
		t.Errorf("ListDocuments() returned %d rows, want 1: a duplicate version must not be stored", len(list))
	}
	if !list[0].IsCurrent || list[0].ID != first.ID {
		t.Error("the refused duplicate disturbed the current document")
	}
}

// TestADraftHasNoDocument is F4.10's boundary at the store: payment details are
// printed only on an issued invoice, and the guard against a draft document is
// here rather than only in the UI.
func TestADraftHasNoDocument(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()

	cust := insertCustomer(t, db)
	draft := newDraft(t, db, cust)

	_, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: draft, GeneratorVersion: 1, Filename: "draft.pdf", Bytes: samplePDF(10, 0x01),
	})
	if !errors.Is(err, ErrInvoiceNotIssued) {
		t.Fatalf("StoreDocument(draft) = %v, want ErrInvoiceNotIssued", err)
	}

	if _, _, err := CurrentDocument(context.Background(), db, draft); !errors.Is(err, ErrNotFound) {
		t.Errorf("CurrentDocument(draft) = %v, want ErrNotFound", err)
	}
}

// TestACorruptStoredDocumentIsRefused proves the recorded checksum is checked on
// read. Without this the column would be decorative, and a database damaged in
// place would email a customer a document the app cannot vouch for.
func TestACorruptStoredDocumentIsRefused(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	if _, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "doc.pdf", Bytes: samplePDF(100, 0x22),
	}); err != nil {
		t.Fatalf("StoreDocument() error = %v", err)
	}

	// Flip one byte in place, bypassing the store's writer.
	if _, err := db.Exec(`UPDATE invoice_documents SET pdf = CAST(x'00' || substr(pdf, 2) AS BLOB)`); err != nil {
		t.Fatalf("corrupt the stored document: %v", err)
	}

	if _, _, err := CurrentDocument(context.Background(), db, id); err == nil {
		t.Fatal("CurrentDocument() returned corrupted bytes with no error")
	} else if !contains(err.Error(), "corrupt") {
		t.Errorf("error = %q, want it to say the document is corrupt", err)
	}
}

// TestStoreRefusesSuspiciousFilenames is defence in depth over the generator: a
// filename with a path separator or a leading .. must never reach a row that a
// future download route might use as a path.
func TestStoreRefusesSuspiciousFilenames(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	for _, name := range []string{
		"",
		"../../etc/passwd",
		"sub/dir/doc.pdf",
		"back\\slash.pdf",
		"..",
		"new\nline.pdf",
	} {
		name := name
		t.Run(name, func(t *testing.T) {
			_, err := StoreDocument(context.Background(), db, DocumentInput{
				InvoiceID: id, GeneratorVersion: 1, Filename: name, Bytes: samplePDF(10, 0x01),
			})
			if err == nil {
				t.Fatalf("StoreDocument(filename=%q) = nil error, want a refusal", name)
			}
		})
	}
}

// TestStoreRefusesAnEmptyDocument: a zero-byte file is not a document, and the
// schema refuses it too (byte_size > 0).
func TestStoreRefusesAnEmptyDocument(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)

	if _, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "doc.pdf",
	}); err == nil {
		t.Fatal("StoreDocument(empty) = nil error, want a refusal")
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestVoidingAnInvoiceKeepsItsDocument: a void is the correction path (F4.8), and
// the document that was emailed is evidence of what was sent. Voiding must
// therefore keep it, not cascade-delete it — the record of the mistake is part of
// the audit trail, and the number is never reused.
func TestVoidingAnInvoiceKeepsItsDocument(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()
	db := st.DB()
	id := issuedInvoice(t, db)
	if _, err := StoreDocument(context.Background(), db, DocumentInput{
		InvoiceID: id, GeneratorVersion: 1, Filename: "doc.pdf", Bytes: samplePDF(48, 0x33),
	}); err != nil {
		t.Fatalf("StoreDocument() error = %v", err)
	}

	if err := Void(context.Background(), db, id, "wrong amount"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	doc, data, err := CurrentDocument(context.Background(), db, id)
	if err != nil {
		t.Fatalf("the document was lost when the invoice was voided: %v", err)
	}
	if len(data) == 0 || doc.ByteSize != int64(len(data)) {
		t.Error("the document did not survive the void intact")
	}
}

// TestANonexistentInvoiceHasNoDocument: the store reads the invoice's number
// before writing, so an unknown id is a 404 rather than an orphaned row.
func TestANonexistentInvoiceHasNoDocument(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	defer st.Close()

	_, err := StoreDocument(context.Background(), st.DB(), DocumentInput{
		InvoiceID: 9999, GeneratorVersion: 1, Filename: "doc.pdf", Bytes: samplePDF(10, 0x01),
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("StoreDocument(nonexistent) = %v, want ErrNotFound", err)
	}
}
