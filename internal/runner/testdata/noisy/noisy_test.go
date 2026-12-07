// Package noisy holds a test fixture whose failure comes after a lot of
// logging, like a test that runs a server with verbose logs.
package noisy

import "testing"

func TestNoisy(t *testing.T) {
	for i := range 30 {
		t.Logf("INFO server.go:%d [core] channel state changed", 100+i)
	}
	t.Fatalf("timed out waiting for the second listener")
}
