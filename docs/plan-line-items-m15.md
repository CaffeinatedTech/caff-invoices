# M15 — Item codes on invoice lines (owner feedback, 2026-11-29)

The owner, testing the product by hand, asked for one thing:

> New Invoice: I want line items to have a product code, like a SKU. InvoiceNinja calls it
> "item", as well as the description. I should be able to type in the item field and it
> shows a list of available items, or allows me to add a new one, that should show a modal
> or expand a section with a form asking for item, description, unit price.

This document is the plan for that. It is a new milestone (M15) because M14 is closed
except its review, and mixing a feature into a review milestone is how a review stops
being able to say what it looked at.

## What the requirement actually is, in this app's terms

Three separable facts, and they matter in this order:

1. **A line can carry an item code** — a short identifier the owner recognises, shown
   beside the description on screen, on the printed PDF, and on the detail page.
2. **The code is picked from a maintained catalogue**, not retyped. Typing into the code
   field offers the catalogue; picking an entry fills the description and unit price,
   which the owner can then adjust per invoice.
3. **A catalogue entry can be created from the invoice editor**, because the moment you
   discover an item is missing is the moment you are typing it, and making the owner
   leave the draft, open another screen, save, and come back is how the catalogue stops
   being used.

## Design decisions

### D1. A separate `items` table, not "codes seen on past lines"

The lazy alternative is a `SELECT DISTINCT description, unit_price FROM invoice_lines`
picker — no table, no admin screen, nothing to archive. Rejected: it cannot express a
price change (which winning row do you offer?), it cannot hold an item the owner has not
invoiced yet, and it cannot be archived. The catalogue is a real list of products, so it
is a real table. It is also the smaller client of the two: ~150 lines of store plus a
copy of the vendors screen.

### D2. `invoice_lines.item_code` is a **text snapshot, not a foreign key**

This is the decision the rest hangs off, so it is stated plainly:

- The line stores the **code string** it was written with. There is no FK to `items`.
- Renaming an item's code therefore does **not** change the code on an issued invoice
  unless the rename explicitly propagates it (`UpdateItem` does exactly that, in the same
  transaction, and the ADR records why: a code is a label, not an amount).
- Deleting a catalogue item is refused while any line still uses the code
  (`items_in_use` view), so a code on a historical invoice never dangles.
- Archiving an item removes it from the picker and leaves every existing line alone. That
  is the ordinary path, and it is the same rule customers and vendors already follow
  (F2.4/F3.2): hide from pickers, keep the history.

Why not a FK: an invoice is a legal record, and F4.7 says its contents do not change
because something else changed. A FK buys referential tidiness and, in exchange, puts a
catalogue edit in the path of an issued document, or forces the deleter to know about
invoices. The snapshot keeps the immutability rule and is enforced by the same test that
already protects the amounts. The price of that choice is a stale code if a rename is
missed — which is why the rename propagates and a delete is refused.

### D3. The item's price is a **default**, never a constraint

Picking an item fills the unit price for convenience. The invoice's price is what the
line stores and what the customer is charged; the store never re-reads the catalogue to
compute anything. Anything else would make a historical invoice depend on today's price
list, which is the wrong answer on a legal document, and would break F4.4's "totals are
computed from the lines".

### D4. The code on the PDF is a column, shown only when used

`pdf.Document.Lines` gains `ItemCode`. The table gains an `ITEM` column **only if at least
one line has a code**, so an owner who never uses items sees exactly the document they see
today and no column of dashes. `Payload()` (the determinism hash) includes the code, so the
F9.2 byte-identical test still means something.

### D5. The picker is a `<datalist>`, the autofill is ~30 lines of `app.js`

No combobox component, no JS framework, no new dependency.

- `<input list="item-codes">` + a `<datalist>` of codes is native: it works with
  JavaScript off (the browser lists them), it is keyboard accessible, and it costs no
  markup beyond the list.
- Filling description and price when a code is chosen needs script. It goes in the one
  hand-written file the app already has, as a delegated `change` listener — the same shape
  as the existing `data-confirm` listener, and CSP-clean (`script-src 'self'`, no inline
  handler).
- On the server, an item code posted with **no** description or price fills them in, so the
  flow also completes with JavaScript off. This is not progressive polish; it is the
  difference between "works" and "silently stores an empty line".

### D6. "Add a new item" is an expanded section, not a modal

The owner offered either. A modal needs focus trapping, escape handling, and a script the
CSP and the "HTML via html/template" rule both make awkward; this repo has no dialog
component and no JS framework. The expander is a `<details>` element: native open/close,
keyboard accessible, works with JavaScript off, and zero lines of script.

It submits to `POST /items` with the **draft's current lines in hidden fields** and
`return_to=draft`, so the picked item can be dropped into the line the owner was typing
without losing the invoice. Creating the item and filling the row happen in one round
trip; the alternative — save the draft, go to the catalogue, create, come back, re-open,
type the code — is the flow that makes people stop using codes.

## Work

### 1. Schema (migration `0007_items_v7.sql`)

