// Command flakegate reruns Go tests many times and reports which ones are flaky.
//
// With no -test flag it reruns the tests affected by the current branch,
// spending a time budget across them:
//
//	flakegate -base main -budget 2m
//
// Or name the tests yourself, and run each a fixed number of times:
//
//	flakegate -pkg ./internal/runner/testdata/flaky -test TestFoo,TestStable -count 50
//
// To replay a failure seen under CPU stress, run any command while every CPU is busy:
//
//	flakegate stress -- go test -run '^(TestFoo)$' -count=20 ./pkg
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/golibco/flakegate/internal/basecheck"
	"github.com/golibco/flakegate/internal/changes"
	"github.com/golibco/flakegate/internal/diagnose"
	"github.com/golibco/flakegate/internal/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the exit code: 0 all stable, 1 a test failed at least once, 2 usage
// or run error, including a test it could not finish running.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "stress" {
		return runStress(ctx, args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("flakegate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "main", "git ref to compare against; tests affected since its merge base are rerun")
	pkg := fs.String("pkg", ".", "package to test (with -test)")
	tests := fs.String("test", "", "comma-separated test names to rerun instead of finding changed tests; a subtest is Test/Sub")
	budget := fs.Duration("budget", time.Minute, "total time to spend rerunning tests")
	maxRuns := fs.Int("max-runs", 1000, "most runs per test within the budget")
	count := fs.Int("count", 0, "run each test exactly this many times instead of using -budget")
	race := fs.Bool("race", false, "also run under the race detector (slower; needs cgo)")
	stress := fs.Bool("stress", true, "also run while every CPU is kept busy, to expose timing bugs")
	waits := fs.Int("waits", 4, "also run with each wait in the test files (time.Sleep, time.After, context.WithTimeout, testify's Eventually) cut to 1/N of its time, to find tests that wait a fixed time for work done elsewhere; 0 turns it off. With -count, every run does, if given")
	shake := fs.Bool("shake", true, "also run with the timing between goroutines shaken: a random yield or short sleep where they meet (channel operations, go statements, sync calls) in the test's package, to bring out orderings that rarely happen. With -count, every run does, if given")
	copies := fs.Int("copies", 4, "also run N copies of each test at once, in separate processes, to find tests that use a fixed port, file or database name, which collide when CI runs several jobs on one machine; 0 or 1 turns it off. With -count, every run does, if given")
	tz := fs.Bool("tz", true, "also run in a time zone whose date differs from UTC's at the moment (Pacific/Kiritimati or Pacific/Pago_Pago), to find tests that assume the machine's zone or take the local date for the UTC date")
	cpu := fs.Int("cpu", 0, "with -count, GOMAXPROCS for every run (go test -cpu); 0 means the default")
	leaks := fs.Bool("leaks", true, "report goroutines a test leaves running after it ends")
	order := fs.Bool("order", true, "also run each package's tests together in shuffled orders, to find tests that fail after another test (spends a quarter of -budget)")
	baseCheck := fs.Bool("base-check", true, "rerun tests that fail on the base commit too; a test that fails as often there does not fail the run (spends up to -budget more, only when a test fails)")
	lines := fs.Bool("lines", true, "rerun each flaky test with coverage, to show the lines of code that run when it fails and not when it passes (spends up to a quarter of -budget more, only when a test is flaky)")
	markdown := fs.String("markdown", "", "also write the report as Markdown to this file, e.g. for a PR comment")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *count < 0 || *budget <= 0 || *maxRuns < 1 || *waits < 0 || *cpu < 0 || *copies < 0 {
		fmt.Fprintln(stderr, "flakegate: -count, -waits, -copies and -cpu must be at least 0, -budget positive and -max-runs at least 1")
		return 2
	}
	set := map[string]bool{} // flags given on the command line
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var names []string
	for _, n := range strings.Split(*tests, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}

	md := mdReport{Base: *base, Budget: *budget, Count: *count, Reasons: map[string]string{}, OnBase: map[string]basecheck.Outcome{}, Lines: map[string][]runner.Line{}}
	writeMD := func() bool {
		if *markdown == "" {
			return true
		}
		if err := os.WriteFile(*markdown, []byte(md.String()), 0o644); err != nil {
			fmt.Fprintln(stderr, "flakegate:", err)
			return false
		}
		return true
	}

	var targets []runner.Target
	if len(names) > 0 {
		md.Base = ""
		for _, n := range names {
			targets = append(targets, runner.Target{Pkg: *pkg, Test: n})
		}
	} else {
		found, err := changes.Find(ctx, ".", *base)
		if err != nil {
			fmt.Fprintln(stderr, "flakegate:", err)
			return 2
		}
		if len(found) == 0 {
			fmt.Fprintf(stdout, "no affected tests since %s\n", *base)
			if !writeMD() {
				return 2
			}
			return 0
		}
		fmt.Fprintf(stdout, "%s affected since %s:\n", plural(len(found), "test"), *base)
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		for _, t := range found {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", t.Pkg, t.Name, t.Reason)
			targets = append(targets, runner.Target{Pkg: t.Pkg, Test: t.Name})
			md.Reasons[t.Pkg+" "+t.Name] = t.Reason
		}
		tw.Flush()
		fmt.Fprintln(stdout)
	}

	var leakCheck *runner.LeakCheck
	if *leaks {
		leakCheck = runner.NewLeakCheck()
		defer leakCheck.Close()
	}

	bins := runner.NewBinaries()
	defer bins.Close()

	start := time.Now()
	var results []runner.Result
	var err error
	if *count > 0 {
		cond := runner.Condition{Race: *race, CPU: *cpu}
		if set["waits"] {
			cond.Waits = *waits
		}
		if set["shake"] {
			cond.Shake = *shake
		}
		if set["copies"] {
			cond.Copies = *copies
		}
		results, err = runCount(ctx, targets, *count, cond, leakCheck, bins)
	} else {
		rerunBudget := *budget
		if *order {
			rerunBudget = *budget * 3 / 4
		}
		results, err = runner.RunBudget(ctx, targets, runner.Budget{
			Total: rerunBudget, MaxRuns: *maxRuns, Conditions: conditions(*race, *stress, *waits, *shake, *copies, *tz), Leaks: leakCheck, Binaries: bins,
		})
		if *order && err == nil {
			md.Order, err = findOrderDeps(ctx, targets, *budget-rerunBudget, bins)
		}
	}
	if err != nil && len(results) == 0 {
		fmt.Fprintln(stderr, "flakegate:", err)
		return 2
	}
	if *baseCheck && md.Base != "" && err == nil {
		err = checkBase(ctx, stdout, *base, results, *budget, bins, md.OnBase)
	}
	if *lines && err == nil {
		err = findLines(ctx, stdout, results, *budget/4, bins, md.Lines)
	}

	code := 0
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, r := range results {
		o, checked := md.OnBase[r.Pkg+" "+r.Name]
		v := verdict(r)
		if checked {
			v += "; " + o.String()
		}
		fmt.Fprintf(tw, "%s\t%s\t%d/%d failed\t%s\t%s\n", r.Pkg, r.Name, r.Fails, r.Runs(), r.Status(), v)
		if r.Fails > 0 && code == 0 && (!checked || o.Blames()) {
			code = 1
		}
		if r.Err != "" {
			code = 2
		}
	}
	tw.Flush()
	if len(md.Order) > 0 && code < 2 {
		code = max(code, 1)
	}
	for _, n := range leakSkips(results) {
		fmt.Fprintf(stdout, "goroutine leaks not checked in %s: %s\n", n.pkg, n.why)
	}
	for _, r := range results {
		if r.Fails > 0 || r.Err != "" || r.Leaked > 0 {
			o, checked := md.OnBase[r.Pkg+" "+r.Name]
			printDetails(stdout, r, o, checked, md.Lines[r.Pkg+" "+r.Name])
		}
	}
	for _, d := range md.Order {
		printOrderDep(stdout, d)
	}
	md.Results, md.Elapsed = results, time.Since(start)
	fmt.Fprintf(stdout, "\n%s in %s\n", plural(len(results), "test"), md.Elapsed.Round(100*time.Millisecond))
	if err != nil { // stopped early, e.g. cancelled: the results above are partial
		md.Stopped = fmt.Sprintf("stopped early after %d of %s: %v", len(results), plural(len(targets), "test"), err)
		fmt.Fprintln(stderr, "flakegate:", md.Stopped)
		code = 2
	}
	if !writeMD() {
		return 2
	}
	return code
}

// runStress runs a command while every CPU is kept busy, and returns its exit code.
func runStress(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: flakegate stress -- <command> [args...]")
		return 2
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	stop := runner.Stress(runtime.NumCPU())
	err := cmd.Run()
	stop()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	default:
		fmt.Fprintln(stderr, "flakegate stress:", err)
		return 2
	}
}

