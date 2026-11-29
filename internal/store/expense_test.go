package store

// Expense store tests (M10, F6). The properties worth breaking, in order:
//
//   - GST defaults to one eleventh when registered, zero when not, and an explicit
//     value always wins (F6.2);
//   - the schema refuses GST larger than the amount, so no code path can record it;
//   - a receipt is stored under a generated key, never the uploaded name (F6.4);
//   - the app never expires a receipt (F12.8), but a deliberate removal or an expense
//     deletion does remove one;
//   - an expense matched to a bank line cannot be deleted out from under it;
//   - FY filtering is exact at the 30 June / 1 July boundary.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// testBlobs returns a blob store in a temp directory.
func testBlobs(t *testing.T) *BlobStore {
	t.Helper()
	b, err := NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewBlobStore() error = %v", err)
	}
	return b
}

// mustExpense creates an expense and fails the test on error.
func mustExpense(t *testing.T, db *sql.DB, amount money.Cents, desc string) int64 {
	t.Helper()
	id, err := CreateExpense(context.Background(), db, testBlobs(t), false, ExpenseInput{
		SpentOn:     "2026-08-10",
		Amount:      amount,
		Description: desc,
	})
	if err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}
	return id
}

// gstOf creates an expense with the given registration flag and returns the stored GST.
func gstOf(t *testing.T, db *sql.DB, registered bool, in ExpenseInput) money.Cents {
	t.Helper()
	id, err := CreateExpense(context.Background(), db, testBlobs(t), registered, in)
	if err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}
	e, err := GetExpense(context.Background(), db, id)
	if err != nil {
		t.Fatalf("GetExpense() error = %v", err)
	}
	return e.GST
}

func cents(n *money.Cents) *money.Cents { return n }

// TestGSTDefaultsToEleventhWhenRegistered is F6.2's first half.
func TestGSTDefaultsToEleventhWhenRegistered(t *testing.T) {
	db := storeDB(t)
	cases := []struct {
		amount, want money.Cents
	}{
		{money.FromDollars(110), money.FromDollars(10)},
		{money.FromDollars(11), money.FromDollars(1)},
		{money.FromDollars(100), money.Cents(909)}, // 100/11 = 9.09…
		{money.Cents(1), money.Cents(0)},           // 1/11 = 0.09 → 0 half-up? no: 0.0909 → 0
		{money.Cents(6), money.Cents(1)},           // 6/11 = 0.545 → 1
	}
	for _, c := range cases {
		got := gstOf(t, db, true, ExpenseInput{
			SpentOn: "2026-08-10", Amount: c.amount, Description: "test",
		})
		if got != c.want {
			t.Errorf("GST of %s = %s, want %s", c.amount.Format(), got.Format(), c.want.Format())
		}
	}
}

// TestGSTIsZeroWhenNotRegistered is F6.2's second half, and the reason the flag exists:
// an unregistered business cannot claim a credit, so recording one would make the P&L
// misleading.
func TestGSTIsZeroWhenNotRegistered(t *testing.T) {
	db := storeDB(t)
	for _, amount := range []money.Cents{money.FromDollars(110), money.Cents(1), money.FromDollars(9999)} {
		got := gstOf(t, db, false, ExpenseInput{
			SpentOn: "2026-08-10", Amount: amount, Description: "test",
		})
		if !got.IsZero() {
			t.Errorf("GST of %s with GST_REGISTERED=false = %s, want 0", amount.Format(), got.Format())
		}
	}
}

// TestAnExplicitGSTAlwaysWins covers the override, including the case that matters most:
// an owner typing 0 for a GST-free purchase must not get the computed sixth back.
func TestAnExplicitGSTAlwaysWins(t *testing.T) {
	db := storeDB(t)
	for _, registered := range []bool{true, false} {
		zero := money.Cents(0)
		if got := gstOf(t, db, registered, ExpenseInput{
			SpentOn: "2026-08-10", Amount: money.FromDollars(110), GST: cents(&zero), Description: "GST-free",
		}); !got.IsZero() {
			t.Errorf("registered=%v: an explicit zero GST stored as %s", registered, got.Format())
		}

		odd := money.FromDollars(3)
		if got := gstOf(t, db, registered, ExpenseInput{
			SpentOn: "2026-08-10", Amount: money.FromDollars(110), GST: cents(&odd), Description: "manual",
		}); got != odd {
			t.Errorf("registered=%v: an explicit %s stored as %s", registered, odd.Format(), got.Format())
		}
	}
}

