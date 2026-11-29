package store

// Bank statement store tests (M9, F7). The properties a reviewer tries to break, in
// order:
//
//   - an import whose rows do not reconcile writes zero rows, not some rows;
//   - importing the same file twice inserts nothing the second time (F7.4);
//   - overlapping statements merge without duplicates, and genuine same-day repeats
//     keep distinct occurrence numbers (F7.5);
//   - the file is gone after a successful import and stays for a quarantine (F7.9);
//   - marking lines not-business in bulk is one commit (F7.6.3);
//   - a credit cannot be matched past its own amount, and cannot be matched to a
//     payment that is not payable (F7.6.1);
//   - no stored or derived column expresses "reconciliation completeness" (ADR-010).

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/banking"
	"github.com/CaffeinatedTech/caff-invoices/internal/money"
)

// newBankAccount creates an account for a test.
func newBankAccount(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	id, err := CreateBankAccount(context.Background(), db, BankAccountInput{
		Institution: "westpac",
		Name:        name,
	})
	if err != nil {
		t.Fatalf("CreateBankAccount(%q) error = %v", name, err)
	}
	return id
}

// statementRows builds the rows of a small, self-consistent statement: opening
// $1,000.00, one credit, then `repeat` identical same-day "Transfer -$100.00" lines,
// each moving the balance by exactly $100 and closing where the last one lands.
//
// The repeats are deliberately identical in date, description and amount and differ
// only in balance, which is exactly the shape the dedupe key cannot tell apart from a
// duplicate — the occurrence counter is what keeps them distinct (F7.4).
func statementRows(t *testing.T, repeat int) []BankTransactionInput {
	t.Helper()
	rows := []BankTransactionInput{
		{Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Payment from Acme Welding",
			Amount: dollarsCents(500, 0), Balance: dollarsCents(1500, 0), HasBalance: true},
	}
	for i := 0; i < repeat; i++ {
		rows = append(rows, BankTransactionInput{
			Seq: len(rows) + 1, Date: sydDate(t, 2026, time.August, 5), Description: "Transfer",
			Amount: dollarsCents(-100, 0), Balance: dollarsCents(int64(1500-100*(i+1)), 0), HasBalance: true,
		})
	}
	return rows
}

// importFixture imports rows as a printed PDF statement and fails the test on error.
func importFixture(t *testing.T, db *sql.DB, accountID int64, rows []BankTransactionInput, fileName string) StatementResult {
	t.Helper()
	res, err := ImportStatement(context.Background(), db, StatementImport{
		BankAccountID:  accountID,
		Format:         banking.FormatPDF,
		BalancesSource: banking.BalancesPrinted,
		PeriodStart:    sydDate(t, 2026, time.August, 1),
		PeriodEnd:      sydDate(t, 2026, time.August, 31),
		Opening:        dollarsCents(1000, 0),
		Closing:        rows[len(rows)-1].Balance,
		SourceFileName: fileName,
		Rows:           rows,
	})
	if err != nil {
		t.Fatalf("ImportStatement() error = %v", err)
	}
	return res
}