// conditions are the settings budget runs rotate through: one CPU, which
// serializes goroutines, and all CPUs, which runs them in parallel; optionally
// all CPUs while every CPU is kept busy, all CPUs with the test's waits cut to
// 1/waits of their time, all CPUs with the timing between goroutines shaken,
// copies of the test running side by side, all CPUs in a time zone whose date
// is not UTC's, and all CPUs under the race detector.
func conditions(race, stress bool, waits int, shake bool, copies int, tz bool) []runner.Condition {
	n := runtime.NumCPU()
	cs := []runner.Condition{{CPU: 1}}
	if n > 1 {
		cs = append(cs, runner.Condition{CPU: n})
	}
	if stress {
		cs = append(cs, runner.Condition{CPU: n, Stress: true})
	}
	if waits > 1 {
		cs = append(cs, runner.Condition{CPU: n, Waits: waits})
	}
	if shake {
		cs = append(cs, runner.Condition{CPU: n, Shake: true})
	}
	if copies > 1 {
		cs = append(cs, runner.Condition{CPU: n, Copies: copies})
	}
	if tz {
		cs = append(cs, runner.Condition{CPU: n, TZ: runner.ZoneAwayFromUTC(time.Now())})
	}
	if race {
		cs = append(cs, runner.Condition{CPU: n, Race: true})
	}
	return cs
}