// TestGSTLargerThanTheAmountIsRefused checks the store's boundary message, and then the
// schema's own CHECK with a direct insert: a future caller that forgets to validate must
// still be unable to record GST larger than the amount it is a component of.
func TestGSTLargerThanTheAmountIsRefused(t *testing.T) {
	db := storeDB(t)
	tooMuch := money.FromDollars(20)
	_, err := CreateExpense(context.Background(), db, testBlobs(t), true, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(10), GST: cents(&tooMuch), Description: "nope",
	})
	if err == nil {
		t.Fatal("CreateExpense() accepted GST larger than the amount")
	}

	now := formatTime(time.Now())
	_, rawErr := db.Exec(
		`INSERT INTO expenses (spent_on, amount_cents, gst_cents, description, created_at, updated_at)
		 VALUES ('2026-08-10', 1000, 2000, 'raw', ?, ?)`, now, now)
	if rawErr == nil {
		t.Fatal("a raw insert recorded gst_cents > amount_cents; the schema CHECK is missing")
	}
}

// TestZeroAndNegativeAmountsAreRefused keeps a meaningless row out of the P&L.
func TestZeroAndNegativeAmountsAreRefused(t *testing.T) {
	db := storeDB(t)
	for _, amount := range []money.Cents{0, money.Cents(-1), money.FromDollars(-500)} {
		_, err := CreateExpense(context.Background(), db, testBlobs(t), false, ExpenseInput{
			SpentOn: "2026-08-10", Amount: amount, Description: "bad",
		})
		if err == nil {
			t.Errorf("CreateExpense() accepted the amount %d cents", int64(amount))
		}
	}
}

// TestABlankDescriptionIsRefused: an expense with no description is unidentifiable in a
// P&L and in a receipt folder five years later.
func TestABlankDescriptionIsRefused(t *testing.T) {
	db := storeDB(t)
	for _, desc := range []string{"", "   ", "\t\n"} {
		_, err := CreateExpense(context.Background(), db, testBlobs(t), false, ExpenseInput{
			SpentOn: "2026-08-10", Amount: money.FromDollars(10), Description: desc,
		})
		var ve *ValidationError
		if err == nil || !asValidation(err, &ve) || ve.Field != "description" {
			t.Errorf("description %q: error = %v, want a ValidationError on description", desc, err)
		}
	}
}

// TestReceiptIsStoredUnderAGeneratedKey is F6.4: the uploaded name is a label, never a
// path. The classic attack is in the name.
func TestReceiptIsStoredUnderAGeneratedKey(t *testing.T) {
	db := storeDB(t)
	blobs := testBlobs(t)
	const hostile = "../../etc/passwd.pdf"

	id, err := CreateExpense(context.Background(), db, blobs, false, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{
			OriginalName: hostile,
			ContentType:  ContentTypePDF,
			Bytes:        []byte("%PDF-1.4 synthetic receipt"),
		},
	})
	if err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}
	e, err := GetExpense(context.Background(), db, id)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidBlobKey(e.ReceiptKey) {
		t.Fatalf("receipt key %q is not 32 lowercase hex characters", e.ReceiptKey)
	}
	if strings.ContainsAny(e.ReceiptKey, "./\\") {
		t.Errorf("receipt key %q contains a path character", e.ReceiptKey)
	}
	// The file is inside the blobs directory, and nowhere else.
	entries, err := os.ReadDir(blobs.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("blobs directory holds %d entries, want 1", len(entries))
	}
	if got := entries[0].Name(); got != e.ReceiptKey+".bin" {
		t.Errorf("stored file = %q, want %q", got, e.ReceiptKey+".bin")
	}
	// The uploaded name is kept as a label, and only as a label.
	meta, err := ReceiptFor(context.Background(), db, e.ReceiptKey)
	if err != nil {
		t.Fatal(err)
	}
	if meta.OriginalName != "passwd.pdf" {
		t.Errorf("stored label = %q, want the base name only", meta.OriginalName)
	}
}

// TestAnEmptyOrUnsupportedReceiptIsRefused keeps the volume free of junk and the
// download path free of types that are not a PDF or an image (S10).
func TestAnEmptyOrUnsupportedReceiptIsRefused(t *testing.T) {
	db := storeDB(t)
	cases := []struct {
		name string
		in   *ReceiptUpload
	}{
		{"empty", &ReceiptUpload{OriginalName: "a.pdf", ContentType: ContentTypePDF, Bytes: nil}},
		{"html", &ReceiptUpload{OriginalName: "a.html", ContentType: "text/html", Bytes: []byte("<script>")}},
		{"octet", &ReceiptUpload{OriginalName: "a.bin", ContentType: "application/octet-stream", Bytes: []byte{0x00}}},
	}
	for _, c := range cases {
		_, err := CreateExpense(context.Background(), db, testBlobs(t), false, ExpenseInput{
			SpentOn: "2026-08-10", Amount: money.FromDollars(10), Description: "x", Receipt: c.in,
		})
		if err == nil {
			t.Errorf("%s receipt was accepted", c.name)
		}
	}
}

