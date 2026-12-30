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
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Condition is a setting tests are run under to expose different kinds of flakiness.
type Condition struct {
	CPU    int  // GOMAXPROCS for the run (go test -cpu); 0 means the default
	Race   bool // run under the race detector
	Stress bool // keep every CPU busy while the test runs, so timing bugs show up (as in Shaker, ICSME 2020)
	// Waits, when above 1, cuts each wait in the test's files (time.Sleep,
	// time.After, context.WithTimeout, testify's Eventually, ...) to 1/Waits
	// of its time, to bring out tests that wait a fixed time for work done
	// elsewhere. It needs Binaries.
	Waits int
	// Shake varies the timing where goroutines meet, in the test's package and
	// its test files: before each channel operation, go statement and call of
	// a sync method, it sometimes yields the CPU or sleeps briefly, to bring
	// out orderings a test only rarely sees. It needs Binaries.
	Shake bool
	// Copies, when above 1, runs that many processes of the test at once,
	// splitting the runs between them, to bring out tests that use a fixed
	// port, file, directory or database name, which collide when CI runs
	// several jobs on one machine.
	Copies int
	// TZ, when set, runs the test with the TZ environment variable set to it,
	// such as a zone whose date differs from UTC's (see ZoneAwayFromUTC), to
	// bring out tests that assume the machine's zone or that the local date
	// is the UTC date. They pass or fail by the hour of day.
	TZ string
}

func (c Condition) String() string {
	s := "default"
	if c.CPU > 0 {
		s = fmt.Sprintf("cpu=%d", c.CPU)
	}
	if c.Race {
		s += ",race"
	}
	if c.Stress {
		s += ",stress"
	}
	if c.Waits > 1 {
		s += fmt.Sprintf(",waits/%d", c.Waits)
	}
	if c.Shake {
		s += ",shake"
	}
	if c.Copies > 1 {
		s += fmt.Sprintf(",copies=%d", c.Copies)
	}
	if c.TZ != "" {
		s += ",TZ=" + c.TZ
	}
	return s
}

// args returns the go test flags for c.
func (c Condition) args() []string {
	var a []string
	if c.CPU > 0 {
		a = append(a, fmt.Sprintf("-cpu=%d", c.CPU))
	}
	if c.Race {
		a = append(a, "-race")
	}
	return a
}

// Options says which tests to rerun and how many times.
type Options struct {
	Pkg       string        // package to test, e.g. "./pkg/orders"
	Tests     []string      // top-level test names, e.g. "TestFoo"
	Count     int           // runs per test
	Dir       string        // working directory for go test; empty means the current one
	Timeout   time.Duration // go test -timeout for the whole invocation; 0 means go's default (10m)
	Condition Condition
	Leaks     *LeakCheck // report goroutines the tests leave running; nil means do not check
	Binaries  *Binaries  // build the test binary once and reuse it; nil means a go test call each run
}

// Tally counts the runs of a test under one condition.
type Tally struct {
	Condition
	Passes, Fails int
}

// Result is the outcome of all runs of one test.
type Result struct {
	Pkg          string
	Name         string
	Passes       int
	Fails        int
	Skips        int      // runs where the test skipped itself; not counted in Runs
	Tallies      []Tally  // runs per condition, in the order first run
	Race         bool     // the race detector reported a data race in this test
	FirstFailure []string // the test's own output from its first failed run
	Repro        string   // a go test command that replays the first failed run
	Err          string   // why flakegate could not finish checking this test; empty if it did

	// Goroutines the test left running after it ended, from the go test call
	// that left the most. Zero when it left none or was not checked.
	Leaked   int
	LeakRuns int      // runs of the test in that call: Leaked close to it means every run leaks
	Leak     []string // stack of the first goroutine left running in that call
	LeakSkip string   // why leaks were not checked, e.g. the package has its own TestMain; empty if they were
}

// Runs is the number of runs that finished.
func (r Result) Runs() int { return r.Passes + r.Fails }

