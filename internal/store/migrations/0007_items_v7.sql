-- Schema v7. Item codes on invoice lines, and the catalogue they come from (M15,
-- owner feedback: "line items should have a product code, like a SKU").
--
-- Two tables' worth of change, and one decision that shapes both:
--
--  1. **`items` is a real table**, not a DISTINCT over past invoice lines. A catalogue
--     has to express a price the owner has set but not yet invoiced, and it has to be
--     archivable; a query over history can do neither. See ADR-018.
--
--  2. **`invoice_lines.item_code` is a TEXT snapshot, not a foreign key.** An issued
--     invoice is a legal record (F4.7) and must not change because the catalogue did.
--     So the line stores the code it was written with, exactly as it stores the
--     description and the price. `items` is the picker; the line is the document.
--     Consequences, all deliberate:
--       * renaming an item's code does not rewrite history — `UpdateItem` propagates the
--         new code to lines in the *same transaction* only because a code is a label, and
--         that is a documented choice (ADR-018), not a cascade the schema forces;
--       * deleting an item is refused while any line uses its code, enforced by the
--         `items_in_use` view below, so a historical code never points at nothing;
--       * archiving is the ordinary path: it hides the item from the picker and leaves
--         every line alone, which is the same rule customers and vendors follow.
--
-- The code is nullable rather than empty-string: NULL means "this line has no item
-- code", which is every existing row and every line an owner writes without one. An
-- empty string would be a second spelling of the same fact, and the CHECK refuses it.
--
-- The catalogue price is integer cents like every other amount (ADR-006) and is a
-- **default** for a new line, never something the totals are computed from: the line's
-- own unit price is what the customer is charged (F4.4).

CREATE TABLE items (
    id               INTEGER PRIMARY KEY,
    -- code is what the owner types and recognises. Uniqueness is case-insensitive, so
    -- "BLT-01" and "blt-01" are one product; the index below is what says so rather than
    -- a form check that a second front door could bypass.
    code             TEXT    NOT NULL CHECK (length(trim(code)) > 0 AND length(code) <= 60),
    description      TEXT    NOT NULL CHECK (length(trim(description)) > 0 AND length(description) <= 500),
    -- unit_price_cents is the default price offered when the item is picked. 0 is legal:
    -- an item quoted at cost, or priced per job, is still a catalogue entry.
    unit_price_cents INTEGER NOT NULL CHECK (unit_price_cents >= 0),
    -- Archival, never hard delete while referenced (same rule as customers and vendors):
    -- archived_at IS NOT NULL is the archived flag, and there is no other.
    archived_at      TEXT,
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL
) STRICT;

CREATE UNIQUE INDEX items_code ON items (code COLLATE NOCASE);
CREATE INDEX items_archived ON items (archived_at);

-- The code a line was written with (nullable: no code). The CHECK keeps NULL and ''
-- from both meaning "no code".
ALTER TABLE invoice_lines
    ADD COLUMN item_code TEXT CHECK (item_code IS NULL OR (length(trim(item_code)) > 0 AND length(item_code) <= 60));

-- The same column on recurring templates, so a generated invoice keeps the codes its
-- template carries (F11.2: the invoice snapshots the template's lines at issue time).
ALTER TABLE recurring_invoice_lines
    ADD COLUMN item_code TEXT CHECK (item_code IS NULL OR (length(trim(item_code)) > 0 AND length(item_code) <= 60));

-- items_in_use answers "is this code still on a document or a template?" in one query,
-- so the delete guard cannot be written once for invoices and forgotten for templates.
-- A VIEW rather than two EXISTS clauses in the store because that is exactly the drift
-- a second call site introduces.
CREATE VIEW items_in_use AS
    SELECT item_code AS code FROM invoice_lines WHERE item_code IS NOT NULL
    UNION
    SELECT item_code AS code FROM recurring_invoice_lines WHERE item_code IS NOT NULL;

-- Finding a line by code is how the delete guard and the rename are scoped; without it
-- both are table scans, which is fine today and embarrassing at ten thousand invoices.
CREATE INDEX invoice_lines_item_code ON invoice_lines (item_code);
