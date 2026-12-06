// Command flakegate reruns Go tests many times and reports which ones are flaky.
//
// With no -test flag it reruns the tests affected by the current branch:
//
//	flakegate -base main -count 50
//
// Or name the tests yourself:
//
//	flakegate -pkg ./internal/runner/testdata/flaky -test TestFoo,TestStable -count 50
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"text/tabwriter"

	"github.com/golibco/flakegate/internal/changes"
	"github.com/golibco/flakegate/internal/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// job is one go test invocation: some tests in one package.
type job struct {
	dir   string // working directory; empty means the current one
	pkg   string
	tests []string
}

// run returns the exit code: 0 all stable, 1 a test failed at least once, 2 usage or run error.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("flakegate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "main", "git ref to compare against; tests affected since its merge base are rerun")
	pkg := fs.String("pkg", ".", "package to test (with -test)")
	tests := fs.String("test", "", "comma-separated test names to rerun instead of finding changed tests")
	count := fs.Int("count", 20, "how many times to run each test")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var names []string
	for _, n := range strings.Split(*tests, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}

	var jobs []job
	if len(names) > 0 {
		jobs = []job{{pkg: *pkg, tests: names}}
	} else {
		root, found, err := changes.Find(ctx, ".", *base)
		if err != nil {
			fmt.Fprintln(stderr, "flakegate:", err)
			return 2
		}
		if len(found) == 0 {
			fmt.Fprintf(stdout, "no changed tests since %s\n", *base)
			return 0
		}
		noun := "tests"
		if len(found) == 1 {
			noun = "test"
		}
		fmt.Fprintf(stdout, "%d %s affected since %s:\n", len(found), noun, *base)
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		index := map[string]int{}
		for _, t := range found {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", t.Pkg, t.Name, t.Reason)
			i, ok := index[t.Pkg]
			if !ok {
				i = len(jobs)
				index[t.Pkg] = i
				jobs = append(jobs, job{dir: root, pkg: t.Pkg})
			}
			jobs[i].tests = append(jobs[i].tests, t.Name)
		}
		tw.Flush()
		fmt.Fprintln(stdout)
	}

	code := 0
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	defer tw.Flush()
	for _, j := range jobs {
		results, err := runner.Run(ctx, runner.Options{Pkg: j.pkg, Tests: j.tests, Count: *count, Dir: j.dir})
		if err != nil {
			tw.Flush()
			fmt.Fprintln(stderr, "flakegate:", err)
			return 2
		}
		for _, r := range results {
			fmt.Fprintf(tw, "%s\t%s\t%d/%d failed\t%s\n", j.pkg, r.Name, r.Fails, r.Runs(), r.Status())
			if r.Fails > 0 {
				code = 1
			}
		}
	}
	return code
}
