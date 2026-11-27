package invoice

// This file is test-only: it is a _test.go file so it is compiled into the test
// binary and never into the shipped binary. The production Sequencer is a SQL
// transaction in internal/store (M5, ADR-007); there is deliberately no
// in-memory implementation outside tests, because an allocator backed by process
// memory would reissue numbers after a restart — the one failure this whole
// design exists to prevent.

import (
	"context"
	"fmt"
	"sync/atomic"
)

// memorySequencer is a Sequencer for tests. It models the contract the real one
// must meet — strictly increasing, never repeating — with a single atomic
// increment, which is what the SQL `UPDATE ... RETURNING` in M5 does under
// SQLite's write lock.
//
// start is INVOICE_START (ADR-007): the first value handed out. It is seeded
// once and never re-read, exactly as the migration seeds the real counter.
type memorySequencer struct {
	next atomic.Int64
	// calls counts NextSeq invocations, so a test can prove the allocator draws
	// exactly one sequence per number.
	scanned atomic.Int64
}

func newMemorySequencer(start int64) *memorySequencer {
	s := &memorySequencer{}
	s.next.Store(start - 1)
	return s
}

func (s *memorySequencer) NextSeq(context.Context) (int64, error) {
	s.scanned.Add(1)
	return s.next.Add(1), nil
}

// ventedSequencer returns values from a fixed list, for testing that the
// allocator notices a Sequencer that repeats or regresses a value. That is the
// failure mode a broken store would have, and the allocator must refuse it
// rather than print two invoices with one number.
type ventedSequencer struct {
	values []int64
	i      atomic.Int64
}

func (s *ventedSequencer) NextSeq(context.Context) (int64, error) {
	i := s.i.Add(1) - 1
	if int(i) >= len(s.values) {
		return 0, fmt.Errorf("ventedSequencer: exhausted after %d values", len(s.values))
	}
	return s.values[i], nil
}

// failingSequencer stands in for a store that cannot allocate a number. The
// caller must issue nothing at all in that case (F4.6: the number is allocated
// atomically at the moment of issue).
type failingSequencer struct{ err error }

func (s failingSequencer) NextSeq(context.Context) (int64, error) { return 0, s.err }