// TestAFailedCreateLeavesNoReceiptFile is the orphan rule. A receipt is never expired by
// the app, so a file left behind by a rolled-back transaction would be permanent.
func TestAFailedCreateLeavesNoReceiptFile(t *testing.T) {
	db := storeDB(t)
	blobs := testBlobs(t)
	before, err := os.ReadDir(blobs.Dir())
	if err != nil {
		t.Fatal(err)
	}

	// An invalid vendor id fails after the blob has been written.
	_, err = CreateExpense(context.Background(), db, blobs, false, ExpenseInput{
		VendorID: 999999,
		SpentOn:  "2026-08-10", Amount: money.FromDollars(10), Description: "x",
		Receipt: &ReceiptUpload{OriginalName: "r.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 x")},
	})
	if err == nil {
		t.Fatal("CreateExpense() accepted a vendor that does not exist")
	}
	after, err := os.ReadDir(blobs.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("a failed create left %d files behind (was %d)", len(after)-len(before), len(before))
	}
}

// TestEditingWithoutAnUploadKeepsTheReceipt is the rule that protects a five-year
// business record from an edit form that simply did not include a file.
func TestEditingWithoutAnUploadKeepsTheReceipt(t *testing.T) {
	db := storeDB(t)
	blobs := testBlobs(t)
	ctx := context.Background()

	id, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{OriginalName: "r.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 keep")},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := GetExpense(ctx, db, id)

	if err := UpdateExpense(ctx, db, blobs, false, id, ExpenseInput{
		SpentOn: "2026-08-11", Amount: money.FromDollars(55), Description: "Materials (corrected)",
	}); err != nil {
		t.Fatalf("UpdateExpense() error = %v", err)
	}
	after, _ := GetExpense(ctx, db, id)
	if after.ReceiptKey != before.ReceiptKey {
		t.Errorf("an edit without an upload changed the receipt from %q to %q", before.ReceiptKey, after.ReceiptKey)
	}
	if _, err := os.Stat(filepath.Join(blobs.Dir(), after.ReceiptKey+".bin")); err != nil {
		t.Errorf("the receipt file is gone after an edit: %v", err)
	}
}

// TestRemovingAReceiptIsDeliberate: only an explicit removal deletes the file.
func TestRemovingAReceiptIsDeliberate(t *testing.T) {
	db := storeDB(t)
	blobs := testBlobs(t)
	ctx := context.Background()

	id, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{OriginalName: "r.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 gone")},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := GetExpense(ctx, db, id)

	if err := UpdateExpense(ctx, db, blobs, false, id, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		RemoveReceipt: true,
	}); err != nil {
		t.Fatalf("UpdateExpense() error = %v", err)
	}
	after, _ := GetExpense(ctx, db, id)
	if after.ReceiptKey != "" {
		t.Errorf("receipt key = %q after an explicit removal", after.ReceiptKey)
	}
	if _, err := os.Stat(filepath.Join(blobs.Dir(), before.ReceiptKey+".bin")); !os.IsNotExist(err) {
		t.Errorf("the file survived an explicit removal: %v", err)
	}
}

// TestAReplacedReceipt'sOldFileGoesOnlyAfterTheRowMovesOn.
func TestAReplacedReceiptDropsTheOldFile(t *testing.T) {
	db := storeDB(t)
	blobs := testBlobs(t)
	ctx := context.Background()

	id, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{OriginalName: "old.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 old")},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := GetExpense(ctx, db, id)

	if err := UpdateExpense(ctx, db, blobs, false, id, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{OriginalName: "new.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 new")},
	}); err != nil {
		t.Fatalf("UpdateExpense() error = %v", err)
	}
	after, _ := GetExpense(ctx, db, id)
	if after.ReceiptKey == before.ReceiptKey {
		t.Fatal("the replacement did not change the key")
	}
	if _, err := os.Stat(filepath.Join(blobs.Dir(), before.ReceiptKey+".bin")); !os.IsNotExist(err) {
		t.Errorf("the superseded receipt is still on disk: %v", err)
	}
	got, err := blobs.Read(after.ReceiptKey)
	if err != nil {
		t.Fatalf("reading the new receipt: %v", err)
	}
	if !bytes.Contains(got, []byte("new")) {
		t.Error("the stored bytes are not the replacement's")
	}
}

// TestAMatchedExpenseCannotBeDeleted: the link is evidence about a statement line.
func TestAMatchedExpenseCannotBeDeleted(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	expenseID := mustExpense(t, db, money.FromDollars(100), "Materials")

	rows := []BankTransactionInput{
		{Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Transfer out",
			Amount: dollarsCents(-100, 0), Balance: dollarsCents(900, 0), HasBalance: true},
	}
	importFixture(t, db, acct, rows, "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	if err := MatchToExpense(context.Background(), db, lines[0].ID, expenseID, money.FromDollars(100)); err != nil {
		t.Fatalf("MatchToExpense() error = %v", err)
	}

	if err := DeleteExpense(context.Background(), db, testBlobs(t), expenseID); err == nil {
		t.Fatal("DeleteExpense() deleted an expense matched to a bank line")
	}
	if _, err := GetExpense(context.Background(), db, expenseID); err != nil {
		t.Errorf("the expense was removed anyway: %v", err)
	}
}