// checkBase reruns each test that failed on the merge base of base and HEAD,
// splitting total between them, and records in onBase whether the branch made
// it fail. If the base commit cannot be checked out, each failing test is
// recorded as unchecked, so it still fails the run. It returns ctx's error if
// the run was stopped.
func checkBase(ctx context.Context, stdout io.Writer, base string, results []runner.Result, total time.Duration, bins *runner.Binaries, onBase map[string]basecheck.Outcome) error {
	var failing []runner.Result
	for _, r := range results {
		if r.Fails > 0 && r.Err == "" {
			failing = append(failing, r)
		}
	}
	if len(failing) == 0 {
		return nil
	}
	wt, err := basecheck.Open(ctx, ".", base)
	if err != nil {
		for _, r := range failing {
			onBase[r.Pkg+" "+r.Name] = basecheck.Outcome{Kind: basecheck.Unchecked, Commit: base, Err: err.Error()}
		}
		return ctx.Err()
	}
	defer wt.Close()
	fmt.Fprintf(stdout, "rerunning %s on base %s, to see if it failed before this change\n\n", plural(len(failing), "failing test"), wt.Commit)
	deadline := time.Now().Add(total)
	for i, r := range failing {
		share := time.Until(deadline) / time.Duration(len(failing)-i)
		o := wt.Check(ctx, r, share, bins)
		if ctx.Err() != nil {
			return ctx.Err() // an interrupted check says nothing about base
		}
		onBase[r.Pkg+" "+r.Name] = o
	}
	return nil
}

// findLines reruns each flaky test with coverage, splitting total between
// them, and records in found the lines of code that run when it fails and not
// when it passes. A test whose lines cannot be found is left out: the reruns
// already reported it. It returns ctx's error if the run was stopped.
func findLines(ctx context.Context, stdout io.Writer, results []runner.Result, total time.Duration, bins *runner.Binaries, found map[string][]runner.Line) error {
	var flaky []runner.Result
	for _, r := range results {
		if r.Status() == "flaky" {
			flaky = append(flaky, r)
		}
	}
	if len(flaky) == 0 {
		return nil
	}
	fmt.Fprintf(stdout, "rerunning %s with coverage, to find the code that runs when it fails\n\n", plural(len(flaky), "flaky test"))
	deadline := time.Now().Add(total)
	for i, r := range flaky {
		share := time.Until(deadline) / time.Duration(len(flaky)-i)
		cond, _ := runner.WorstCondition(r)
		ls, _ := runner.Lines(ctx, runner.Target{Pkg: r.Pkg, Test: r.Name}, cond, share, bins)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(ls) > 0 {
			found[r.Pkg+" "+r.Name] = ls
		}
	}
	return nil
}

