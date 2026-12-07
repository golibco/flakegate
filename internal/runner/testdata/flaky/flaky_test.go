// Package flaky holds test fixtures for the runner. It lives under testdata,
// so `go test ./...` skips it; the runner tests run it by path.
package flaky

import (
	"math/rand/v2"
	"testing"
	"time"
)

// TestFoo is flaky on purpose: a worker sleeps 0–11 ms but the test waits only
// 10 ms, so it fails about 1 run in 6, like a real timing race.
func TestFoo(t *testing.T) {
	done := make(chan struct{})
	go func() {
		time.Sleep(time.Duration(rand.IntN(12)) * time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Millisecond):
		t.Fatal("worker did not finish within 10ms")
	}
}

// TestStable always passes.
func TestStable(t *testing.T) {
	if 1+1 != 2 {
		t.Fatal("math is broken")
	}
}

// TestRace has a data race: it always passes normally, and fails only under
// the race detector.
func TestRace(t *testing.T) {
	n := 0
	done := make(chan struct{})
	go func() { n++; close(done) }()
	n++
	<-done
	_ = n
}

// TestSkip skips itself, like a test that needs an env var or another OS.
func TestSkip(t *testing.T) {
	t.Skip("needs INTEG_TESTS")
}

// TestTable has a flaky subtest and a stable one, like a table test or a
// suite run as subtests of one top-level test.
func TestTable(t *testing.T) {
	t.Run("flaky", func(t *testing.T) {
		if rand.IntN(4) == 0 {
			t.Fatal("unlucky draw")
		}
	})
	t.Run("stable", func(t *testing.T) {
		t.Run("inner", func(t *testing.T) {})
	})
}