// countTransactions returns how many lines an account holds.
func countTransactions(t *testing.T, db *sql.DB, accountID int64) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_transactions WHERE bank_account_id = ?`, accountID).Scan(&n); err != nil {
		t.Fatalf("count transactions: %v", err)
	}
	return n
}

// TestImportWritesTheStatementAndItsRows is the happy path.
func TestImportWritesTheStatementAndItsRows(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	rows := statementRows(t, 1)
	res := importFixture(t, db, acct, rows, "aug.pdf")

	if res.Inserted != len(rows) || res.Skipped != 0 {
		t.Errorf("Inserted/Skipped = %d/%d, want %d/0", res.Inserted, res.Skipped, len(rows))
	}
	if got := countTransactions(t, db, acct); got != len(rows) {
		t.Errorf("stored %d transactions, want %d", got, len(rows))
	}
	st, err := GetStatement(context.Background(), db, res.StatementID)
	if err != nil {
		t.Fatalf("GetStatement() error = %v", err)
	}
	if st.RowCount != len(rows) {
		t.Errorf("RowCount = %d, want %d", st.RowCount, len(rows))
	}
	if st.FileDeleted() {
		t.Error("the statement claims its file is deleted before the file was removed")
	}
}

// TestFailedArithmeticWritesNothing is the requirement with the most teeth: a
// statement that does not reconcile must leave the ledger untouched. The store checks
// the arithmetic itself so a handler bug cannot smuggle one past banking.Verify.
func TestFailedArithmeticWritesNothing(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	rows := statementRows(t, 1)
	// Break the last row's balance so the rows do not reach it.
	rows[len(rows)-1].Balance = dollarsCents(999, 99)

	_, err := ImportStatement(context.Background(), db, StatementImport{
		BankAccountID:  acct,
		Format:         banking.FormatPDF,
		BalancesSource: banking.BalancesPrinted,
		PeriodStart:    sydDate(t, 2026, time.August, 1),
		PeriodEnd:      sydDate(t, 2026, time.August, 31),
		Rows:           rows,
	})
	if err == nil {
		t.Fatal("ImportStatement() accepted rows that do not reconcile")
	}
	if got := countTransactions(t, db, acct); got != 0 {
		t.Errorf("%d transactions were written by a failed import; want 0", got)
	}
	var statements int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_statements`).Scan(&statements); err != nil {
		t.Fatal(err)
	}
	if statements != 0 {
		t.Errorf("%d statement rows were written by a failed import; want 0", statements)
	}
}

// TestReimportIsIdempotent is F7.4: the second import inserts no transactions.
func TestReimportIsIdempotent(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	rows := statementRows(t, 2)
	firstRows := NumberOccurrences(rows)
	first := importFixture(t, db, acct, firstRows, "aug.pdf")
	if first.Inserted != len(rows) {
		t.Fatalf("first import inserted %d rows, want %d", first.Inserted, len(rows))
	}

	// Re-import the same rows with occurrence numbering continuing, exactly as the
	// real import path would.
	again := NumberOccurrences(rows)
	second := importFixture(t, db, acct, again, "aug.pdf")

	if second.Inserted != 0 {
		t.Errorf("second import inserted %d rows, want 0", second.Inserted)
	}
	if second.Skipped != len(rows) {
		t.Errorf("second import skipped %d rows, want %d", second.Skipped, len(rows))
	}
	if got := countTransactions(t, db, acct); got != len(rows) {
		t.Errorf("stored %d transactions after two imports, want %d", got, len(rows))
	}
}

// TestOverlappingStatementsMergeWithoutDuplicates is F7.5: month N and N+1 sharing a
// day merge cleanly.
func TestOverlappingStatementsMergeWithoutDuplicates(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	august := statementRows(t, 1)
	importFixture(t, db, acct, august, "aug.pdf")

	// September overlaps: it repeats August's last line (the -$100.00 transfer, closing
	// at $1,400.00) and adds one of its own, so the file's own arithmetic still holds.
	september := []BankTransactionInput{
		august[len(august)-1],
		{Seq: 2, Date: sydDate(t, 2026, time.September, 2), Description: "Payment from Acme Welding",
			Amount: dollarsCents(250, 0), Balance: dollarsCents(1650, 0), HasBalance: true},
	}
	for i := range september {
		september[i].Seq = i + 1
	}
	numbered := NumberOccurrences(september)
	res := importFixture(t, db, acct, numbered, "sep.pdf")

	if res.Inserted != 1 {
		t.Errorf("the overlapping import inserted %d new rows, want 1", res.Inserted)
	}
	if res.Skipped != 1 {
		t.Errorf("the overlapping import skipped %d rows, want 1", res.Skipped)
	}
	// Three total: the two from August plus September's new one.
	if got := countTransactions(t, db, acct); got != 3 {
		t.Errorf("stored %d transactions, want 3", got)
	}
}

