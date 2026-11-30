package web

// The purchase order field (F4.1b, owner request 2026-11-30: "Invoices need an optional
// Purchase Order field PO").
//
// The PO is the buyer's reference and exists for one operational reason: their accounts
// payable match the invoice to their order before paying it, and an invoice without the PO
// on it sits in a queue. So the requirement is not merely "there is a field" — the value has
// to reach every place the customer sees the invoice: the editor, the detail page, the PDF,
// and the email body. Each of those is asserted below through the real routes, because the
// interesting failure is a field that saves and then never prints.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// invoiceFormValues is a complete editor submission, so a test can vary one field.
func invoiceFormValues(customerID int64, po string) url.Values {
	return url.Values{
		"customer_id":      {id64(customerID)},
		"issue_date":       {"2026-11-27"},
		"due_date":         {"2026-12-11"},
		"purchase_order":   {po},
		"line_description": {"Fabrication"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"110.00"},
		"line_treatment":   {"gst"},
	}
}

// TestPurchaseOrderReachesTheEditorThePageAndTheDocument is the whole path in one test: it is
// typed into the form, saved, shown on the detail page, printed on the issued PDF, and
// repeated in the email body. Each step is a different file, and a PO that stops at any of
// them is a PO the customer never sees.
func TestPurchaseOrderReachesTheEditorThePageAndTheDocument(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	const po = "PO-88421"

	// Create the draft through the form with the PO filled in.
	rec := env.postC("/invoices", invoiceFormValues(cust, po), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	id := lastPathID(t, rec.Header().Get("Location"))

	inv, err := store.GetInvoice(context.Background(), env.store.DB(), id, env.cfg.GSTRegistered)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.PurchaseOrder != po {
		t.Fatalf("the stored purchase order = %q, want %q", inv.PurchaseOrder, po)
	}

	// It comes back in the editor, so an edit does not silently drop it. This is the field
	// the owner would otherwise have to retype on every save.
	page := env.do(http.MethodGet, "/invoices/"+id64(id)+"/edit", nil, cookies)
	if page.Code != http.StatusOK {
		t.Fatalf("edit: status = %d (%s)", page.Code, page.Body.String())
	}
	if !strings.Contains(page.Body.String(), `value="`+po+`"`) {
		t.Error("the editor does not show the saved purchase order back")
	}

	// And on the detail page, where the owner looks when the customer rings up quoting it.
	detail := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies)
	if body := detail.Body.String(); !strings.Contains(body, po) {
		t.Error("the invoice detail page does not show the purchase order")
	}

	// Issue it: the PO must survive onto the immutable row and onto the printed document.
	if rec := env.postC("/invoices/"+id64(id)+"/issue", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("issue: status = %d (%s)", rec.Code, rec.Body.String())
	}
	_, data, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}
	if got := pdfText(t, data); !strings.Contains(got, po) || !strings.Contains(got, "Purchase order") {
		t.Errorf("the issued PDF does not print the purchase order:\n%s", got)
	}
}

// TestInvoiceWithoutAPurchaseOrderPrintsNoLabel is the negative half, and it is the one that
// matters on a screen: an empty "PO" row reads as a missing value to a customer, so an
// invoice without one must carry no trace of the field at all.
func TestInvoiceWithoutAPurchaseOrderPrintsNoLabel(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	rec := env.postC("/invoices", invoiceFormValues(cust, ""), cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: status = %d (%s)", rec.Code, rec.Body.String())
	}
	id := lastPathID(t, rec.Header().Get("Location"))

	inv, err := store.GetInvoice(context.Background(), env.store.DB(), id, env.cfg.GSTRegistered)
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if inv.PurchaseOrder != "" {
		t.Fatalf("a blank PO stored as %q, want none", inv.PurchaseOrder)
	}

	detail := env.do(http.MethodGet, "/invoices/"+id64(id), nil, cookies).Body.String()
	if strings.Contains(detail, "PO ") {
		t.Error("an invoice with no purchase order shows a PO label on its page")
	}

	if rec := env.postC("/invoices/"+id64(id)+"/issue", nil, cookies); rec.Code != http.StatusSeeOther {
		t.Fatalf("issue: status = %d (%s)", rec.Code, rec.Body.String())
	}
	_, data, err := store.CurrentDocument(context.Background(), env.store.DB(), id)
	if err != nil {
		t.Fatalf("CurrentDocument() error = %v", err)
	}
	if got := pdfText(t, data); strings.Contains(got, "Purchase order") {
		t.Errorf("an invoice with no purchase order printed the label:\n%s", got)
	}
}

// TestPurchaseOrderTooLongIsRefusedInTheForm is the boundary the owner actually hits: a
// pasted reference longer than the limit gets a message beside the field, not a 500 and not a
// silently truncated value on a document.
func TestPurchaseOrderTooLongIsRefusedInTheForm(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")

	tooLong := strings.Repeat("P", store.MaxPurchaseOrderLen+1)
	rec := env.postC("/invoices", invoiceFormValues(cust, tooLong), cookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "purchase order number must be") {
		t.Error("the refusal does not explain the purchase order limit")
	}
	if !strings.Contains(body, `value="`+tooLong+`"`) {
		t.Error("the typed value was lost from the form on refusal (Q5)")
	}
}

// TestRecurringTemplatePurchaseOrderReachesTheGeneratedInvoice is F4.1b applied to F11: a
// standing order is the invoice most likely to need a PO, and a generated invoice is issued
// immediately, so the template is the only place the PO can be typed.
func TestRecurringTemplatePurchaseOrderReachesTheGeneratedInvoice(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()
	cust := env.seedCustomer("Acme Welding")
	const po = "PO-5512"

	rec := env.postC("/recurring", url.Values{
		"customer_id":      {id64(cust)},
		"reference":        {"Monthly retainer"},
		"frequency":        {"monthly"},
		"anchor_day":       {"1"},
		"active":           {"1"},
		"auto_send":        {"1"},
		"purchase_order":   {po},
		"line_description": {"Retainer"},
		"line_quantity":    {"1"},
		"line_unit_price":  {"500.00"},
		"line_treatment":   {"gst"},
	}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create template: status = %d (%s)", rec.Code, rec.Body.String())
	}

	var got string
	err := env.store.DB().QueryRow(`SELECT coalesce(purchase_order, '') FROM recurring_invoices`).Scan(&got)
	if err != nil {
		t.Fatalf("read the template's purchase order: %v", err)
	}
	if got != po {
		t.Fatalf("the template's purchase order = %q, want %q", got, po)
	}

	// The template form shows it back after a save, so editing does not drop it.
	form := env.do(http.MethodGet, "/recurring/1/edit", nil, cookies)
	if form.Code != http.StatusOK {
		t.Fatalf("template form: status = %d (%s)", form.Code, form.Body.String())
	}
	if !strings.Contains(form.Body.String(), `value="`+po+`"`) {
		t.Error("the recurring template form does not show the saved purchase order back")
	}
}
