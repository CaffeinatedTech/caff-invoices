-- Schema v8. The owner's colour scheme (owner request, 2026-11-29).
--
-- One nullable column on the single-row account table. NULL means light, which is what
-- every existing row means by having no preference: adding this column must not change
-- what an owner signed in to yesterday sees, and the column's absence from their history
-- is indistinguishable from having chosen light.
--
-- The CHECK is the allow-list (S9's rule applied to a value that becomes a CSS attribute).
-- A NULL is allowed because that is "never chosen"; an empty string is REFUSED, not folded,
-- so "light" has exactly one stored spelling and no writer can introduce a second. The
-- application turns a blank form value into ThemeLight before it gets here.
--
-- Forward-only, like every migration here: a database that has this column and then runs
-- an older binary is refused by the version check in migrate.go, not silently downgraded.
ALTER TABLE account
    ADD COLUMN theme TEXT
    CHECK (theme IS NULL OR theme IN ('light', 'dark'));
