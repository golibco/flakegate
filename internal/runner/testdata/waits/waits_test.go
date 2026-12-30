package waits

import (
	"sync/atomic"
	"testing"
	"time"
)

// TestSleepsForWorker waits a fixed 40 ms for 8–12 ms of work: it passes
// here, and fails when its wait is cut to 10 ms, as on a slower machine.
func TestSleepsForWorker(t *testing.T) {
	var done atomic.Bool
	Start(&done)
	time.Sleep(40 * time.Millisecond)
	if !done.Load() {
		t.Fatal("worker not done after 40ms")
	}
}

// TestNoWaits has no wait to cut.
func TestNoWaits(t *testing.T) {
	var done atomic.Bool
	Start(&done)
	for !done.Load() {
	}
}
