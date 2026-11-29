package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// storeDB is a migrated encrypted store for these tests, using the same create +
// migrate path production uses.
func storeDB(t *testing.T) *sql.DB {
	t.Helper()
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	t.Cleanup(func() { _ = st.Close() })
	return st.DB()
}

func minimalCustomer(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	id, err := CreateCustomer(context.Background(), db, CustomerInput{Name: name})
	if err != nil {
		t.Fatalf("CreateCustomer(%q) error = %v", name, err)
	}
	return id
}

// TestCustomerMinimumIsAName is F2.1: a name alone creates a working customer, with
// the documented defaults filled in.
func TestCustomerMinimumIsAName(t *testing.T) {
	db := storeDB(t)
	id := minimalCustomer(t, db, "Acme Welding")

	c, err := GetCustomer(context.Background(), db, id)
	if err != nil {
		t.Fatalf("GetCustomer() error = %v", err)
	}
	if c.Name != "Acme Welding" {
		t.Errorf("Name = %q", c.Name)
	}
	if c.Country != "AU" {
		t.Errorf("Country = %q, want the AU default", c.Country)
	}
	if c.Email != "" || c.EmailDisplay != "" {
		t.Errorf("email = %q/%q, want empty for an absent one", c.Email, c.EmailDisplay)
	}
	if c.Archived() {
		t.Error("a new customer is archived")
	}
}

// TestCustomerRoundTrip covers every optional field, because a scan/column-order
// drift is the bug this guards and a name-only test would not catch it.
func TestCustomerRoundTrip(t *testing.T) {
	db := storeDB(t)
	in := CustomerInput{
		Name:             "Acme Welding",
		ContactName:      "Sam Example",
		Email:            "Customer@Example.com",
		Phone:            "0400 000 000",
		ABN:              "12345678901",
		AddressLine1:     "1 Example St",
		AddressLine2:     "Unit 2",
		Suburb:           "Exampletown",
		State:            "NSW",
		Postcode:         "2000",
		Country:          "AU",
		PaymentTermsDays: 30,
		Notes:            "Prefers email.",
	}
	id, err := CreateCustomer(context.Background(), db, in)
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}
	c, err := GetCustomer(context.Background(), db, id)
	if err != nil {
		t.Fatalf("GetCustomer() error = %v", err)
	}
	if c.Name != in.Name || c.ContactName != in.ContactName || c.Phone != in.Phone {
		t.Errorf("scalar fields did not round-trip: %+v", c)
	}
	if c.ABN != in.ABN || c.AddressLine1 != in.AddressLine1 || c.AddressLine2 != in.AddressLine2 {
		t.Errorf("address/ABN did not round-trip: %+v", c)
	}
	if c.Suburb != in.Suburb || c.State != in.State || c.Postcode != in.Postcode {
		t.Errorf("suburb/state/postcode did not round-trip: %+v", c)
	}
	if c.PaymentTermsDays != 30 || c.Notes != in.Notes {
		t.Errorf("terms/notes did not round-trip: %+v", c)
	}
	if c.CreatedAt.IsZero() || c.UpdatedAt.IsZero() {
		t.Error("timestamps are zero after a create")
	}
}

// TestEmailIsNormalisedForComparisonOnly is F2.3: the lowercased form is for
// comparison, the original is preserved for display.
func TestEmailIsNormalisedForComparisonOnly(t *testing.T) {
	db := storeDB(t)
	id, err := CreateCustomer(context.Background(), db, CustomerInput{
		Name: "Acme Welding", Email: "Customer@Example.COM",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() error = %v", err)
	}
	c, err := GetCustomer(context.Background(), db, id)
	if err != nil {
		t.Fatalf("GetCustomer() error = %v", err)
	}
	if c.Email != "customer@example.com" {
		t.Errorf("Email = %q, want the lowercased comparison form", c.Email)
	}
	if c.EmailDisplay != "Customer@Example.COM" {
		t.Errorf("EmailDisplay = %q, want the operator's original", c.EmailDisplay)
	}
}

func TestCustomerValidation(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()

	tests := []struct {
		name  string
		input CustomerInput
		field string
	}{
		{"empty name", CustomerInput{Name: "   "}, "name"},
		{"name too long", CustomerInput{Name: strings.Repeat("a", maxNameLen+1)}, "name"},
		{"bad email", CustomerInput{Name: "Acme", Email: "not-an-email"}, "email"},
		{"email without domain dot", CustomerInput{Name: "Acme", Email: "a@b"}, "email"},
		{"email with trailing dot", CustomerInput{Name: "Acme", Email: "a@b."}, "email"},
		{"email with space", CustomerInput{Name: "Acme", Email: "a b@example.com"}, "email"},
		{"negative terms", CustomerInput{Name: "Acme", PaymentTermsDays: -1}, "payment_terms_days"},
		{"absurd terms", CustomerInput{Name: "Acme", PaymentTermsDays: maxTermsDays + 1}, "payment_terms_days"},
		{"notes too long", CustomerInput{Name: "Acme", Notes: strings.Repeat("x", maxNotesLen+1)}, "notes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateCustomer(ctx, db, tc.input)
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("CreateCustomer() error = %v, want a ValidationError", err)
			}
			if ve.Field != tc.field {
				t.Errorf("error field = %q, want %q", ve.Field, tc.field)
			}
		})
	}
}

