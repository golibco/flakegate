// Package lines holds a test fixture for finding the code that runs only in
// failing runs. It lives under testdata, so `go test ./...` skips it.
package lines

import (
	"errors"
	"math/rand/v2"
	"time"
)

var errTimeout = errors.New("fetch timed out")

// Fetch waits up to timeout for a worker. One call in 10 the worker is slow.
func Fetch(timeout time.Duration) error {
	done := make(chan struct{})
	go func() {
		if rand.IntN(10) == 0 {
			time.Sleep(200 * time.Millisecond)
		}
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(timeout):
		return errTimeout
	}
}
