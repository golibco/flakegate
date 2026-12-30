// Package lines holds a test fixture for finding the code that runs only in
// failing runs. It lives under testdata, so `go test ./...` skips it.
package lines

import (
	"errors"
	"math/rand/v2"
	"time"
)

var errTimeout = errors.New("fetch timed out")

// Fetch waits up to timeout for a worker that takes 0–11 ms.
func Fetch(timeout time.Duration) error {
	done := make(chan struct{})
	go func() {
		time.Sleep(time.Duration(rand.IntN(12)) * time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(timeout):
		return errTimeout
	}
}
