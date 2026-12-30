package shake

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestComputesOnce calls GetOrCompute from two goroutines and expects one
// computation. It nearly always passes, and fails when the goroutines meet
// between the check and the store.
func TestComputesOnce(t *testing.T) {
	c := NewCache()
	var computed atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.GetOrCompute("k", func() int { computed.Add(1); return 1 })
		}()
	}
	wg.Wait()
	if n := computed.Load(); n != 1 {
		t.Fatalf("computed %d times, want once", n)
	}
}
