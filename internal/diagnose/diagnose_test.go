package diagnose

import (
	"strings"
	"testing"

	"github.com/golibco/flakegate/internal/runner"
)

func tally(cpu int, stress bool, passes, fails int) runner.Tally {
	return runner.Tally{Condition: runner.Condition{CPU: cpu, Stress: stress}, Passes: passes, Fails: fails}
}

func TestExplain(t *testing.T) {
	cases := []struct {
		name     string
		r        runner.Result
		cause    string
		evidence string // a substring of the joined evidence
	}{
		{
			name:     "race detector",
			r:        runner.Result{Passes: 9, Fails: 1, Race: true, FirstFailure: []string{"WARNING: DATA RACE"}},
			cause:    "data race",
			evidence: "race detector reported",
		},
		{
			name:     "timeout message",
			r:        runner.Result{Passes: 9, Fails: 1, FirstFailure: []string{"flaky_test.go:22: worker did not finish within 10ms"}},
			cause:    "async wait",
			evidence: `"did not finish"`,
		},
		{
			name: "fails with its waits cut short",
			r: runner.Result{Passes: 140, Fails: 20, FirstFailure: []string{"x_test.go:5: worker not ready"}, Tallies: []runner.Tally{
				tally(1, false, 50, 0), tally(8, false, 50, 0),
				{Condition: runner.Condition{CPU: 8, Waits: 4}, Passes: 40, Fails: 20},
			}},
			cause:    "async wait",
			evidence: "fails more with its waits cut short (20/60 vs 0/100)",
		},
		{
			name: "fails with the timing between goroutines shaken",
			r: runner.Result{Passes: 160, Fails: 30, FirstFailure: []string{"x_test.go:5: computed 2 times, want once"}, Tallies: []runner.Tally{
				tally(1, false, 50, 0), tally(8, false, 50, 0),
				{Condition: runner.Condition{CPU: 8, Shake: true}, Passes: 60, Fails: 30},
			}},
			cause:    "concurrency",
			evidence: "fails more with the timing between goroutines shaken (30/90 vs 0/100)",
		},
		{
			name: "fails with copies side by side",
			r: runner.Result{Passes: 100, Fails: 40, FirstFailure: []string{"x_test.go:5: listen tcp 127.0.0.1:8080: bind: address already in use"}, Tallies: []runner.Tally{
				tally(1, false, 50, 0), tally(8, false, 50, 0),
				{Condition: runner.Condition{CPU: 8, Copies: 4}, Passes: 0, Fails: 40},
			}},
			cause:    "shared resource",
			evidence: "fails more with copies of it running side by side (40/40 vs 0/100)",
		},
		{
			name: "fails in another time zone",
			r: runner.Result{Passes: 100, Fails: 40, FirstFailure: []string{"x_test.go:5: got 2026-12-31, want 2026-12-30"}, Tallies: []runner.Tally{
				tally(1, false, 50, 0), tally(8, false, 50, 0),
				{Condition: runner.Condition{CPU: 8, TZ: "Pacific/Kiritimati"}, Passes: 0, Fails: 40},
			}},
			cause:    "time zone or date",
			evidence: "fails more in time zone Pacific/Kiritimati, where the date is not UTC's (40/40 vs 0/100)",
		},
		{
			name:     "context deadline",
			r:        runner.Result{Passes: 9, Fails: 1, FirstFailure: []string{"x_test.go:5: context deadline exceeded"}},
			cause:    "async wait",
			evidence: "deadline exceeded",
		},
		{
			name:     "out of local ports",
			r:        runner.Result{Passes: 10, Fails: 622, FirstFailure: []string{"client_server_test.go:592: resp=nil, err=dial tcp 127.0.0.1:55454: connect: can't assign requested address"}},
			cause:    "out of ports or file handles",
			evidence: `"can't assign requested address"`,
		},
		{
			name:     "out of file handles",
			r:        runner.Result{Passes: 9, Fails: 1, FirstFailure: []string{"x_test.go:5: open /tmp/x: too many open files"}},
			cause:    "out of ports or file handles",
			evidence: "too many open files",
		},
		{
			name:     "port in use",
			r:        runner.Result{Passes: 9, Fails: 1, FirstFailure: []string{"listen tcp :8080: bind: address already in use"}},
			cause:    "network or port",
			evidence: "address already in use",
		},
		{
			name: "only with several CPUs",
			r: runner.Result{Passes: 46, Fails: 4, FirstFailure: []string{"got 1, want 2"},
				Tallies: []runner.Tally{tally(1, false, 25, 0), tally(8, false, 21, 4)}},
			cause:    "concurrency",
			evidence: "fails only with several CPUs (4/25) and never with one (0/25)",
		},
		{
			name: "more under stress",
			r: runner.Result{Passes: 53, Fails: 7, FirstFailure: []string{"got 1, want 2"},
				Tallies: []runner.Tally{tally(8, false, 20, 1), tally(8, true, 13, 7), tally(1, false, 20, 1)}},
			cause:    "timing",
			evidence: "fails more while the CPUs are busy (7/20 vs 2/42)",
		},
		{
			// From flakegate's own CI: a test that assumed a run count within a time budget.
			name: "only under stress, few runs",
			r: runner.Result{Passes: 14, Fails: 3, FirstFailure: []string{`runner_test.go:106: TestStable: 0/35 failed, status "stable"; want 0/500 stable`},
				Tallies: []runner.Tally{tally(1, false, 7, 0), tally(4, false, 7, 0), tally(4, true, 0, 3)}},
			cause:    "timing",
			evidence: "fails more while the CPUs are busy (3/3 vs 0/14)",
		},
		{
			name: "too few runs to tell",
			r: runner.Result{Passes: 3, Fails: 2, FirstFailure: []string{"got 1, want 2"},
				Tallies: []runner.Tally{tally(1, false, 1, 0), tally(8, false, 2, 2)}},
			cause: "unknown",
		},
		{
			name:     "duplicate row",
			r:        runner.Result{Passes: 9, Fails: 1, FirstFailure: []string{"insert: user already exists"}},
			cause:    "shared state or test order",
			evidence: "already exists",
		},
		{
			name: "no pattern",
			r: runner.Result{Passes: 18, Fails: 2, FirstFailure: []string{"got 3, want 4"},
				Tallies: []runner.Tally{tally(1, false, 9, 1), tally(8, false, 9, 1)}},
			cause: "unknown",
		},
		{
			name: "leaked goroutines",
			r: runner.Result{Passes: 18, Fails: 2, FirstFailure: []string{"got 3, want 4"}, Leaked: 20, LeakRuns: 20,
				Tallies: []runner.Tally{tally(1, false, 9, 1), tally(8, false, 9, 1)}},
			cause:    "leaked goroutine",
			evidence: "leaves goroutines running after it ends (20 after 20 runs)",
		},
		{
			name:     "leak as extra evidence for a timeout",
			r:        runner.Result{Passes: 9, Fails: 1, Leaked: 3, LeakRuns: 10, FirstFailure: []string{"x_test.go:5: timed out"}},
			cause:    "async wait",
			evidence: "leaves goroutines running",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, ok := Explain(c.r)
			if !ok {
				t.Fatal("Explain returned false for a failing test")
			}
			if d.Cause != c.cause {
				t.Errorf("cause = %q, want %q (%s)", d.Cause, c.cause, d)
			}
			if got := strings.Join(d.Evidence, "; "); !strings.Contains(got, c.evidence) {
				t.Errorf("evidence = %q, want it to contain %q", got, c.evidence)
			}
			if d.Advice == "" {
				t.Error("no advice")
			}
		})
	}
}

func TestExplainStable(t *testing.T) {
	if _, ok := Explain(runner.Result{Passes: 100}); ok {
		t.Error("Explain returned a cause for a test that never failed")
	}
}
