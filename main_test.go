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