// Status is "stable" (never failed), "flaky" (failed sometimes), "failing"
// (failed every run), "skipped" (skipped itself every run, so it was not
// checked) or "error" (flakegate could not finish running it; see Err).
func (r Result) Status() string {
	switch {
	case r.Err != "":
		return "error"
	case r.Runs() == 0 && r.Skips > 0:
		return "skipped"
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

// add merges the runs in o into r, keeping r's first failure if it has one.
func (r *Result) add(o Result) {
	r.Passes += o.Passes
	r.Fails += o.Fails
	r.Skips += o.Skips
	r.Race = r.Race || o.Race
	if o.Leaked > r.Leaked {
		r.Leaked, r.LeakRuns, r.Leak = o.Leaked, o.LeakRuns, o.Leak
	}
	if r.LeakSkip == "" {
		r.LeakSkip = o.LeakSkip
	}
	if r.FirstFailure == nil && o.FirstFailure != nil {
		r.FirstFailure, r.Repro = o.FirstFailure, o.Repro
	}
	for _, t := range o.Tallies {
		found := false
		for i := range r.Tallies {
			if r.Tallies[i].Condition == t.Condition {
				r.Tallies[i].Passes += t.Passes
				r.Tallies[i].Fails += t.Fails
				found = true
			}
		}
		if !found {
			r.Tallies = append(r.Tallies, t)
		}
	}
}

// event is one line of `go test -json` output.
type event struct {
	Action string
	Test   string
	Output string
}

// maxLeakLines caps how much of a leaked goroutine's stack is kept.
const maxLeakLines = 12

// Run runs the tests Count times with `go test -json -shuffle=on` and returns
// one Result per test, in the order given.
func Run(ctx context.Context, opts Options) ([]Result, error) {
	if len(opts.Tests) == 0 {
		return nil, errors.New("no tests given")
	}
	if opts.Count < 1 {
		return nil, fmt.Errorf("count must be at least 1, got %d", opts.Count)
	}
	if len(opts.Tests) > 1 && hasSubtest(opts.Tests) {
		return runEach(ctx, opts)
	}
	pkg := opts.Pkg
	if pkg == "" {
		pkg = "."
	}

	copies := max(opts.Condition.Copies, 1)
	perCopy := opts.Count // runs in each process
	if copies > 1 {
		perCopy = max(1, (opts.Count+copies-1)/copies)
	}
	args := []string{"test", "-json",
		"-run", RunPattern(opts.Tests),
		fmt.Sprintf("-count=%d", perCopy),
		"-shuffle=on"}
	args = append(args, opts.Condition.args()...)
	if opts.Timeout > 0 {
		args = append(args, "-timeout="+opts.Timeout.String())
	}
	var leakSkip, overlay string
	replace := map[string]string{} // files the overlay replaces
	if opts.Leaks != nil {
		if s := opts.Leaks.setup(ctx, opts.Dir, pkg); s.overlay != "" {
			overlay = s.overlay
			for k, v := range s.replace {
				replace[k] = v
			}
		} else {
			leakSkip = s.skip
		}
	}
	if opts.Condition.rewrites() {
		if opts.Binaries == nil {
			return nil, fmt.Errorf("condition %s needs Binaries", opts.Condition)
		}
		files, err := opts.Binaries.rewrite(ctx, opts.Dir, pkg, opts.Condition)
		if err != nil {
			return nil, err
		}
		for k, v := range files {
			replace[k] = v
		}
		if overlay, err = opts.Binaries.overlayFile(replace); err != nil {
			return nil, err
		}
	}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	var newCmd func() *exec.Cmd
	if opts.Binaries != nil {
		bin, test2json, err := opts.Binaries.get(ctx, opts.Dir, pkg, build{overlay: overlay, race: opts.Condition.Race})
		if err != nil {
			return nil, err
		}
		o := opts
		o.Count = perCopy
		newCmd = func() *exec.Cmd {
			cmd := exec.CommandContext(ctx, test2json, append([]string{"-t", bin.path}, binaryArgs(o)...)...)
			cmd.Dir = bin.pkgDir // where go test runs it, so tests find their testdata
			return cmd
		}
	} else {
		newCmd = func() *exec.Cmd {
			cmd := exec.CommandContext(ctx, "go", append(args, pkg)...)
			cmd.Dir = opts.Dir
			return cmd
		}
	}
	// Each copy is a separate process, started together, as a CI machine
	// running several jobs at once would run them.
	outs := make([]bytes.Buffer, copies)
	errs := make([]bytes.Buffer, copies)
	runErrs := make([]error, copies)
	var stopStress func()
	if opts.Condition.Stress {
		stopStress = Stress(runtime.NumCPU())
	}
	var wg sync.WaitGroup
	env := opts.Condition.env()
	if opts.Leaks != nil && leakSkip == "" && len(opts.Tests) > 1 {
		// Show each leaked goroutine's creators, to tell which test started it.
		env = godebugWith(env, fmt.Sprintf("tracebackancestors=%d", leakAncestors))
	}
	for i := range copies {
		cmd := newCmd()
		cmd.Env = env
		cmd.Stdout, cmd.Stderr = &outs[i], &errs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			runErrs[i] = cmd.Run() // exits non-zero whenever a test fails, so judge by the events
		}()
	}
	wg.Wait()
	if stopStress != nil {
		stopStress()
	}
	runErr := errors.Join(runErrs...)
	var stdout, stderr bytes.Buffer
	for i := range copies {
		stderr.Write(errs[i].Bytes())
	}

	byName := make(map[string]*Result, len(opts.Tests))
	for _, name := range opts.Tests {
		byName[name] = &Result{Pkg: pkg, Name: name}
	}
	seed := ""
	var leaks leakReport   // from the copy that left the most goroutines running
	var pkgOutput []string // output outside any test, e.g. a crash before the first one
	for i := range copies {
		current := map[string][]string{} // output of each test's run in progress
		var copyLeaks leakReport
		stdout.Write(outs[i].Bytes())
		sc := bufio.NewScanner(&outs[i])
		sc.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
		for sc.Scan() {
			var ev event
			if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
				continue // not a JSON event, e.g. stray output
			}
			if ev.Test == "" && ev.Action == "output" && strings.HasPrefix(ev.Output, "-test.shuffle ") {
				if seed == "" {
					seed = strings.TrimSpace(strings.TrimPrefix(ev.Output, "-test.shuffle "))
				}
				continue
			}
			if ev.Test == "" && ev.Action == "output" && parseLeakLine(&copyLeaks, ev.Output) {
				continue
			}
			if ev.Test == "" && ev.Action == "output" && keepLine(ev.Output) && !strings.HasPrefix(ev.Output, "ok ") &&
				len(pkgOutput) < maxFailureLines {
				pkgOutput = append(pkgOutput, strings.TrimRight(ev.Output, "\n"))
			}
			name, ok := target(byName, ev.Test) // fold subtest output into its test
			if !ok {
				continue // package events, or tests not asked for
			}
			r := byName[name]
			switch {
			case ev.Action == "run" && ev.Test == name:
				current[name] = nil
			case ev.Action == "output":
				if strings.Contains(ev.Output, "WARNING: DATA RACE") || strings.Contains(ev.Output, "race detected during execution of test") {
					r.Race = true
				}
				if keepLine(ev.Output) {
					current[name] = capture(current[name], strings.TrimRight(ev.Output, "\n"))
				}
			case ev.Action == "pass" && ev.Test == name:
				r.Passes++
			case ev.Action == "skip" && ev.Test == name:
				r.Skips++
			case ev.Action == "fail" && ev.Test == name:
				r.Fails++
				if r.FirstFailure == nil {
					r.FirstFailure = failureLines(current[name], maxFailureLines)
					if r.FirstFailure == nil {
						r.FirstFailure = []string{}
					}
				}
			}
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("reading go test output: %w", err)
		}
		if copyLeaks.seen && (!leaks.seen || copyLeaks.count > leaks.count) {
			leaks = copyLeaks
		}
	}

	results := make([]Result, 0, len(opts.Tests))
	var missing []string
	for _, name := range opts.Tests {
		r := byName[name]
		if r.Runs() == 0 && r.Skips == 0 {
			missing = append(missing, name)
		}
		r.Tallies = []Tally{{Condition: opts.Condition, Passes: r.Passes, Fails: r.Fails}}
		r.LeakSkip = leakSkip
		if leaks.seen {
			if n, st := leaksOf(leaks, name, opts.Tests); n > 0 {
				r.Leaked, r.LeakRuns, r.Leak = n, (r.Runs()+r.Skips)/copies, trimStack(st, maxLeakLines)
			}
		}
		if r.Fails > 0 {
			r.Repro = repro(name, opts, pkg, seed)
		}
		results = append(results, *r)
	}
	if len(missing) == len(opts.Tests) && runErr != nil {
		msg := strings.TrimSpace(stderr.String() + buildOutput(stdout.Bytes()) + strings.Join(pkgOutput, "\n"))
		return nil, fmt.Errorf("go test failed before running any test: %v\n%s", runErr, msg)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("tests not found in %s: %s", pkg, strings.Join(missing, ", "))
	}
	return results, nil
}

