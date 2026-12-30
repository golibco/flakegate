package main

import (
	"strings"
	"testing"
	"time"

	"github.com/golibco/flakegate/internal/runner"
)

func TestMarkdownReport(t *testing.T) {
	m := mdReport{
		Base:   "origin/main",
		Budget: 2 * time.Minute,
		Reasons: map[string]string{
			"./orders TestStable":   "changed",
			"./orders TestCheckout": "uses changed worker.Timeout",
		},
		Results: []runner.Result{
			{Pkg: "./orders", Name: "TestStable", Passes: 200},
			{
				Pkg: "./orders", Name: "TestCheckout", Passes: 40, Fails: 10,
				Tallies: []runner.Tally{
					{Condition: runner.Condition{CPU: 1}, Passes: 25, Fails: 0},
					{Condition: runner.Condition{CPU: 8}, Passes: 15, Fails: 10},
				},
				FirstFailure: []string{"    orders_test.go:12: checkout timed out"},
				Repro:        "go test -run '^(TestCheckout)$' -count=25 -shuffle=42 -cpu=8 ./orders",
			},
		},
		Elapsed: 90 * time.Second,
	}
	got := m.String()

	for _, want := range []string{
		mdMarker,
		"### Flake check: 1 of 2 tests failed at least once",
		"| `TestCheckout` | `./orders` | uses changed worker.Timeout | 10/50 | **flaky: fails about 20% of runs**, likely async wait |",
		"| `TestStable` | `./orders` | changed | 0/200 | stable: fails <1.5% of runs (95% confidence) |",
		"By condition: cpu=1: 0/25 failed · cpu=8: 10/25 failed",
		"orders_test.go:12: checkout timed out",
		"**Likely cause: async wait.** The failure is a timeout (\"timed out\")",
		"go test -run '^(TestCheckout)$' -count=25 -shuffle=42 -cpu=8 ./orders",
		"budget 2m0s, took 1m30s, tests affected since `origin/main`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q\n\n%s", want, got)
		}
	}
	// Failing tests are listed before stable ones.
	if strings.Index(got, "`TestCheckout` |") > strings.Index(got, "`TestStable` |") {
		t.Errorf("flaky test not listed first:\n%s", got)
	}
}

func TestMarkdownReportNoTests(t *testing.T) {
	got := mdReport{Base: "origin/main"}.String()
	if !strings.HasPrefix(got, mdMarker) || !strings.Contains(got, "no affected tests") {
		t.Errorf("got %q", got)
	}
}

func TestMarkdownReportSkipped(t *testing.T) {
	got := mdReport{Results: []runner.Result{
		{Pkg: ".", Name: "TestStable", Passes: 100},
		{Pkg: ".", Name: "TestInteg", Skips: 1},
	}}.String()
	for _, want := range []string{
		"### Flake check: 2 tests, none failed (1 skipped)",
		"| `TestInteg` | `.` | 0/0 | skipped: skipped itself every run, so not checked |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q\n\n%s", want, got)
		}
	}
}

func TestMarkdownReportErrorAndStopped(t *testing.T) {
	got := mdReport{
		Stopped: "stopped early after 2 of 3 tests: context canceled",
		Results: []runner.Result{
			{Pkg: ".", Name: "TestStable", Passes: 100},
			{Pkg: ".", Name: "TestCrash", Passes: 4, Err: "go test failed before running any test: exit status 3"},
		},
	}.String()
	for _, want := range []string{
		"### Flake check: 2 tests, none failed (1 could not be run)",
		"**Stopped early:** stopped early after 2 of 3 tests: context canceled. The results below are partial.",
		"| `TestCrash` | `.` | 0/4 | **error: could not finish running it after 4 runs: go test failed before running any test: exit status 3** |",
		"Could not finish running it:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q\n\n%s", want, got)
		}
	}
	if strings.Index(got, "`TestCrash` |") > strings.Index(got, "`TestStable` |") {
		t.Errorf("errored test not listed first:\n%s", got)
	}
}

func TestMarkdownReportLeaks(t *testing.T) {
	got := mdReport{Results: []runner.Result{
		{Pkg: ".", Name: "TestStable", Passes: 100},
		{Pkg: ".", Name: "TestLeaks", Passes: 12, Leaked: 12, LeakRuns: 12,
			Leak: []string{"goroutine 7 [chan receive]:", "p.startWorker.func1()"}},
		{Pkg: "./own", Name: "TestOwnMain", Passes: 5, LeakSkip: "it has its own TestMain"},
	}}.String()
	for _, want := range []string{
		"### Flake check: 3 tests, none failed (1 leaves goroutines running)",
		"| `TestLeaks` | `.` | 0/12 | stable: fails <22% of runs (95% confidence); leaves goroutines running |",
		"<code>TestLeaks</code> stable: details</summary>",
		"**Leaves goroutines running:** 12 after 12 runs, about one or more per run.",
		"goroutine 7 [chan receive]:\np.startWorker.func1()",
		"Goroutine leaks not checked in `./own`: it has its own TestMain.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q\n\n%s", want, got)
		}
	}
	if strings.Index(got, "`TestLeaks` |") > strings.Index(got, "`TestStable` |") {
		t.Errorf("leaking test not listed first:\n%s", got)
	}
}

func TestMarkdownReportOrder(t *testing.T) {
	got := mdReport{
		Results: []runner.Result{{Pkg: "./cache", Name: "TestVictim", Passes: 100}, {Pkg: "./cache", Name: "TestPolluter", Passes: 100}},
		Order: []runner.OrderDep{{Pkg: "./cache", Victim: "TestVictim", Polluter: "TestPolluter",
			Failure: []string{"    cache_test.go:14: cache not empty"},
			Repro:   "go test -run '^(TestPolluter|TestVictim)$' -count=1 -shuffle=7 ./cache"}},
	}.String()
	for _, want := range []string{
		"### Flake check: 2 tests, 1 fails after another test",
		"#### Tests that fail after another test",
		"<code>TestVictim fails after TestPolluter</code> (<code>./cache</code>)",
		"TestPolluter leaves state behind",
		"cache_test.go:14: cache not empty",
		"go test -run '^(TestPolluter|TestVictim)$' -count=1 -shuffle=7 ./cache",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q\n\n%s", want, got)
		}
	}
}

func TestMarkdownReportLines(t *testing.T) {
	m := mdReport{
		Results: []runner.Result{{Pkg: "./orders", Name: "TestCheckout", Passes: 90, Fails: 10}},
		Lines: map[string][]runner.Line{"./orders TestCheckout": {
			{File: "orders/worker.go", Line: 23, Code: "case <-time.After(timeout):", Fails: 10, InFails: 10, Passes: 90, InPasses: 0},
		}},
	}
	got := m.String()
	for _, want := range []string{
		"Code that runs differently when it fails:",
		"| `orders/worker.go:23` | `case <-time.After(timeout):` | 10/10 | 0/90 |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q\n\n%s", want, got)
		}
	}
}
