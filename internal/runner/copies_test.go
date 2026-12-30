package runner

import (
	"context"
	"testing"
	"time"
)

// Tests that use a fixed port or file pass one at a time and fail when copies
// run side by side; a test with its own directory does not. The runs are split
// between the copies. Both ways of running, a prebuilt binary and go test,
// run copies, but go test's copies start up to a few hundred milliseconds
// apart, so only the binaries, which start together, must collide.
func TestRunCopies(t *testing.T) {
	for _, bins := range []*Binaries{newBinaries(t), nil} {
		tests := []string{"TestFixedPort", "TestFixedFile", "TestOwnDir"}
		opts := Options{Pkg: "./testdata/copies", Tests: tests, Count: 8, Binaries: bins}
		rs, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if r.Status() != "stable" || r.Runs() != 8 {
				t.Errorf("binaries %v: %s one at a time: %s, %d runs; want stable, 8 runs", bins != nil, r.Name, r.Status(), r.Runs())
			}
		}
		opts.Condition = Condition{Copies: 4}
		if rs, err = Run(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
		for _, r := range rs[:2] {
			if r.Runs() != 8 {
				t.Errorf("binaries %v: %s with 4 copies: %d runs, want 8", bins != nil, r.Name, r.Runs())
			}
			if bins == nil {
				continue
			}
			if r.Fails == 0 {
				t.Errorf("binaries %v: %s with 4 copies: %d/%d failed; want failures in 8 runs", bins != nil, r.Name, r.Fails, r.Runs())
			}
			if want := "flakegate -pkg ./testdata/copies -test '" + r.Name + "' -count=8 -copies=4"; r.Repro != want {
				t.Errorf("binaries %v: %s repro = %q, want %q", bins != nil, r.Name, r.Repro, want)
			}
		}
		if r := rs[2]; r.Status() != "stable" || r.Runs() != 8 {
			t.Errorf("binaries %v: TestOwnDir with 4 copies: %s, %d runs; want stable, 8 runs", bins != nil, r.Status(), r.Runs())
		}
	}
}

// Coverage reruns under copies run them side by side too, so they see the
// failures, and the error return that runs only when the copies collide.
func TestLinesUnderCopies(t *testing.T) {
	ls, err := Lines(context.Background(), Target{Pkg: "./testdata/copies", Test: "TestFixedFile"}, Condition{Copies: 4}, 20*time.Second, newBinaries(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) == 0 || ls[0].File != "internal/runner/testdata/copies/store.go" || ls[0].Line != 21 || ls[0].InPasses != 0 {
		t.Errorf("lines = %v; want store.go:21, the mismatch check's error branch, run only when it fails", ls)
	}
}
