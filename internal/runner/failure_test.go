package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestFailureLines(t *testing.T) {
	logs := []string{
		"    tlogger.go:133: INFO server.go:745 [core] Server created",
		"    tlogger.go:133: INFO clientconn.go:514 [core] Channel created",
		"    x_test.go:12: INFO starting the server",
	}
	cases := []struct {
		name  string
		lines []string
		want  []string
	}{
		{"error after logs", append(slices.Clone(logs), "    producer_test.go:470: timed out waiting for listener 2", "    tlogger.go:133: INFO Server stopped"),
			[]string{"    producer_test.go:470: timed out waiting for listener 2", "    tlogger.go:133: INFO Server stopped"}},
		{"testify block", append(slices.Clone(logs), "    Error Trace:\tx_test.go:131", "    Error:\tNot equal:", "    expected: 230", "    actual  : 227"),
			[]string{"    Error Trace:\tx_test.go:131", "    Error:\tNot equal:", "    expected: 230", "    actual  : 227"}},
		{"panic", []string{"setting up", "panic: runtime error: index out of range [3] with length 3", "goroutine 7 [running]:"},
			[]string{"panic: runtime error: index out of range [3] with length 3", "goroutine 7 [running]:"}},
		{"race", []string{"==================", "WARNING: DATA RACE", "Write at 0x00c by goroutine 8:"},
			[]string{"WARNING: DATA RACE", "Write at 0x00c by goroutine 8:"}},
		{"no error line keeps the end", []string{"a", "b", "c", "d"}, []string{"c", "d"}},
	}
	for _, c := range cases {
		max := 12
		if c.name == "no error line keeps the end" {
			max = 2
		}
		if got := failureLines(c.lines, max); !slices.Equal(got, c.want) {
			t.Errorf("%s:\ngot  %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestCaptureKeepsErrorsPastTheCap(t *testing.T) {
	var lines []string
	for range maxCapturedLines + 10 {
		lines = capture(lines, "tlogger.go:1: INFO busy")
	}
	lines = capture(lines, "x_test.go:9: boom")
	if len(lines) != maxCapturedLines+1 || lines[len(lines)-1] != "x_test.go:9: boom" {
		t.Errorf("kept %d lines, last %q; want the cap plus the error", len(lines), lines[len(lines)-1])
	}
}

// The report shows the error, not the logging before it.
func TestRunShowsErrorAfterLogs(t *testing.T) {
	rs, err := Run(context.Background(), Options{Pkg: "./testdata/noisy", Tests: []string{"TestNoisy"}, Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rs[0].FirstFailure, "\n"); !strings.Contains(got, "timed out waiting for the second listener") || strings.Contains(got, "channel state changed") {
		t.Errorf("first failure:\n%s\nwant the timeout message without the INFO logs", got)
	}
}