// TestCustomerSearchIsParameterisedAndEscaped covers the two SQL concerns the review
// focus names: injection through the search box, and whether a literal % in the
// text is treated as a wildcard.
func TestCustomerSearchIsParameterisedAndEscaped(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()

	minimalCustomer(t, db, "Acme Welding")
	minimalCustomer(t, db, "Beta Pty Ltd")
	// The fixture is chosen so an UNESCAPED wildcard would produce a false match:
	// if % in the search is not escaped, "100%" becomes LIKE '%100%%', which matches
	// "100 items Ltd" too. A single row named "100% Discount Co" would pass either
	// way and prove nothing (found by mutation-testing this very test).
	minimalCustomer(t, db, "100% Discount Co")
	minimalCustomer(t, db, "100 items Ltd")
	// Likewise for _: unescaped, "under_" matches "underXscore" as well.
	minimalCustomer(t, db, "under_score Ltd")
	minimalCustomer(t, db, "underXscore Ltd")

	t.Run("literal percent is not a wildcard", func(t *testing.T) {
		got, err := ListCustomers(ctx, db, ListCustomersOptions{Search: "100%"})
		if err != nil {
			t.Fatalf("ListCustomers() error = %v", err)
		}
		if len(got) != 1 || got[0].Name != "100% Discount Co" {
			t.Errorf("search for 100%% returned %v, want just the literal match", names(got))
		}
	})

	t.Run("literal underscore is not a wildcard", func(t *testing.T) {
		got, err := ListCustomers(ctx, db, ListCustomersOptions{Search: "under_"})
		if err != nil {
			t.Fatalf("ListCustomers() error = %v", err)
		}
		if len(got) != 1 || got[0].Name != "under_score Ltd" {
			t.Errorf("search for under_ returned %v, want only the literal match (an unescaped _ also matches underXscore)", names(got))
		}
	})

	t.Run("substring match on name", func(t *testing.T) {
		got, err := ListCustomers(ctx, db, ListCustomersOptions{Search: "weld"})
		if err != nil {
			t.Fatalf("ListCustomers() error = %v", err)
		}
		if len(got) != 1 || got[0].Name != "Acme Welding" {
			t.Errorf("search for wel produced %v", names(got))
		}
	})

	t.Run("SQL injection attempt is data, not syntax", func(t *testing.T) {
		// A quoting attack: if the search were concatenated into SQL this would
		// either error or return every row.
		got, err := ListCustomers(ctx, db, ListCustomersOptions{Search: `'; DROP TABLE customers; --`})
		if err != nil {
			t.Fatalf("ListCustomers() with an injection attempt error = %v", err)
		}
		if len(got) != 0 {
			t.Errorf("injection search returned %v, want none", names(got))
		}
		// And the table is still there.
		if _, err := ListCustomers(ctx, db, ListCustomersOptions{}); err != nil {
			t.Fatalf("customers table is gone after the injection attempt: %v", err)
		}
	})
}

func names(cs []Customer) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// TestArchiveHidesFromPickersButKeepsTheRow is F2.4.
func TestArchiveHidesFromPickersButKeepsTheRow(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	id := minimalCustomer(t, db, "Acme Welding")

	if err := ArchiveCustomer(ctx, db, id); err != nil {
		t.Fatalf("ArchiveCustomer() error = %v", err)
	}

	live, err := ListCustomers(ctx, db, ListCustomersOptions{})
	if err != nil {
		t.Fatalf("ListCustomers() error = %v", err)
	}
	if len(live) != 0 {
		t.Errorf("archived customer still appears in pickers: %v", names(live))
	}

	all, err := ListCustomers(ctx, db, ListCustomersOptions{IncludeArchived: true})
	if err != nil {
		t.Fatalf("ListCustomers(IncludeArchived) error = %v", err)
	}
	if len(all) != 1 {
		t.Errorf("IncludeArchived returned %d, want 1", len(all))
	}

	// The row still reads, with the archive timestamp set.
	c, err := GetCustomer(ctx, db, id)
	if err != nil {
		t.Fatalf("GetCustomer() on an archived customer error = %v", err)
	}
	if !c.Archived() {
		t.Error("ArchivedAt is zero after archiving")
	}

	// Archiving twice is not an error (a double-click).
	if err := ArchiveCustomer(ctx, db, id); err != nil {
		t.Errorf("second ArchiveCustomer() error = %v, want idempotent success", err)
	}

	// And it can be restored.
	if err := UnarchiveCustomer(ctx, db, id); err != nil {
		t.Fatalf("UnarchiveCustomer() error = %v", err)
	}
	live, _ = ListCustomers(ctx, db, ListCustomersOptions{})
	if len(live) != 1 {
		t.Errorf("restored customer does not appear: %v", names(live))
	}
}

