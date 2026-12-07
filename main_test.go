package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestStressRunsCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"stress", "--", "go", "version"}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "go version") {
		t.Errorf("code %d, stdout %q, stderr %q; want 0 and the go version", code, out.String(), errOut.String())
	}
}

func TestStressPassesExitCode(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"stress", "--", "go", "no-such-command"}, &out, &errOut); code == 0 {
		t.Errorf("code 0 for a failing command; stderr %q", errOut.String())
	}
	if code := run(context.Background(), []string{"stress"}, &out, &errOut); code != 2 {
		t.Errorf("code %d with no command, want 2", code)
	}
}

// A test flakegate cannot run is reported, with exit code 2, not swallowed.
func TestRunReportsErroredTest(t *testing.T) {
	for _, mode := range [][]string{{"-budget", "3s"}, {"-count", "2"}} {
		var out, errOut bytes.Buffer
		args := append([]string{"-pkg", "./internal/runner/testdata/crash", "-test", "TestCrash"}, mode...)
		code := run(context.Background(), args, &out, &errOut)
		if code != 2 || !strings.Contains(out.String(), "TestCrash") || !strings.Contains(out.String(), "could not finish running it") {
			t.Errorf("%v: code %d, stdout %q, stderr %q; want 2 and TestCrash reported as an error", mode, code, out.String(), errOut.String())
		}
	}
}

// A test that passes but leaves goroutines running is reported, without
// changing the exit code; -leaks=false turns the check off.
func TestRunReportsLeaks(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-pkg", "./internal/runner/testdata/leaky", "-test", "TestLeaks,TestClean", "-count", "3"}, &out, &errOut)
	for _, want := range []string{"stable  fails <63% of runs (95% confidence); leaves goroutines running", "leaves goroutines running: 3 after 3 runs", "first goroutine left running:", "startWorker"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q", want)
		}
	}
	if code != 0 || strings.Contains(out.String(), "TestClean stable") {
		t.Errorf("code %d, want 0 and no details for TestClean; stdout:\n%s\nstderr: %s", code, out.String(), errOut.String())
	}

	out.Reset()
	code = run(context.Background(), []string{"-pkg", "./internal/runner/testdata/leaky", "-test", "TestLeaks", "-count", "2", "-leaks=false"}, &out, &errOut)
	if code != 0 || strings.Contains(out.String(), "goroutines running") {
		t.Errorf("-leaks=false: code %d, stdout:\n%s", code, out.String())
	}

	out.Reset()
	run(context.Background(), []string{"-pkg", "./internal/runner/testdata/testmain", "-test", "TestLeaks", "-count", "1"}, &out, &errOut)
	if want := "goroutine leaks not checked in ./internal/runner/testdata/testmain: it has its own TestMain"; !strings.Contains(out.String(), want) {
		t.Errorf("output missing %q:\n%s", want, out.String())
	}
}

// The order check finds a test that fails after another, and fails the run.
func TestRunReportsOrderDeps(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-pkg", "./internal/runner/testdata/order", "-test", "TestVictim,TestPolluter", "-budget", "8s", "-stress=false"}, &out, &errOut)
	for _, want := range []string{"TestVictim fails after TestPolluter (test order", "reproduce: go test -run '^(TestPolluter|TestVictim)$'"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if code != 1 {
		t.Errorf("code %d, want 1; stderr %s", code, errOut.String())
	}

	out.Reset()
	code = run(context.Background(), []string{"-pkg", "./internal/runner/testdata/order", "-test", "TestVictim", "-budget", "3s", "-order=false"}, &out, &errOut)
	if code != 0 || strings.Contains(out.String(), "test order") {
		t.Errorf("-order=false: code %d, output:\n%s", code, out.String())
	}
}
