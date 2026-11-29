package web

// Item-code screens (F3a, M15). These exercise the request path rather than the store:
// what the editor renders, what a browser's post does with a code, and what the
// add-item round trip does to the draft.
//
// The three properties a store test cannot see:
//
//  1. the picker is on the page at all (a `<datalist>` the templates forgot is invisible
//     to every store test);
//  2. a code with no description or price is filled in on the server, which is the
//     JavaScript-off path and therefore the one that must work;
//  3. the add-item form returns to the editor with the code in the row it was aimed at,
//     without losing the other lines or abandoning the draft.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/money"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

func (e *testEnv) seedItem(code, description string, price money.Cents) int64 {
	e.t.Helper()
	id, err := store.CreateItem(context.Background(), e.store.DB(), store.ItemInput{
		Code: code, Description: description, UnitPrice: price,
	})
	if err != nil {
		e.t.Fatalf("CreateItem(%q) error = %v", code, err)
	}
	return id
}

// TestInvoiceEditorOffersTheItemPicker: the datalist is on the new-invoice page and it
// carries the catalogue's codes. A picker that exists only in the store is a feature
// nobody can use.
func TestInvoiceEditorOffersTheItemPicker(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedItem("GATE-01", "Gate frame, galvanised", money.FromDollars(110))

	body := env.do(http.MethodGet, "/invoices/new", nil, cookies).Body.String()
	if !strings.Contains(body, `<datalist id="item-codes">`) {
		t.Fatalf("the invoice editor has no item datalist:\n%s", body)
	}
	if !strings.Contains(body, "GATE-01") {
		t.Error("the catalogue's code is not offered by the picker")
	}
	if !strings.Contains(body, `name="line_item_code"`) {
		t.Error("the line rows have no item code input")
	}
	if !strings.Contains(body, `action="/invoices/item"`) {
		t.Error("the editor has no add-item form")
	}
}

// TestItemCodeWithNoDescriptionIsFilledFromTheCatalogue is the no-JavaScript path: the
// owner types a code (or picks from the browser's datalist with script off), posts, and the
// server completes the row. Without this the stored line would be empty and refused.
func TestItemCodeWithNoDescriptionIsFilledFromTheCatalogue(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.seedItem("GATE-01", "Gate frame, galvanised", money.FromDollars(110))

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_item_code":   {"GATE-01"},
		"line_description": {""},
		"line_quantity":    {"1"},
		"line_unit_price":  {""},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("creating a draft from a bare code: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	draftID := lastPathID(t, rec.Header().Get("Location"))

	inv, err := store.GetInvoice(context.Background(), env.store.DB(), draftID, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if len(inv.Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(inv.Lines))
	}
	if got := inv.Lines[0].Description; got != "Gate frame, galvanised" {
		t.Errorf("Description = %q, want the catalogue's", got)
	}
	if got := inv.Lines[0].UnitPrice; got != money.FromDollars(110) {
		t.Errorf("UnitPrice = %s, want $110.00", got.Format())
	}
	if got := inv.Lines[0].ItemCode; got != "GATE-01" {
		t.Errorf("ItemCode = %q", got)
	}
}

// TestUnknownItemCodeIsKeptAsTyped: a code from another system is legal on a line, and the
// server must not silently drop it or refuse the row for being un-catalogued.
func TestUnknownItemCodeIsKeptAsTyped(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices", url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"line_item_code":   {"LEGACY-9"},
		"line_description": {"Migrated line"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"95.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	inv, err := store.GetInvoice(context.Background(), env.store.DB(), lastPathID(t, rec.Header().Get("Location")), true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if got := inv.Lines[0].ItemCode; got != "LEGACY-9" {
		t.Errorf("ItemCode = %q, want LEGACY-9", got)
	}
}

// TestAddItemFromTheEditorFillsTheRow is F3a.4's whole point: the item is created and the
// editor comes back with it in the row, with the draft's other values intact.
func TestAddItemFromTheEditorFillsTheRow(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices/item", url.Values{
		"customer_id":          {id64(cust)},
		"issue_date":           {"2026-11-27"},
		"due_date":             {"2026-12-11"},
		"line_item_code":       {""},
		"line_description":     {"Existing line"},
		"line_quantity":        {"2"},
		"line_unit_price":      {"95.00"},
		"line_treatment":       {"gst"},
		"next_line":            {"0"},
		"new_item_code":        {"GATE-01"},
		"new_item_description": {"Gate frame, galvanised"},
		"new_item_unit_price":  {"110.00"},
	}, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	// The catalogue gained the item.
	it, err := store.FindItem(context.Background(), env.store.DB(), "GATE-01")
	if err != nil {
		t.Fatalf("FindItem() error = %v", err)
	}
	if it.Description != "Gate frame, galvanised" || it.UnitPrice != money.FromDollars(110) {
		t.Errorf("stored item = %+v", it)
	}
	// The editor came back with the code in a row, and with the values that were already
	// typed still on the page (Q5: a round trip must not lose work).
	if !strings.Contains(body, `value="GATE-01"`) {
		t.Error("the returned editor does not carry the new code in a line")
	}
	if !strings.Contains(body, ">Existing line</textarea>") {
		t.Error("the returned editor lost the line that was already typed")
	}
	if !strings.Contains(body, "GATE-01 added to the catalogue") {
		t.Error("the returned editor does not say the item was added")
	}
	// Two rows: the typed one, untouched, and the new one carrying the code. The code must
	// not have replaced the price the owner had already typed.
	if got := strings.Count(body, `name="line_description"`); got != 2 {
		t.Errorf("line rows = %d, want 2 (the typed row plus the new one)", got)
	}
	if !strings.Contains(body, `value="95.00"`) {
		t.Error("the typed line's price was overwritten by the catalogue's")
	}
	// Nothing was saved as an invoice: a draft behind the owner's back is the thing this
	// flow deliberately avoids.
	var n int
	if err := env.db().QueryRow(`SELECT count(*) FROM invoices`).Scan(&n); err != nil {
		t.Fatalf("count invoices: %v", err)
	}
	if n != 0 {
		t.Errorf("invoices = %d after adding an item, want 0 (the draft is not saved here)", n)
	}
}

