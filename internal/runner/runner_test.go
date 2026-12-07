package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRunFindsFlakyTest(t *testing.T) {
	results, err := Run(context.Background(), Options{
		Pkg:   "./testdata/flaky",
		Tests: []string{"TestFoo", "TestStable"},
		Count: 100, // TestFoo fails ~1 in 6, so 100 clean runs is about 1 in 80 million
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}

	foo, stable := results[0], results[1]
	if foo.Runs() != 100 || stable.Runs() != 100 {
		t.Errorf("runs: TestFoo %d, TestStable %d; want 100 each", foo.Runs(), stable.Runs())
	}
	if foo.Status() != "flaky" {
		t.Errorf("TestFoo: %d/%d failed, status %q; want flaky", foo.Fails, foo.Runs(), foo.Status())
	}
	if stable.Status() != "stable" {
		t.Errorf("TestStable: %d/%d failed, status %q; want stable", stable.Fails, stable.Runs(), stable.Status())
	}
}

func TestRunUnknownTest(t *testing.T) {
	_, err := Run(context.Background(), Options{
		Pkg:   "./testdata/flaky",
		Tests: []string{"TestDoesNotExist"},
		Count: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "TestDoesNotExist") {
		t.Fatalf("err = %v; want it to name TestDoesNotExist", err)
	}
}

// A test that skips itself was found, so it is reported as skipped, not as missing.
func TestRunSkippedTest(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg:   "./testdata/flaky",
		Tests: []string{"TestSkip", "TestStable"},
		Count: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Status() != "skipped" || rs[0].Skips != 3 || rs[0].Runs() != 0 {
		t.Errorf("TestSkip: %+v, want skipped 3 times with no runs", rs[0])
	}
	if rs[1].Status() != "stable" || rs[1].Runs() != 3 {
		t.Errorf("TestStable: %+v, want 3 stable runs", rs[1])
	}
}

func TestRunPattern(t *testing.T) {
	got := RunPattern([]string{"TestA", "TestB.x"})
	want := `^(TestA|TestB\.x)$`
	if got != want {
		t.Errorf("RunPattern = %q, want %q", got, want)
	}
}

func TestStatus(t *testing.T) {
	cases := []struct {
		r    Result
		want string
	}{
		{Result{Passes: 5}, "stable"},
		{Result{Passes: 4, Fails: 1}, "flaky"},
		{Result{Fails: 5}, "failing"},
		{Result{Skips: 5}, "skipped"},
		{Result{Passes: 3, Skips: 2}, "stable"},
	}
	for _, c := range cases {
		if got := c.r.Status(); got != c.want {
			t.Errorf("%+v: Status() = %q, want %q", c.r, got, c.want)
		}
	}
}

func TestMaxFailRate(t *testing.T) {
	got := Result{Passes: 200}.MaxFailRate()
	if got < 0.0148 || got > 0.0150 {
		t.Errorf("MaxFailRate for 0 in 200 = %v, want about 0.0149", got)
	}
}

func TestRunBudget(t *testing.T) {
	budget := 6 * time.Second
	start := time.Now()
	conds := []Condition{{CPU: 1}, {CPU: 4}}
	results, err := RunBudget(context.Background(), []Target{
		{Pkg: "./testdata/flaky", Test: "TestFoo"},
		{Pkg: "./testdata/flaky", Test: "TestStable"},
	}, Budget{Total: budget, MaxRuns: 500, Conditions: conds})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*budget {
		t.Errorf("took %v, budget %v", took, budget)
	}
	foo, stable := results[0], results[1]
	if foo.Status() != "flaky" {
		t.Fatalf("TestFoo: %d/%d failed, status %q; want flaky", foo.Fails, foo.Runs(), foo.Status())
	}
	if len(foo.Tallies) != 2 || foo.Tallies[0].Condition != conds[0] || foo.Tallies[1].Condition != conds[1] {
		t.Errorf("TestFoo tallies = %+v, want one per condition", foo.Tallies)
	}
	if got := strings.Join(foo.FirstFailure, "\n"); !strings.Contains(got, "worker did not finish within 10ms") {
		t.Errorf("TestFoo first failure = %q, want the t.Fatal message", got)
	}
	if !strings.Contains(foo.Repro, "-run '^(TestFoo)$'") || !strings.Contains(foo.Repro, "-shuffle=") || !strings.Contains(foo.Repro, "-cpu=") {
		t.Errorf("TestFoo repro = %q, want -run, -shuffle and -cpu", foo.Repro)
	}
	// How many runs fit in the budget depends on the machine (flakegate's own
	// CI found that asserting exactly 500 fails on a busy one), so check only
	// that it ran, stayed stable and kept within the cap.
	if stable.Status() != "stable" || stable.Runs() < 1 || stable.Runs() > 500 {
		t.Errorf("TestStable: %d/%d failed, status %q; want stable with 1 to 500 runs", stable.Fails, stable.Runs(), stable.Status())
	}
	if stable.Repro != "" || stable.FirstFailure != nil {
		t.Errorf("TestStable has failure details: %+v", stable)
	}
}

func TestRunDetectsRace(t *testing.T) {
	if testing.Short() {
		t.Skip("builds with -race")
	}
	opts := Options{Pkg: "./testdata/flaky", Tests: []string{"TestRace"}, Count: 3}
	rs, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Status() != "stable" || rs[0].Race {
		t.Errorf("without -race: %+v, want stable with no race", rs[0])
	}
	opts.Condition = Condition{Race: true}
	rs, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Fails == 0 || !rs[0].Race || !strings.Contains(rs[0].Repro, " -race ") {
		t.Errorf("with -race: %+v, want failures, a race and -race in the repro", rs[0])
	}
}

// A skipping test gets one run, not its share of the budget, and does not
// stop the tests after it.
func TestRunBudgetSkippedTest(t *testing.T) {
	results, err := RunBudget(context.Background(), []Target{
		{Pkg: "./testdata/flaky", Test: "TestSkip"},
		{Pkg: "./testdata/flaky", Test: "TestStable"},
	}, Budget{Total: 4 * time.Second, MaxRuns: 100, Conditions: []Condition{{CPU: 1}, {CPU: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	skip, stable := results[0], results[1]
	if skip.Status() != "skipped" || skip.Skips != 1 {
		t.Errorf("TestSkip: %+v, want skipped once", skip)
	}
	if stable.Status() != "stable" || stable.Runs() < 1 {
		t.Errorf("TestStable: %+v, want stable runs", stable)
	}
}

// Unknown names fail before any of the budget is spent, not when their turn comes.
func TestRunBudgetUnknownTestFailsFast(t *testing.T) {
	start := time.Now()
	results, err := RunBudget(context.Background(), []Target{
		{Pkg: "./testdata/flaky", Test: "TestStable"},
		{Pkg: "./testdata/flaky", Test: "TestDoesNotExist"},
	}, Budget{Total: time.Minute, MaxRuns: 1000})
	if err == nil || !strings.Contains(err.Error(), "TestDoesNotExist") || results != nil {
		t.Fatalf("results %+v, err %v; want no results and an error naming TestDoesNotExist", results, err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("took %v to report an unknown test; want it before spending the 1m budget", took)
	}
}

// A test that cannot be run is reported as an error, and the tests after it still run.
func TestRunBudgetKeepsGoingAfterError(t *testing.T) {
	results, err := RunBudget(context.Background(), []Target{
		{Pkg: "./testdata/crash", Test: "TestCrash"},
		{Pkg: "./testdata/flaky", Test: "TestStable"},
	}, Budget{Total: 4 * time.Second, MaxRuns: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	crash, stable := results[0], results[1]
	if crash.Status() != "error" || crash.Err == "" {
		t.Errorf("TestCrash: %+v, want status error with a message", crash)
	}
	if stable.Status() != "stable" || stable.Runs() < 1 {
		t.Errorf("TestStable: %+v, want stable runs", stable)
	}
}

// Cancelling a run returns what finished before it, not nothing.
func TestRunBudgetCancelledKeepsResults(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	results, err := RunBudget(ctx, []Target{
		{Pkg: "./testdata/flaky", Test: "TestStable"},
		{Pkg: "./testdata/flaky", Test: "TestFoo"},
	}, Budget{Total: 2 * time.Minute, MaxRuns: 100_000})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's deadline error", err)
	}
	if len(results) == 0 || results[0].Name != "TestStable" || results[0].Runs() < 1 || results[0].Status() != "stable" {
		t.Errorf("results = %+v, want TestStable's runs from before the cancel", results)
	}
}

// A subtest can be rerun on its own; its results are its own, not its parent's
// or its siblings'.
func TestRunSubtests(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg:   "./testdata/flaky",
		Tests: []string{"TestTable/flaky", "TestTable/stable", "TestStable"},
		Count: 100, // TestTable/flaky fails 1 in 4, so 100 clean runs is about 1 in 3 billion
	})
	if err != nil {
		t.Fatal(err)
	}
	flaky, stable, top := rs[0], rs[1], rs[2]
	if flaky.Name != "TestTable/flaky" || flaky.Status() != "flaky" || flaky.Runs() != 100 {
		t.Errorf("TestTable/flaky: %s %s, %d runs; want flaky, 100 runs", flaky.Name, flaky.Status(), flaky.Runs())
	}
	if !strings.Contains(strings.Join(flaky.FirstFailure, "\n"), "unlucky draw") {
		t.Errorf("first failure = %q", flaky.FirstFailure)
	}
	if want := "go test -run '^(TestTable)$/^(flaky)$' -count=100"; !strings.HasPrefix(flaky.Repro, want) {
		t.Errorf("repro = %q, want it to start %q", flaky.Repro, want)
	}
	if stable.Status() != "stable" || stable.Runs() != 100 || top.Status() != "stable" || top.Runs() != 100 {
		t.Errorf("TestTable/stable %s %d runs, TestStable %s %d runs; want stable, 100 runs each", stable.Status(), stable.Runs(), top.Status(), top.Runs())
	}
}

func TestRunUnknownSubtest(t *testing.T) {
	for _, name := range []string{"TestTable/nosuch", "TestNoSuch/flaky"} {
		_, err := Run(context.Background(), Options{Pkg: "./testdata/flaky", Tests: []string{name}, Count: 1})
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v; want it to name the test", name, err)
		}
		missing, err := Missing(context.Background(), "", "./testdata/flaky", []string{name})
		if want := name == "TestNoSuch/flaky"; err != nil || (len(missing) == 1) != want {
			t.Errorf("Missing(%s) = %v, %v; want missing %v (subtests are only known once run)", name, missing, err, want)
		}
	}
}

func TestRunPatternSubtest(t *testing.T) {
	if got, want := RunPattern([]string{"Test/Producer.Multiple"}), `^(Test)$/^(Producer\.Multiple)$`; got != want {
		t.Errorf("RunPattern = %q, want %q", got, want)
	}
}

func TestRunBudgetSubtest(t *testing.T) {
	rs, err := RunBudget(context.Background(), []Target{{Pkg: "./testdata/flaky", Test: "TestTable/flaky"}},
		Budget{Total: 3 * time.Second, MaxRuns: 200, Conditions: []Condition{{CPU: 1}, {CPU: 2}}, Binaries: newBinaries(t)})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Status() != "flaky" {
		t.Errorf("TestTable/flaky: %s after %d runs, want flaky", rs[0].Status(), rs[0].Runs())
	}
}
