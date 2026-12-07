package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// OrderDep is a test that fails when another test runs before it in the same
// process, and passes on its own: the other test leaves behind state, such as
// a global, an env var or a file, that the victim depends on.
type OrderDep struct {
	Pkg      string
	Victim   string   // the test that fails
	Polluter string   // the test that, run before it, makes it fail; "" if no single one was found
	Failure  []string // the victim's output from a failing run
	Repro    string   // a go test command whose order makes the victim fail
}

// Order checks for order-dependent tests: Packages lists the packages to
// check, with the time to spend on each.
type Order struct {
	Binaries *Binaries // required: each check is a short run of the whole package
	// Isolated is how many runs on its own a victim must pass to rule out
	// that it is just flaky. 0 means 20.
	Isolated int
	// Covered is how many times each test of a set must have run before the
	// victim, without it failing, to decide the set does not make it fail.
	// 0 means 2.
	Covered int
}

// FindOrderDeps runs pkg's tests together, in shuffled orders, for about
// share. When a test fails there, it checks that the same order fails again,
// that the test passes on its own, and then narrows the tests that ran before
// it down to the one that makes it fail. Each victim is reported once.
func (o Order) FindOrderDeps(ctx context.Context, dir, pkg string, share time.Duration) (deps []OrderDep, err error) {
	if o.Binaries == nil {
		return nil, errors.New("order check needs Binaries")
	}
	if o.Isolated == 0 {
		o.Isolated = 20
	}
	if o.Covered == 0 {
		o.Covered = 2
	}
	deadline := time.Now().Add(share)
	parent := ctx
	ctx, cancel := context.WithDeadline(ctx, deadline) // a slow package must not overrun its share
	defer cancel()
	defer func() {
		if parent.Err() == nil && ctx.Err() != nil {
			err = nil // the share ran out mid-run: keep what was found
		}
	}()
	checked := map[string]bool{} // victims already looked at
	for time.Now().Before(deadline) {
		run, err := o.runOnce(ctx, dir, pkg, nil, "on")
		if err != nil {
			return deps, err
		}
		for _, victim := range run.failed {
			if checked[victim] || time.Now().After(deadline) {
				continue
			}
			checked[victim] = true
			dep, ok, err := o.check(ctx, dir, pkg, victim, run, deadline)
			if ok {
				deps = append(deps, dep) // even if narrowing it down was cut short
			}
			if err != nil {
				return deps, err
			}
		}
	}
	return deps, nil
}

// check decides whether victim, which failed in run, is order-dependent, and if so finds its polluter.
func (o Order) check(ctx context.Context, dir, pkg, victim string, run pkgRun, deadline time.Time) (OrderDep, bool, error) {
	// The same seed over the same tests gives the same order: it must fail again.
	again, err := o.runOnce(ctx, dir, pkg, nil, run.seed)
	if err != nil || !again.fails(victim) {
		return OrderDep{}, false, err
	}
	// On its own it must pass, or it is just flaky and the rerun check reports it.
	alone, err := Run(ctx, Options{Dir: dir, Pkg: pkg, Tests: []string{victim}, Count: o.Isolated, Binaries: o.Binaries})
	if err != nil || alone[0].Fails > 0 || alone[0].Runs() == 0 {
		return OrderDep{}, false, err
	}

	dep := OrderDep{Pkg: pkg, Victim: victim, Failure: run.output[victim],
		Repro: fmt.Sprintf("go test -count=1 -shuffle=%s %s", run.seed, pkg)}
	// Narrow the tests that ran before it, half at a time, keeping a half that still makes it fail.
	suspects := run.before(victim)
	for len(suspects) > 1 && time.Now().Before(deadline) {
		half := suspects[:len(suspects)/2]
		hit, _, err := o.failsWith(ctx, dir, pkg, victim, half)
		if err != nil {
			return dep, true, err
		}
		if hit {
			suspects = half
			continue
		}
		rest := suspects[len(suspects)/2:]
		if hit, _, err = o.failsWith(ctx, dir, pkg, victim, rest); err != nil {
			return dep, true, err
		}
		if !hit {
			return dep, true, nil // needs tests from both halves, or a rare order: no single polluter
		}
		suspects = rest
	}
	if len(suspects) == 1 && time.Now().Before(deadline) {
		hit, seed, err := o.failsWith(ctx, dir, pkg, victim, suspects)
		if err != nil {
			return dep, true, err
		}
		if hit {
			dep.Polluter = suspects[0]
			dep.Repro = fmt.Sprintf("go test -run '%s' -count=1 -shuffle=%s %s", RunPattern([]string{dep.Polluter, victim}), seed, pkg)
		}
	}
	return dep, true, nil
}

