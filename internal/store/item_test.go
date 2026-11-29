package store

// Item catalogue tests (F3a, M15).
//
// The three properties that matter, in the order they fail in the real world:
//
//  1. a code cannot be duplicated by case, because two "BLT-01"s in a picker is a
//     silent choice between two different prices;
//  2. a code on an issued invoice survives a catalogue edit, because the document is
//     a record (F4.7) — and when the code itself is renamed the *label* travels with
//     it, because a document naming a code the catalogue no longer has is unfindable;
//  3. an item in use cannot be deleted, only archived, because the alternative is a
//     dangling code on a legal record.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

func createItem(t *testing.T, db *sql.DB, code, description string, price money.Cents) int64 {
	t.Helper()
	id, err := CreateItem(context.Background(), db, ItemInput{Code: code, Description: description, UnitPrice: price})
	if err != nil {
		t.Fatalf("CreateItem(%q) error = %v", code, err)
	}
	return id
}

// draftWithItem is a draft carrying one line with a code, for the propagation and delete
// tests.
func draftWithItem(t *testing.T, db *sql.DB, code string) int64 {
	t.Helper()
	cust := minimalCustomer(t, db, "Acme Welding")
	id, err := CreateDraft(context.Background(), db, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  sydDate(t, 2026, time.December, 1),
		DueDate:    sydDate(t, 2026, time.December, 15),
		Lines: []InvoiceLineInput{{
			ItemCode: code, Description: "Gate frame", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(110), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	return id
}

func TestItemCodeIsStoredOnTheLineAndReadBack(t *testing.T) {
	db := storeDB(t)
	createItem(t, db, "GATE-01", "Gate frame, galvanised", money.FromDollars(110))
	invID := draftWithItem(t, db, "GATE-01")

	inv, err := GetInvoice(context.Background(), db, invID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if len(inv.Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(inv.Lines))
	}
	if got := inv.Lines[0].ItemCode; got != "GATE-01" {
		t.Errorf("ItemCode = %q, want %q", got, "GATE-01")
	}
}

// TestItemCodeIsNullWhenAbsent is the migration's promise: a line with no code stores
// NULL, not an empty string, so there is one spelling of "no code".
func TestItemCodeIsNullWhenAbsent(t *testing.T) {
	db := storeDB(t)
	cust := minimalCustomer(t, db, "Acme Welding")
	id, err := CreateDraft(context.Background(), db, InvoiceDraftInput{
		CustomerID: cust,
		IssueDate:  sydDate(t, 2026, time.December, 1),
		DueDate:    sydDate(t, 2026, time.December, 15),
		Lines: []InvoiceLineInput{{
			Description: "Welding", Quantity: money.Qty(1),
			UnitPrice: money.FromDollars(95), Treatment: invoice.TreatmentGST,
		}},
	})
	if err != nil {
		t.Fatalf("CreateDraft() error = %v", err)
	}
	var isNull int
	if err := db.QueryRow(`SELECT item_code IS NULL FROM invoice_lines WHERE invoice_id = ?`, id).Scan(&isNull); err != nil {
		t.Fatalf("read item_code: %v", err)
	}
	if isNull != 1 {
		t.Error("a line with no code did not store NULL")
	}
}

func TestItemCodeUniquenessIgnoresCase(t *testing.T) {
	db := storeDB(t)
	createItem(t, db, "BLT-01", "Bolt", money.FromDollars(2))

	_, err := CreateItem(context.Background(), db, ItemInput{Code: "blt-01", Description: "Bolt again", UnitPrice: money.FromDollars(3)})
	if !errors.Is(err, ErrItemExists) {
		t.Fatalf("CreateItem(blt-01) error = %v, want ErrItemExists", err)
	}
}

func TestItemValidationNamesTheField(t *testing.T) {
	db := storeDB(t)
	cases := []struct {
		name  string
		in    ItemInput
		field string
	}{
		{"no code", ItemInput{Description: "Bolt"}, "code"},
		{"blank code", ItemInput{Code: "   ", Description: "Bolt"}, "code"},
		{"code too long", ItemInput{Code: strings.Repeat("A", 61), Description: "Bolt"}, "code"},
		{"newline in code", ItemInput{Code: "BLT\n01", Description: "Bolt"}, "code"},
		{"no description", ItemInput{Code: "BLT-01"}, "description"},
		{"negative price", ItemInput{Code: "BLT-01", Description: "Bolt", UnitPrice: -1}, "unit_price"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateItem(context.Background(), db, tc.in)
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("CreateItem() error = %v, want a ValidationError", err)
			}
			if ve.Field != tc.field {
				t.Errorf("Field = %q, want %q", ve.Field, tc.field)
			}
		})
	}
}

// TestRenamingTheCodeRewritesTheLines is ADR-018's trade: the code is a label, so a
// rename travels to the documents that carry it, while the amounts never move.
func TestRenamingTheCodeRewritesTheLines(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	id := createItem(t, db, "GATE-01", "Gate frame", money.FromDollars(110))
	invID := draftWithItem(t, db, "GATE-01")

	if err := UpdateItem(ctx, db, id, ItemInput{Code: "GATE-02", Description: "Gate frame", UnitPrice: money.FromDollars(120)}); err != nil {
		t.Fatalf("UpdateItem() error = %v", err)
	}

	inv, err := GetInvoice(ctx, db, invID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if got := inv.Lines[0].ItemCode; got != "GATE-02" {
		t.Errorf("ItemCode = %q after rename, want GATE-02", got)
	}
	// The line's own price is untouched: only the label travelled. This is the half of
	// ADR-018 that stops a catalogue edit from changing a document's money.
	if got := inv.Lines[0].UnitPrice; got != money.FromDollars(110) {
		t.Errorf("UnitPrice = %s after a catalogue price change, want $110.00 (the line's own)", got.Format())
	}
}

// TestRenamingTheCodeIsCaseInsensitive: a line written as "blt-01" belongs to the item
// "BLT-01", so a rename has to catch it too.
func TestRenamingTheCodeIsCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	id := createItem(t, db, "BLT-01", "Bolt", money.FromDollars(2))
	invID := draftWithItem(t, db, "blt-01")

	if err := UpdateItem(ctx, db, id, ItemInput{Code: "BOLT-01", Description: "Bolt", UnitPrice: money.FromDollars(2)}); err != nil {
		t.Fatalf("UpdateItem() error = %v", err)
	}
	inv, err := GetInvoice(ctx, db, invID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if got := inv.Lines[0].ItemCode; got != "BOLT-01" {
		t.Errorf("ItemCode = %q, want BOLT-01", got)
	}
}

func TestDeleteRefusedWhileALineUsesTheCode(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	id := createItem(t, db, "GATE-01", "Gate frame", money.FromDollars(110))
	draftWithItem(t, db, "GATE-01")

	if err := DeleteItem(ctx, db, id); !errors.Is(err, ErrItemInUse) {
		t.Fatalf("DeleteItem() error = %v, want ErrItemInUse", err)
	}
	// It still exists.
	if _, err := GetItem(ctx, db, id); err != nil {
		t.Fatalf("GetItem() after a refused delete error = %v", err)
	}
}

func TestDeleteAllowedOnceNothingUsesTheCode(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	id := createItem(t, db, "GATE-01", "Gate frame", money.FromDollars(110))

	if err := DeleteItem(ctx, db, id); err != nil {
		t.Fatalf("DeleteItem() error = %v", err)
	}
	if _, err := GetItem(ctx, db, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetItem() after delete error = %v, want ErrNotFound", err)
	}
}

// TestArchivingLeavesTheLineAlone is the ordinary removal path.
func TestArchivingLeavesTheLineAlone(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	id := createItem(t, db, "GATE-01", "Gate frame", money.FromDollars(110))
	invID := draftWithItem(t, db, "GATE-01")

	if err := ArchiveItem(ctx, db, id); err != nil {
		t.Fatalf("ArchiveItem() error = %v", err)
	}
	// Gone from the picker.
	items, err := ListItems(ctx, db, ListItemsOptions{})
	if err != nil {
		t.Fatalf("ListItems() error = %v", err)
	}
	if len(items) != 0 {
		t.Errorf("ListItems() = %d items, want 0 (archived hidden)", len(items))
	}
	// Still answers a lookup, so editing an old draft does not blank the row.
	if _, err := FindItem(ctx, db, "GATE-01"); err != nil {
		t.Errorf("FindItem() on an archived item error = %v", err)
	}
	// Still on the document.
	inv, err := GetInvoice(ctx, db, invID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if got := inv.Lines[0].ItemCode; got != "GATE-01" {
		t.Errorf("ItemCode = %q after archiving, want GATE-01", got)
	}
}

// TestItemListSearchIsBounded is the M13 review's lesson applied to a new screen: an
// oversized ?q= is a validation refusal, not a driver error.
func TestItemListSearchIsBounded(t *testing.T) {
	db := storeDB(t)
	_, err := ListItems(context.Background(), db, ListItemsOptions{Search: strings.Repeat("x", MaxSearchLen+1)})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("ListItems() with an oversized search error = %v, want a ValidationError", err)
	}
}

// TestItemCodeSurvivesIssuing is F4.7 applied to the new column: issuing is the moment a
// line becomes part of a legal record, and the code has to be there afterwards.
func TestItemCodeSurvivesIssuing(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	invID := draftWithItem(t, db, "GATE-01")

	seq := NewSequencer(db)
	alloc, err := invoice.NewAllocator(seq, invoice.NumberLayout)
	if err != nil {
		t.Fatalf("NewAllocator() error = %v", err)
	}
	if _, err := Issue(ctx, db, alloc, invID); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	issued, err := GetInvoice(ctx, db, invID, true)
	if err != nil {
		t.Fatalf("GetInvoice() after issue error = %v", err)
	}
	if got := issued.Lines[0].ItemCode; got != "GATE-01" {
		t.Errorf("ItemCode = %q on the issued invoice, want GATE-01", got)
	}
	// And the issued line cannot be rewritten by a catalogue rename in a way that touches
	// money, which TestRenamingTheCodeRewritesTheLines pins from the draft side.
	if got := issued.Lines[0].UnitPrice; got != money.FromDollars(110) {
		t.Errorf("UnitPrice = %s on the issued invoice", got.Format())
	}
}