// TestDeleteRemovesAnUnmatchedExpenseAndItsReceipt is the deliberate-deletion path.
func TestDeleteRemovesAnUnmatchedExpenseAndItsReceipt(t *testing.T) {
	db := storeDB(t)
	blobs := testBlobs(t)
	ctx := context.Background()

	id, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{OriginalName: "r.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 del")},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := GetExpense(ctx, db, id)
	if err := DeleteExpense(ctx, db, blobs, id); err != nil {
		t.Fatalf("DeleteExpense() error = %v", err)
	}
	if _, err := GetExpense(ctx, db, id); err == nil {
		t.Error("the expense row survived")
	}
	if _, err := os.Stat(filepath.Join(blobs.Dir(), e.ReceiptKey+".bin")); !os.IsNotExist(err) {
		t.Errorf("the receipt survived a deliberate expense deletion: %v", err)
	}
}

// TestExpensesFilterAcrossTheFYBoundary is F6.3's feed into F8: 30 June is in the old
// year and 1 July in the new one, and a 5-August expense is in neither FY2024-25.
func TestExpensesFilterAcrossTheFYBoundary(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	for _, day := range []string{"2026-06-30", "2026-07-01", "2026-08-05"} {
		if _, err := CreateExpense(ctx, db, testBlobs(t), false, ExpenseInput{
			SpentOn: day, Amount: money.FromDollars(10), Description: "on " + day,
		}); err != nil {
			t.Fatalf("CreateExpense(%s) error = %v", day, err)
		}
	}

	old, err := ListExpenses(ctx, db, ExpenseFilters{FY: "2025-26"})
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 1 || !strings.Contains(old[0].Description, "2026-06-30") {
		t.Errorf("FY2025-26 = %v, want only the 30 June expense", descriptions(old))
	}

	next, err := ListExpenses(ctx, db, ExpenseFilters{FY: "2026-27"})
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 2 {
		t.Errorf("FY2026-27 = %v, want the 1 July and 5 August expenses", descriptions(next))
	}
}

// TestCategoryAndTotalsAgreeWithTheRows keeps the header arithmetic honest: the sum shown
// must be the sum of what is listed, including uncategorised rows.
func TestCategoryAndTotalsAgreeWithTheRows(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	inputs := []ExpenseInput{
		{SpentOn: "2026-08-01", Amount: money.FromDollars(100), Description: "a", Category: "Materials"},
		{SpentOn: "2026-08-02", Amount: money.FromDollars(50), Description: "b", Category: "Materials"},
		{SpentOn: "2026-08-03", Amount: money.FromDollars(25), Description: "c", Category: ""},
	}
	for _, in := range inputs {
		if _, err := CreateExpense(ctx, db, testBlobs(t), true, in); err != nil {
			t.Fatalf("CreateExpense() error = %v", err)
		}
	}

	totals, err := SumExpenses(ctx, db, ExpenseFilters{})
	if err != nil {
		t.Fatal(err)
	}
	if totals.Count != 3 || totals.Amount != money.FromDollars(175) {
		t.Errorf("totals = %d rows / %s, want 3 / $175.00", totals.Count, totals.Amount.Format())
	}

	cats, err := ExpenseTotalsByCategory(ctx, db, ExpenseFilters{})
	if err != nil {
		t.Fatal(err)
	}
	var sum money.Cents
	for _, c := range cats {
		sum = sum.Add(c.Amount)
	}
	if sum != totals.Amount {
		t.Errorf("categories sum to %s but the total is %s", sum.Format(), totals.Amount.Format())
	}
	if len(cats) != 2 || cats[0].Category != "Materials" {
		t.Errorf("categories = %+v, want Materials first by amount", cats)
	}
	// The uncategorised row must be present, not dropped.
	var sawUncategorised bool
	for _, c := range cats {
		if c.Category == "Uncategorised" {
			sawUncategorised = true
		}
	}
	if !sawUncategorised {
		t.Error("the uncategorised expense is missing from the breakdown; its total would not add up")
	}
}

