// Command flakegate reruns Go tests many times and reports which ones are flaky.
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

	"github.com/golibco/flakegate/internal/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the exit code: 0 all stable, 1 a test failed at least once, 2 usage or run error.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("flakegate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	pkg := fs.String("pkg", ".", "package to test")
	tests := fs.String("test", "", "comma-separated test names to rerun (required)")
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
	if len(names) == 0 {
		fmt.Fprintln(stderr, "flakegate: -test is required")
		fs.Usage()
		return 2
	}

	results, err := runner.Run(ctx, runner.Options{Pkg: *pkg, Tests: names, Count: *count})
	if err != nil {
		fmt.Fprintln(stderr, "flakegate:", err)
		return 2
	}

	code := 0
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, r := range results {
		fmt.Fprintf(tw, "%s\t%d/%d failed\t%s\n", r.Name, r.Fails, r.Runs(), r.Status())
		if r.Fails > 0 {
			code = 1
		}
	}
	tw.Flush()
	return code
}
