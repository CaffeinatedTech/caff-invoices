package store

// The SQL-backed invoice-number sequencer (F4.8, ADR-007).
//
// This is the half of the allocator that M3 could not prove: internal/invoice
// proves the template, the padding, the R prefix and the refusal to repeat a
// rendered number, while the property that makes the sequence safe — every draw
// is strictly greater than every draw before it, and no value is ever handed out
// twice — is a property of one SQL statement.
//
// `UPDATE ... RETURNING` is what makes it one statement. A read-then-write
// (SELECT next_seq, then UPDATE ... SET next_seq = ?) has a window between the
// two in which a second issuer reads the same value; there is no window here
// because the row is locked by the write and the drawn value is computed by
// SQLite from the row it just modified.
//
// Sequencing runs inside the caller's transaction (IssueInvoice), so a failed
// issue rolls the counter back and leaves a gap-free sequence. Rolling back is
// better than the alternative: a burned number is legal but indistinguishable
// from a lost invoice, and a missing invoice number is the kind of thing an
// accountant asks about a year later.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
)

// NewSequencer returns the invoice-number source for db.
//
// It is exported so the HTTP layer can be given a Sequencer without importing
// SQL semantics: cmd wires the two together, and the web package only ever sees
// the one-method interface.
func NewSequencer(db *sql.DB) invoice.Sequencer { return invoiceSequencer{ex: db} }

// invoiceSequencer implements invoice.Sequencer against invoice_sequences.
//
// It holds the execer (a *sql.DB, or a *sql.Conn inside a transaction) rather
// than reaching for the database itself, so an issue can draw its number inside
// the same transaction that writes the row it numbers.
type invoiceSequencer struct {
	ex  execer
	now func() time.Time
}

// txSequencerKey carries the transaction's connection to a sequencer that was
// constructed long before the transaction existed.
//
// This exists because the allocator is a process-lifetime object (it remembers
// every number this process has issued, which is half of what makes it useful)
// while the number must be drawn on the transaction's connection. The
// alternatives are worse: constructing an allocator per issue throws away the
// dedupe memory, and drawing the number outside the transaction means a failed
// issue burns a number. So Issue puts its connection in the context, and
// NextSeq prefers it over the pool.
type txSequencerKey struct{}

func withTxSequencer(ctx context.Context, ex execer) context.Context {
	return context.WithValue(ctx, txSequencerKey{}, ex)
}

// sequencerExecer returns the transaction connection if one is in flight.
func sequencerExecer(ctx context.Context, fallback execer) execer {
	if ex, ok := ctx.Value(txSequencerKey{}).(execer); ok {
		return ex
	}
	return fallback
}

// NextSeq draws the next sequence value, incrementing the counter by one.
//
// The expression `next_seq - 1` is the value drawn: the UPDATE stores the *next*
// value, so the caller receives the one the counter held. Reading it as a
// post-update expression is what makes the increment and the read atomic.
//
// A missing counter row is a broken database, not a first-run case: migration
// seeds it once (seedInvoiceStart) and refuses to run without a seed, so this
// reports it rather than inventing a number.
func (s invoiceSequencer) NextSeq(ctx context.Context) (int64, error) {
	var drawn int64
	err := sequencerExecer(ctx, s.ex).QueryRowContext(ctx,
		`UPDATE invoice_sequences
		    SET next_seq = next_seq + 1, updated_at = ?
		  WHERE prefix = ?
		  RETURNING next_seq - 1`,
		formatTime(s.clock()), invoiceSeqPrefix).Scan(&drawn)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("store: the invoice counter row is missing: the database was never seeded")
		}
		return 0, fmt.Errorf("store: draw the next invoice sequence: %w", err)
	}
	return drawn, nil
}

// clock is the sequencer's time source, defaulting to the wall clock. A test
// substitutes one so the updated_at stamp is deterministic; nothing in the
// numbering rules depends on the value.
func (s invoiceSequencer) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// NextInvoiceSequence reports the value the next issue would draw, without
// drawing it.
//
// This is what the issue confirmation renders as "the number that will be
// allocated" (PLAN M5). It peeks rather than reserving: reserving would burn a
// number every time the owner opened the dialog and changed their mind, and a
// burned number is indistinguishable from a lost invoice. The consequence is
// that the previewed number is only a promise if nothing else issues between the
// render and the confirm — a second signed-in session or the M12 worker can make
// the page stale, and a stale page is handled by re-rendering with the number
// that was actually allocated, never by issuing twice.
func NextInvoiceSequence(ctx context.Context, db execer) (int64, error) {
	var next int64
	err := db.QueryRowContext(ctx,
		`SELECT next_seq FROM invoice_sequences WHERE prefix = ?`, invoiceSeqPrefix).Scan(&next)
	if err != nil {
		return 0, fmt.Errorf("store: read the invoice counter: %w", err)
	}
	return next, nil
}

// compile-time proof that the sequencer satisfies the seam it plugs into.
var _ invoice.Sequencer = invoiceSequencer{}
