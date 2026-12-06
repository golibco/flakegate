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
	budget := 4 * time.Second
	start := time.Now()
	results, err := RunBudget(context.Background(), []Target{
		{Pkg: "./testdata/flaky", Test: "TestFoo"},
		{Pkg: "./testdata/flaky", Test: "TestStable"},
	}, budget, 500)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*budget {
		t.Errorf("took %v, budget %v", took, budget)
	}
	foo, stable := results[0], results[1]
	if foo.Status() != "flaky" {
		t.Errorf("TestFoo: %d/%d failed, status %q; want flaky", foo.Fails, foo.Runs(), foo.Status())
	}
	// TestFoo stops at its first failure, leaving most of the budget to TestStable,
	// which takes microseconds per run, so it should reach the cap.
	if stable.Status() != "stable" || stable.Runs() != 500 {
		t.Errorf("TestStable: %d/%d failed, status %q; want 0/500 stable", stable.Fails, stable.Runs(), stable.Status())
	}
}
