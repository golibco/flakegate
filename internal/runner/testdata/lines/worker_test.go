package lines

import (
	"testing"
	"time"
)

// TestFetch fails about 1 run in 10, when the worker is slow. The margins are
// wide, so a busy machine does not change that.
func TestFetch(t *testing.T) {
	if err := Fetch(50 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
}
