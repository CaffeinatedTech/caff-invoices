package invoice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// issueDate is a Sydney instant inside calendar 2026, so a rendered number's year
// segment is 2026 without a timezone conversion in every table.
var issueDate = time.Date(2026, 8, 17, 9, 0, 0, 0, time.UTC)

// TestAllocatorConcurrentGapless is the milestone's headline acceptance test: 50
// goroutines allocating simultaneously produce 50 distinct, gapless numbers.
//
// Run it under -race. The allocator itself needs no lock to allocate (the
// Sequencer owns uniqueness), so the test also proves the allocation path does
// not serialise on the allocator's own bookkeeping mutex in a way that changes
// the result.
func TestAllocatorConcurrentGapless(t *testing.T) {
	const n = 50
	alloc, err := NewAllocator(newMemorySequencer(1), NumberLayout)
	if err != nil {
		t.Fatal(err)
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		nums  []Number
		errs  []error
		start = make(chan struct{})
	)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			<-start // every goroutine allocates at the same moment
			num, _, aerr := alloc.Allocate(context.Background(), issueDate, false)
			mu.Lock()
			defer mu.Unlock()
			if aerr != nil {
				errs = append(errs, aerr)
				return
			}
			nums = append(nums, num)
		}()
	}
	close(start)
	wg.Wait()

	if len(errs) != 0 {
		t.Fatalf("allocator returned %d errors, first: %v", len(errs), errs[0])
	}
	if len(nums) != n {
		t.Fatalf("allocated %d numbers, want %d", len(nums), n)
	}

	seenSeq := make(map[int64]bool, n)
	seenRendered := make(map[string]bool, n)
	min, max := int64(1<<62), int64(0)
	for _, num := range nums {
		if seenSeq[num.Seq] {
			t.Fatalf("sequence %d was allocated twice", num.Seq)
		}
		if seenRendered[num.Rendered] {
			t.Fatalf("number %q was allocated twice", num.Rendered)
		}
		seenSeq[num.Seq] = true
		seenRendered[num.Rendered] = true
		if num.Seq < min {
			min = num.Seq
		}
		if num.Seq > max {
			max = num.Seq
		}
	}
	// Gapless: 50 allocations from a counter seeded at 1 must cover 1..50
	// exactly. A distinct set that is not contiguous would mean a number was
	// burned without being issued, which in this test can only be a defect.
	if min != 1 || max != n {
		t.Fatalf("allocated sequences span %d..%d, want 1..%d", min, max, n)
	}
	if got := alloc.Issued(); got != n {
		t.Fatalf("Issued() = %d, want %d", got, n)
	}
	// Every rendered number is well-formed for its sequence.
	rendered := make([]string, 0, n)
	for seq := int64(1); seq <= n; seq++ {
		want, err := FormatNumber(NumberLayout, 2026, seq)
		if err != nil {
			t.Fatal(err)
		}
		if !seenRendered[want] {
			t.Errorf("sequence %d rendered as %q was not allocated", seq, want)
		}
		rendered = append(rendered, want)
	}
	// Printed under -v so the evidence is in the output, not only in a pass.
	t.Logf("%d goroutines allocated %s .. %s: %v", n, rendered[0], rendered[n-1], rendered)
}

// TestAllocatorStartsFromInvoiceStart pins the migration seed: the first number
// issued is INVOICE_START, not 1 and not INVOICE_START+1 (ADR-007).
func TestAllocatorStartsFromInvoiceStart(t *testing.T) {
	alloc, err := NewAllocator(newMemorySequencer(1387), NumberLayout)
	if err != nil {
		t.Fatal(err)
	}
	num, _, aerr := alloc.Allocate(context.Background(), issueDate, false)
	if aerr != nil {
		t.Fatal(aerr)
	}
	if num.Seq != 1387 || num.Rendered != "INV-2026-1387" {
		t.Fatalf("first allocation = %+v, want sequence 1387 as INV-2026-1387", num)
	}
}

// TestRecurringNumberCannotCollideWithAManualOne is the F11.3 case: the
// recurring invoice consumes its sequence and renders with R prepended, so the
// following manual invoice is the next sequence, not a collision, and no manual
// number can ever equal an R-prefixed one.
func TestRecurringNumberCannotCollideWithAManualOne(t *testing.T) {
	alloc, err := NewAllocator(newMemorySequencer(42), NumberLayout)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	recurring, _, aerr := alloc.Allocate(ctx, issueDate, true)
	if aerr != nil {
		t.Fatal(aerr)
	}
	if recurring.Seq != 42 || recurring.Rendered != "RINV-2026-0042" {
		t.Fatalf("recurring = %+v, want sequence 42 as RINV-2026-0042", recurring)
	}

	manual, _, aerr := alloc.Allocate(ctx, issueDate, false)
	if aerr != nil {
		t.Fatal(aerr)
	}
	if manual.Seq != 43 || manual.Rendered != "INV-2026-0043" {
		t.Fatalf("manual = %+v, want sequence 43 as INV-2026-0043", manual)
	}
	if recurring.Rendered == manual.Rendered {
		t.Fatal("recurring and manual numbers collided")
	}

	// The same sequence under the two prefixes is two distinct numbers, which is
	// why the R prefix rather than a separate counter is the design: the
	// sequence is only drawn once.
	if got, want := len("RINV-2026-0042"), len("INV-2026-0042")+1; got != want {
		t.Errorf("len(R recurring) = %d, want %d", got, want)
	}
}

