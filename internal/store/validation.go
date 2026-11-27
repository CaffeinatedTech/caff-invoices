package store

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
