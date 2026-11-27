// Package invoice holds the invoice arithmetic that has to be right for money to
// be right: line totals, document totals, status derivation, financial-year
// boundaries and the invoice-number allocator.
//
// It is pure Go. There is no database, no HTTP and no template here, so every
// rule in this package is testable in isolation; the SQL-backed sequencer that
// ADR-007 requires lives in internal/store (M5) and is injected through the
// Sequencer seam.
//
// GST registration is a parameter, never a package-level global: the business is
// currently not registered (F5a.1), and a package that read the environment
// could not compute both modes in one test run.
package invoice
