-- Schema v2. The single account (F1.1, F1.2, F1.10).
--
-- There is exactly one row, and the database enforces that rather than the
-- application: `id = 1` with a CHECK. A second row would mean a second person
-- can sign in, which F1.1 forbids outright, so it is a constraint and not a
-- convention. Inserting with any other id fails, and inserting twice fails on
-- the primary key.
--
-- No password column is ever selected into a template or a log line. The hash is
-- Argon2id in PHC string form ("$argon2id$v=19$m=...,t=...,p=...$salt$hash"),
-- which carries its parameters so rehash-on-login can compare them against the
-- configured ones without a second table (F1.2).
--
-- TOTP is nullable and default-off (F1.10): no secret means no second factor,
-- and the login page decides whether to render the field from that fact rather
-- than from a preference the user could leave inconsistent with reality.
CREATE TABLE account (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    username            TEXT    NOT NULL CHECK (length(trim(username)) > 0),
    password_hash       TEXT    NOT NULL CHECK (length(trim(password_hash)) > 0),
    -- RFC 6238 secret, base32 as enrolled. NULL = TOTP not enabled.
    totp_secret         TEXT,
    -- The last TOTP step accepted, so a code cannot be replayed inside the
    -- drift window (F1.10, S4). An integer count of 30-second steps.
    totp_last_step      INTEGER,
    totp_enabled_at     TEXT,
    created_at          TEXT    NOT NULL,
    updated_at          TEXT    NOT NULL,
    -- A secret without an enable time, or an enable time without a secret, is a
    -- half-finished enrollment: refuse it rather than leaving a login page that
    -- asks for a code nobody can produce.
    CHECK ((totp_secret IS NULL) = (totp_enabled_at IS NULL)),
    CHECK ((totp_secret IS NULL) = (totp_last_step IS NULL))
) STRICT;

-- F1.10: recovery codes are single-use and stored as hashes, never in the clear.
-- The plaintext exists only in the one response that shows them. `used_at` marks
-- consumption instead of deleting the row, so "was this code used" survives.
CREATE TABLE recovery_codes (
    id          INTEGER PRIMARY KEY,
    code_hash   TEXT    NOT NULL UNIQUE CHECK (length(code_hash) = 64),
    created_at  TEXT    NOT NULL,
    used_at     TEXT
) STRICT;

CREATE INDEX recovery_codes_unused ON recovery_codes (used_at);
