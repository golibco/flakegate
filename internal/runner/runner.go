// Package runner reruns Go tests many times and counts how often each one fails.
package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Options says which tests to rerun and how many times.
type Options struct {
	Pkg     string        // package to test, e.g. "./pkg/orders"
	Tests   []string      // top-level test names, e.g. "TestFoo"
	Count   int           // runs per test
	Dir     string        // working directory for go test; empty means the current one
	Timeout time.Duration // go test -timeout for the whole invocation; 0 means go's default (10m)
}

// Result is the outcome of all runs of one test.
type Result struct {
	Pkg    string
	Name   string
	Passes int
	Fails  int
}

// Runs is the number of runs that finished.
func (r Result) Runs() int { return r.Passes + r.Fails }

// Status is "stable" (never failed), "flaky" (failed sometimes) or "failing" (failed every run).
func (r Result) Status() string {
	switch {
	case r.Fails == 0:
		return "stable"
	case r.Passes == 0:
		return "failing"
	default:
		return "flaky"
	}
}

// FailRate is the share of runs that failed.
func (r Result) FailRate() float64 {
	if r.Runs() == 0 {
		return 0
	}
	return float64(r.Fails) / float64(r.Runs())
}

// MaxFailRate is, for a test that never failed, the highest failure rate still
// consistent with that at 95% confidence: the p where (1-p)^runs = 0.05.
// About 3/runs; 0 failures in 200 runs gives 1.5%.
func (r Result) MaxFailRate() float64 {
	if r.Runs() == 0 {
		return 1
	}
	return 1 - math.Pow(0.05, 1/float64(r.Runs()))
}

// event is one line of `go test -json` output.
type event struct {
	Action string
	Test   string
}

// Run runs the tests Count times with `go test -json -shuffle=on` and returns
// one Result per test, in the order given.
func Run(ctx context.Context, opts Options) ([]Result, error) {
	if len(opts.Tests) == 0 {
		return nil, errors.New("no tests given")
	}
	if opts.Count < 1 {
		return nil, fmt.Errorf("count must be at least 1, got %d", opts.Count)
	}
	pkg := opts.Pkg
	if pkg == "" {
		pkg = "."
	}

	args := []string{"test", "-json",
		"-run", RunPattern(opts.Tests),
		fmt.Sprintf("-count=%d", opts.Count),
		"-shuffle=on"}
	if opts.Timeout > 0 {
		args = append(args, "-timeout="+opts.Timeout.String())
	}
	cmd := exec.CommandContext(ctx, "go", append(args, pkg)...)
	cmd.Dir = opts.Dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run() // exits non-zero whenever a test fails, so judge by the events

	byName := make(map[string]*Result, len(opts.Tests))
	for _, name := range opts.Tests {
		byName[name] = &Result{Pkg: pkg, Name: name}
	}
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for sc.Scan() {
		var ev event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue // not a JSON event, e.g. stray output
		}
		r, ok := byName[ev.Test] // subtests ("TestFoo/x") and package events are skipped
		if !ok {
			continue
		}
		switch ev.Action {
		case "pass":
			r.Passes++
		case "fail":
			r.Fails++
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading go test output: %w", err)
	}

	results := make([]Result, 0, len(opts.Tests))
	var missing []string
	for _, name := range opts.Tests {
		r := byName[name]
		if r.Runs() == 0 {
			missing = append(missing, name)
		}
		results = append(results, *r)
	}
	if len(missing) == len(opts.Tests) && runErr != nil {
		return nil, fmt.Errorf("go test failed before running any test: %v\n%s%s",
			runErr, stderr.String(), buildOutput(stdout.Bytes()))
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("tests not found in %s: %s", pkg, strings.Join(missing, ", "))
	}
	return results, nil
}

// RunPattern builds a -run regexp that matches exactly the given top-level tests.
func RunPattern(tests []string) string {
	quoted := make([]string, len(tests))
	for i, t := range tests {
		quoted[i] = regexp.QuoteMeta(t)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// buildOutput pulls compiler errors out of `go test -json` output.
func buildOutput(out []byte) string {
	var b strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		var ev struct{ Action, Output string }
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Action == "build-output" {
			b.WriteString(ev.Output)
		}
	}
	return b.String()
}

// Target is one test in one package.
type Target struct {
	Dir  string // working directory for go test; empty means the current one
	Pkg  string
	Test string
}

// RunBudget spends about budget rerunning the targets, one at a time. Each gets
// an equal share of the time left when its turn comes, so time one test does
// not use (it is fast, or failed early) goes to the tests after it. Within its
// share a test runs in rounds sized from the time per run measured so far, so
// fast tests get many runs and slow ones few, up to maxRuns each.
func RunBudget(ctx context.Context, targets []Target, budget time.Duration, maxRuns int) ([]Result, error) {
	if budget <= 0 {
		return nil, fmt.Errorf("budget must be positive, got %v", budget)
	}
	if maxRuns < 1 {
		return nil, fmt.Errorf("max runs must be at least 1, got %d", maxRuns)
	}
	deadline := time.Now().Add(budget)
	results := make([]Result, 0, len(targets))
	for i, t := range targets {
		share := time.Until(deadline) / time.Duration(len(targets)-i)
		r, err := runFor(ctx, t, share, maxRuns)
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, nil
}

// stopAfterFails ends a test that has failed this many times and never passed: it is failing, not flaky.
const stopAfterFails = 3

func runFor(ctx context.Context, t Target, share time.Duration, maxRuns int) (Result, error) {
	total := Result{Pkg: t.Pkg, Name: t.Test}
	start := time.Now()
	count := 1 // the first round also measures compile time, so its estimate errs long
	for {
		roundStart := time.Now()
		rs, err := Run(ctx, Options{
			Dir: t.Dir, Pkg: t.Pkg, Tests: []string{t.Test}, Count: count,
			Timeout: max(2*share, time.Minute), // a hung test should not run forever
		})
		if err != nil {
			return Result{}, err
		}
		total.Passes += rs[0].Passes
		total.Fails += rs[0].Fails

		switch {
		case total.Fails > 0 && total.Passes > 0: // flaky: known, no need to spend more
			return total, nil
		case total.Fails >= stopAfterFails && total.Passes == 0:
			return total, nil
		case total.Runs() >= maxRuns:
			return total, nil
		}
		perRun := time.Since(roundStart) / time.Duration(count)
		left := share - time.Since(start)
		if perRun <= 0 || left < perRun {
			return total, nil
		}
		count = min(int(left/perRun), maxRuns-total.Runs())
	}
}
