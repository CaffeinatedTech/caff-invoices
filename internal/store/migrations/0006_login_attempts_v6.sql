-- Schema v6. A failed login with no username still counts (M14, F1.8).
--
-- `login_attempts.username` was `NOT NULL CHECK (length(trim(username)) > 0)`, so an attempt
-- carrying a blank username could not be recorded at all. `recordFailure` logged a warning and
-- moved on, which meant:
--
--   * the per-IP limit never saw those attempts, so an attacker could probe with a blank
--     username without consuming the IP's budget; and
--   * the owner got a warning line per probe, which is noise that hides a real problem.
--
-- A blank username is not a fact worth storing, but the *attempt* is — the rate limit is keyed
-- on the client IP as well as the username, and F1.8 says both are enforced. So the column
-- becomes nullable and NULL means "no username offered"; the username-keyed limit ignores NULL
-- rows (there is nothing to key on) while the IP-keyed limit counts them, which is exactly the
-- intent.
--
-- SQLite cannot drop a NOT NULL constraint in place, so this is the documented table rebuild:
-- create the new shape, copy, drop, rename, recreate the indexes. It runs inside the migration
-- transaction with `PRAGMA user_version`, so it is all-or-nothing.
--
-- Nothing is lost: existing rows all have a non-blank username (the CHECK guaranteed it), and
-- they copy across unchanged.

CREATE TABLE login_attempts_v6 (
    id           INTEGER PRIMARY KEY,
    client_ip    TEXT    NOT NULL CHECK (length(trim(client_ip)) > 0),
    -- NULL means the request carried no usable username. A blank attempt still counts against
    -- its client IP, which is the control that matters for a spray across many names.
    username     TEXT    CHECK (username IS NULL OR length(trim(username)) > 0),
    succeeded    INTEGER NOT NULL CHECK (succeeded IN (0, 1)),
    attempted_at TEXT    NOT NULL
) STRICT;

INSERT INTO login_attempts_v6 (id, client_ip, username, succeeded, attempted_at)
     SELECT id, client_ip, username, succeeded, attempted_at FROM login_attempts;

DROP TABLE login_attempts;

ALTER TABLE login_attempts_v6 RENAME TO login_attempts;

CREATE INDEX login_attempts_ip ON login_attempts (client_ip, attempted_at);

-- The username index is partial: a NULL username has nothing to key on, and the per-username
-- limit asks "how many failures for *this* name", which a NULL row cannot answer.
CREATE INDEX login_attempts_username ON login_attempts (username, attempted_at)
    WHERE username IS NOT NULL;
