package lines

import (
	"testing"
	"time"
)

// TestFetch fails about 1 run in 6: the worker sometimes takes longer than 10 ms.
func TestFetch(t *testing.T) {
	if err := Fetch(10 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
}
