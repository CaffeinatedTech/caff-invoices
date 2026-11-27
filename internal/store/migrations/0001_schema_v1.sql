-- Schema v1. Applied by internal/store/migrate.go inside one transaction
-- together with `PRAGMA user_version = 1`.
--
-- Timestamps. Every point in time is TEXT, ISO-8601 UTC to the second:
--   '2026-11-27T12:38:19Z'      (columns ending _at)
-- and every calendar date is TEXT, ISO-8601:
--   '2026-11-27'                (_date, date, period_start, period_end)
-- Both sort correctly as text, need no driver-specific scanning, survive a
-- backup being read on another host, and cannot drift into a local timezone by
-- accident because there is no zone field to forget. SQLite's own date types are
-- deliberately not used: they are affinity suggestions, not types.
--
-- Money. Every amount is INTEGER cents (ADR-006). No REAL/FLOAT/DOUBLE appears
-- anywhere in this file, and a test greps this directory to keep it that way.
-- Each table is STRICT, so SQLite refuses a REAL or a string in an INTEGER
-- column instead of storing 12.50 in a money column (measured: "cannot store
-- REAL value in INTEGER column"). Quantity is fractional, so it is stored as an
-- integer scaled by 1000 (quantity_milli: 1500 = 1.5 hours) rather than as a
-- float that would put a float into the line-total multiplication.
--
-- Derived values are not stored (AGENTS.md): invoice totals, amount paid,
-- amount outstanding, invoice status, `overdue`, and a statement's "how much is
-- unmatched". Those are computed on read from invoice_lines, payments and
-- bank_matches. What is stored is the state they are derived from: whether an
-- invoice was issued (issued_at), whether it was voided (voided_at), and which
-- bank line is linked to which payment or expense.

-- ---------------------------------------------------------------- customers

-- F2: customers are archived, never hard-deleted while referenced (F2.4), so
-- there is no delete path and `archived_at IS NOT NULL` is the archived flag.
-- Email is stored twice on purpose (F2.3): `email` lowercased for comparison,
-- `email_display` as the operator typed it, for display.
CREATE TABLE customers (
    id                 INTEGER PRIMARY KEY,
    name               TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    contact_name       TEXT,
    email              TEXT,
    email_display      TEXT,
    phone              TEXT,
    abn                TEXT,
    address_line1      TEXT,
    address_line2      TEXT,
    suburb             TEXT,
    state              TEXT,
    postcode           TEXT,
    country            TEXT    NOT NULL DEFAULT 'AU',
    payment_terms_days INTEGER NOT NULL DEFAULT 14 CHECK (payment_terms_days >= 0),
    notes              TEXT,
    archived_at        TEXT,
    created_at         TEXT    NOT NULL,
    updated_at         TEXT    NOT NULL
) STRICT;

CREATE INDEX customers_name ON customers (name);

-- ------------------------------------------------------------------ vendors

-- F3: the expense-side counterparty. Same archival rule as customers (F3.2).
CREATE TABLE vendors (
    id            INTEGER PRIMARY KEY,
    name          TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    email         TEXT,
    email_display TEXT,
    phone         TEXT,
    abn           TEXT,
    notes         TEXT,
    archived_at   TEXT,
    created_at    TEXT    NOT NULL,
    updated_at    TEXT    NOT NULL
) STRICT;

-- ------------------------------------------------------- recurring templates

-- F11.1/F11.2: a recurring template is the *source* that generation snapshots.
-- It has no period: the period belongs to the invoice it generates, which is why
-- the (template_id, period_start) uniqueness of F11.4 lives on `invoices` below.
-- `send_after_minutes` is F11.7's `send_after` delay: 0 means immediate.
CREATE TABLE recurring_invoices (
    id                 INTEGER PRIMARY KEY,
    customer_id        INTEGER NOT NULL REFERENCES customers (id) ON DELETE RESTRICT,
    reference          TEXT    NOT NULL CHECK (length(trim(reference)) > 0),
    frequency          TEXT    NOT NULL CHECK (frequency IN ('monthly', 'yearly')),
    anchor_day         INTEGER CHECK (anchor_day BETWEEN 1 AND 31),
    next_issue_date    TEXT    NOT NULL,
    end_date           TEXT,
    active             INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    auto_send          INTEGER NOT NULL DEFAULT 1 CHECK (auto_send IN (0, 1)),
    send_after_minutes INTEGER NOT NULL DEFAULT 0 CHECK (send_after_minutes >= 0),
    notes              TEXT,
    created_at         TEXT    NOT NULL,
    updated_at         TEXT    NOT NULL
) STRICT;

CREATE INDEX recurring_invoices_customer ON recurring_invoices (customer_id);
CREATE INDEX recurring_invoices_next_issue ON recurring_invoices (next_issue_date);

-- F11.2 requires template line items to exist so a generated invoice can copy
-- them; column names and types are identical to invoice_lines so the snapshot is
-- one INSERT...SELECT and any drift is visible by inspection.
CREATE TABLE recurring_invoice_lines (
    id                  INTEGER PRIMARY KEY,
    recurring_invoice_id INTEGER NOT NULL REFERENCES recurring_invoices (id) ON DELETE RESTRICT,
    line_no             INTEGER NOT NULL CHECK (line_no >= 1),
    description         TEXT    NOT NULL CHECK (length(trim(description)) > 0),
    quantity_milli      INTEGER NOT NULL CHECK (quantity_milli > 0),
    unit_price_cents    INTEGER NOT NULL CHECK (unit_price_cents >= 0),
    gst_treatment       TEXT    NOT NULL CHECK (gst_treatment IN ('gst', 'gst-free', 'input-taxed')),
    UNIQUE (recurring_invoice_id, line_no)
) STRICT;

-- ----------------------------------------------------------------- invoices

-- F4. A draft has no number (F4.6); issuing allocates one and stamps issued_at
-- (F4.8). `number` is UNIQUE because a duplicate rendered number must be refused
-- by the database, not only by the allocator (F4.9); SQLite treats NULLs as
-- distinct, so every draft can have none. Amounts are not stored here: totals,
-- amount paid, outstanding and status are derived (F4.4/F4.5), and stamping a
-- status column is how `overdue` goes stale.
--
-- The partial index on (recurring_template_id, period_start) is F11.4. It is not
-- partial on status or voided_at on purpose: a period is generated exactly once,
-- for ever. A voided recurring invoice therefore does not regenerate on the next
-- scheduler run — F11.5's catch-up is about *missed* periods, not voided ones —
-- and a correction to a recurring invoice is a manual invoice with no
-- recurring_template_id, which is the documented way to fix one.
CREATE TABLE invoices (
    id                   INTEGER PRIMARY KEY,
    customer_id          INTEGER NOT NULL REFERENCES customers (id) ON DELETE RESTRICT,
    recurring_template_id INTEGER REFERENCES recurring_invoices (id) ON DELETE RESTRICT,
    period_start         TEXT,
    number               TEXT    UNIQUE,
    issue_date           TEXT    NOT NULL,
    due_date             TEXT    NOT NULL,
    currency             TEXT    NOT NULL DEFAULT 'AUD' CHECK (currency = 'AUD'),
    notes                TEXT,
    issued_at            TEXT,
    voided_at            TEXT,
    void_reason          TEXT,
    created_at           TEXT    NOT NULL,
    updated_at           TEXT    NOT NULL,
    -- An issued invoice always has a number and a draft never has one (F4.6):
    -- the two facts are one fact, so they are one CHECK. Only an issued invoice
    -- can be voided (a draft is deleted instead, having touched nothing).
    CHECK ((issued_at IS NULL) = (number IS NULL)),
    CHECK (number IS NULL OR length(trim(number)) > 0),
    CHECK (voided_at IS NULL OR issued_at IS NOT NULL),
    CHECK (voided_at IS NULL OR length(trim(void_reason)) > 0),
    CHECK ((recurring_template_id IS NULL) = (period_start IS NULL))
) STRICT;

CREATE INDEX invoices_customer ON invoices (customer_id);
CREATE INDEX invoices_issue_date ON invoices (issue_date);
CREATE UNIQUE INDEX invoices_recurring_period
    ON invoices (recurring_template_id, period_start)
    WHERE recurring_template_id IS NOT NULL;

-- F4.2/F4.7: a line item is description, fractional quantity, unit price and GST
-- treatment. The line total is not stored, because it is unit_price_cents *
-- quantity_milli / 1000 rounded half-up (ADR-006) and a stored copy is a second
-- answer that can disagree with the first.
CREATE TABLE invoice_lines (
    id               INTEGER PRIMARY KEY,
    invoice_id       INTEGER NOT NULL REFERENCES invoices (id) ON DELETE RESTRICT,
    line_no          INTEGER NOT NULL CHECK (line_no >= 1),
    description      TEXT    NOT NULL CHECK (length(trim(description)) > 0),
    quantity_milli   INTEGER NOT NULL CHECK (quantity_milli > 0),
    unit_price_cents INTEGER NOT NULL CHECK (unit_price_cents >= 0),
    gst_treatment    TEXT    NOT NULL CHECK (gst_treatment IN ('gst', 'gst-free', 'input-taxed')),
    UNIQUE (invoice_id, line_no)
) STRICT;

CREATE INDEX invoice_lines_invoice ON invoice_lines (invoice_id);

-- ---------------------------------------------------------------- payments

-- F5: money received against one invoice, many per invoice, partial payments are
-- first class. ON DELETE RESTRICT is the day-one constraint: a payment is the
-- evidence that money arrived, so an invoice with payments cannot be deleted
-- even if some future screen offers it (F5.5 wants a soft delete, with audit).
CREATE TABLE payments (
    id           INTEGER PRIMARY KEY,
    invoice_id   INTEGER NOT NULL REFERENCES invoices (id) ON DELETE RESTRICT,
    paid_on      TEXT    NOT NULL,
    amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
    method       TEXT    NOT NULL CHECK (method IN ('bank-transfer', 'cash', 'card', 'other')),
    reference    TEXT,
    notes        TEXT,
    deleted_at   TEXT,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
) STRICT;

CREATE INDEX payments_invoice ON payments (invoice_id);

-- ---------------------------------------------------------------- expenses

-- F6. gst_cents is an amount in cents (0 for a GST-unregistered business,
-- F6.2), not a rate. The receipt is an opaque key on the data volume, never a
-- user-supplied filename (F6.4). A debit-triggered expense is linked through
-- bank_matches, not by a column here (ADR-010).
CREATE TABLE expenses (
    id           INTEGER PRIMARY KEY,
    vendor_id    INTEGER REFERENCES vendors (id) ON DELETE RESTRICT,
    spent_on     TEXT    NOT NULL,
    amount_cents INTEGER NOT NULL CHECK (amount_cents >= 0),
    gst_cents    INTEGER NOT NULL DEFAULT 0 CHECK (gst_cents >= 0 AND gst_cents <= amount_cents),
    category     TEXT,
    description  TEXT    NOT NULL CHECK (length(trim(description)) > 0),
    reference    TEXT,
    receipt_key  TEXT,
    notes        TEXT,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
) STRICT;

CREATE INDEX expenses_spent_on ON expenses (spent_on);
CREATE INDEX expenses_vendor ON expenses (vendor_id);
CREATE INDEX expenses_category ON expenses (category);

-- ------------------------------------------------------------ bank accounts

-- `institution` is deliberately not an allow-list CHECK: F7.2 says adding an
-- institution is a new parser plus a fixture, and a closed set here would make
-- that a table rebuild. `name` is what the owner calls the account.
CREATE TABLE bank_accounts (
    id             INTEGER PRIMARY KEY,
    institution    TEXT NOT NULL CHECK (length(trim(institution)) > 0),
    name           TEXT NOT NULL CHECK (length(trim(name)) > 0),
    bsb            TEXT,
    account_number TEXT,
    archived_at    TEXT,
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL
) STRICT;

-- ---------------------------------------------------------- bank statements

-- F7.1a: a statement records its source format and whether its opening/closing
-- balances were printed on the document (PDF) or confirmed by the user (CSV), so
-- the strength of the assurance behind an imported period is visible rather than
-- assumed. The file itself is deleted after import (F12.8); `file_deleted_at`
-- keeps the provenance and `row_count` keeps what a future reader cannot
-- re-derive without it.
CREATE TABLE bank_statements (
    id                     INTEGER PRIMARY KEY,
    bank_account_id        INTEGER NOT NULL REFERENCES bank_accounts (id) ON DELETE RESTRICT,
    source_format          TEXT    NOT NULL CHECK (source_format IN ('pdf', 'csv')),
    balances_source        TEXT    NOT NULL CHECK (balances_source IN ('printed', 'user-confirmed')),
    period_start           TEXT    NOT NULL,
    period_end             TEXT    NOT NULL,
    opening_balance_cents  INTEGER NOT NULL,
    closing_balance_cents  INTEGER NOT NULL,
    row_count              INTEGER NOT NULL CHECK (row_count > 0),
    source_file_name       TEXT,
    imported_at            TEXT    NOT NULL,
    file_deleted_at        TEXT,
    created_at             TEXT    NOT NULL,
    CHECK (period_end >= period_start)
) STRICT;

CREATE INDEX bank_statements_account ON bank_statements (bank_account_id, period_start);

-- -------------------------------------------------------- bank transactions

-- F7.4/F7.5: a transaction is keyed on (account, date, normalised description,
-- signed amount) plus an occurrence counter for genuine same-day repeats. The
-- dedupe key is a UNIQUE index, not merely an index, because idempotent
-- re-import is the point: the second import of an overlapping statement inserts
-- nothing rather than relying on the importer remembering to check. The parser
-- must therefore number occurrences per account over the merged period, not per
-- file (M9).
--
-- `business` is F7.6.3's classification and is deliberately tri-state: NULL is
-- "not looked at yet", which is not the same as "not business". A statement line
-- being unclassified is not a task and is never counted as one (ADR-010).
CREATE TABLE bank_transactions (
    id               INTEGER PRIMARY KEY,
    statement_id     INTEGER NOT NULL REFERENCES bank_statements (id) ON DELETE RESTRICT,
    bank_account_id  INTEGER NOT NULL REFERENCES bank_accounts (id) ON DELETE RESTRICT,
    seq              INTEGER NOT NULL CHECK (seq >= 1),
    occurred_on      TEXT    NOT NULL,
    description      TEXT    NOT NULL,
    description_norm TEXT    NOT NULL,
    amount_cents     INTEGER NOT NULL,
    balance_cents    INTEGER,
    occurrence       INTEGER NOT NULL DEFAULT 1 CHECK (occurrence >= 1),
    business         INTEGER CHECK (business IN (0, 1)),
    UNIQUE (statement_id, seq),
    UNIQUE (bank_account_id, occurred_on, description_norm, amount_cents, occurrence)
) STRICT;

CREATE INDEX bank_transactions_statement ON bank_transactions (statement_id);

-- ------------------------------------------------------------ bank matches

-- ADR-010: matching, not reconciliation. This is a link and nothing else — a
-- credit to one invoice payment (possibly several rows for one credit split
-- across invoices), or a debit to one expense. No adjustment amounts, no
-- variance, no "statement is closed" state. The partial uniques stop the same
-- payment or expense being attached to the same line twice, which is the defect
-- a double-click would otherwise cause.
CREATE TABLE bank_matches (
    id                  INTEGER PRIMARY KEY,
    bank_transaction_id INTEGER NOT NULL REFERENCES bank_transactions (id) ON DELETE RESTRICT,
    payment_id          INTEGER REFERENCES payments (id) ON DELETE RESTRICT,
    expense_id          INTEGER REFERENCES expenses (id) ON DELETE RESTRICT,
    amount_cents        INTEGER NOT NULL CHECK (amount_cents > 0),
    created_at          TEXT    NOT NULL,
    CHECK ((payment_id IS NOT NULL) <> (expense_id IS NOT NULL))
) STRICT;

CREATE UNIQUE INDEX bank_matches_payment
    ON bank_matches (bank_transaction_id, payment_id)
    WHERE payment_id IS NOT NULL;
CREATE UNIQUE INDEX bank_matches_expense
    ON bank_matches (bank_transaction_id, expense_id)
    WHERE expense_id IS NOT NULL;

-- --------------------------------------------------------------- email log

-- F10.7: one row per attempted send, with a persisted state machine. `message_id`
-- is ours and is stored (F10.4/F10.7) so a customer dispute is answerable from
-- the app; `smtp_accepted_at` is what forbids a resend once the server accepted
-- the message, even if delivery later failed.
CREATE TABLE email_log (
    id               INTEGER PRIMARY KEY,
    invoice_id       INTEGER REFERENCES invoices (id) ON DELETE RESTRICT,
    message_id       TEXT    NOT NULL UNIQUE CHECK (length(trim(message_id)) > 0),
    recipient        TEXT    NOT NULL CHECK (length(trim(recipient)) > 0),
    variant          TEXT    NOT NULL CHECK (variant IN ('initial', 'resend', 'reminder')),
    state            TEXT    NOT NULL CHECK (state IN ('queued', 'sending', 'sent', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at  TEXT,
    smtp_accepted_at TEXT,
    sent_at          TEXT,
    last_error       TEXT,
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL
) STRICT;

CREATE INDEX email_log_pending ON email_log (state, next_attempt_at);
CREATE INDEX email_log_invoice ON email_log (invoice_id);

-- ----------------------------------------------------------- email bounces

-- F10.8: DSNs land here so a hard bounce can mark an address suspect. A hard
-- bounce never retries; a soft one does.
CREATE TABLE email_bounces (
    id             INTEGER PRIMARY KEY,
    email_log_id   INTEGER REFERENCES email_log (id) ON DELETE RESTRICT,
    message_id     TEXT,
    recipient      TEXT NOT NULL CHECK (length(trim(recipient)) > 0),
    classification TEXT NOT NULL CHECK (classification IN ('hard', 'soft')),
    status_code    TEXT,
    diagnostic     TEXT,
    received_at    TEXT NOT NULL
) STRICT;

CREATE INDEX email_bounces_recipient ON email_bounces (recipient);

-- ------------------------------------------------------------ suppressions

-- F10.10: an explicit "stop emailing me" must be honoured immediately and keeps
-- being honoured until it is cleared. `cleared_at IS NULL` is "suppressed";
-- clearing a suppression must not prevent a later one, hence the partial unique
-- index rather than a UNIQUE column.
CREATE TABLE suppressions (
    id         INTEGER PRIMARY KEY,
    address    TEXT NOT NULL CHECK (length(trim(address)) > 0),
    reason     TEXT,
    created_at TEXT NOT NULL,
    cleared_at TEXT
) STRICT;

CREATE UNIQUE INDEX suppressions_active ON suppressions (address) WHERE cleared_at IS NULL;

-- ------------------------------------------------------ invoice sequences

-- ADR-007: one continuous counter keyed on a constant row. The rendered year is
-- decoration from CAFF_INVOICE_TEMPLATE, so changing the template must never
-- create a second counter. `prefix` is the primary key of a single-row table so
-- a future document type can carry its own row without a schema change. The
-- counter must be positive: a zero or negative seed would render an invoice
-- number that sorts before history.
CREATE TABLE invoice_sequences (
    prefix     TEXT    PRIMARY KEY CHECK (length(trim(prefix)) > 0),
    next_seq   INTEGER NOT NULL CHECK (next_seq > 0),
    updated_at TEXT    NOT NULL
) STRICT;

-- ---------------------------------------------------------------- sessions

-- ADR-005: server-side sessions, and only SHA-256 hashes are stored, so a
-- leaked database cannot be replayed as a live session. Two expiries because
-- there are two rules (F1.5): `expires_at` slides on use, `absolute_expires_at`
-- does not. The CSRF token is per session (F1.7) and is stored the same way.
CREATE TABLE sessions (
    id                  INTEGER PRIMARY KEY,
    token_hash          TEXT    NOT NULL UNIQUE CHECK (length(token_hash) = 64),
    csrf_token_hash     TEXT    NOT NULL CHECK (length(csrf_token_hash) = 64),
    client_ip           TEXT,
    user_agent          TEXT,
    created_at          TEXT    NOT NULL,
    last_seen_at        TEXT    NOT NULL,
    expires_at          TEXT    NOT NULL,
    absolute_expires_at TEXT    NOT NULL,
    revoked_at          TEXT
) STRICT;

CREATE INDEX sessions_expiry ON sessions (expires_at);

-- ---------------------------------------------------------- login attempts

-- F1.8: rate limiting keys on client IP and on username, and the state is
-- stored so it survives a restart. Only attempts are stored; the current
-- backoff is counted from them, so there is no bucket that can go stale.
CREATE TABLE login_attempts (
    id           INTEGER PRIMARY KEY,
    client_ip    TEXT    NOT NULL CHECK (length(trim(client_ip)) > 0),
    username     TEXT    NOT NULL CHECK (length(trim(username)) > 0),
    succeeded    INTEGER NOT NULL CHECK (succeeded IN (0, 1)),
    attempted_at TEXT    NOT NULL
) STRICT;

CREATE INDEX login_attempts_ip ON login_attempts (client_ip, attempted_at);
CREATE INDEX login_attempts_username ON login_attempts (username, attempted_at);

-- ---------------------------------------------------------------- settings

-- Key/value settings that are not configuration (configuration is environment
-- only, F12.1). `invoice_start` lives here: its presence is what makes
-- CAFF_INVOICE_START a one-time seed, so a changed environment variable has no
-- effect afterwards (F4.8).
CREATE TABLE settings (
    key        TEXT PRIMARY KEY CHECK (length(trim(key)) > 0),
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

-- --------------------------------------------------------------- audit log

-- F5.5 and general traceability: an append-only row describing something that
-- happened to a record. It is not a change journal with before/after images;
-- there is one user and one database, and the detail column carries whatever the
-- action needs to be explainable later.
CREATE TABLE audit_log (
    id          INTEGER PRIMARY KEY,
    occurred_at TEXT NOT NULL,
    entity      TEXT NOT NULL CHECK (length(trim(entity)) > 0),
    entity_id   INTEGER,
    action      TEXT NOT NULL CHECK (length(trim(action)) > 0),
    detail      TEXT
) STRICT;

CREATE INDEX audit_log_entity ON audit_log (entity, entity_id, occurred_at);
