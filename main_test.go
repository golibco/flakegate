package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

// A test that already fails on the base branch is reported but does not fail
// the run; one the branch breaks does. -base-check=false blames both.
func TestRunComparesWithBase(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
		"GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		t.Setenv(k, v)
	}
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(msg string, files map[string]string) {
		t.Helper()
		for path, content := range files {
			full := filepath.Join(repo, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", ".")
		git("commit", "-q", "-m", msg)
	}
	testFile := func(old, fixed string) string {
		return "package a\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) {\n\t" + old + "\n}\n\nfunc TestFixed(t *testing.T) {\n\t" + fixed + "\n}\n"
	}
	git("init", "-q", "-b", "main")
	commit("main", map[string]string{
		"go.mod":      "module example.com/demo\n\ngo 1.26\n",
		"a/a_test.go": testFile(`t.Fatal("broken on main")`, ``),
	})
	git("checkout", "-q", "-b", "branch")
	t.Chdir(repo)
	args := []string{"-base", "main", "-budget", "6s", "-order=false", "-stress=false", "-leaks=false"}

	// The branch touches TestOld, which already failed on main.
	commit("touch TestOld", map[string]string{"a/a_test.go": testFile(`t.Fatal("broken on main, still")`, ``)})
	var out, errOut bytes.Buffer
	md := filepath.Join(t.TempDir(), "report.md")
	code := run(context.Background(), append(args, "-markdown", md), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "fails as often on base") {
		t.Errorf("only TestOld affected: code %d, want 0 and TestOld failing as often on base; stdout:\n%s\nstderr: %s", code, out.String(), errOut.String())
	}
	if report, _ := os.ReadFile(md); !strings.Contains(string(report), "none made flaky by this change (1 more failed as often before this change)") {
		t.Errorf("report does not say the failure came before this change:\n%s", report)
	}

	// Now the branch also breaks TestFixed, which passed on main.
	commit("break TestFixed", map[string]string{"a/a_test.go": testFile(`t.Fatal("broken on main, still")`, `t.Fatal("broken by the branch")`)})
	out.Reset()
	code = run(context.Background(), args, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "never failed on base") {
		t.Errorf("TestFixed broken: code %d, want 1 and TestFixed never failing on base; stdout:\n%s\nstderr: %s", code, out.String(), errOut.String())
	}

	// Without the check, the old failure fails the run too.
	git("reset", "-q", "--hard", "HEAD~1")
	out.Reset()
	code = run(context.Background(), append(args, "-base-check=false"), &out, &errOut)
	if code != 1 || strings.Contains(out.String(), "on base") {
		t.Errorf("-base-check=false: code %d, want 1 and no base check; stdout:\n%s", code, out.String())
	}
}

// A flaky test's report shows the code that runs only when it fails; -lines=false turns it off.
func TestRunReportsLines(t *testing.T) {
	args := []string{"-pkg", "./internal/runner/testdata/lines", "-test", "TestFetch", "-budget", "8s", "-order=false", "-stress=false"}
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, &out, &errOut)
	for _, want := range []string{"code that runs differently when it fails:", "internal/runner/testdata/lines/worker.go:23  case <-time.After(timeout):"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if code != 1 {
		t.Errorf("code %d, want 1; stderr %s", code, errOut.String())
	}

	out.Reset()
	run(context.Background(), append(args, "-lines=false"), &out, &errOut)
	if strings.Contains(out.String(), "runs differently") {
		t.Errorf("-lines=false still shows lines:\n%s", out.String())
	}
}

// A test that waits a fixed time for work done elsewhere is caught by cutting
// its waits short, and its reproduce command replays that with flakegate.
func TestRunReportsShortWaits(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-pkg", "./internal/runner/testdata/waits", "-test", "TestSleepsForWorker", "-budget", "6s", "-order=false", "-lines=false", "-stress=false"}, &out, &errOut)
	for _, want := range []string{"likely cause: async wait", "fails more with its waits cut short", ",waits/4", "reproduce: flakegate -pkg ./internal/runner/testdata/waits -test 'TestSleepsForWorker'"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if code != 1 {
		t.Errorf("code %d, want 1; stderr %s", code, errOut.String())
	}

	// The reproduce command's flags: -count with -waits and -cpu.
	out.Reset()
	code = run(context.Background(), []string{"-pkg", "./internal/runner/testdata/waits", "-test", "TestSleepsForWorker", "-count", "20", "-cpu", "2", "-waits", "4"}, &out, &errOut)
	// It fails about a third of runs with waits/4, so 20 clean runs is about 1 in 3000.
	if want := "-count=20 -cpu=2 -waits=4"; code != 1 || !strings.Contains(out.String(), want) {
		t.Errorf("-count 20 -cpu 2 -waits 4: code %d, want 1 and a repro with %q; stdout:\n%s", code, want, out.String())
	}
}

// A check-then-act bug between goroutines that plain reruns do not show is
// caught by shaking the timing where they meet.
func TestRunReportsShake(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-pkg", "./internal/runner/testdata/shake", "-test", "TestComputesOnce", "-budget", "6s", "-order=false", "-lines=false"}, &out, &errOut)
	for _, want := range []string{"likely cause: concurrency", "fails more with the timing between goroutines shaken", ",shake ", "-shake"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if code != 1 {
		t.Errorf("code %d, want 1; stderr %s", code, errOut.String())
	}
}

// A test that uses a fixed port passes one at a time and is caught when copies
// of it run side by side.
func TestRunReportsCopies(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-pkg", "./internal/runner/testdata/copies", "-test", "TestFixedPort", "-budget", "6s", "-order=false", "-lines=false", "-stress=false", "-shake=false"}, &out, &errOut)
	for _, want := range []string{"likely cause: shared resource", "fails more with copies of it running side by side", ",copies=4", "-copies=4"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if code != 1 {
		t.Errorf("code %d, want 1; stderr %s", code, errOut.String())
	}
}

// A test that takes the local date for the UTC date passes on a UTC machine
// and is caught by running it in a zone whose date is not UTC's.
func TestRunReportsTimeZone(t *testing.T) {
	t.Setenv("TZ", "UTC")
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-pkg", "./internal/runner/testdata/tz", "-test", "TestReportName", "-budget", "5s", "-order=false", "-lines=false", "-stress=false", "-copies=0"}, &out, &errOut)
	for _, want := range []string{"likely cause: time zone or date", "fails more in time zone Pacific/", ",TZ=Pacific/", "reproduce: TZ=Pacific/"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if code != 1 {
		t.Errorf("code %d, want 1; stderr %s", code, errOut.String())
	}
}