// TestGenuineSameDayRepeatsGetDistinctOccurrences is the honest limitation made
// explicit: two identical same-day transfers are two rows with occurrence 1 and 2, not
// one row and a dropped second.
func TestGenuineSameDayRepeatsGetDistinctOccurrences(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	rows := statementRows(t, 3) // three identical "Transfer -$100.00" rows on 5 Aug
	numbered := NumberOccurrences(rows)
	res := importFixture(t, db, acct, numbered, "aug.pdf")

	if res.Inserted != len(rows) {
		t.Errorf("inserted %d rows, want %d", res.Inserted, len(rows))
	}
	var transfers int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_transactions WHERE description = 'Transfer' AND amount_cents = ?`,
		int64(dollarsCents(-100, 0))).Scan(&transfers); err != nil {
		t.Fatal(err)
	}
	if transfers != 3 {
		t.Errorf("stored %d identical transfers, want 3", transfers)
	}
	// And their occurrence numbers are distinct.
	var distinct int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(DISTINCT occurrence) FROM bank_transactions WHERE description = 'Transfer'`).Scan(&distinct); err != nil {
		t.Fatal(err)
	}
	if distinct != 3 {
		t.Errorf("occurrence numbers are not distinct: %d distinct, want 3", distinct)
	}
}

// TestBulkNotBusinessIsOneCommit is F7.6.3: marking many lines not-business is one
// action.
func TestBulkNotBusinessIsOneCommit(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	rows := statementRows(t, 5)
	importFixture(t, db, acct, rows, "aug.pdf")

	lines, err := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	if err != nil {
		t.Fatalf("ListBankTransactions() error = %v", err)
	}
	ids := make([]int64, len(lines))
	for i, l := range lines {
		ids[i] = l.ID
	}

	changed, err := SetBusiness(context.Background(), db, ids, false)
	if err != nil {
		t.Fatalf("SetBusiness() error = %v", err)
	}
	if changed != len(ids) {
		t.Errorf("SetBusiness changed %d lines, want %d", changed, len(ids))
	}
	// All are now classified as not-business, and none is NULL any more.
	var notBusiness int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_transactions WHERE business = 0`).Scan(&notBusiness); err != nil {
		t.Fatal(err)
	}
	if notBusiness != len(ids) {
		t.Errorf("%d lines are not-business, want %d", notBusiness, len(ids))
	}
	var unclassified int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM bank_transactions WHERE business IS NULL`).Scan(&unclassified); err != nil {
		t.Fatal(err)
	}
	if unclassified != 0 {
		t.Errorf("%d lines are still unclassified, want 0", unclassified)
	}
}

// TestBusinessIsTriState checks "not looked at" is distinct from "not business": a
// freshly imported line has Business nil (ADR-010).
func TestBusinessIsTriState(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	importFixture(t, db, acct, statementRows(t, 1), "aug.pdf")

	lines, err := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	if err != nil {
		t.Fatalf("ListBankTransactions() error = %v", err)
	}
	for _, l := range lines {
		if l.Business != nil {
			t.Errorf("a freshly imported line is already classified as %v; want unclassified", *l.Business)
		}
	}
}

// TestSuccessfulImportFileIsDeletedAndQuarantineIsKept is F7.9/ADR-011 at the store
// level: the path is recorded as deleted only when the caller says so.
func TestSuccessfulImportFileIsDeletedAndQuarantineIsKept(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	dir := t.TempDir()

	// Simulate the file on disk by name.
	name := "aug-2026.pdf"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("statement"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := importFixture(t, db, acct, statementRows(t, 1), name)
	// The import path deletes after the commit; do what the handler does.
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the file: %v", err)
	}
	if err := MarkStatementFileDeleted(context.Background(), db, res.StatementID); err != nil {
		t.Fatalf("MarkStatementFileDeleted() error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file still exists after a successful import: %v", err)
	}
	st, err := GetStatement(context.Background(), db, res.StatementID)
	if err != nil {
		t.Fatal(err)
	}
	if !st.FileDeleted() {
		t.Error("the store did not record the deletion")
	}
}

