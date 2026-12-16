package crew

import (
	"runtime"
	"sync/atomic"
	"testing"
)

// TestCrew: every piece is done once and once only, by a worker whose
// number is below the count asked for and that no other worker has at the
// same time.
func TestCrew(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(8))
	var c Crew
	for _, n := range [][2]int{{0, 4}, {1, 1}, {1, 9}, {5, 0}, {7, 3}, {1000, 7}, {64, 64}, {3, 100}} {
		pieces, workers := n[0], n[1]
		done := make([]atomic.Int32, pieces)
		busy := make([]atomic.Int32, max(workers, 1))
		var bad atomic.Int32
		for round := 0; round < 3; round++ {
			c.Run(pieces, workers, func(i, worker int) {
				if worker < 0 || worker >= min(workers, pieces) || busy[worker].Add(1) != 1 {
					bad.Add(1)
					return
				}
				done[i].Add(1)
				runtime.Gosched()
				busy[worker].Add(-1)
			})
		}
		want := int32(3)
		if workers <= 0 {
			want = 0
		}
		for i := range done {
			if got := done[i].Load(); got != want {
				t.Fatalf("%d pieces, %d workers: piece %d done %d times, want %d", pieces, workers, i, got, want)
			}
		}
		if bad.Load() != 0 {
			t.Fatalf("%d pieces, %d workers: %d pieces had a worker's number out of range or in use", pieces, workers, bad.Load())
		}
	}
}
