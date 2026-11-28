-- Schema v3. Stored invoice documents (M6, F9.1).
--
-- F9.1 says an invoice is rendered to a PDF that is **stored**, not re-rendered
-- on download, and that the stored PDF is what was emailed. That sentence is the
-- whole reason this table exists: the bytes a customer received must still be
-- byte-for-byte recoverable after the layout or the configuration changes,
-- because a dispute is about the document that was sent and not about what
-- today's code would produce.
--
-- **Identity is the content.** The key that stops a duplicate is
-- (invoice_id, content_hash), not a layout version. The first version of this
-- schema keyed on the generator version, and a live drill showed why that is
-- wrong: flipping CAFF_GST_REGISTERED changes every figure and the heading on an
-- invoice, so a re-render produces a genuinely different document — yet the
-- layout version had not changed, so the store refused it as a duplicate and the
-- owner was left unable to reissue a correct document. The content hash is the
-- only key that means "is this the same document or a different one?" for every
-- input that can change it: the layout, the configuration, and the invoice data.
--
-- `version` is the display ordinal (1, 2, 3 …) and is assigned at insert time. It
-- is deliberately **not** the identity: two renders that happen to produce the
-- same bytes are the same document and share a row, so an ordinal cannot be the
-- key without either renumbering or duplicating. It is kept because a page wants
-- to say "version 2 of 2" and a URL wants a stable small integer.
--
-- The bytes are a BLOB in the encrypted database rather than a file on the
-- volume. S11 accepts plaintext receipt files because they are business records
-- that must be retained; an invoice PDF is the same record but it is small
-- (~30 KB), produced by us, and there is no reason to widen the plaintext
-- exposure when the database encryption already covers it. A backup then carries
-- the documents inside the ciphertext.
--
-- Byte size is INTEGER, not REAL: it is a count, and this schema has no floating
-- point anywhere (ADR-006, enforced by a test over these files).
CREATE TABLE invoice_documents (
    id                INTEGER PRIMARY KEY,
    invoice_id        INTEGER NOT NULL REFERENCES invoices (id) ON DELETE RESTRICT,
    -- version is the display ordinal, assigned as (highest for this invoice)+1.
    version           INTEGER NOT NULL CHECK (version >= 1),
    -- generator_version is internal/pdf.GeneratorVersion at the time of writing.
    -- It is metadata for forensics ("which code wrote these bytes?"), not the
    -- identity — see the header.
    generator_version INTEGER NOT NULL CHECK (generator_version >= 1),
    -- content_hash is the hex SHA-256 of `pdf`. It is both the dedupe key and the
    -- integrity check on read.
    content_hash      TEXT    NOT NULL CHECK (length(content_hash) = 64),
    -- filename is what the attachment is called (F9.3), stored rather than
    -- recomputed: a customer rename or a future filename rule must not rename a
    -- document that was already emailed.
    filename          TEXT    NOT NULL CHECK (length(trim(filename)) > 0),
    content_type      TEXT    NOT NULL DEFAULT 'application/pdf' CHECK (content_type = 'application/pdf'),
    byte_size         INTEGER NOT NULL CHECK (byte_size > 0),
    pdf               BLOB    NOT NULL CHECK (length(pdf) = byte_size),
    is_current        INTEGER NOT NULL DEFAULT 1 CHECK (is_current IN (0, 1)),
    rendered_at       TEXT    NOT NULL,
    created_at        TEXT    NOT NULL,
    -- The same bytes for the same invoice are one document.
    UNIQUE (invoice_id, content_hash),
    -- And the ordinal is unique per invoice, so a "version 2" is unambiguous.
    UNIQUE (invoice_id, version)
) STRICT;

-- One current document per invoice. The partial index is what makes "current"
-- singular: an insert that tries to add a second current row fails rather than
-- leaving two answers to "which PDF did we send?".
CREATE UNIQUE INDEX invoice_documents_current
    ON invoice_documents (invoice_id)
    WHERE is_current = 1;

CREATE INDEX invoice_documents_invoice ON invoice_documents (invoice_id);