// keepLine reports whether a line of test output is worth showing in a failure:
// the test's own messages, not go test's === RUN / --- FAIL bookkeeping.
func keepLine(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	for _, p := range []string{"=== ", "--- ", "PASS", "FAIL"} {
		if strings.HasPrefix(t, p) {
			return false
		}
	}
	return true
}

// repro returns a go test command that replays the same call for one test:
// same count, shuffle seed and condition. Timing flakes may still need a few
// tries. A condition that rewrites the test's code, or runs copies of it,
// cannot be replayed by go test alone, so for it the command is a flakegate one.
func repro(name string, opts Options, pkg, seed string) string {
	cmd := reproCmd(name, opts, pkg, seed)
	if opts.Condition.TZ != "" {
		return "TZ=" + opts.Condition.TZ + " " + cmd
	}
	return cmd
}

func reproCmd(name string, opts Options, pkg, seed string) string {
	if opts.Condition.rewrites() || opts.Condition.Copies > 1 {
		parts := []string{"flakegate", "-pkg", pkg, "-test", "'" + name + "'", fmt.Sprintf("-count=%d", opts.Count)}
		if opts.Condition.Stress {
			parts = append([]string{"flakegate stress --"}, parts...)
		}
		if opts.Condition.CPU > 0 {
			parts = append(parts, fmt.Sprintf("-cpu=%d", opts.Condition.CPU))
		}
		if opts.Condition.Race {
			parts = append(parts, "-race")
		}
		if opts.Condition.Waits > 1 {
			parts = append(parts, fmt.Sprintf("-waits=%d", opts.Condition.Waits))
		}
		if opts.Condition.Shake {
			parts = append(parts, "-shake")
		}
		if opts.Condition.Copies > 1 {
			parts = append(parts, fmt.Sprintf("-copies=%d", opts.Condition.Copies))
		}
		return strings.Join(parts, " ")
	}
	parts := []string{"go test", "-run '" + RunPattern([]string{name}) + "'", fmt.Sprintf("-count=%d", opts.Count)}
	if opts.Condition.Stress {
		parts = append([]string{"flakegate stress --"}, parts...)
	}
	if seed != "" {
		parts = append(parts, "-shuffle="+seed)
	}
	parts = append(parts, opts.Condition.args()...)
	return strings.Join(append(parts, pkg), " ")
}

