package runner

import "regexp"

const (
	// maxFailureLines caps how much of a failed run's output is kept for the report.
	maxFailureLines = 12
	// maxCapturedLines caps how much of a running test's output is held while
	// it runs; past it, only lines that look like the error are kept.
	maxCapturedLines = 5000
)

var (
	// errorLine matches output that reports a failure rather than logs progress:
	// a message from a test file (t.Error, t.Fatal, t.Log in a _test.go file),
	// a panic, a race report, or testify's failure block.
	errorLine = regexp.MustCompile(`_test\.go:\d+:|^\s*panic:|WARNING: DATA RACE|^\s*Error Trace:|^\s*Error:`)
	// logLine matches log output at a level below warning, such as
	// "x_test.go:12: INFO ..." from a logger that writes through t.Log.
	logLine = regexp.MustCompile(`\b(INFO|DEBUG|TRACE)\b|\blevel=(info|debug)\b`)
)

// capture adds a line of a running test's output to lines, bounded by maxCapturedLines.
func capture(lines []string, line string) []string {
	if len(lines) < maxCapturedLines || isErrorLine(line) {
		return append(lines, line)
	}
	return lines
}

func isErrorLine(l string) bool { return errorLine.MatchString(l) && !logLine.MatchString(l) }

// failureLines picks up to max lines of a failed run's output that show why
// it failed: from the first line that reports an error, with the lines after
// it for context, such as testify's expected and actual values. Logging before
// the error, which can be hundreds of lines, is left out. With no such line it
// keeps the last lines, which are closer to the failure than the first.
func failureLines(lines []string, max int) []string {
	for i, l := range lines {
		if isErrorLine(l) {
			return lines[i:min(len(lines), i+max)]
		}
	}
	if len(lines) > max {
		return lines[len(lines)-max:]
	}
	return lines
}
