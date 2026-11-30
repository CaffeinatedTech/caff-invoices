-- Schema v9. An optional purchase order reference on an invoice (owner request,
-- 2026-11-30: "Invoices need an optional Purchase Order field PO").
--
-- The purchase order is the **buyer's** identifier for the order, and it is printed on the
-- document so their accounts-payable process can match the invoice to it. That is the whole
-- reason it exists: an invoice without the PO number on it gets parked in a queue, which is a
-- payment delay for a document this system exists to get paid. So it is part of the document,
-- not an internal note, and it goes on the PDF beside the invoice number.
--
-- Three decisions shape these two columns:
--
--  1. **TEXT snapshot, not a foreign key.** There is no purchase-orders table, and this is
--     not the start of one. The owner types the number their customer gave them; it is stored
--     exactly as written, like a line's item code (ADR-018) and for the same reason: an
--     issued invoice is a legal record (F4.7) and does not change because something else did.
--
--  2. **NULL means "no PO", and '' is refused.** This is the same rule as
--     `invoice_lines.item_code`: two spellings of the same fact is one spelling too many, and
--     the application turns a blank form value into NULL before it gets here rather than
--     storing whitespace.
--
--  3. **The recurring template carries one too.** A standing order — the customer most likely
--     to require a PO at all — is invoiced by a template, and a generated invoice is issued
--     immediately (F11.7). Without a column on the template, a recurring invoice could never
--     carry a PO, because the generated row is immutable the moment it exists. It is
--     snapshotted into each generated invoice exactly like the template's notes (F11.2), so
--     changing the template later does not rewrite a document already sent.
--
-- 60 characters, the same ceiling as an item code: a PO reference is a short token, and a
-- long one is a data-entry mistake that would wrap the printed line.
ALTER TABLE invoices
    ADD COLUMN purchase_order TEXT
    CHECK (purchase_order IS NULL OR (length(trim(purchase_order)) > 0 AND length(purchase_order) <= 60));

ALTER TABLE recurring_invoices
    ADD COLUMN purchase_order TEXT
    CHECK (purchase_order IS NULL OR (length(trim(purchase_order)) > 0 AND length(purchase_order) <= 60));