// env returns the environment for a run under c: this process's, with TZ set if c sets it.
func (c Condition) env() []string {
	env := os.Environ()
	if c.TZ == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, "TZ=") {
			out = append(out, e)
		}
	}
	return append(out, "TZ="+c.TZ)
}

// ZoneAwayFromUTC returns a time zone whose date differs from UTC's at now:
// Pacific/Kiritimati (UTC+14) from 10:00 UTC, when it is already tomorrow
// there, and Pacific/Pago_Pago (UTC-11) before, when it is still yesterday.
// A test that takes the local date for the UTC date, or the other way round,
// fails in it whatever the hour.
func ZoneAwayFromUTC(now time.Time) string {
	if now.UTC().Hour() >= 10 {
		return "Pacific/Kiritimati"
	}
	return "Pacific/Pago_Pago"
}

// stressSink keeps the compiler from optimizing the stress loops away.
var stressSink atomic.Int64

// Stress keeps n CPUs busy until the returned func is called. The busy loops
// compete with other processes, such as a test binary, for CPU time, delaying
// their goroutines and timers the way a loaded CI machine does.
func Stress(n int) (stop func()) {
	var done atomic.Bool
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := int64(0)
			for !done.Load() {
				for j := range int64(100_000) {
					x += j ^ x
				}
			}
			stressSink.Add(x)
		}()
	}
	return func() {
		done.Store(true)
		wg.Wait()
	}
}

// target returns which of the tests in byName the event for test belongs to:
// the test itself, or the nearest enclosing one for a subtest.
func target(byName map[string]*Result, test string) (string, bool) {
	for name := test; name != ""; {
		if _, ok := byName[name]; ok {
			return name, true
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			break
		}
		name = name[:i]
	}
	return "", false
}