- `items(id, code, description, unit_price_cents, archived_at, created_at, updated_at)`,
  STRICT, `money` is `INTEGER` cents, `CHECK (unit_price_cents >= 0)`.
- `UNIQUE INDEX items_code ON items (code COLLATE NOCASE)` — "BLT-01" and "blt-01" are one
  product; the index is what says so, not the form.
- `invoice_lines.item_code TEXT` and `recurring_invoice_lines.item_code TEXT`, both
  nullable with `CHECK (item_code IS NULL OR length(trim(item_code)) > 0)`. Nullable means
  "no code", which is not the same as an empty string; existing rows migrate as NULL.
- `VIEW items_in_use` — the `UNION` of codes on invoice lines and template lines, so the
  delete guard is one query and cannot forget the templates.

### 2. Store

- `internal/store/item.go`: `Item`, `ItemInput`, `CreateItem`, `UpdateItem` (renames
  propagate), `GetItem`, `FindItem` (case-insensitive, by code), `ListItems`,
  `ArchiveItem`, `UnarchiveItem`, `DeleteItem` (refused via `items_in_use`),
  `ItemInUse`. Validation is the house shape: `*ValidationError` naming the field.
- `invoice.go`: `InvoiceLine.ItemCode`, `InvoiceLineInput.ItemCode`, read in `loadLines`,
  written in `insertLines`, validated in `validateLines` (length and formatting only — the
  code is a label, and a line is allowed a code that is not in the catalogue, which is what
  a migration from another system looks like).
- `recurring.go`: the same two fields on template lines, and carried through
  `insertGeneratedInvoice` so a generated invoice keeps the codes its template held.

### 3. Money

`Cents.FormatInput()` — plain `"110.00"`, no `$` and no thousands separator, so a
form field value round-trips through `money.Parse`. Tested as a round trip over a table
including `0`, `1`, `99`, `100`, `MaxLineTotalCents`.

### 4. Web

- `internal/web/items.go`: list (search, archived toggle), new, create, edit, update,
  archive, restore, delete. The same thin-handler shape as `vendors.go`.
- `GET /items`, `GET /items/new`, `POST /items`, `GET /items/{id}/edit`, `POST /items/{id}`,
  `POST /items/{id}/archive`, `POST /items/{id}/restore`, `POST /items/{id}/delete`.
  Every write is a POST behind CSRF; every read is a GET.
- Nav: "Items" next to "Vendors".
- `invoice_editor.go`: `lineRow.ItemCode`, `parseLineRows` reads `line_item_code` (the
  find-or-create fallback for a code with no description, D5), the picker is loaded on
  every render including the HTMX totals partial, and the create-item round trip rebuilds
  the editor from hidden fields.
- Templates: `invoice_form.html` gains the Item column, the datalist and the `<details>`
  add-item section; `recurring_form.html` gets the Item column and the datalist;
  `invoice_detail.html` gains an Item column (rendered only when some line has a code);
  `items.html` / `item_rows` / `item_form.html` for the catalogue.
- `app.js`: the code → description/price autofill.

### 5. PDF

`pdf.Line.ItemCode`, an `ITEM` column present only when used, `Payload()` includes it, and
`invoicedoc.Render` passes it through.

### 6. Docs

- `docs/requirements.md`: F3a (items) and F4.2b (a line's item code), so the spec and the
  code cannot disagree.
- `docs/decisions/README.md`: ADR-018 — item codes are snapshots on the line, not foreign
  keys; renames propagate; deletes are refused while a code is in use.
- `PLAN.md` / `PROGRESS.md` per the house rule.

## Evidence this has to produce

1. `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...` clean and offline.
2. Store tests: create/rename-propagates/archive/delete-refused-while-used, case-insensitive
   uniqueness (`BLT-01` vs `blt-01`), and a code that is too long refused with the field named.
3. Line tests: code survives create → read → issue → PDF payload; a generated recurring
   invoice carries its template's codes; a line with no code is NULL, not `''`.
4. Handler tests: the editor offers codes; a code with no description/price is filled from
   the catalogue; the add-item round trip returns to the editor with the code in the row and
   does not lose the other lines; a duplicate code is refused inline.
5. PDF test: the `ITEM` column appears when a line has a code and does not when none do.
6. `make check` (fmt, css-check, vet, build, test) — which means `make css` after the new
   classes, because the committed sheet is what the binary serves.
7. Browser check at 375 px and 1440 px (AGENTS.md definition of done 7): the editor with
   the new column, the datalist, the expanded add-item form, and the items list.
8. No real data anywhere: `Acme Welding`, `gate-frame`, `customer@example.com`.

## Deliberately not in this milestone

- Stock levels, units of measure, per-customer pricing, or item categories. Nothing asked
  for them and each is a real feature.
- An item picker on the expense form (F6). Expenses record a total and a GST amount, not
  line items, so there is nothing for a code to attach to.
- Searching the catalogue by description from the editor. The code is the key, and a
  second search box in a table row is a second thing to explain.
