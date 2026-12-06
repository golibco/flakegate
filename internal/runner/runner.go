// Package runner reruns Go tests many times and counts how often each one fails.
package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// Options says which tests to rerun and how many times.
type Options struct {
	Pkg   string   // package to test, e.g. "./pkg/orders"
	Tests []string // top-level test names, e.g. "TestFoo"
	Count int      // runs per test
	Dir   string   // working directory for go test; empty means the current one
}

// Result is the outcome of all runs of one test.
type Result struct {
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

	cmd := exec.CommandContext(ctx, "go", "test", "-json",
		"-run", RunPattern(opts.Tests),
		fmt.Sprintf("-count=%d", opts.Count),
		"-shuffle=on",
		pkg)
	cmd.Dir = opts.Dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run() // exits non-zero whenever a test fails, so judge by the events

	byName := make(map[string]*Result, len(opts.Tests))
	for _, name := range opts.Tests {
		byName[name] = &Result{Name: name}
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