// maxTries caps the shuffled runs failsWith makes for one set of tests.
const maxTries = 40

// failsWith reports whether victim fails in shuffled runs with just the given
// tests and itself, and the seed of a failing run. Shuffling puts a test
// before the victim in only some runs, so it runs until each test has run
// before the victim o.Covered times, reading the order of each run.
func (o Order) failsWith(ctx context.Context, dir, pkg, victim string, tests []string) (bool, string, error) {
	set := append(append([]string{}, tests...), victim)
	covered := map[string]int{}
	for range maxTries {
		run, err := o.runOnce(ctx, dir, pkg, set, "on")
		if err != nil {
			return false, "", err
		}
		if run.fails(victim) {
			return true, run.seed, nil
		}
		for _, t := range run.before(victim) {
			covered[t]++
		}
		done := true
		for _, t := range tests {
			if covered[t] < o.Covered {
				done = false
			}
		}
		if done {
			return false, "", nil
		}
	}
	return false, "", nil
}

// pkgRun is one run of some of a package's tests in one process.
type pkgRun struct {
	seed   string
	order  []string            // top-level tests in the order they ran
	failed []string            // top-level tests that failed, in order
	output map[string][]string // each failed test's output
}

func (r pkgRun) fails(test string) bool {
	_, ok := r.output[test]
	return ok
}

// before returns the tests that ran before test.
func (r pkgRun) before(test string) []string {
	for i, t := range r.order {
		if t == test {
			return r.order[:i]
		}
	}
	return nil
}

// runOnce runs pkg's top-level tests (all of them, or just tests) once, shuffled with seed.
func (o Order) runOnce(ctx context.Context, dir, pkg string, tests []string, seed string) (pkgRun, error) {
	bin, test2json, err := o.Binaries.get(ctx, dir, pkg, "", false)
	if err != nil {
		return pkgRun{}, err
	}
	args := []string{"-t", bin.path, "-test.v=test2json", "-test.count=1", "-test.shuffle=" + seed, "-test.timeout=10m0s"}
	if len(tests) > 0 {
		args = append(args, "-test.run="+RunPattern(tests))
	}
	cmd := exec.CommandContext(ctx, test2json, args...)
	cmd.Dir = bin.pkgDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run() // non-zero whenever a test fails; judge by the events

	run := pkgRun{output: map[string][]string{}}
	current := map[string][]string{}
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for sc.Scan() {
		var ev event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Test == "" {
			if s, ok := strings.CutPrefix(ev.Output, "-test.shuffle "); ok {
				run.seed = strings.TrimSpace(s)
			}
			continue
		}
		top, _, _ := strings.Cut(ev.Test, "/")
		switch {
		case ev.Action == "run" && ev.Test == top:
			run.order = append(run.order, top)
			current[top] = nil
		case ev.Action == "output" && keepLine(ev.Output) && len(current[top]) < maxFailureLines:
			current[top] = append(current[top], strings.TrimRight(ev.Output, "\n"))
		case ev.Action == "fail" && ev.Test == top:
			run.failed = append(run.failed, top)
			run.output[top] = current[top]
		}
	}
	if ctx.Err() != nil {
		return pkgRun{}, ctx.Err()
	}
	if len(run.order) == 0 && runErr != nil {
		return pkgRun{}, fmt.Errorf("running %s: %v\n%s", pkg, runErr, strings.TrimSpace(stderr.String()))
	}
	return run, nil
}