// TestArchiveRefusesToEdit is the rule the schema cannot express on its own: an
// archived row is history, so an update is refused rather than silently applied.
func TestArchiveRefusesToEdit(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	id := minimalCustomer(t, db, "Acme Welding")
	if err := ArchiveCustomer(ctx, db, id); err != nil {
		t.Fatalf("ArchiveCustomer() error = %v", err)
	}

	err := UpdateCustomer(ctx, db, id, CustomerInput{Name: "Renamed"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateCustomer() on an archived customer = %v, want ErrNotFound", err)
	}
	c, _ := GetCustomer(ctx, db, id)
	if c.Name != "Acme Welding" {
		t.Errorf("the archived customer was renamed to %q", c.Name)
	}
}

// TestDeleteRefusesWhileAnInvoiceReferences is F2.4 and the acceptance criterion:
// a hard delete while referenced is refused with a message pointing at archive.
func TestDeleteRefusesWhileAnInvoiceReferences(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	id := minimalCustomer(t, db, "Acme Welding")

	if _, err := db.Exec(
		`INSERT INTO invoices (customer_id, issue_date, due_date, number, issued_at, created_at, updated_at)
		 VALUES (?, '2026-07-01', '2026-07-15', 'INV-2026-0001', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')`,
		id); err != nil {
		t.Fatalf("insert invoice error = %v", err)
	}

	err := DeleteCustomer(ctx, db, id)
	if !errors.Is(err, ErrCustomerReferenced) {
		t.Fatalf("DeleteCustomer() with a referencing invoice = %v, want ErrCustomerReferenced", err)
	}
	if !strings.Contains(err.Error(), "archive") {
		t.Errorf("the refusal does not mention archiving: %v", err)
	}
	// The row is still there.
	if _, err := GetCustomer(ctx, db, id); err != nil {
		t.Errorf("the customer was deleted despite the refusal: %v", err)
	}
}

// TestDeleteSucceedsWhenUnreferenced is the other half: a mistyped customer can be
// removed outright.
func TestDeleteSucceedsWhenUnreferenced(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	id := minimalCustomer(t, db, "Typo Pty Ltd")

	if err := DeleteCustomer(ctx, db, id); err != nil {
		t.Fatalf("DeleteCustomer() error = %v", err)
	}
	if _, err := GetCustomer(ctx, db, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetCustomer() after delete = %v, want ErrNotFound", err)
	}
}

// TestDuplicateNamesIsAdvisory is F2.5: an exact-name match is reported, not blocked.
func TestDuplicateNamesIsAdvisory(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	minimalCustomer(t, db, "Acme Welding")

	dupes, err := DuplicateNames(ctx, db, "Acme Welding", 0)
	if err != nil {
		t.Fatalf("DuplicateNames() error = %v", err)
	}
	if len(dupes) != 1 {
		t.Fatalf("DuplicateNames() = %d, want 1", len(dupes))
	}

	// Creating the duplicate anyway is allowed: the warning is advisory.
	if _, err := CreateCustomer(ctx, db, CustomerInput{Name: "Acme Welding"}); err != nil {
		t.Errorf("CreateCustomer() of a duplicate name = %v, want success (advisory only)", err)
	}
	// And two distinct names are not duplicates.
	if dupes, _ := DuplicateNames(ctx, db, "Beta Pty Ltd", 0); len(dupes) != 0 {
		t.Errorf("DuplicateNames() = %v for a unique name", names(dupes))
	}
}

// TestCustomerOrderIsCaseInsensitive keeps the list readable: "acme" sorts next to
// "Acme", not after every capital letter.
func TestCustomerOrderIsCaseInsensitive(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	for _, n := range []string{"zeta Pty", "Acme Welding", "beta Ltd"} {
		minimalCustomer(t, db, n)
	}
	got, err := ListCustomers(ctx, db, ListCustomersOptions{})
	if err != nil {
		t.Fatalf("ListCustomers() error = %v", err)
	}
	want := []string{"Acme Welding", "beta Ltd", "zeta Pty"}
	if strings.Join(names(got), ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want case-insensitive alphabetical %v", names(got), want)
	}
}

// TestVendorMinimumAndRoundTrip is F3.1/F3.2.
func TestVendorMinimumAndRoundTrip(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()

	id, err := CreateVendor(ctx, db, VendorInput{Name: "Bunnings"})
	if err != nil {
		t.Fatalf("CreateVendor() error = %v", err)
	}
	v, err := GetVendor(ctx, db, id)
	if err != nil {
		t.Fatalf("GetVendor() error = %v", err)
	}
	if v.Name != "Bunnings" {
		t.Errorf("Name = %q", v.Name)
	}

	if err := UpdateVendor(ctx, db, id, VendorInput{Name: "Bunnings Warehouse", Email: "receipts@example.com"}); err != nil {
		t.Fatalf("UpdateVendor() error = %v", err)
	}
	v, _ = GetVendor(ctx, db, id)
	if v.Name != "Bunnings Warehouse" || v.Email != "receipts@example.com" || v.EmailDisplay != "receipts@example.com" {
		t.Errorf("update did not round-trip: %+v", v)
	}
}

func TestVendorValidation(t *testing.T) {
	db := storeDB(t)
	_, err := CreateVendor(context.Background(), db, VendorInput{Name: ""})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "name" {
		t.Errorf("CreateVendor(empty name) error = %v, want a name ValidationError", err)
	}
	_, err = CreateVendor(context.Background(), db, VendorInput{Name: "Bunnings", Email: "bad"})
	if !errors.As(err, &ve) || ve.Field != "email" {
		t.Errorf("CreateVendor(bad email) error = %v, want an email ValidationError", err)
	}
}

func TestVendorArchiveAndDelete(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	id, err := CreateVendor(ctx, db, VendorInput{Name: "Bunnings"})
	if err != nil {
		t.Fatalf("CreateVendor() error = %v", err)
	}

	if err := ArchiveVendor(ctx, db, id); err != nil {
		t.Fatalf("ArchiveVendor() error = %v", err)
	}
	if got, _ := ListVendors(ctx, db, ListVendorsOptions{}); len(got) != 0 {
		t.Errorf("archived vendor appears in the list: %v", got)
	}
	if got, _ := ListVendors(ctx, db, ListVendorsOptions{IncludeArchived: true}); len(got) != 1 {
		t.Errorf("IncludeArchived returned %d, want 1", len(got))
	}

	// A referenced vendor cannot be deleted.
	if _, err := db.Exec(
		`INSERT INTO expenses (vendor_id, spent_on, amount_cents, description, created_at, updated_at)
		 VALUES (?, '2026-07-01', 1000, 'Washers', '2026-07-01T00:00:00Z', '2026-07-01T00:00:00Z')`,
		id); err != nil {
		t.Fatalf("insert expense error = %v", err)
	}
	if err := DeleteVendor(ctx, db, id); !errors.Is(err, ErrVendorReferenced) {
		t.Errorf("DeleteVendor() with a referencing expense = %v, want ErrVendorReferenced", err)
	}
}

// TestAnOversizedSearchIsRefusedOnEveryListScreen is the M13 review's F1. `MaxSearchLen` and
// its check lived in three of the five list screens; /customers and /vendors were missing it,
// so a 100 KB ?q= reached SQLite and came back as `LIKE or GLOB pattern too complex` — an
// unhandled 500 logged at ERROR level for user input. The check is now one helper
// (CheckSearchLen) so a new list screen cannot forget it, and this test covers the two that
// were missing it.
func TestAnOversizedSearchIsRefusedOnEveryListScreen(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	minimalCustomer(t, db, "Acme Welding")
	t.Cleanup(func() {})

	long := strings.Repeat("a", MaxSearchLen+1)
	at := strings.Repeat("a", MaxSearchLen)

	// Over the limit: a ValidationError naming the field, not a driver error.
	if _, err := ListCustomers(ctx, db, ListCustomersOptions{Search: long}); err == nil {
		t.Error("ListCustomers accepted a search over MaxSearchLen")
	} else {
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Field != "q" {
			t.Errorf("ListCustomers over-long search = %v, want a ValidationError on field q", err)
		}
	}
	if _, err := ListVendors(ctx, db, ListVendorsOptions{Search: long}); err == nil {
		t.Error("ListVendors accepted a search over MaxSearchLen")
	} else {
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Field != "q" {
			t.Errorf("ListVendors over-long search = %v, want a ValidationError on field q", err)
		}
	}

	// At the limit: accepted, so the boundary is not off by one.
	if _, err := ListCustomers(ctx, db, ListCustomersOptions{Search: at}); err != nil {
		t.Errorf("ListCustomers rejected a search of exactly MaxSearchLen: %v", err)
	}
	if _, err := ListVendors(ctx, db, ListVendorsOptions{Search: at}); err != nil {
		t.Errorf("ListVendors rejected a search of exactly MaxSearchLen: %v", err)
	}
}