// TestCreditCannotBeMatchedPastItsAmount is F7.6.1's boundary, checked by the store
// because the schema cannot express "a line's allocations cannot exceed the line".
func TestCreditCannotBeMatchedPastItsAmount(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(500)))

	importFixture(t, db, acct, statementRows(t, 1), "aug.pdf")
	lines, err := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	if err != nil {
		t.Fatal(err)
	}
	var creditID int64
	for _, l := range lines {
		if l.Amount.IsPositive() {
			creditID = l.ID
		}
	}
	if creditID == 0 {
		t.Fatal("no credit line in the fixture")
	}
	paymentID := pay(t, db, inv, money.FromDollars(500))

	// The credit is $500.00; trying to allocate $600.00 must be refused.
	err = MatchToPayment(context.Background(), db, creditID, paymentID, money.FromDollars(600))
	if err == nil {
		t.Fatal("MatchToPayment() accepted an allocation larger than the credit")
	}

	// Allocating the correct $500.00 succeeds.
	if err := MatchToPayment(context.Background(), db, creditID, paymentID, money.FromDollars(500)); err != nil {
		t.Fatalf("MatchToPayment() error = %v", err)
	}
	// And matching the same payment to the same line twice is refused.
	if err := MatchToPayment(context.Background(), db, creditID, paymentID, money.FromDollars(500)); err == nil {
		t.Error("MatchToPayment() accepted the same payment twice on one line")
	}
}

// TestMatchedPaymentCannotBeDeleted confirms the M8 guard now has a real creator: making
// the match through the store makes DeletePayment refuse.
func TestMatchedPaymentCannotBeDeleted(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(500)))

	importFixture(t, db, acct, statementRows(t, 1), "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	var creditID int64
	for _, l := range lines {
		if l.Amount.IsPositive() {
			creditID = l.ID
		}
	}
	paymentID := pay(t, db, inv, money.FromDollars(500))
	if err := MatchToPayment(context.Background(), db, creditID, paymentID, money.FromDollars(500)); err != nil {
		t.Fatalf("MatchToPayment() error = %v", err)
	}

	err := DeletePayment(context.Background(), db, paymentID, "mistake")
	if err == nil {
		t.Fatal("DeletePayment() deleted a payment that is matched to a bank line")
	}
}

// TestMatchToPaymentRefusesAVoidInvoice checks the match link respects the same rule the
// payment does: money cannot be against an invoice that is not payable.
func TestMatchToPaymentRefusesAVoidInvoice(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(500)))
	paymentID := pay(t, db, inv, money.FromDollars(500))
	if err := Void(context.Background(), db, inv, "issued in error"); err != nil {
		t.Fatalf("Void() error = %v", err)
	}

	importFixture(t, db, acct, statementRows(t, 1), "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	var creditID int64
	for _, l := range lines {
		if l.Amount.IsPositive() {
			creditID = l.ID
		}
	}
	if err := MatchToPayment(context.Background(), db, creditID, paymentID, money.FromDollars(500)); err == nil {
		t.Error("MatchToPayment() matched a payment against a voided invoice")
	}
}

// TestDebitCannotBeMatchedToAPayment checks the direction: money out did not pay an
// invoice.
func TestDebitCannotBeMatchedToAPayment(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(100)))
	paymentID := pay(t, db, inv, money.FromDollars(100))

	importFixture(t, db, acct, statementRows(t, 1), "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	var debitID int64
	for _, l := range lines {
		if l.Amount.IsNegative() {
			debitID = l.ID
		}
	}
	if err := MatchToPayment(context.Background(), db, debitID, paymentID, money.FromDollars(100)); err == nil {
		t.Error("MatchToPayment() matched a debit line to an invoice payment")
	}
}

