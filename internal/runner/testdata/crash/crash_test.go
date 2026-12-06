// Package crash holds a test fixture for the runner: its test binary lists its
// tests but exits before running any, like a binary that crashes on start-up.
package crash

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		os.Exit(m.Run()) // go test -list still works
	}
	os.Stderr.WriteString("crash: exiting before any test runs\n")
	os.Exit(3)
}

func TestCrash(t *testing.T) {}