// RunPattern builds a -run regexp that matches exactly the given tests. They
// are top-level tests, such as TestFoo, or one subtest, such as
// Test/ProducerMultipleListeners: go test matches each level of a name
// separately, so a pattern cannot pick several subtests of different tests.
func RunPattern(tests []string) string {
	if len(tests) == 1 {
		levels := strings.Split(tests[0], "/")
		for i, l := range levels {
			levels[i] = "^(" + regexp.QuoteMeta(l) + ")$"
		}
		return strings.Join(levels, "/")
	}
	quoted := make([]string, len(tests))
	for i, t := range tests {
		quoted[i] = regexp.QuoteMeta(t)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// hasSubtest reports whether any of tests names a subtest.
func hasSubtest(tests []string) bool {
	for _, t := range tests {
		if strings.Contains(t, "/") {
			return true
		}
	}
	return false
}

// runEach runs each test in its own call, for sets one -run pattern cannot match exactly.
func runEach(ctx context.Context, opts Options) ([]Result, error) {
	var results []Result
	for _, t := range opts.Tests {
		o := opts
		o.Tests = []string{t}
		rs, err := Run(ctx, o)
		if err != nil {
			return nil, err
		}
		results = append(results, rs...)
	}
	return results, nil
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

// Missing returns which of tests are not defined in pkg, using `go test -list`,
// which compiles the package and names its tests without running them. It
// fails if the package does not build. A subtest such as Test/Sub is checked
// by its top-level test, since subtests are only known once they run.
func Missing(ctx context.Context, dir, pkg string, tests []string) ([]string, error) {
	if pkg == "" {
		pkg = "."
	}
	var tops []string
	seen := map[string]bool{}
	for _, t := range tests {
		top, _, _ := strings.Cut(t, "/")
		if !seen[top] {
			seen[top] = true
			tops = append(tops, top)
		}
	}
	cmd := exec.CommandContext(ctx, "go", "test", "-list", RunPattern(tops), pkg)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("listing tests in %s: %v\n%s%s", pkg, err, stdout.String(), stderr.String())
	}
	found := map[string]bool{}
	for _, l := range strings.Split(stdout.String(), "\n") {
		found[strings.TrimSpace(l)] = true
	}
	var missing []string
	for _, t := range tests {
		if top, _, _ := strings.Cut(t, "/"); !found[top] {
			missing = append(missing, t)
		}
	}
	return missing, nil
}

// Target is one test in one package.
type Target struct {
	Dir  string // working directory for go test; empty means the current one
	Pkg  string
	Test string
}

// Budget says how to spend time across targets.
type Budget struct {
	Total      time.Duration
	MaxRuns    int         // most runs per test
	Conditions []Condition // rotated round by round; empty means one default condition
	Leaks      *LeakCheck  // report goroutines tests leave running; nil means do not check
	Binaries   *Binaries   // build each test binary once and reuse it; nil means a go test call each run
}

// RunBudget spends about b.Total rerunning the targets, one at a time. Each gets
// an equal share of the time left when its turn comes, so time one test does
// not use (it is fast, or settled early) goes to the tests after it. Within its
// share a test runs in rounds, rotating through the conditions and sized from
// the time per run measured under each, so fast tests get many runs and slow
// ones few, up to b.MaxRuns each.
//
// Test names are checked before any run, so a typo or a package that does not
// build fails in seconds, not after the budget. A test that errors later, say
// because its package stops building, gets Err set and the rest still run. If
// ctx is cancelled, RunBudget returns the results so far along with ctx's error.
func RunBudget(ctx context.Context, targets []Target, b Budget) ([]Result, error) {
	if b.Total <= 0 {
		return nil, fmt.Errorf("budget must be positive, got %v", b.Total)
	}
	if b.MaxRuns < 1 {
		return nil, fmt.Errorf("max runs must be at least 1, got %d", b.MaxRuns)
	}
	if len(b.Conditions) == 0 {
		b.Conditions = []Condition{{}}
	}
	if err := checkTargets(ctx, targets); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(b.Total)
	results := make([]Result, 0, len(targets))
	for i, t := range targets {
		share := time.Until(deadline) / time.Duration(len(targets)-i)
		r, err := runFor(ctx, t, share, b)
		if ctx.Err() != nil {
			if r.Runs() > 0 || r.Skips > 0 {
				results = append(results, r)
			}
			return results, ctx.Err()
		}
		if err != nil {
			r.Err = err.Error()
		}
		results = append(results, r)
	}
	return results, nil
}

// checkTargets fails if any target's test is not defined in its package.
func checkTargets(ctx context.Context, targets []Target) error {
	type key struct{ dir, pkg string }
	var order []key
	byPkg := map[key][]string{}
	for _, t := range targets {
		k := key{t.Dir, t.Pkg}
		if _, ok := byPkg[k]; !ok {
			order = append(order, k)
		}
		byPkg[k] = append(byPkg[k], t.Test)
	}
	for _, k := range order {
		missing, err := Missing(ctx, k.dir, k.pkg, byPkg[k])
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			return fmt.Errorf("tests not found in %s: %s", k.pkg, strings.Join(missing, ", "))
		}
	}
	return nil
}

const (
	// stopAfterFails ends a test that has failed this many times and never passed: it is failing, not flaky.
	stopAfterFails = 3
	// minRunsPerCondition is how many runs each condition gets before a flaky
	// test stops, so the report can say which conditions it fails under.
	minRunsPerCondition = 20
)

func runFor(ctx context.Context, t Target, share time.Duration, b Budget) (Result, error) {
	total := Result{Pkg: t.Pkg, Name: t.Test}
	n := len(b.Conditions)
	capPer := max(b.MaxRuns/n, 1)      // runs allowed per condition, so the total stays within MaxRuns
	perRun := make([]time.Duration, n) // measured time per run under each condition; 0 = not yet
	runs := make([]int, n)
	for ci, c := range b.Conditions {
		// A condition that rewrites nothing in this test's package would only
		// repeat another: give it no runs.
		if c.rewrites() {
			if files, err := rewriteFor(ctx, t, c, b.Binaries); err != nil || len(files) == 0 {
				runs[ci] = capPer
			}
		}
	}
	start := time.Now()
	var roundBudget time.Duration
	for round := 0; ; round++ {
		ci := round % n
		if ci == 0 { // a new cycle: split what is left evenly across the conditions
			roundBudget = (share - time.Since(start)) / time.Duration(n)
		}
		left := share - time.Since(start)
		if round > 0 && (left <= 0 || (perRun[ci] > 0 && left < perRun[ci])) {
			return total, nil
		}
		count := 1 // first run under a condition measures it (and compiles, so it errs long)
		if perRun[ci] > 0 {
			count = max(1, int(roundBudget/perRun[ci]))
		}
		count = min(count, capPer-runs[ci])
		if count < 1 {
			if allAt(runs, capPer) {
				return total, nil
			}
			continue
		}

		roundStart := time.Now()
		rs, err := Run(ctx, Options{
			Dir: t.Dir, Pkg: t.Pkg, Tests: []string{t.Test}, Count: count,
			Condition: b.Conditions[ci],
			Leaks:     b.Leaks,
			Binaries:  b.Binaries,
			Timeout:   max(2*share, time.Minute), // a hung test should not run forever
		})
		if ctx.Err() != nil {
			// Drop this round: the test killed mid-run may show as a failure it never had.
			return total, ctx.Err()
		}
		if err != nil && b.Conditions[ci].rewrites() && runs[ci] == 0 {
			// The rewritten code does not build or run, say because a name
			// shadows a package it calls: the condition cannot be used here.
			runs[ci] = capPer
			continue
		}
		if err != nil {
			return total, err // keep the runs that finished
		}
		perRun[ci] = max(time.Since(roundStart)/time.Duration(count), time.Microsecond)
		runs[ci] += count
		total.add(rs[0])

		switch {
		case total.Status() == "skipped":
			return total, nil // it skips itself here, e.g. needs an env var; rerunning shows nothing
		case total.Fails >= stopAfterFails && total.Passes == 0:
			return total, nil
		case total.Status() == "flaky" && allAt(runs, min(minRunsPerCondition, capPer)):
			return total, nil // flaky, and every condition has had enough runs to compare
		case allAt(runs, capPer):
			return total, nil
		}
	}
}

// rewriteFor returns the files condition c rewrites in t's package.
func rewriteFor(ctx context.Context, t Target, c Condition, bins *Binaries) (map[string]string, error) {
	if bins == nil {
		return nil, fmt.Errorf("condition %s needs Binaries", c)
	}
	pkg := t.Pkg
	if pkg == "" {
		pkg = "."
	}
	return bins.rewrite(ctx, t.Dir, pkg, c)
}

func allAt(runs []int, n int) bool {
	for _, r := range runs {
		if r < n {
			return false
		}
	}
	return true
}