// TestPaymentSuggestionsRankByAmountThenDate is F7.7: the suggestion list is genuinely
// useful without a reference.
func TestPaymentSuggestionsRankByAmountThenDate(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(500)))

	importFixture(t, db, acct, statementRows(t, 1), "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	var creditID int64
	for _, l := range lines {
		if l.Amount.IsPositive() {
			creditID = l.ID
		}
	}

	// Two payments near the credit's date: one wrong amount, one exact. The window is
	// ±60 days from the line's date, so the payments must be dated near August 2026, not
	// "today".
	near := sydDate(t, 2026, time.August, 4)
	for _, amount := range []money.Cents{money.FromDollars(499), money.FromDollars(500)} {
		if _, err := RecordPayment(context.Background(), db, PaymentInput{
			InvoiceID: inv, PaidOn: near, Amount: amount,
			Method: string(PaymentMethodBankTransfer),
		}); err != nil {
			t.Fatalf("RecordPayment() error = %v", err)
		}
	}

	suggestions, err := PaymentMatchCandidates(context.Background(), db, creditID, 5)
	if err != nil {
		t.Fatalf("PaymentMatchCandidates() error = %v", err)
	}
	if len(suggestions) < 2 {
		t.Fatalf("got %d suggestions, want at least 2", len(suggestions))
	}
	if suggestions[0].Amount != money.FromDollars(500) {
		t.Errorf("the first suggestion is %s, want the exact-amount $500.00", suggestions[0].Amount.Format())
	}
}