// TestAddItemRefusesADuplicateButStillFillsTheRow: the code already exists — the item was
// exactly what the owner wanted, so the useful answer is "carry on", not a dead end.
func TestAddItemRefusesADuplicateButStillFillsTheRow(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	env.seedItem("GATE-01", "Gate frame, galvanised", money.FromDollars(110))

	rec := env.postC("/invoices/item", url.Values{
		"customer_id":          {id64(cust)},
		"issue_date":           {"2026-11-27"},
		"due_date":             {"2026-12-11"},
		"line_description":     {""},
		"line_quantity":        {"1"},
		"line_unit_price":      {""},
		"line_treatment":       {"gst"},
		"next_line":            {"0"},
		"new_item_code":        {"gate-01"},
		"new_item_description": {"A different gate"},
		"new_item_unit_price":  {"999.00"},
	}, cookies)
	body := rec.Body.String()
	if !strings.Contains(body, "already in the catalogue") {
		t.Errorf("a duplicate code was not explained; body:\n%s", body)
	}
	if !strings.Contains(body, `value="GATE-01"`) {
		t.Error("the existing item's code was not filled into the row")
	}
	// The description is a <textarea> now (owner feedback), so its content is element text
	// rather than a value attribute.
	if !strings.Contains(body, ">Gate frame, galvanised</textarea>") {
		t.Error("the existing item's description was not filled into the row")
	}
	// The typed duplicate attempt is echoed back into the expander (Q5: a refusal keeps
	// what was typed) but must not have touched the catalogue row.
	it, err := store.FindItem(context.Background(), env.db(), "GATE-01")
	if err != nil {
		t.Fatalf("FindItem() error = %v", err)
	}
	if it.Description != "Gate frame, galvanised" || it.UnitPrice != money.FromDollars(110) {
		t.Errorf("the duplicate attempt overwrote the catalogue entry: %+v", it)
	}
}

// TestItemScreensRequireAuthAndCSRF is the M2 gate applied to the new routes. A feature
// that ships a bypass is not a feature.
func TestItemScreensRequireAuthAndCSRF(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id := env.seedItem("GATE-01", "Gate frame", money.FromDollars(110))

	for _, path := range []string{"/items", "/items/new", "/items/" + id64(id) + "/edit"} {
		if rec := env.do(http.MethodGet, path, nil, nil); rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s without a session: status = %d, want 303", path, rec.Code)
		}
	}
	posts := []string{
		"/items",
		"/items/" + id64(id),
		"/items/" + id64(id) + "/archive",
		"/items/" + id64(id) + "/restore",
		"/items/" + id64(id) + "/delete",
		"/invoices/item",
	}
	for _, path := range posts {
		// No CSRF token: refused, and nothing written.
		if rec := env.do(http.MethodPost, path, url.Values{"name": {"x"}}, cookies); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without CSRF: status = %d, want 403", path, rec.Code)
		}
	}
	// And the item survived every one of those attempts.
	if _, err := store.FindItem(context.Background(), env.db(), "GATE-01"); err != nil {
		t.Errorf("the item is gone after refused writes: %v", err)
	}
}

