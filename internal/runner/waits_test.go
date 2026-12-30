package runner

import (
	"context"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"
)

func TestWaitEdits(t *testing.T) {
	src := `package p

import (
	"context"
	tm "time"

	"github.com/stretchr/testify/require"
)

func f(t T) {
	tm.Sleep(50 * tm.Millisecond)
	<-tm.After(d)
	ctx, cancel := context.WithTimeout(context.Background(), 2*tm.Second)
	require.Eventually(t, cond, tm.Second, 10*tm.Millisecond)
	time.Sleep(1) // not the time package here: it is imported as tm
	tm.Now()
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p_test.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := string(applyEdits([]byte(src), waitEdits(fset, f)))
	for _, want := range []string{
		"tm.Sleep(flakegateWait(50 * tm.Millisecond))",
		"<-tm.After(flakegateWait(d))",
		"context.WithTimeout(context.Background(), flakegateWait(2*tm.Second))",
		"require.Eventually(t, cond, flakegateWait(tm.Second), 10*tm.Millisecond)",
		"time.Sleep(1)",
		"tm.Now()",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten file missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Errorf("rewriting changed the number of lines:\n%s", got)
	}
}

// With its waits cut to a quarter, a test that waits a fixed time for work
// done elsewhere fails, in its internal and external test files alike; a test
// that waits for a signal stays stable. The reproduce command is flakegate's.
func TestRunShortWaits(t *testing.T) {
	bins := newBinaries(t)
	tests := []string{"TestSleepsForWorker", "TestDeadline", "TestWaitsOnSignal"}
	rs, err := Run(context.Background(), Options{Pkg: "./testdata/waits", Tests: tests, Count: 30, Binaries: bins})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Status() != "stable" {
			t.Errorf("%s without short waits: %s (%d/%d failed), want stable", r.Name, r.Status(), r.Fails, r.Runs())
		}
	}
	rs, err = Run(context.Background(), Options{Pkg: "./testdata/waits", Tests: tests, Count: 30, Binaries: bins,
		Condition: Condition{Waits: 4}, Leaks: newLeakCheck(t)})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs[:2] {
		if r.Fails == 0 {
			t.Errorf("%s with waits/4: never failed in %d runs, want failures", r.Name, r.Runs())
		}
		if want := "flakegate -pkg ./testdata/waits -test '" + r.Name + "' -count=30 -waits=4"; r.Repro != want {
			t.Errorf("%s repro = %q, want %q", r.Name, r.Repro, want)
		}
	}
	if r := rs[2]; r.Status() != "stable" {
		t.Errorf("TestWaitsOnSignal with waits/4: %s (%d/%d failed), want stable", r.Status(), r.Fails, r.Runs())
	}
}

// A condition that rewrites nothing in a test's package gets no runs.
func TestRunBudgetSkipsUselessRewrite(t *testing.T) {
	rs, err := RunBudget(context.Background(), []Target{{Pkg: "./testdata/order", Test: "TestPolluter"}},
		Budget{Total: 2 * time.Second, MaxRuns: 50, Conditions: []Condition{{CPU: 1}, {CPU: 1, Waits: 4}}, Binaries: newBinaries(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got := rs[0].Tallies; len(got) != 1 || got[0].Waits != 0 {
		t.Errorf("tallies = %+v; want only the plain condition", got)
	}
}
