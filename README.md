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
   tests get hundreds of runs, slow ones fewer.
3. **Reports the result.** A test that never failed gets an honest bound, like
   "fails <0.3% of runs". A flaky test gets its error message and a command
   to reproduce it.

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
  first failure:
    orders_test.go:7: checkout timed out
  reproduce: go test -run '^(TestCheckout)$' -count=398 -shuffle=1796527201769079000 -cpu=10 ./orders
```

It exits with 0 if every test is stable, 1 if any test failed at least once,
and 2 if it could not run.

Common options:

| Option | What it does |
| --- | --- |
| `-base main` | Branch to compare against |
| `-budget 2m` | How long to spend running tests |
| `-race` | Also run with Go's race detector |
| `-test TestA,TestB -pkg ./orders` | Check these tests instead of finding them |

Run `flakegate -h` for all options.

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
      - uses: golibco/flakegate@v0.1.1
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

## License

MIT. See [LICENSE](LICENSE).
