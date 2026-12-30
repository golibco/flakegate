// Package waits holds test fixtures for cutting the waits in test files
// short. It lives under testdata, so `go test ./...` skips it.
package waits

import (
	"context"
	"math/rand/v2"
	"sync/atomic"
	"time"
)

// work takes 8–12 ms.
func work() { time.Sleep(time.Duration(8+rand.IntN(5)) * time.Millisecond) }

// Start does the work in the background and sets done when it is finished.
func Start(done *atomic.Bool) {
	go func() {
		work()
		done.Store(true)
	}()
}

// Run does the work, or returns ctx's error if ctx ends first.
func Run(ctx context.Context) error {
	finished := make(chan struct{})
	go func() {
		work()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
