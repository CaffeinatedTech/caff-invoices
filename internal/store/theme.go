package store

// Display preferences (owner request, 2026-11-29: "add a dark mode, switchable in
// settings").
//
// Three rules, and the first is the one that decided the shape of this file:
//
//  1. **The preference belongs on the account, not in the browser.** The alternative —
//     localStorage plus a few bytes of script in <head> — flashes the wrong theme for a
//     frame before the script runs, and does not work at all with JavaScript off, which
//     this app otherwise does not require (Q1). The server knows the preference before it
//     renders, so the correct palette is in the first byte and there is nothing to flash.
//  2. **One row, one column.** The account table already has a CHECK enforcing exactly one
//     row (F1.1), so a preference is a column on it rather than a new table. A table for
//     one boolean would be a join and a migration for no gain.
//  3. **An unknown value is a refusal, not a silent default.** A stored value this binary
//     does not understand (a downgrade, a hand-edited row) must not render an unstyled
//     page: it reads as "light", which is the safe answer, and the writer refuses anything
//     that is not in the closed list rather than storing a typo.
//
// The value is a closed set of two rather than a free string because it drives a CSS
// attribute; anything not in the set would be a selector injection of sorts, and the
// allow-list is the same defence S9 applies to ORDER BY.

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Theme is the chosen colour scheme. The two values are also the CSS values written into
// `data-theme`, so a new theme is a migration plus a palette, and nothing in the web
// package needs to know the list.
type Theme string

const (
	// ThemeLight is the default. It is deliberately the zero value's meaning: a database
	// written before this column existed reads as light, which is what those users chose
	// by using it.
	ThemeLight Theme = "light"
	// ThemeDark is the dark palette.
	ThemeDark Theme = "dark"
)

// ParseTheme validates a form value against the closed list. An empty string means
// "light", because the select's first option is the one a form submits when nothing is
// chosen, and a blank field is not a typo worth a sentence.
func ParseTheme(s string) (Theme, error) {
	switch Theme(s) {
	case ThemeLight, "":
		return ThemeLight, nil
	case ThemeDark:
		return ThemeDark, nil
	}
	return "", &ValidationError{Field: "theme", Message: "Choose light or dark."}
}

// Valid reports whether a stored value is one this binary understands. The read path
// calls it rather than ParseTheme because a stored empty string is not a form submission.
func (t Theme) Valid() bool {
	return t == ThemeLight || t == ThemeDark
}

// Theme returns the account's saved colour scheme, defaulting to light when the column is
// empty or holds a value this binary does not recognise.
//
// It reads one column from one row: the account table is single-row by constraint, so
// there is no "which user" question and no lookup by id.
func ReadTheme(ctx context.Context, db *sql.DB) (Theme, error) {
	var stored sql.NullString
	err := db.QueryRowContext(ctx, `SELECT theme FROM account WHERE id = 1`).Scan(&stored)
	if err == sql.ErrNoRows {
		// No account yet (the login page, before bootstrap): there is no preference to
		// read and light is the right answer rather than an error the login page would
		// have to handle.
		return ThemeLight, nil
	}
	if err != nil {
		return ThemeLight, fmt.Errorf("store: read theme: %w", err)
	}
	t := Theme(stored.String)
	if !t.Valid() {
		return ThemeLight, nil
	}
	return t, nil
}

// SetTheme saves the chosen colour scheme and returns it, so the handler can write the
// cookie from one source rather than from the form value it hoped was valid.
//
// It touches only `theme` and `updated_at`. Nothing else about the account changes, and in
// particular this is not a credential write: no password hash, TOTP secret or recovery
// code is read or written here, and the function cannot be made to.
func SetTheme(ctx context.Context, db *sql.DB, theme Theme) error {
	if !theme.Valid() {
		return &ValidationError{Field: "theme", Message: "Choose light or dark."}
	}
	res, err := db.ExecContext(ctx,
		`UPDATE account SET theme = ?, updated_at = ? WHERE id = 1`,
		string(theme), formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("store: save theme: %w", err)
	}
	// Zero rows means there is no account, which for this single-user app means bootstrap
	// has not run. Report it as the setup step rather than as a silent success, which
	// would leave settings claiming a choice that was never stored.
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNoAccount
	}
	return nil
}