// TestItemsListPageRenders is the smoke test for the catalogue screen, and it carries the
// archive/delete affordances because those are the parts a rename would silently drop.
func TestItemsListPageRenders(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	id := env.seedItem("GATE-01", "Gate frame, galvanised", money.FromDollars(110))

	body := env.do(http.MethodGet, "/items", nil, cookies).Body.String()
	for _, want := range []string{"GATE-01", "Gate frame, galvanised", "$110.00", "/items/new"} {
		if !strings.Contains(body, want) {
			t.Errorf("the items page does not contain %q", want)
		}
	}

	edit := env.do(http.MethodGet, "/items/"+id64(id)+"/edit", nil, cookies).Body.String()
	for _, want := range []string{`value="GATE-01"`, `value="110.00"`, "/items/" + id64(id) + "/archive"} {
		if !strings.Contains(edit, want) {
			t.Errorf("the item form does not contain %q", want)
		}
	}
}

// TestItemCreateThroughTheForm is the ordinary CRUD path, including the money parse. A form
// that accepts "1,5o" as a price is the defect this asserts against.
func TestItemCreateThroughTheForm(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	rec := env.postC("/items", url.Values{
		"code":        {"BLT-01"},
		"description": {"3/8 bolt, galvanised"},
		"unit_price":  {"1,234.56"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	it, err := store.FindItem(context.Background(), env.db(), "BLT-01")
	if err != nil {
		t.Fatalf("FindItem() error = %v", err)
	}
	if it.UnitPrice != 123456 {
		t.Errorf("UnitPrice = %s, want $1,234.56", it.UnitPrice.Format())
	}

	// A mis-typed price is a 422 naming the field, not a silent zero.
	rec = env.postC("/items", url.Values{
		"code":        {"BLT-02"},
		"description": {"Nut"},
		"unit_price":  {"1,5o"},
	}, cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mis-typed price: status = %d, want 422", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not an amount") {
		t.Error("the refusal did not explain the price field")
	}
}

// TestRecurringFormOffersTheItemPicker keeps the template form from drifting behind the
// invoice editor: both write the same line columns, so both need the same control.
func TestRecurringFormOffersTheItemPicker(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	env.seedItem("SVC-01", "Quarterly servicing", money.FromDollars(220))

	body := env.do(http.MethodGet, "/recurring/new", nil, cookies).Body.String()
	if !strings.Contains(body, `<datalist id="item-codes">`) {
		t.Error("the recurring form has no item datalist")
	}
	if !strings.Contains(body, "SVC-01") {
		t.Error("the recurring form does not offer the catalogue's codes")
	}
	if !strings.Contains(body, `name="line_item_code"`) {
		t.Error("the recurring form's rows have no item code input")
	}
}

// TestRemoveLineDropsOnlyThatRow is the owner's report that a line could not be removed at
// all. The interesting cases are the ones a naive implementation gets wrong: the row that
// stays must keep its own values (not shift), the indexes must be renumbered so the next
// render's field names match, and the last row must be unremovable — an invoice with no
// lines cannot be issued, so a Remove that only produces a refusal is worse than no button.
func TestRemoveLineDropsOnlyThatRow(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	form := url.Values{
		"customer_id":      {"1"},
		"issue_date":       {"2026-11-29"},
		"due_date":         {"2026-12-13"},
		"line_description": {"Keep me", "Delete me", "Also keep"},
		"line_quantity":    {"1", "2", "3"},
		"line_unit_price":  {"95.00", "10.00", "5.00"},
		"line_treatment":   {"gst", "gst", "gst"},
		"line_item_code":   {"", "", ""},
		"remove_line":      {"1"},
	}
	rec := env.postC("/invoices/totals", form, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	doc := parseHTML(t, rec.Body.String())
	block := findByID(doc, "invoice-lines")
	if block == nil {
		t.Fatal("no #invoice-lines in the response")
	}
	if got := len(findAllTag(block, "tr")) - 1; got != 2 { // minus the header row
		t.Errorf("rows = %d, want 2 after removing one of three", got)
	}
	// The surviving rows keep their own descriptions and prices: removal is positional, and
	// an implementation that removed by value (or re-parsed after deleting) would shift them.
	var descs, prices []string
	for _, ta := range findAllTag(block, "textarea") {
		descs = append(descs, strings.TrimSpace(textOf(ta)))
	}
	for _, in := range findAllTag(block, "input") {
		if attr(in, "name") == "line_unit_price" {
			prices = append(prices, attr(in, "value"))
		}
	}
	if strings.Join(descs, "|") != "Keep me|Also keep" {
		t.Errorf("descriptions = %v, want [Keep me, Also keep]", descs)
	}
	if strings.Join(prices, "|") != "95.00|5.00" {
		t.Errorf("prices = %v, want [95.00, 5.00]", prices)
	}
	// And the totals are the two survivors': $95.00 + (3 × $5.00) = $110.00. The removed row
	// was the 2 × $10.00 one, so a total that still included it would read $130.00.
	if got := textOf(block); !strings.Contains(got, "$110.00") {
		t.Errorf("total is not $110.00 ($95 + 3x$5) after removal; block:\n%s", got)
	}
	// Field names are renumbered, so the next render's per-row errors point at the right row.
	var ids []string
	for _, ta := range findAllTag(block, "textarea") {
		ids = append(ids, attr(ta, "id"))
	}
	if strings.Join(ids, "|") != "f_line_0_description|f_line_1_description" {
		t.Errorf("row ids = %v, want f_line_0… then f_line_1…", ids)
	}
}

// TestTheLastLineCannotBeRemoved: a lone row carries no Remove button, because "no lines" is
// not a valid invoice and the only possible outcome would be a refusal.
func TestTheLastLineCannotBeRemoved(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	body := env.do(http.MethodGet, "/invoices/new", nil, cookies).Body.String()
	doc := parseHTML(t, body)
	for _, b := range findAllTag(doc, "button") {
		if attr(b, "name") == "remove_line" {
			t.Errorf("the single starting row offers Remove (%q); it should not exist", attr(b, "value"))
		}
	}

	// With two rows it appears, once per row, carrying each row's index.
	rec := env.postC("/invoices/totals", url.Values{
		"customer_id":      {"1"},
		"issue_date":       {"2026-11-29"},
		"due_date":         {"2026-12-13"},
		"line_description": {"One", "Two"},
		"line_quantity":    {"1", "1"},
		"line_unit_price":  {"1.00", "2.00"},
		"line_treatment":   {"gst", "gst"},
		"add_line":         {"1"},
	}, cookies)
	var values []string
	for _, b := range findAllTag(parseHTML(t, rec.Body.String()), "button") {
		if attr(b, "name") == "remove_line" {
			values = append(values, attr(b, "value"))
		}
	}
	if strings.Join(values, ",") != "0,1,2" {
		t.Errorf("remove buttons carry values %v, want 0,1,2 (one per row, by index)", values)
	}
}

// TestRemovingALineFromASavedDraftPersists: the removal has to survive the save, not just the
// recalculation. UpdateDraft replaces the lines wholesale, which is the behaviour that makes
// this work — the test exists so a future "diff the lines" optimisation cannot quietly
// resurrect a removed row.
func TestRemovingALineFromASavedDraftPersists(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	form := url.Values{
		"customer_id":      {id64(cust)},
		"issue_date":       {"2026-11-29"},
		"due_date":         {"2026-12-13"},
		"line_description": {"Keep me", "Remove me"},
		"line_quantity":    {"1", "1"},
		"line_unit_price":  {"95.00", "10.00"},
		"line_treatment":   {"gst", "gst"},
		"line_item_code":   {"", ""},
	}
	rec := env.postC("/invoices", form, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d (%s)", rec.Code, rec.Body.String())
	}
	id := lastPathID(t, rec.Header().Get("Location"))

	// Edit it, remove the second row, save.
	edit := cloneValues(form)
	edit.Set("remove_line", "1")
	edit.Set("csrf_token", env.csrfToken(cookies))
	if rec := env.do(http.MethodPost, "/invoices/"+id64(id), edit, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("update: status = %d (%s)", rec.Code, rec.Body.String())
	}

	inv, err := store.GetInvoice(context.Background(), env.db(), id, true)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if len(inv.Lines) != 1 {
		t.Fatalf("lines = %d after removal, want 1", len(inv.Lines))
	}
	if got := inv.Lines[0].Description; got != "Keep me" {
		t.Errorf("surviving description = %q, want %q", got, "Keep me")
	}
	if got := inv.Totals.Total; got != money.FromDollars(95) {
		t.Errorf("total = %s after removal, want $95.00", got.Format())
	}
}
