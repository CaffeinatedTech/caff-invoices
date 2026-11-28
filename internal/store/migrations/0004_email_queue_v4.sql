-- Schema v4. The email queue's missing facts (M7, F10.7/F10.8).
--
-- v1 created `email_log` and `email_bounces` when the queue was still a plan. Two
-- things the real send path needs are not expressible on that shape, and one of
-- them is the requirement that stops a double send:
--
--  1. **A generation must not be visible at the same instant the acceptance is.**
--     A crash between "the server said 250" and "we wrote sent" leaves a row that
--     is indistinguishable from "we never sent it", so the retry sends the invoice
--     twice. `smtp_accepted_at` already records the acceptance; `attempts` already
--     counts. What was missing is the reason a row stopped being retriable without
--     being a success: a dead address. `state = 'failed'` covers it, but "failed
--     permanently, do not retry" versus "failed, retry later" was a boolean the
--     schema could not hold, so the retry loop had to guess.
--     Solution: `retriable`. A hard bounce (or a 5xx at RCPT TO) sets it to 0 and
--     the sender never picks the row up again.
--  2. **The document that was emailed must be pinned.** F9.1 says the stored PDF
--     is what was emailed. A re-render (a GST registration flip, a layout bump)
--     appends a new document and marks it current, so resolving "the document"
--     at send time can attach bytes the customer was not sent last week, or — 
--     worse — attach version 2 to a row whose version 1 the customer already has.
--     `document_id` pins the exact row that went out.
--
-- `variant` gains 'manual'? No: F10.1's three variants are initial, resend and
-- reminder and v1's CHECK already matches. A re-render is not a new variant, it is
-- the same invoice's document changing.
--
-- A NULL `document_id` is legitimate and means "the row existed before this
-- column (or a test captured a message without a stored PDF)". It is not an error
-- to send without one — a resend of an invoice whose stored document was deleted
-- by hand would otherwise be impossible — so the sender treats it as a reason to
-- re-resolve rather than to refuse. What must never happen is a row pointing at a
-- document belonging to a different invoice, which a triggerless CHECK cannot see
-- and the store therefore verifies on write.
ALTER TABLE email_log ADD COLUMN retriable INTEGER NOT NULL DEFAULT 1 CHECK (retriable IN (0, 1));
ALTER TABLE email_log ADD COLUMN document_id INTEGER REFERENCES invoice_documents (id) ON DELETE RESTRICT;

-- The sender asks "what is ready to send, oldest first" once per tick, so the
-- partial index is on exactly that predicate rather than on the table.
CREATE INDEX email_log_ready
    ON email_log (next_attempt_at, id)
    WHERE state IN ('queued', 'sending') AND retriable = 1;

-- Bounce polling needs to know whether a DSN has already been absorbed, because
-- the same mailbox is polled repeatedly and a bounce counted twice would be two
-- rows for one event (and a second warning to the owner for a bounce they already
-- saw). `email_log_id` can be NULL on a bounce we could not match, which is a real
-- case: a DSN for an old Message-ID from before this database existed.
CREATE INDEX email_bounces_unmatched ON email_bounces (message_id) WHERE email_log_id IS NULL;
