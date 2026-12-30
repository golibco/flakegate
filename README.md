# flakegate

[![CI](https://github.com/golibco/flakegate/actions/workflows/ci.yml/badge.svg)](https://github.com/golibco/flakegate/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/golibco/flakegate.svg)](https://pkg.go.dev/github.com/golibco/flakegate)
[![Go Report Card](https://goreportcard.com/badge/github.com/golibco/flakegate)](https://goreportcard.com/report/github.com/golibco/flakegate)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Catch flaky Go tests in the pull request that adds them, before they merge.

A flaky test passes sometimes and fails sometimes on the same code. flakegate
finds the tests your change affects, runs them many times, and tells you which
ones are flaky.

## How it works

1. **Finds the affected tests.** It looks at what changed on your branch and
   picks every test that uses that code, even through other functions or
   packages. Tests your change doesn't touch are skipped.
2. **Runs them many times** within a time budget (1 minute by default). Fast
   tests get hundreds of runs, slow ones fewer. It switches between one CPU,
   all CPUs, all CPUs kept busy, the test's waits cut short, the timing
   between goroutines shaken, copies of the test running side by side, and
   another time zone, because a busy or slow machine, an unlucky ordering,
   another job on the same machine, or the hour of day brings out these bugs
   much sooner.
3. **Checks the base branch.** Each test that failed is rerun on the commit
   your branch started from, under the same conditions. A test that fails
   about as often there is reported, but doesn't fail your branch: it was
   flaky before your change.
4. **Reports the result.** A test that never failed gets an honest bound, like
   "fails <0.3% of runs". A flaky test gets its likely cause, its error
   message and a command to reproduce it.

## Install

```sh
go install github.com/golibco/flakegate@latest
```

## Use it

From your branch, inside a Go module:

```sh
flakegate
```

```
1 test affected since main:
  ./orders  TestCheckout  uses changed worker.Timeout

./orders  TestCheckout  4/1000 failed  flaky  fails about 0.40% of runs

TestCheckout flaky
  likely cause: async wait: the failure is a timeout ("timed out")
  what to check: the test waits a fixed time for work done elsewhere; wait for a signal (channel, WaitGroup) or poll with a longer deadline
  first failure:
    orders_test.go:7: checkout timed out
  reproduce: go test -run '^(TestCheckout)$' -count=398 -shuffle=1796527201769079000 -cpu=10 ./orders
```

It exits with 0 if every test is stable, 1 if any test failed at least once
and didn't fail as often before your change, and 2 if it could not run. Test names are checked before any run, so a typo
fails in seconds. If one test cannot be run, or you stop flakegate early, it
still reports every result it has, and exits with 2.

Common options:

| Option | What it does |
| --- | --- |
| `-base main` | Branch to compare against |
| `-budget 2m` | How long to spend running tests |
| `-race` | Also run with Go's race detector |
| `-leaks=false` | Don't report goroutines tests leave running |
| `-order=false` | Don't look for tests that fail after another test |
| `-waits 0` | Don't run tests with their waits cut short (default: cut to 1/4) |
| `-shake=false` | Don't run tests with the timing between goroutines shaken |
| `-copies 0` | Don't run copies of each test side by side (default: 4) |
| `-tz=false` | Don't run tests in a time zone whose date is not UTC's |
| `-lines=false` | Don't show the code that runs only when a flaky test fails |
| `-base-check=false` | Don't rerun failing tests on the base branch; any failure fails the run |
| `-test TestA,TestB -pkg ./orders` | Check these tests instead of finding them. A subtest is `TestA/case` |

Run `flakegate -h` for all options.

flakegate also looks for tests that fail only after another test. It spends
a quarter of the budget running each package's tests together in shuffled
orders. When a test fails there but passes on its own, flakegate narrows the
tests that ran before it down to the one that breaks it, and gives a
command that replays that order:

```
TestVictim fails after TestPolluter (test order, ./cache)
  what to check: TestPolluter leaves state behind (a global, env var, file or cache) that TestVictim depends on; restore it with t.Cleanup in TestPolluter, or have TestVictim set up its own
  reproduce: go test -run '^(TestPolluter|TestVictim)$' -count=1 -shuffle=1796613554919085000 ./cache
```

Only pairs that involve an affected test are reported, so a pull request is
not blamed for problems it doesn't touch.

When a test fails, flakegate checks out the commit your branch started from
in a temporary git worktree and reruns the test there, up to as many times
and under the same conditions. This takes up to the budget again, and only
when a test failed. Each failing test then says what the base branch shows:

```
./orders  TestCheckout  4/1000 failed  flaky  fails about 0.40% of runs; never failed on base 3f2a9c1 (0/1000)
./orders  TestRefund    9/1000 failed  flaky  fails about 0.90% of runs; fails as often on base 3f2a9c1 (8/1000), so not caused by this change
```

A test is blamed on your branch if it is new, never failed on base, or fails
clearly more often than on base (at least twice as often, and unlikely to be
chance). If the base commit can't be checked, for example because it doesn't
build, the failure is blamed too.

flakegate also reports tests that leave goroutines running after they end,
even when they pass. A leaked goroutine keeps running into later tests, where
it can change shared state or make them fail. The report shows where the
goroutine is stuck and which test started it. Leaks don't change the exit
code. The check adds a `TestMain` to the package while it runs, without
changing your files, so packages with their own `TestMain` are not checked
(use [goleak](https://github.com/uber-go/goleak) there).

For each flaky test, flakegate also shows the code that runs when it fails
and not when it passes. It reruns the test with coverage on, one run per
process, and compares the lines the failing runs ran with those the passing
runs ran. A line that runs in every failing run and no passing one is on the
path to the failure, and is often its cause:

```
  code that runs differently when it fails:
    orders/worker.go:23  case <-time.After(timeout):  (ran in 20/20 failing runs, 0/62 passing)
    orders/worker.go:21  case <-done:  (ran in 0/20 failing runs, 62/62 passing)
```

This takes up to a quarter of the budget more, only when a test is flaky.
Coverage covers the packages of your module that the test uses, not test
files. Turn it off with `-lines=false`.

Some tests wait a fixed time for work done elsewhere, such as
`time.Sleep(50 * time.Millisecond)` before checking a result. They pass on a
fast laptop and fail on a busy CI machine. To catch them before CI does,
flakegate also runs each test with every wait in its test files cut to a
quarter of its time: the duration given to `time.Sleep`, `time.After`,
`time.NewTimer`, `time.AfterFunc`, `context.WithTimeout` and testify's
`Eventually`. A test that waits for a signal with a generous deadline still
passes; one that only passes when the work is quick enough fails:

```
TestSleepsForWorker flaky
  likely cause: async wait: fails more with its waits cut short (10/23 vs 0/39)
  by condition: cpu=1 0/9 failed, cpu=10 0/17 failed, cpu=10,stress 0/13 failed, cpu=10,waits/4 10/23 failed
  reproduce: flakegate -pkg ./orders -test 'TestSleepsForWorker' -count=20 -cpu=10 -waits=4
```

The waits are cut in a copy of the test files given to `go test -overlay`, so
your files are not changed, and line numbers in failures still match them.
Set the fraction with `-waits 8`, or turn it off with `-waits 0`. With
`-count`, `-waits` and `-cpu` apply to every run, which is how the reproduce
command replays the failure.

Some bugs between goroutines need one goroutine to stop at just the wrong
moment, such as between checking a cache and filling it, which happens once
in thousands of runs. To make it happen often, flakegate also runs each test
with the timing between goroutines shaken: before each channel send, receive,
close and select, each `go` statement, and each call of a `sync` or
`sync/atomic` method, in the test's package and its test files, it sometimes
yields the CPU (one time in 5) or sleeps up to a millisecond (one in 50).
After a `go` statement it sometimes yields too, so the new goroutine runs
first. In flakegate's own fixture, a check-then-act bug that failed 0 of
3,000 plain runs fails about 28% of shaken ones:

```
TestComputesOnce flaky
  likely cause: concurrency: fails more with the timing between goroutines shaken (58/200 vs 0/529)
  by condition: cpu=1 0/129 failed, cpu=10 0/200 failed, cpu=10,stress 0/200 failed, cpu=10,shake 58/200 failed
  reproduce: flakegate -pkg ./cache -test 'TestComputesOnce' -count=3 -cpu=10 -shake
```

Like the short waits, the calls go into copies given to `go test -overlay`.
Turn it off with `-shake=false`. The coverage reruns shake only the test
files, because `go test -cover` reads the package's own files from disk.

CI machines often run several jobs at once, and test runners shard a suite
across processes. A test that listens on a fixed port, or writes a fixed
file, directory or database name, passes on its own and fails when another
copy of it runs at the same time. flakegate also runs 4 copies of each test
at once, in separate processes, splitting the runs between them:

```
TestFixedPort flaky
  likely cause: shared resource: fails more with copies of it running side by side (51/68 vs 0/51)
  what to check: ... use a port chosen by the OS (":0"), t.TempDir, or a name unique to the run
  first failure:
    copies_test.go:19: listen tcp 127.0.0.1:47613: bind: address already in use
  reproduce: flakegate -pkg ./server -test 'TestFixedPort' -count=4 -cpu=10 -copies=4
```

Set the number with `-copies 8`, or turn it off with `-copies 0`.

A test that takes the local date for the UTC date, or assumes the
machine's time zone, passes or fails by the hour of day, and by where the CI
machine is. flakegate also runs each test in a zone whose date differs from
UTC's at that moment: Pacific/Kiritimati (UTC+14) from 10:00 UTC, when it is
already tomorrow there, and Pacific/Pago_Pago (UTC-11) before, when it is
still yesterday:

```
TestReportName flaky
  likely cause: time zone or date: fails more in time zone Pacific/Kiritimati, where the date is not UTC's (48/48 vs 0/243)
  first failure:
    report_test.go:13: ReportName() = "report-2026-12-31.csv", want "report-2026-12-30.csv"
  reproduce: TZ=Pacific/Kiritimati go test -run '^(TestReportName)$' -count=1 -cpu=10 ./reports
```

Turn it off with `-tz=false`.

When a test fails only while the CPUs are busy, its reproduce command starts
with `flakegate stress --`, which runs any command while every CPU is kept
busy.

## Use it on pull requests

Add this workflow to `.github/workflows/flakegate.yml`:

```yaml
name: flakegate
on: pull_request

permissions:
  contents: read
  pull-requests: write

jobs:
  flakegate:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - uses: golibco/flakegate@v0.5.0
```

flakegate then comments on each pull request with the results and fails the
check if a test is flaky. Set `fail-on-flaky: "false"` under `with:` to only
report.

The comment looks like this:

> ### Flake check: 1 of 1 test failed at least once
>
> | Test | Package | Why picked | Failed runs | Result |
> | --- | --- | --- | --- | --- |
> | `TestCheckout` | `./orders` | uses changed worker.Timeout | 4/1000 | **flaky: fails about 0.40% of runs** |
>
> Each flaky test also gets its error message and a command to reproduce it.

## Based on research

flakegate puts ideas from studies of flaky tests into one Go tool:

- Likely causes follow the root causes found most often in
  [An Empirical Analysis of Flaky Tests](https://huang.isis.vanderbilt.edu/cs8395/paper/flakytest.pdf)
  (Luo et al., FSE 2014) and the failure vocabulary in
  [What is the Vocabulary of Flaky Tests?](https://ar5iv.labs.arxiv.org/html/2103.12670)
  (Pinto et al., MSR 2020).
- Keeping the CPUs busy to expose timing bugs comes from
  [Shake It! Detecting Flaky Tests Caused by Concurrency with Shaker](https://cin.ufpe.br/~damorim/publications/Silva_ETAL_ICSME20.pdf)
  (Silva et al., ICSME 2020).
- Comparing the code that failing and passing runs ran is spectrum-based
  fault localization, from
  [Empirical Evaluation of the Tarantula Automatic Fault-Localization Technique](https://dl.acm.org/doi/10.1145/1101908.1101949)
  (Jones and Harrold, ASE 2005), applied to the runs of one test.
- Shaking the timing where goroutines meet follows the noise making of
  [Multithreaded Java program test generation](https://dl.acm.org/doi/10.1147/sj.411.0111)
  (Edelstein et al., IBM Systems Journal 2002, the ConTest tool).
- How many runs it takes to trust a pass is discussed in
  [An Empirical Study of Flaky Tests in Python](https://arxiv.org/pdf/2101.09077)
  (Gruber et al., ICST 2021).

## License

MIT. See [LICENSE](LICENSE).