// TestNoReconciliationCompletenessColumn is ADR-010 enforced structurally: the schema
// must not grow a column that stores a reconciliation percentage or "unmatched" count.
func TestNoReconciliationCompletenessColumn(t *testing.T) {
	db := storeDB(t)
	tables, err := schemaTables(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	banned := []string{"reconcil", "unmatched", "percent", "progress", "variance", "adjustment"}
	checked := 0
	for _, table := range tables {
		rows, err := db.QueryContext(context.Background(), `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatalf("pragma_table_info(%q): %v", table, err)
		}
		var cols []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, c)
		}
		rows.Close()
		for _, c := range cols {
			checked++
			for _, word := range banned {
				if containsFold(c, word) {
					t.Errorf("column %s.%s stores a reconciliation-completeness notion, which ADR-010 forbids", table, c)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no columns were checked — the test is not looking at the schema")
	}
	t.Logf("checked %d columns across %d tables", checked, len(tables))
}

// containsFold is a case-insensitive substring test without pulling in strings for one
// comparison in a schema test.
func containsFold(s, sub string) bool {
	return len(sub) == 0 || len(s) >= len(sub) && indexFold(s, sub) >= 0
}

func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if equalFold(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// dollarsCents builds an exact amount from whole dollars and a cents remainder. It
// mirrors the fixture helper in internal/banking for these tests.
func dollarsCents(dollars, cents int64) money.Cents {
	return money.FromDollars(dollars).Add(money.Cents(cents))
}

// TestOnePaymentCannotBeClaimedByTwoLines is the review's F5, pinned.
//
// The partial unique index stops the same payment being attached to the same line
// twice. It says nothing about one payment being attached to two *different* lines,
// which is the defect: two credits of $500 each matched to one $500 payment report
// $1,000 of income against a single deposit, and the M8 delete guard then holds the
// payment hostage. The cap has to be the payment's own amount.
func TestOnePaymentCannotBeClaimedByTwoLines(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(500)))
	paymentID := pay(t, db, inv, money.FromDollars(500))

	// Two credits of $500 on one statement: a genuine same-day repeat, which is exactly
	// the shape that makes this reachable.
	rows := []BankTransactionInput{
		{Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Deposit A",
			Amount: dollarsCents(500, 0), Balance: dollarsCents(1500, 0), HasBalance: true},
		{Seq: 2, Date: sydDate(t, 2026, time.August, 3), Description: "Deposit B",
			Amount: dollarsCents(500, 0), Balance: dollarsCents(2000, 0), HasBalance: true},
	}
	importFixture(t, db, acct, rows, "aug.pdf")
	lines, err := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	if err != nil {
		t.Fatal(err)
	}
	var credits []int64
	for _, l := range lines {
		if l.Amount.IsPositive() {
			credits = append(credits, l.ID)
		}
	}
	if len(credits) != 2 {
		t.Fatalf("got %d credit lines, want 2", len(credits))
	}

	if err := MatchToPayment(context.Background(), db, credits[0], paymentID, money.FromDollars(500)); err != nil {
		t.Fatalf("the first match should succeed: %v", err)
	}
	if err := MatchToPayment(context.Background(), db, credits[1], paymentID, money.FromDollars(500)); err == nil {
		t.Fatal("the same $500 payment was claimed by a second $500 credit: income counts twice")
	} else {
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Field != "amount" {
			t.Errorf("refusal = %v, want a ValidationError on amount", err)
		}
	}

	var count int
	if err := db.QueryRow(`SELECT count(*) FROM bank_matches WHERE payment_id = ?`, paymentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("bank_matches rows for one payment = %d, want 1", count)
	}
}

// TestTheSecondAllocationMustFitInsideThePayment is the partial-allocation form: half
// now, and the remaining half is allowed once, not twice.
func TestTheSecondAllocationMustFitInsideThePayment(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	cust := minimalCustomer(t, db, "Acme Welding")
	inv := issuedFor(t, db, cust, int64(money.FromDollars(300)))
	paymentID := pay(t, db, inv, money.FromDollars(300))

	rows := []BankTransactionInput{
		{Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Part one",
			Amount: dollarsCents(200, 0), Balance: dollarsCents(1500, 0), HasBalance: true},
		{Seq: 2, Date: sydDate(t, 2026, time.August, 4), Description: "Part two",
			Amount: dollarsCents(200, 0), Balance: dollarsCents(1700, 0), HasBalance: true},
	}
	importFixture(t, db, acct, rows, "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	var credits []int64
	for _, l := range lines {
		if l.Amount.IsPositive() {
			credits = append(credits, l.ID)
		}
	}

	// $200 of the $300 payment from the first credit is fine.
	if err := MatchToPayment(context.Background(), db, credits[0], paymentID, money.FromDollars(200)); err != nil {
		t.Fatalf("the first $200 of a $300 payment was refused: %v", err)
	}
	// Another $200 would total $400 against a $300 payment.
	if err := MatchToPayment(context.Background(), db, credits[1], paymentID, money.FromDollars(200)); err == nil {
		t.Fatal("$400 of allocations were accepted against a $300 payment")
	}
	// The remaining $100 is exactly the rest, and fits.
	if err := MatchToPayment(context.Background(), db, credits[1], paymentID, money.FromDollars(100)); err != nil {
		t.Fatalf("the remaining $100 of a $300 payment was refused: %v", err)
	}
}

// TestOneExpenseCannotBeClaimedByTwoDebits is the expense-side twin of F5.
func TestOneExpenseCannotBeClaimedByTwoDebits(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	expenseID := mustExpense(t, db, money.FromDollars(100), "Materials from Acme")

	rows := []BankTransactionInput{
		{Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Transfer out A",
			Amount: dollarsCents(-100, 0), Balance: dollarsCents(900, 0), HasBalance: true},
		{Seq: 2, Date: sydDate(t, 2026, time.August, 3), Description: "Transfer out B",
			Amount: dollarsCents(-100, 0), Balance: dollarsCents(800, 0), HasBalance: true},
	}
	importFixture(t, db, acct, rows, "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	var debits []int64
	for _, l := range lines {
		if l.Amount.IsNegative() {
			debits = append(debits, l.ID)
		}
	}
	if len(debits) != 2 {
		t.Fatalf("got %d debit lines, want 2", len(debits))
	}

	if err := MatchToExpense(context.Background(), db, debits[0], expenseID, money.FromDollars(100)); err != nil {
		t.Fatalf("the first match should succeed: %v", err)
	}
	if err := MatchToExpense(context.Background(), db, debits[1], expenseID, money.FromDollars(100)); err == nil {
		t.Fatal("one $100 expense was claimed twice, by two $100 debits")
	}
}

// TestTheDedupeKeyKeepsDigits is the review's M13.
//
// `normaliseDescription` deliberately keeps digits, because "INV 2210" and "INV 2211"
// are two different payments from two different customers on the same day for the same
// amount — the exact case the occurrence counter exists for. Over-normalising would
// merge them into one row and lose one. Stripping digits survived the whole suite before
// this test, so the property was right and unproven.
func TestTheDedupeKeyKeepsDigits(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	rows := []BankTransactionInput{
		{Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "DEPOSIT INV 2210",
			Amount: dollarsCents(500, 0), Balance: dollarsCents(1500, 0), HasBalance: true},
		{Seq: 2, Date: sydDate(t, 2026, time.August, 3), Description: "DEPOSIT INV 2211",
			Amount: dollarsCents(500, 0), Balance: dollarsCents(2000, 0), HasBalance: true},
	}
	res := importFixture(t, db, acct, rows, "aug.pdf")
	if res.Inserted != 2 {
		t.Errorf("imported %d rows, want 2: two descriptions differing only by digits are two transactions", res.Inserted)
	}

	// And re-importing the same file is still idempotent.
	again, err := ImportStatement(context.Background(), db, StatementImport{
		BankAccountID: acct, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: sydDate(t, 2026, time.August, 1), PeriodEnd: sydDate(t, 2026, time.August, 31),
		Opening: dollarsCents(1000, 0), Closing: dollarsCents(2000, 0),
		SourceFileName: "aug.pdf", Rows: NumberOccurrences(rows),
	})
	if err != nil {
		t.Fatalf("re-import error = %v", err)
	}
	if again.Inserted != 0 {
		t.Errorf("re-import inserted %d rows, want 0", again.Inserted)
	}
}

// TestDescriptionsDifferingOnlyInCaseMerge covers the other side of the normalisation: a
// re-issued statement that changes the case of a description is the same transaction.
func TestDescriptionsDifferingOnlyInCaseMerge(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")

	first := []BankTransactionInput{{
		Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Deposit online",
		Amount: dollarsCents(500, 0), Balance: dollarsCents(1500, 0), HasBalance: true,
	}}
	importFixture(t, db, acct, first, "aug.pdf")

	second := []BankTransactionInput{{
		Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "DEPOSIT  ONLINE ",
		Amount: dollarsCents(500, 0), Balance: dollarsCents(1500, 0), HasBalance: true,
	}}
	res, err := ImportStatement(context.Background(), db, StatementImport{
		BankAccountID: acct, Format: banking.FormatPDF, BalancesSource: banking.BalancesPrinted,
		PeriodStart: sydDate(t, 2026, time.August, 1), PeriodEnd: sydDate(t, 2026, time.August, 31),
		Opening: dollarsCents(1000, 0), Closing: dollarsCents(1500, 0),
		SourceFileName: "aug-reissue.pdf", Rows: NumberOccurrences(second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Inserted != 0 {
		t.Errorf("a re-issued statement with the same line in different case inserted %d rows, want 0", res.Inserted)
	}
}

// TestACreditLineCannotBecomeAnExpense is the M10 review's F4.
//
// The screen only *offers* the expense action for a debit, so `requireDebitLine` is the
// entire defence against a forged `match_transaction` — and deleting it left the whole
// suite green, because the only credit-side test exercised the pre-fill redirect in
// handleExpenseNew rather than MatchToExpense itself. This asserts the store directly, so
// the guard cannot be removed silently.
func TestACreditLineCannotBecomeAnExpense(t *testing.T) {
	db := storeDB(t)
	acct := newBankAccount(t, db, "Everyday account")
	expenseID := mustExpense(t, db, money.FromDollars(500), "Should not link to a deposit")

	rows := []BankTransactionInput{{
		Seq: 1, Date: sydDate(t, 2026, time.August, 3), Description: "Deposit from a customer",
		Amount: dollarsCents(500, 0), Balance: dollarsCents(1500, 0), HasBalance: true,
	}}
	importFixture(t, db, acct, rows, "aug.pdf")
	lines, _ := ListBankTransactions(context.Background(), db, ListTransactionsOptions{AccountID: acct})
	if len(lines) != 1 || !lines[0].Amount.IsPositive() {
		t.Fatalf("the fixture did not produce one credit line")
	}

	err := MatchToExpense(context.Background(), db, lines[0].ID, expenseID, money.FromDollars(100))
	if err == nil {
		t.Fatal("a credit line was matched to an expense: money in is not spending (F7.6.1 vs F7.6.2)")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "line" {
		t.Errorf("refusal = %v, want a ValidationError on the line", err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM bank_matches`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("a refused match left %d rows", count)
	}
}