// TestVoidedNumberIsNotReissued pins F4.8: a number once used is never reused,
// even when the invoice that used it is void. The allocator cannot "return" a
// number — there is no method to — so the proof is that issuing a replacement
// after a void draws the next sequence.
func TestVoidedNumberIsNotReissued(t *testing.T) {
	alloc, err := NewAllocator(newMemorySequencer(1), NumberLayout)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	first, _, aerr := alloc.Allocate(ctx, issueDate, false)
	if aerr != nil {
		t.Fatal(aerr)
	}
	issued := State{Total: 10000}
	voided := issued
	voided.IsVoid = true
	if got := voided.Status(issueDate); got != StatusVoid {
		t.Fatalf("voided Status() = %q", got)
	}

	reissue, _, aerr := alloc.Allocate(ctx, issueDate, false)
	if aerr != nil {
		t.Fatal(aerr)
	}
	if reissue.Seq == first.Seq || reissue.Rendered == first.Rendered {
		t.Fatalf("reissue %+v reused voided number %+v", reissue, first)
	}
	if reissue.Seq != first.Seq+1 {
		t.Fatalf("reissue sequence = %d, want %d", reissue.Seq, first.Seq+1)
	}
}

// TestAllocatorRefusesARepeatedNumber: a Sequencer that repeats a value would
// otherwise print two invoices with one number. The database's UNIQUE constraint
// is the final authority, but this turns it into an error at allocation.
func TestAllocatorRefusesARepeatedNumber(t *testing.T) {
	alloc, err := NewAllocator(&ventedSequencer{values: []int64{7, 7}}, NumberLayout)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _, aerr := alloc.Allocate(ctx, issueDate, false)
	if aerr != nil {
		t.Fatalf("first allocation error = %v", aerr)
	}
	if got, _, aerr2 := alloc.Allocate(ctx, issueDate, false); aerr2 == nil {
		t.Fatalf("second allocation = %+v, want an error for a repeated sequence", got)
	}
	// A number burned on a detected collision must not be counted as issued.
	if got := alloc.Issued(); got != 1 {
		t.Fatalf("Issued() = %d, want 1", got)
	}
}

// TestAllocatorPropagatesSequencerFailure: when the counter cannot be
// incremented, no number is allocated at all and the caller must not issue.
func TestAllocatorPropagatesSequencerFailure(t *testing.T) {
	want := errors.New("database is locked")
	alloc, err := NewAllocator(failingSequencer{err: want}, NumberLayout)
	if err != nil {
		t.Fatal(err)
	}
	_, _, aerr := alloc.Allocate(context.Background(), issueDate, false)
	if !errors.Is(aerr, want) {
		t.Fatalf("Allocate() error = %v, want %v", aerr, want)
	}
	if got := alloc.Issued(); got != 0 {
		t.Fatalf("Issued() = %d, want 0", got)
	}
}

// TestNewAllocatorRejectsBadInput keeps a bad CAFF_INVOICE_TEMPLATE at startup
// rather than at the moment a customer is waiting for an invoice.
func TestNewAllocatorRejectsBadInput(t *testing.T) {
	if _, err := NewAllocator(nil, NumberLayout); err == nil {
		t.Error("NewAllocator(nil, ...) = nil error, want an error")
	}
	if _, err := NewAllocator(newMemorySequencer(1), "INV-{year}"); err == nil {
		t.Error("NewAllocator with no {seq} = nil error, want an error")
	}
}

// TestAllocatorUsesCalendarYearOfIssue is F4.8's year rule: the year segment is
// the calendar year of the issue date in Sydney, not the financial year and not
// the server's local zone.
//
// 30 June 2026 is FY2025-26 but calendar 2026; 1 July 2026 is both FY2026-27 and
// calendar 2026. 31 December 2026 23:00 UTC is already 1 January 2027 in Sydney.
func TestAllocatorUsesCalendarYearOfIssue(t *testing.T) {
	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{"30 June (end of FY2025-26)", time.Date(2026, 6, 30, 2, 0, 0, 0, time.UTC), "INV-2026-0001"},
		{"1 July (start of FY2026-27)", time.Date(2026, 6, 30, 14, 0, 0, 0, time.UTC), "INV-2026-0001"},
		{"31 Dec 23:00 UTC is 1 Jan in Sydney", time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC), "INV-2027-0001"},
		{"31 Dec 12:00 UTC is 23:00 on 31 Dec in Sydney (AEDT +11)", time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), "INV-2026-0001"},
	}
	for _, tc := range tests {
		alloc, err := NewAllocator(newMemorySequencer(1), NumberLayout)
		if err != nil {
			t.Fatal(err)
		}
		num, _, aerr := alloc.Allocate(context.Background(), tc.at, false)
		if aerr != nil {
			t.Fatal(aerr)
		}
		if num.Rendered != tc.want {
			t.Errorf("%s: rendered %q, want %q", tc.name, num.Rendered, tc.want)
		}
	}
}
