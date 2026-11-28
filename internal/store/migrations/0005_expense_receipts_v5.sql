-- Schema v5. Expense receipts (M10, F6.4, S10, S11).
--
-- A receipt is a business record the ATO requires for five years, stored as a file on
-- the data volume rather than as a BLOB in this database. Two consequences are baked
-- into this file and must stay:
--
--  1. **The key is generated, and the uploaded name is a label.** `receipt_key` in
--     `expenses` is an opaque `<32 hex>`, never the filename the browser sent
--     (F6.4). The filename is kept here as `original_name` purely so a human can tell
--     which of three invoices from one supplier is which; it is never joined into a
--     path.
--
--  2. **Nothing expires.** There is deliberately no expiry column, no sweep, and no
--     scheduled deletion: this is the opposite of statement files (ADR-011), and the
--     distinction is the point of that ADR's last paragraph. Receipts are plaintext on
--     the volume (S11), which is the residual exposure the owner accepted, and the
--     mitigations that do apply — never served without auth, never served inline,
--     served as an attachment — are enforced at the handler.
--
-- `expenses.receipt_key` remains the authoritative pointer and is nullable, so a row
-- can exist with this table empty (an attachment recorded but its metadata lost, or a
-- receipt removed on purpose). `content_hash` is the integrity check on read, matching
-- the invoice_documents idiom.

CREATE TABLE receipt_blobs (
    id            INTEGER PRIMARY KEY,
    -- key is the filename stem on disk under <data>/blobs/. 32 lowercase hex, which is
    -- what makes it safe to join to a directory: no separators, no dots, no NUL.
    key           TEXT    NOT NULL UNIQUE CHECK (length(key) = 32 AND key NOT GLOB '*[^0-9a-f]*'),
    -- original_name is the uploaded filename, kept only to label a download. It may
    -- contain anything, including separators, and is never a path segment.
    original_name TEXT    NOT NULL DEFAULT '' CHECK (length(original_name) <= 255),
    -- content_type is the sniffed type, not the client's claim (S10).
    content_type  TEXT    NOT NULL CHECK (length(trim(content_type)) > 0),
    byte_size     INTEGER NOT NULL CHECK (byte_size > 0),
    content_hash  TEXT    NOT NULL CHECK (length(content_hash) = 64),
    created_at    TEXT    NOT NULL
) STRICT;

CREATE INDEX receipt_blobs_created_at ON receipt_blobs (created_at);
