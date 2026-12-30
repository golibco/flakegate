package runner

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// The timeout case runs in every failing run and no passing one, and the
// success case the other way round; both are found, with their source. A
// block of code starts at its case line, so that is the line shown.
func TestLinesFindsFailingBranch(t *testing.T) {
	ls, err := Lines(context.Background(), Target{Pkg: "./testdata/lines", Test: "TestFetch"}, Condition{}, 20*time.Second, newBinaries(t))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]Line{}
	for _, l := range ls {
		found[l.Code] = l
	}
	timeout, ok := found["case <-time.After(timeout):"]
	if !ok || timeout.File != "internal/runner/testdata/lines/worker.go" || timeout.Line != 23 ||
		timeout.InFails != timeout.Fails || timeout.InPasses != 0 {
		t.Errorf("lines = %+v; want worker.go:23, the timeout case, in every failing run and no passing one", ls)
	}
	if l, ok := found["case <-done:"]; !ok || l.InFails != 0 || l.InPasses != l.Passes {
		t.Errorf("lines = %+v; want the done case, in every passing run and no failing one", ls)
	}
}

// A stable test gives no failing runs to compare, so no lines.
func TestLinesStableTest(t *testing.T) {
	ls, err := Lines(context.Background(), Target{Pkg: "./testdata/flaky", Test: "TestStable"}, Condition{}, 2*time.Second, newBinaries(t))
	if err != nil || ls != nil {
		t.Errorf("Lines = %+v, %v; want none", ls, err)
	}
}

func TestCompareRuns(t *testing.T) {
	run := func(lines ...string) map[string]bool {
		m := map[string]bool{}
		for _, l := range lines {
			m[l] = true
		}
		return m
	}
	fails := []map[string]bool{run("a.go:1", "a.go:9", "a.go:10"), run("a.go:1", "a.go:9", "a.go:10")}
	passes := []map[string]bool{run("a.go:1", "a.go:5"), run("a.go:1", "a.go:5"), run("a.go:1"), run("a.go:1", "a.go:9")}
	got := compareRuns(fails, passes)
	want := []Line{
		// a.go:9 is next to a.go:10 but splits differently (one passing run ran it), so both are kept.
		{File: "a.go", Line: 10, Fails: 2, InFails: 2, Passes: 4, InPasses: 0},
		{File: "a.go", Line: 9, Fails: 2, InFails: 2, Passes: 4, InPasses: 1},
		{File: "a.go", Line: 5, Fails: 2, InFails: 0, Passes: 4, InPasses: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("compareRuns =\n%+v\nwant\n%+v", got, want)
	}
}

func TestWorstCondition(t *testing.T) {
	r := Result{Tallies: []Tally{
		{Condition: Condition{CPU: 1}, Passes: 10, Fails: 0},
		{Condition: Condition{CPU: 4}, Passes: 90, Fails: 10},
		{Condition: Condition{CPU: 4, Stress: true}, Passes: 5, Fails: 5},
		{Condition: Condition{CPU: 4, Race: true}, Passes: 0, Fails: 3},
	}}
	if c, ok := WorstCondition(r); !ok || c != (Condition{CPU: 4, Stress: true}) {
		t.Errorf("WorstCondition = %v, %v; want cpu=4,stress", c, ok)
	}
	if _, ok := WorstCondition(Result{Tallies: []Tally{{Passes: 3}}}); ok {
		t.Error("WorstCondition found one for a test that never failed")
	}
}