// printDetails explains a failing test: where it fails, what it printed, how
// to replay it, and, if it was checked, whether it failed before this change.
func printDetails(w io.Writer, r runner.Result, onBase basecheck.Outcome, checked bool, lines []runner.Line) {
	fmt.Fprintf(w, "\n%s %s\n", r.Name, r.Status())
	if checked {
		fmt.Fprintf(w, "  compared with base: %s\n", onBase)
	}
	if r.Err != "" {
		fmt.Fprintln(w, "  could not finish running it:")
		for _, l := range strings.Split(strings.TrimSpace(r.Err), "\n") {
			fmt.Fprintf(w, "    %s\n", l)
		}
	}
	if d, ok := diagnose.Explain(r); ok {
		fmt.Fprintf(w, "  likely cause: %s\n", d)
		fmt.Fprintf(w, "  what to check: %s\n", d.Advice)
	}
	if len(r.Tallies) > 1 {
		parts := make([]string, len(r.Tallies))
		for i, t := range r.Tallies {
			parts[i] = fmt.Sprintf("%s %d/%d failed", t.Condition, t.Fails, t.Passes+t.Fails)
		}
		fmt.Fprintf(w, "  by condition: %s\n", strings.Join(parts, ", "))
	}
	if len(r.FirstFailure) > 0 {
		fmt.Fprintln(w, "  first failure:")
		for _, l := range r.FirstFailure {
			fmt.Fprintf(w, "    %s\n", strings.TrimSpace(l))
		}
	}
	if len(lines) > 0 {
		fmt.Fprintln(w, "  code that runs differently when it fails:")
		for _, l := range lines {
			fmt.Fprintf(w, "    %s\n", l)
		}
	}
	if r.Leaked > 0 {
		fmt.Fprintf(w, "  leaves goroutines running: %s\n", leakSummary(r))
		fmt.Fprintf(w, "  to fix the leak: %s\n", leakAdvice)
		fmt.Fprintln(w, "  first goroutine left running:")
		for _, l := range r.Leak {
			fmt.Fprintf(w, "    %s\n", strings.TrimSpace(l))
		}
	}
	if r.Repro != "" {
		fmt.Fprintf(w, "  reproduce: %s\n", r.Repro)
	}
}

// findOrderDeps checks each package with targets for order-dependent tests,
// splitting total between them, and keeps those where the victim or the
// polluter is a target, so a change is not blamed for problems it does not touch.
func findOrderDeps(ctx context.Context, targets []runner.Target, total time.Duration, bins *runner.Binaries) ([]runner.OrderDep, error) {
	var pkgs []string
	isTarget := map[string]bool{}
	for _, t := range targets {
		if !isTarget[t.Pkg+" "] {
			isTarget[t.Pkg+" "] = true
			pkgs = append(pkgs, t.Pkg)
		}
		top, _, _ := strings.Cut(t.Test, "/") // the order check works on top-level tests
		isTarget[t.Pkg+" "+top] = true
	}
	var deps []runner.OrderDep
	deadline := time.Now().Add(total)
	for i, p := range pkgs {
		share := time.Until(deadline) / time.Duration(len(pkgs)-i)
		found, err := runner.Order{Binaries: bins}.FindOrderDeps(ctx, "", p, share)
		for _, d := range found {
			if isTarget[p+" "+d.Victim] || isTarget[p+" "+d.Polluter] {
				deps = append(deps, d)
			}
		}
		if err != nil && ctx.Err() != nil {
			return deps, err
		}
		// A package whose tests cannot all run together is not checked; the reruns already reported on its tests.
	}
	return deps, nil
}

// orderAdvice says how to fix an order-dependent test.
func orderAdvice(d runner.OrderDep) string {
	if d.Polluter == "" {
		return "a test that runs before it leaves state behind (a global, env var, file or cache) that it depends on; restore that state with t.Cleanup, or have " + d.Victim + " set up its own"
	}
	return d.Polluter + " leaves state behind (a global, env var, file or cache) that " + d.Victim + " depends on; restore it with t.Cleanup in " + d.Polluter + ", or have " + d.Victim + " set up its own"
}

