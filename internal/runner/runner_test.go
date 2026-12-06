package runner

import (
	"context"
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
