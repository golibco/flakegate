package waits_test

import (
	"context"
	"testing"
	tm "time"

	"github.com/golibco/flakegate/internal/runner/testdata/waits"
)

// TestDeadline gives 8–12 ms of work a 40 ms deadline, through a renamed
// import of time: cut to 10 ms, the deadline often comes first.
func TestDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*tm.Millisecond)
	defer cancel()
	if err := waits.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestWaitsOnSignal waits for the work with a deadline far longer than it
// needs: still long enough when cut short, so it stays stable.
func TestWaitsOnSignal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*tm.Second)
	defer cancel()
	if err := waits.Run(ctx); err != nil {
		t.Fatal(err)
	}
}