// TestGSTTotalsAreSummedInCents: no float, and the GST headline is the sum of the stored
// amounts, not a recomputation that could disagree with the rows.
func TestGSTTotalsAreSummedInCents(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	for _, amount := range []money.Cents{money.FromDollars(11), money.FromDollars(110)} {
		if _, err := CreateExpense(ctx, db, testBlobs(t), true, ExpenseInput{
			SpentOn: "2026-08-01", Amount: amount, Description: "gst " + amount.Format(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	totals, err := SumExpenses(ctx, db, ExpenseFilters{})
	if err != nil {
		t.Fatal(err)
	}
	if totals.GST != money.FromDollars(11) {
		t.Errorf("GST total = %s, want $11.00 (1 + 10)", totals.GST.Format())
	}
}

// TestCategoriesAreASuggestedListAlsoAcceptsFreeText is F6.1: a fixed list plus free
// text, so a new kind of spending does not need a migration.
func TestCategoriesAreASuggestedListAlsoAcceptsFreeText(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	if len(ExpenseCategories()) == 0 {
		t.Fatal("ExpenseCategories() is empty")
	}
	id, err := CreateExpense(ctx, db, testBlobs(t), false, ExpenseInput{
		SpentOn: "2026-08-01", Amount: money.FromDollars(10), Description: "x", Category: "Welding gas",
	})
	if err != nil {
		t.Fatalf("a free-text category was refused: %v", err)
	}
	e, _ := GetExpense(ctx, db, id)
	if e.Category != "Welding gas" {
		t.Errorf("category = %q, want the free text", e.Category)
	}
}

// descriptions is a test helper for readable failures.
func descriptions(list []Expense) []string {
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, e.Description)
	}
	return out
}

// asValidation is errors.As specialised for the inline-error test above, kept here so
// the import list stays honest about what it uses.
func asValidation(err error, target **ValidationError) bool {
	ve, ok := err.(*ValidationError)
	if ok {
		*target = ve
	}
	return ok
}

// TestValidBlobKeyIsTheOnlyPathGuard is the M10 review's F5.
//
// `ValidBlobKey` is the sole thing standing between a submitted key and a path, and with
// it weakened to `return true` the whole suite stayed green — because the web test's
// traversal keys 404 from the database lookup before the key is ever used as a path. This
// table tests the guard itself, so a regression cannot pass as a 404.
func TestValidBlobKeyIsTheOnlyPathGuard(t *testing.T) {
	valid := []string{
		"0123456789abcdef0123456789abcdef",
		"ffffffffffffffffffffffffffffffff",
	}
	for _, k := range valid {
		if !ValidBlobKey(k) {
			t.Errorf("ValidBlobKey(%q) = false, want true", k)
		}
	}

	invalid := []string{
		"",
		"..",
		"../victim",
		"../../etc/passwd",
		"/etc/passwd",
		"..%2fvictim",
		"0123456789abcdef0123456789abcde",   // 31
		"0123456789abcdef0123456789abcdef0", // 33
		"0123456789ABCDEF0123456789ABCDEF",  // uppercase
		"0123456789abcdef0123456789abcdeg",  // non-hex
		"0123456789abcdef0123456789abcde\x00",
		"0123456789abcdef0123456789abcde/",
		"0123456789abcdef0123456789abcde.",
	}
	for _, k := range invalid {
		if ValidBlobKey(k) {
			t.Errorf("ValidBlobKey(%q) = true, want false", k)
		}
	}
}

// TestReadRefusesATraversalKey is the same guard at the function that opens the file.
func TestReadRefusesATraversalKey(t *testing.T) {
	dir := t.TempDir()
	blobs, err := NewBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A file one level above the blobs directory, which a traversal key would reach.
	secret := filepath.Join(dir, "victim")
	if err := os.WriteFile(secret, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"../victim", "../../etc/passwd", "..%2fvictim"} {
		data, err := blobs.Read(key)
		if err == nil {
			t.Errorf("Read(%q) returned %q, want a refusal", key, data)
			continue
		}
		// The refusal must be the key guard's own ValidationError, not an incidental
		// "file not found" from the join. Without this assertion, deleting Read's check
		// still "refuses" (the path it builds does not exist) and the guard rots
		// silently — the M10 review's F5 in its second form.
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Field != "receipt" {
			t.Errorf("Read(%q) error = %v, want a ValidationError on receipt from the key guard", key, err)
		}
	}
}

// TestAnOversizedReceiptIsRefusedByTheStore is the M10 review's N-1 at the store layer.
func TestAnOversizedReceiptIsRefusedByTheStore(t *testing.T) {
	blobs := testBlobs(t)
	big := make([]byte, maxReceiptBytes+1)
	if _, err := blobs.Put(big, ContentTypePDF, "big.pdf"); err == nil {
		t.Fatal("the store accepted a receipt over its cap")
	}

	// And exactly at the cap is accepted, so the boundary is not off by one.
	exact := make([]byte, maxReceiptBytes)
	stored, err := blobs.Put(exact, ContentTypePDF, "exact.pdf")
	if err != nil {
		t.Fatalf("the store refused a receipt exactly at the cap: %v", err)
	}
	blobs.Discard(stored.Key)
}

// TestATamperedBlobFailsVerification is the store half of the M10 review's F2.
func TestATamperedBlobFailsVerification(t *testing.T) {
	db := storeDB(t)
	dir := t.TempDir()
	blobs, err := NewBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	id, err := CreateExpense(ctx, db, blobs, false, ExpenseInput{
		SpentOn: "2026-08-10", Amount: money.FromDollars(50), Description: "Materials",
		Receipt: &ReceiptUpload{OriginalName: "r.pdf", ContentType: ContentTypePDF, Bytes: []byte("%PDF-1.4 original")},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := GetExpense(ctx, db, id)

	// The untouched bytes verify, and the hash is the uploaded content's.
	if _, got, err := blobs.ReadVerified(ctx, db, e.ReceiptKey); err != nil {
		t.Fatalf("ReadVerified() on an untouched receipt = %v", err)
	} else if want := sha256Hex([]byte("%PDF-1.4 original")); got != want {
		t.Errorf("recorded hash = %s, want the uploaded bytes' %s", got, want)
	}

	// Changed bytes are a hard error, not a warning.
	path := filepath.Join(dir, "blobs", e.ReceiptKey+".bin")
	if err := os.WriteFile(path, []byte("%PDF-1.4 tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := blobs.ReadVerified(ctx, db, e.ReceiptKey); err == nil {
		t.Fatal("ReadVerified() served bytes that no longer match the recorded checksum")
	}
}

// TestTotalsForRowsIsHandChecked pins the M11 refactor that closed the M10 review's N-11
// (`/expenses` ran the same filter three times per request to produce its header, its
// breakdown and its rows). `SumExpenses` and `ExpenseTotalsByCategory` now delegate to
// `TotalsForRows`, so comparing the three against each other would be a comparison of one
// function with itself — a test that passes no matter what the arithmetic does. The
// expected figures are therefore written out by hand from the fixture.
func TestTotalsForRowsIsHandChecked(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	// 100 + 50 = 150 in Materials, 25 uncategorised, 11 in Other. Total $186.00, on a
	// registered business so GST is 1/11 of each, half-up: 909, 455, 227, 100 cents.
	for _, in := range []ExpenseInput{
		{SpentOn: "2026-08-01", Amount: money.FromDollars(100), Description: "a", Category: "Materials"},
		{SpentOn: "2026-08-02", Amount: money.FromDollars(50), Description: "b", Category: "Materials"},
		{SpentOn: "2026-08-03", Amount: money.FromDollars(25), Description: "c", Category: ""},
		{SpentOn: "2026-08-04", Amount: money.FromDollars(11), Description: "d", Category: "Other"},
	} {
		if _, err := CreateExpense(ctx, db, testBlobs(t), true, in); err != nil {
			t.Fatalf("CreateExpense() error = %v", err)
		}
	}

	rows, err := ListExpenses(ctx, db, ExpenseFilters{})
	if err != nil {
		t.Fatalf("ListExpenses() error = %v", err)
	}
	totals, cats := TotalsForRows(rows)

	if totals.Count != 4 {
		t.Errorf("count = %d, want 4", totals.Count)
	}
	if want := money.FromDollars(186); totals.Amount != want {
		t.Errorf("total = %s, want %s", totals.Amount.Format(), want.Format())
	}
	// 909 + 455 + 227 + 100 cents. (Worked out by hand, then confirmed against
	// money.GSTOfInclusive: $50.00 is 455 cents, not 454 — 5000/11 = 454.5, rounded up.)
	if want := money.Cents(909 + 455 + 227 + 100); totals.GST != want {
		t.Errorf("GST = %s, want %s", totals.GST.Format(), want.Format())
	}

	// Largest first: Materials 150, Uncategorised 25, Other 11.
	want := []struct {
		name   string
		amount money.Cents
		count  int
	}{
		{"Materials", money.FromDollars(150), 2},
		{"Uncategorised", money.FromDollars(25), 1},
		{"Other", money.FromDollars(11), 1},
	}
	if len(cats) != len(want) {
		t.Fatalf("categories = %+v, want %d rows", cats, len(want))
	}
	for i := range want {
		if cats[i].Category != want[i].name || cats[i].Amount != want[i].amount || cats[i].Count != want[i].count {
			t.Errorf("category %d = %+v, want %s / %s / %d",
				i, cats[i], want[i].name, want[i].amount.Format(), want[i].count)
		}
	}

	// And the two query-path wrappers still agree with those figures, which is now a
	// check of the wrappers rather than of the arithmetic.
	sum, err := SumExpenses(ctx, db, ExpenseFilters{})
	if err != nil {
		t.Fatalf("SumExpenses() error = %v", err)
	}
	if sum != totals {
		t.Errorf("SumExpenses = %+v, TotalsForRows = %+v", sum, totals)
	}
	byCategory, err := ExpenseTotalsByCategory(ctx, db, ExpenseFilters{})
	if err != nil {
		t.Fatalf("ExpenseTotalsByCategory() error = %v", err)
	}
	if len(byCategory) != len(cats) {
		t.Errorf("ExpenseTotalsByCategory returned %d rows, TotalsForRows %d", len(byCategory), len(cats))
	}
}

// TestTotalsForRowsAgreesWithASQLSum is the independent check the M11 review's F6 asked
// for. `SumExpenses` and `ExpenseTotalsByCategory` now delegate to `TotalsForRows`, so
// comparing them with each other compares one function with itself. This compares the Go
// arithmetic with the database's own aggregate over the same rows, which is the only
// remaining independent implementation and therefore the only check that can disagree.
func TestTotalsForRowsAgreesWithASQLSum(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	for _, in := range []ExpenseInput{
		{SpentOn: "2026-08-01", Amount: money.FromDollars(100), Description: "a", Category: "Materials"},
		{SpentOn: "2026-08-02", Amount: money.FromDollars(50), Description: "b", Category: "Materials"},
		{SpentOn: "2026-08-03", Amount: money.FromDollars(25), Description: "c", Category: ""},
		{SpentOn: "2026-08-04", Amount: money.FromDollars(11), Description: "d", Category: "Other"},
		// Outside the FY the report will ask for, so a filter bug is visible.
		{SpentOn: "2027-08-01", Amount: money.FromDollars(999), Description: "next year", Category: "Materials"},
	} {
		if _, err := CreateExpense(ctx, db, testBlobs(t), true, in); err != nil {
			t.Fatalf("CreateExpense() error = %v", err)
		}
	}

	// The filter the report uses for FY2026-27, and the same rows the list screen shows.
	filters := ExpenseFilters{FY: "2026-27"}
	rows, err := ListExpenses(ctx, db, filters)
	if err != nil {
		t.Fatalf("ListExpenses() error = %v", err)
	}
	totals, _ := TotalsForRows(rows)

	var sqlCount int
	var sqlAmount, sqlGST int64
	if err := db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(sum(amount_cents), 0), coalesce(sum(gst_cents), 0)
		   FROM expenses WHERE spent_on BETWEEN '2026-07-01' AND '2027-06-30'`).
		Scan(&sqlCount, &sqlAmount, &sqlGST); err != nil {
		t.Fatalf("SQL aggregate: %v", err)
	}
	if totals.Count != sqlCount {
		t.Errorf("count = %d, SQL says %d", totals.Count, sqlCount)
	}
	if int64(totals.Amount) != sqlAmount {
		t.Errorf("amount = %d cents, SQL says %d", int64(totals.Amount), sqlAmount)
	}
	if int64(totals.GST) != sqlGST {
		t.Errorf("GST = %d cents, SQL says %d", int64(totals.GST), sqlGST)
	}
	// The fixture must actually exercise the FY boundary.
	if sqlCount != 4 {
		t.Errorf("the FY filter selected %d rows, want 4 — the fixture is not testing the boundary", sqlCount)
	}
}

// TestDeletingAnExpenseRecordsWhatItWas is the M10 review's N-4, closed in M13. The delete is
// still hard (F12.8 forbids *automatic* deletion; a soft delete would need a filter in every
// read, and that is a bigger decision than this), but it now writes an audit row **in the same
// transaction** recording what was deleted — the description, the date, the amount, the GST and
// whether a receipt went with it. Before this, the store was silent and only a handler chose to
// log, so a caller that forgot destroyed a five-year ATO record with no trace.
func TestDeletingAnExpenseRecordsWhatItWas(t *testing.T) {
	db := storeDB(t)
	ctx := context.Background()
	blobs := testBlobs(t)
	id, err := CreateExpense(ctx, db, blobs, true, ExpenseInput{
		SpentOn: "2026-09-02", Amount: money.FromDollars(220), Description: "Steel order",
		Category: "Materials",
		Receipt: &ReceiptUpload{
			OriginalName: "invoice.pdf", ContentType: ContentTypePDF,
			Bytes: []byte("%PDF-1.4 synthetic receipt"),
		},
	})
	if err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}

	if err := DeleteExpense(ctx, db, blobs, id); err != nil {
		t.Fatalf("DeleteExpense() error = %v", err)
	}

	var detail string
	err = db.QueryRowContext(ctx,
		`SELECT coalesce(detail, '') FROM audit_log
		  WHERE entity = 'expense' AND entity_id = ? AND action = 'deleted'
		  ORDER BY id DESC LIMIT 1`, id).Scan(&detail)
	if err != nil {
		t.Fatalf("no audit row was written for the deleted expense: %v", err)
	}
	for _, want := range []string{"Steel order", "2026-09-02", "$220.00", "$20.00", "receipt discarded"} {
		if !strings.Contains(detail, want) {
			t.Errorf("the audit row is missing %q: %s", want, detail)
		}
	}

	// The expense itself is gone.
	if _, err := GetExpense(ctx, db, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetExpense after delete = %v, want ErrNotFound", err)
	}
}

// TestUncategorisedDrillThroughFindsTheRows is M14's F8.8 fix.
//
// The P&L groups rows with no category under the label "Uncategorised" and links the total to
// /expenses?category=Uncategorised. The list filtered `e.category = ?` literally, and the stored
// value is NULL, so the link behind a non-zero total returned nothing. "A figure that is not
// stated cannot be checked" — here it was stated and could not be checked.
func TestUncategorisedDrillThroughFindsTheRows(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)

	if _, err := CreateExpense(ctx, db, testBlobs(t), false, ExpenseInput{
		SpentOn: "2026-08-01", Amount: 10000, Description: "Steel", Category: "Materials",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateExpense(ctx, db, testBlobs(t), false, ExpenseInput{
		SpentOn: "2026-08-02", Amount: 2500, Description: "Sundries", // no category
	}); err != nil {
		t.Fatal(err)
	}

	rows, err := ListExpenses(ctx, db, ExpenseFilters{FY: "2026-27"})
	if err != nil {
		t.Fatal(err)
	}
	_, cats := TotalsForRows(rows)
	var uncategorised money.Cents
	for _, c := range cats {
		if c.Category == UncategorisedLabel {
			uncategorised = c.Amount
		}
	}
	if uncategorised.IsZero() {
		t.Fatal("the fixture produced no Uncategorised total to check")
	}

	drill, err := ListExpenses(ctx, db, ExpenseFilters{FY: "2026-27", Category: UncategorisedLabel})
	if err != nil {
		t.Fatal(err)
	}
	if len(drill) != 1 {
		t.Fatalf("the Uncategorised total links to %d rows; 1 row is behind it", len(drill))
	}
	// And the total behind the link equals the total on the report, so the two agree.
	total, _ := TotalsForRows(drill)
	if total.Amount != uncategorised {
		t.Errorf("linked rows total %s, the report says %s", total.Amount.Format(), uncategorised.Format())
	}
}

// TestEditingAnExpenseKeepsItsRecordedGST is M14's data-loss fix.
//
// While the business is unregistered the expense form hides the GST field, so an edit posts no
// `gst` at all. `resolveGST` read the absence as a deliberate zero and wiped the stored figure —
// destroying a recorded GST on a five-year business record as a side effect of fixing a typo in
// its description. F5a.5 explicitly allows non-zero recorded GST on a database whose flag is off.
func TestEditingAnExpenseKeepsItsRecordedGST(t *testing.T) {
	ctx := context.Background()
	db := storeDB(t)
	blobs := testBlobs(t)

	// Created while registered, so it carries a real GST figure.
	id, err := CreateExpense(ctx, db, blobs, true, ExpenseInput{
		SpentOn: "2026-08-01", Amount: money.FromDollars(110), Description: "Steel",
	})
	if err != nil {
		t.Fatalf("CreateExpense() error = %v", err)
	}
	before, err := GetExpense(ctx, db, id)
	if err != nil {
		t.Fatalf("GetExpense() error = %v", err)
	}
	if before.GST.IsZero() {
		t.Fatal("the fixture recorded no GST to preserve")
	}

	// Edited while unregistered, with no gst field in the input at all — exactly what the form
	// posts when the field is hidden.
	if err := UpdateExpense(ctx, db, blobs, false, id, ExpenseInput{
		SpentOn: "2026-08-01", Amount: money.FromDollars(110), Description: "Steel, corrected",
	}); err != nil {
		t.Fatalf("UpdateExpense() error = %v", err)
	}
	after, err := GetExpense(ctx, db, id)
	if err != nil {
		t.Fatalf("GetExpense() error = %v", err)
	}
	if after.GST != before.GST {
		t.Errorf("recorded GST = %s after an unrelated edit, was %s — a business record was destroyed",
			after.GST.Format(), before.GST.Format())
	}

	// An explicit zero is still honoured: the owner can clear it on purpose.
	zero := money.Cents(0)
	if err := UpdateExpense(ctx, db, blobs, false, id, ExpenseInput{
		SpentOn: "2026-08-01", Amount: money.FromDollars(110), Description: "Steel, corrected", GST: &zero,
	}); err != nil {
		t.Fatalf("UpdateExpense() error = %v", err)
	}
	cleared, _ := GetExpense(ctx, db, id)
	if !cleared.GST.IsZero() {
		t.Errorf("an explicit zero GST was not honoured: %s", cleared.GST.Format())
	}
}
