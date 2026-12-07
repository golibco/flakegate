package runner

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func newBinaries(t *testing.T) *Binaries {
	b := NewBinaries()
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	return b
}

// A prebuilt binary gives the same results as go test: pass and fail
// counts, skips, failure output and the reproduce command.
func TestBinariesSameResults(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg: "./testdata/flaky", Tests: []string{"TestFoo", "TestStable", "TestSkip"}, Count: 100,
		Condition: Condition{CPU: 2}, Binaries: newBinaries(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	foo, stable, skip := rs[0], rs[1], rs[2]
	if foo.Status() != "flaky" || foo.Runs() != 100 || stable.Status() != "stable" || stable.Runs() != 100 {
		t.Errorf("TestFoo %s %d runs, TestStable %s %d runs; want flaky and stable, 100 runs each", foo.Status(), foo.Runs(), stable.Status(), stable.Runs())
	}
	if skip.Status() != "skipped" || skip.Skips != 100 {
		t.Errorf("TestSkip: %+v, want skipped 100 times", skip)
	}
	if !strings.Contains(strings.Join(foo.FirstFailure, "\n"), "worker did not finish within 10ms") {
		t.Errorf("TestFoo first failure = %q", foo.FirstFailure)
	}
	if !strings.HasPrefix(foo.Repro, "go test -run '^(TestFoo)$' -count=100 -shuffle=") || !strings.HasSuffix(foo.Repro, " -cpu=2 ./testdata/flaky") {
		t.Errorf("repro = %q", foo.Repro)
	}
}

// Each package and build setting is built once, then reused.
func TestBinariesBuildOnce(t *testing.T) {
	b := newBinaries(t)
	run := func(cond Condition) {
		t.Helper()
		if _, err := Run(context.Background(), Options{Pkg: "./testdata/flaky", Tests: []string{"TestStable"}, Count: 1, Condition: cond, Binaries: b}); err != nil {
			t.Fatal(err)
		}
	}
	run(Condition{CPU: 1})
	first := b.byKey[binaryKey{pkg: "./testdata/flaky"}].path
	info, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	run(Condition{CPU: 4})
	run(Condition{CPU: 4, Stress: true})
	if len(b.byKey) != 1 {
		t.Errorf("built %d binaries for one package and setting, want 1", len(b.byKey))
	}
	if again, err := os.Stat(first); err != nil || !again.ModTime().Equal(info.ModTime()) {
		t.Errorf("binary was rebuilt: %v", err)
	}
	run(Condition{Race: true})
	if len(b.byKey) != 2 {
		t.Errorf("-race did not get its own binary: %d built", len(b.byKey))
	}
}

func TestBinariesDetectRace(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg: "./testdata/flaky", Tests: []string{"TestRace"}, Count: 3, Condition: Condition{Race: true}, Binaries: newBinaries(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Fails == 0 || !rs[0].Race || !strings.Contains(rs[0].Repro, " -race ") {
		t.Errorf("got %+v, want a race reported with a -race repro", rs[0])
	}
}

func TestBinariesWithLeakCheck(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg: "./testdata/leaky", Tests: []string{"TestLeaks", "TestClean"}, Count: 3,
		Leaks: newLeakCheck(t), Binaries: newBinaries(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Leaked != 3 || rs[1].Leaked != 0 {
		t.Errorf("leaked: TestLeaks %d, TestClean %d; want 3 and 0", rs[0].Leaked, rs[1].Leaked)
	}
}

// A binary that exits before running any test is an error, as with go test.
func TestBinariesCrash(t *testing.T) {
	_, err := Run(context.Background(), Options{Pkg: "./testdata/crash", Tests: []string{"TestCrash"}, Count: 1, Binaries: newBinaries(t)})
	if err == nil || !strings.Contains(err.Error(), "exiting before any test runs") {
		t.Fatalf("err = %v; want the crash output", err)
	}
}

func TestBinariesBuildFailure(t *testing.T) {
	b := newBinaries(t)
	for range 2 { // the second call reports the remembered failure
		_, err := Run(context.Background(), Options{Pkg: "./testdata/nosuchpkg", Tests: []string{"TestX"}, Count: 1, Binaries: b})
		if err == nil {
			t.Fatal("no error for a package that does not exist")
		}
	}
}

// Budget runs make many short rounds, so reusing the binary gives more runs
// in the same time; at least it must not give fewer.
func TestBinariesBudget(t *testing.T) {
	targets := []Target{{Pkg: "./testdata/flaky", Test: "TestFoo"}}
	budget := Budget{Total: 3 * time.Second, MaxRuns: 100000, Conditions: []Condition{{CPU: 1}, {CPU: 2}}}
	plain, err := RunBudget(context.Background(), targets, budget)
	if err != nil {
		t.Fatal(err)
	}
	budget.Binaries = newBinaries(t)
	fast, err := RunBudget(context.Background(), targets, budget)
	if err != nil {
		t.Fatal(err)
	}
	if fast[0].Runs() < plain[0].Runs() {
		t.Errorf("with prebuilt binaries %d runs, with go test %d; want at least as many", fast[0].Runs(), plain[0].Runs())
	}
	t.Logf("runs in 3s: go test %d, prebuilt binary %d", plain[0].Runs(), fast[0].Runs())
}
