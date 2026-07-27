package parallel

import (
	"sync/atomic"
	"testing"
)

func TestMapPreservesOrderAndVisitsEverything(t *testing.T) {
	items := make([]int, 500)
	for i := range items {
		items[i] = i
	}

	results := Map(items, 16, func(n int) int { return n * 2 })

	if len(results) != len(items) {
		t.Fatalf("want %d results, got %d", len(items), len(results))
	}
	for i, got := range results {
		if got != i*2 {
			t.Fatalf("result %d out of order: got %d", i, got)
		}
	}
}

func TestMapHandlesDegenerateInputs(t *testing.T) {
	if got := Map(nil, 4, func(n int) int { return n }); len(got) != 0 {
		t.Errorf("want no results for no items, got %d", len(got))
	}
	// Zero workers must be corrected rather than deadlock.
	if got := Map([]int{1, 2}, 0, func(n int) int { return n }); len(got) != 2 {
		t.Errorf("want 2 results with a corrected worker count, got %d", len(got))
	}
	if got := Map([]int{1, 2}, -5, func(n int) int { return n }); len(got) != 2 {
		t.Errorf("want a negative worker count corrected too, got %d", len(got))
	}
}

// Every item must be handed to fn exactly once: a duplicate would mean a file
// hashed twice, and a miss would mean a directory never scanned.
func TestMapCallsEachItemExactlyOnce(t *testing.T) {
	const count = 200
	items := make([]int, count)
	for i := range items {
		items[i] = i
	}

	var calls atomic.Int64
	seen := make([]atomic.Int64, count)
	Map(items, 8, func(n int) int {
		calls.Add(1)
		seen[n].Add(1)
		return n
	})

	if calls.Load() != count {
		t.Errorf("want %d calls, got %d", count, calls.Load())
	}
	for i := range seen {
		if got := seen[i].Load(); got != 1 {
			t.Errorf("item %d handled %d times, want 1", i, got)
		}
	}
}

// The pool must not run more work at once than it was allowed to.
func TestMapRespectsWorkerLimit(t *testing.T) {
	const limit = 4

	var inFlight, peak atomic.Int64
	items := make([]int, 100)

	Map(items, limit, func(int) int {
		current := inFlight.Add(1)
		for {
			was := peak.Load()
			if current <= was || peak.CompareAndSwap(was, current) {
				break
			}
		}
		inFlight.Add(-1)
		return 0
	})

	if peak.Load() > limit {
		t.Errorf("want at most %d concurrent calls, saw %d", limit, peak.Load())
	}
}
