// Package leaky holds test fixtures for the goroutine leak check. It lives
// under testdata, so `go test ./...` skips it; the runner tests run it by path.
package leaky

import (
	"testing"
	"time"
)

// block is never closed, so a goroutine waiting on it never ends.
var block = make(chan struct{})

// TestLeaks passes, but leaves a goroutine running every run.
func TestLeaks(t *testing.T) {
	startWorker()
}

func startWorker() {
	go func() { <-block }()
}

// TestFinishesLate leaves a goroutine that ends 50ms after the test does.
// It is still finishing, not leaked, so it must not be reported.
func TestFinishesLate(t *testing.T) {
	go func() { time.Sleep(50 * time.Millisecond) }()
}

// TestClean waits for the goroutine it starts.
func TestClean(t *testing.T) {
	done := make(chan struct{})
	go func() { close(done) }()
	<-done
}
