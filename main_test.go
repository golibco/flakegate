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