// orderTitle says which test fails after which, e.g. "TestB fails after TestA".
func orderTitle(d runner.OrderDep) string {
	if d.Polluter == "" {
		return d.Victim + " fails after some other tests in its package"
	}
	return d.Victim + " fails after " + d.Polluter
}

// printOrderDep explains an order-dependent test.
func printOrderDep(w io.Writer, d runner.OrderDep) {
	fmt.Fprintf(w, "\n%s (test order, %s)\n", orderTitle(d), d.Pkg)
	fmt.Fprintf(w, "  it passes on its own, and fails when run in the same process after the other test\n")
	fmt.Fprintf(w, "  what to check: %s\n", orderAdvice(d))
	if len(d.Failure) > 0 {
		fmt.Fprintln(w, "  failure:")
		for _, l := range d.Failure {
			fmt.Fprintf(w, "    %s\n", strings.TrimSpace(l))
		}
	}
	fmt.Fprintf(w, "  reproduce: %s\n", d.Repro)
}

// runCount runs each package's targets in one go test call, count times each.
func runCount(ctx context.Context, targets []runner.Target, count int, cond runner.Condition, leaks *runner.LeakCheck, bins *runner.Binaries) ([]runner.Result, error) {
	var order []string
	byPkg := map[string][]string{}
	for _, t := range targets {
		if _, ok := byPkg[t.Pkg]; !ok {
			order = append(order, t.Pkg)
		}
		byPkg[t.Pkg] = append(byPkg[t.Pkg], t.Test)
	}
	var results []runner.Result
	for _, p := range order {
		rs, err := runner.Run(ctx, runner.Options{Pkg: p, Tests: byPkg[p], Count: count, Condition: cond, Leaks: leaks, Binaries: bins})
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		if err != nil { // record it on this package's tests and go on with the others
			rs = nil
			for _, name := range byPkg[p] {
				rs = append(rs, runner.Result{Pkg: p, Name: name, Err: err.Error()})
			}
		}
		results = append(results, rs...)
	}
	return results, nil
}

// verdict says what the runs show about how often the test fails, and
// whether it leaves goroutines running.
func verdict(r runner.Result) string {
	v := failVerdict(r)
	if r.Leaked > 0 {
		v += "; leaves goroutines running"
	}
	return v
}

func failVerdict(r runner.Result) string {
	if r.Race {
		// The race detector reports each race once per process, so a rate would understate it.
		return "data race found by -race"
	}
	switch r.Status() {
	case "error":
		msg, _, _ := strings.Cut(r.Err, "\n")
		if r.Runs() == 0 {
			return "could not run it: " + msg
		}
		return fmt.Sprintf("could not finish running it after %d runs: %s", r.Runs(), msg)
	case "skipped":
		return "skipped itself every run, so not checked"
	case "stable":
		return "fails <" + percent(r.MaxFailRate()) + " of runs (95% confidence)"
	case "flaky":
		return "fails about " + percent(r.FailRate()) + " of runs"
	default:
		return "fails every run"
	}
}

// leakAdvice says how to stop a test leaving goroutines running.
const leakAdvice = "stop every goroutine the test starts before it returns: close a channel, cancel a context, or wait on a WaitGroup"

// leakSummary says how many goroutines a test left running, e.g. "12 after 12 runs, about one per run".
func leakSummary(r runner.Result) string {
	s := fmt.Sprintf("%d after %s", r.Leaked, plural(r.LeakRuns, "run"))
	if r.LeakRuns > 1 && r.Leaked >= r.LeakRuns {
		s += ", about one or more per run"
	}
	return s
}

type leakSkip struct{ pkg, why string }

// leakSkips lists, once per package, why goroutine leaks were not checked there.
func leakSkips(rs []runner.Result) []leakSkip {
	var out []leakSkip
	seen := map[string]bool{}
	for _, r := range rs {
		if r.LeakSkip != "" && !seen[r.Pkg] {
			seen[r.Pkg] = true
			out = append(out, leakSkip{r.Pkg, r.LeakSkip})
		}
	}
	return out
}

func percent(p float64) string {
	v := 100 * p
	switch {
	case v >= 10:
		return fmt.Sprintf("%.0f%%", v)
	case v >= 1:
		return fmt.Sprintf("%.1f%%", v)
	default:
		return fmt.Sprintf("%.2f%%", v)
	}
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
