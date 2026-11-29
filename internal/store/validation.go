package store

import (
	"fmt"
	"strings"
)

// ValidationError is a boundary rejection from an input check, naming the field the
// way the form does so a handler can put the message next to the right input (Q5:
// inline errors, values preserved). It is deliberately not a 500: a bad field is an
// expected outcome of a form, not a bug.
type ValidationError struct {
	// Field is the form field name, e.g. "name" or "payment_terms_days".
	Field string
	// Message is safe to show a user verbatim and never echoes a credential.
	Message string
}

// Error implements error, so a ValidationError can travel as an ordinary error and
// still be type-asserted at the boundary.
func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

// MaxSearchLen bounds a list search string. It exists because SQLite refuses a LIKE pattern
// over its internal complexity limit, so an oversized query was an unhandled 500 rather than
// a refusal naming the field.
//
// It is exported and shared rather than redefined because the first version lived in one
// file and three of the five list screens used it: /customers and /vendors did not, and the
// M13 review found a 100 KB ?q= threw `sqlite3: LIKE or GLOB pattern too complex` and logged
// at ERROR level for user input. 200 characters is far more than a customer name or an
// invoice number needs.
const MaxSearchLen = 200

// CheckSearchLen refuses an over-long search term with a field error the form can render
// beside the input. Every list screen calls it before building a LIKE pattern, so a new
// screen cannot forget — which is what happened when this was three copies of the same
// three lines in three files.
func CheckSearchLen(s string, limit int) error {
	if limit <= 0 {
		return nil
	}
	if len(strings.TrimSpace(s)) > limit {
		return &ValidationError{
			Field:   "q",
			Message: fmt.Sprintf("Search must be %d characters or fewer.", limit),
		}
	}
	return nil
}
