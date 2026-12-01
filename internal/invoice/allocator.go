package invoice

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Sequencer is the one-method seam the invoice-number allocator reads through.
//
// It exists so the allocation logic in this package — the template, the padding,
// the R prefix, the refusal to reuse a number — can be proven without a
// database. internal/store implements it in M5 as a single transaction that
// increments the counter and returns the new value (ADR-007); the concurrency
// property is the sequencer's job, and M5 re-runs the same test against the real
// implementation.
//
// The contract: each call returns a value strictly greater than every value it
// has returned before, and once a value is returned it is never returned again.
// A Sequencer that breaks this is a defect, not something the allocator can
// repair.
//
// The allocator detects the *duplicate* half of that contract (see
// Allocator.record) and cannot detect the monotonicity half: under concurrency
// the goroutine that drew a high number may record it first, so record order is
// not draw order, and a check here would reject valid allocations. Monotonicity
// is proven where it is created — the SQL `UPDATE ... RETURNING` in M5.
type Sequencer interface {
	NextSeq(ctx context.Context) (int64, error)
}

// Number is one allocated invoice number: the sequence value drawn, the rendered
// string that goes on the document, and whether it is a recurring invoice.
//
// Both halves are kept because they answer different questions: uniqueness and
// sort order come from Seq (F4.8 — string order breaks when the padding
// widens), and Rendered is what the customer and the accountant read.
type Number struct {
	Seq       int64
	Rendered  string
	Recurring bool
}

// Allocator hands out invoice numbers: it draws a sequence value from the
// Sequencer, renders it through the template, and prepends "R" for a recurring
// invoice (F11.3).
//
// It is safe for concurrent use, and it is meant to be constructed once at
// startup and shared: the process is the only place the set of issued numbers is
// visible, so a per-request Allocator would start with an empty memory of them.
//
// It also remembers every number it has issued and refuses to hand out the same
// rendered string twice, which catches the case no template validation can: a
// Sequencer that repeats or regresses a value. The database's UNIQUE constraint
// on the rendered number remains the final authority (F4.9); this turns the same
// defect into an error at allocation, as a last line of defence for the one
// mistake this entire design exists to prevent.
//
// The set is bounded by the invoices issued by this process — tens of strings
// for this business — so it is not pruned. ponytail: if issuance ever became
// long-running at volume, the ceiling is memory proportional to invoices issued
// since start, and the upgrade is to keep only the last sequence value drawn and
// compare against it.
type Allocator struct {
	sequencer Sequencer
	template  string

	mu     sync.Mutex
	issued map[string]int64
}

// NewAllocator validates the template once, at startup, rather than at the
// moment an invoice has to be issued and a customer is waiting.
func NewAllocator(sequencer Sequencer, template string) (*Allocator, error) {
	if sequencer == nil {
		return nil, fmt.Errorf("invoice: allocator needs a Sequencer")
	}
	if err := ValidateTemplate(template); err != nil {
		return nil, err
	}
	return &Allocator{
		sequencer: sequencer,
		template:  template,
		issued:    make(map[string]int64),
	}, nil
}

// Allocate draws the next sequence value and renders it for an invoice issued on
// issueDate, in Sydney's calendar year — the year segment is the calendar year
// of issue, not the financial year (F4.8).
//
// The sequence is drawn once per call, on the **caller's transaction** — the allocator takes
// a context that internal/store fills with the transaction's sequencer, so the draw and the
// invoice row commit together. A failure *inside* that transaction therefore un-draws the
// number (no gap); a failure *after* it commits leaves a gap. Both are acceptable under F4.8
// (a gap is legal, a reused number is not), but the distinction is stated here because the
// two layers' comments once described it in opposite terms — the M13 review's F4.
//
// **The returned Release must be called when the caller does not commit.** The claim on the
// rendered number is made here, before the transaction ends, because a duplicate has to be
// refused at allocation rather than at INSERT. But a draw that the database rolls back leaves
// the counter where it was, so the next attempt draws the same value again — and if this
// claim were still held, `record` would refuse it for ever. Measured: one failed issue made
// every later issue in the process fail with "already issued for sequence 7", because the
// counter never advanced past it. That was the M14 review's B3, and it turned a transient
// database error into a restart-only outage of the one operation this whole design exists to
// protect.
//
// So the caller takes the claim and gives it back on the failure path. Two shapes are legal;
// both call sites in internal/store use the second, because the release can then be handed back
// from the same accumulator whether the failure is before or inside the transaction:
//
//	num, release, err := alloc.Allocate(ctx, date, false)
//	if err != nil { return err }
//	defer func() { if !committed { release() } }()   // the deferred flag form
//
//	var releaseOnFailure func()                      // the accumulator form, in use
//	num, release, err := alloc.Allocate(ctx, date, false)
//	if err != nil { return err }
//	releaseOnFailure = release
//	// ... on any failure from here: releaseOnFailure()
//
// On the success path the release is not called and the claim stands for the life of the
// process, which is what catches a regressing sequencer.
//
// Either way the release must follow a failure *after* NextSeq has returned. A failure that
// stops the call reaching the draw (a cancelled context reserving a connection, say) leaves no
// claim to leak, so it proves nothing about this invariant — the M14 review's M-F2, where a
// test built on exactly that failure stayed green with the release removed.
func (a *Allocator) Allocate(ctx context.Context, issueDate time.Time, recurring bool) (Number, func(), error) {
	seq, err := a.sequencer.NextSeq(ctx)
	if err != nil {
		return Number{}, func() {}, fmt.Errorf("invoice: allocate number: %w", err)
	}
	year, _, _ := issueDate.In(sydney).Date()

	rendered, err := FormatNumber(a.template, year, seq)
	if err != nil {
		return Number{}, func() {}, err
	}
	if recurring {
		rendered = RecurringPrefix + rendered
	}

	if err := a.record(rendered, seq); err != nil {
		return Number{}, func() {}, err
	}
	return Number{Seq: seq, Rendered: rendered, Recurring: recurring}, func() { a.unrecord(rendered) }, nil
}

// record claims a rendered number, failing if it was already issued.
//
// The map is keyed by the rendered string, which is exactly what the UNIQUE
// constraint covers.
//
// It deliberately does NOT check that seq increased. An earlier attempt to did
// exactly that and was wrong: under concurrency the goroutine that draws seq 23
// may reach record() before the one that drew 1, so record order is not draw
// order and a monotonicity check here rejects a perfectly valid set of
// allocations (it broke TestAllocatorConcurrentGapless). Monotonicity is a
// property of the *Sequencer*, not of this function: the SQL implementation's
// `UPDATE ... RETURNING` can only increase, and that is where M5 proves it.
func (a *Allocator) record(rendered string, seq int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev, ok := a.issued[rendered]; ok {
		return fmt.Errorf("invoice: number %q already issued for sequence %d (drawn %d); the Sequencer must never repeat a value",
			rendered, prev, seq)
	}
	a.issued[rendered] = seq
	return nil
}

// unrecord gives a claim back after a failed transaction (see Allocate). It is safe to call
// on a claim that is not held, so a caller cannot turn a bookkeeping detail into a panic
// during error handling.
func (a *Allocator) unrecord(rendered string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.issued, rendered)
}

// Issued returns how many numbers this allocator has handed out. It is used by
// tests and by the issue handler to detect that nothing was allocated before a
// document was written.
func (a *Allocator) Issued() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.issued)
}
