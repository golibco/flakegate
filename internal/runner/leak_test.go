package runner

import (
	"context"
	"go/format"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func newLeakCheck(t *testing.T) *LeakCheck {
	l := NewLeakCheck()
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	return l
}

func byName(rs []Result) map[string]Result {
	m := map[string]Result{}
	for _, r := range rs {
		m[r.Name] = r
	}
	return m
}

// One test per call, as budget runs make them: every leaked goroutine is that test's.
func TestLeakCheckOneTest(t *testing.T) {
	l := newLeakCheck(t)
	for _, c := range []struct {
		test   string
		leaked int
	}{{"TestLeaks", 4}, {"TestFinishesLate", 0}, {"TestClean", 0}} {
		rs, err := Run(context.Background(), Options{Pkg: "./testdata/leaky", Tests: []string{c.test}, Count: 4, Leaks: l})
		if err != nil {
			t.Fatal(err)
		}
		r := rs[0]
		if r.Status() != "stable" || r.Leaked != c.leaked || r.LeakSkip != "" {
			t.Errorf("%s: status %s, leaked %d, skip %q; want stable, %d leaked, checked", c.test, r.Status(), r.Leaked, r.LeakSkip, c.leaked)
		}
		if c.leaked > 0 {
			if r.LeakRuns != 4 {
				t.Errorf("%s: leak runs %d, want 4", c.test, r.LeakRuns)
			}
			if stack := strings.Join(r.Leak, "\n"); !strings.Contains(stack, "startWorker") || !strings.Contains(stack, "leaky_test.go") {
				t.Errorf("%s: leak stack does not show where it started:\n%s", c.test, stack)
			}
		}
	}
}

// Several tests in one call: each leak goes to the test that started it.
func TestLeakCheckAttributesLeaks(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg: "./testdata/leaky", Tests: []string{"TestClean", "TestLeaks", "TestFinishesLate"}, Count: 3,
		Leaks: newLeakCheck(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := byName(rs)
	if got["TestLeaks"].Leaked != 3 || got["TestClean"].Leaked != 0 || got["TestFinishesLate"].Leaked != 0 {
		t.Errorf("leaked: TestLeaks %d, TestClean %d, TestFinishesLate %d; want 3, 0, 0",
			got["TestLeaks"].Leaked, got["TestClean"].Leaked, got["TestFinishesLate"].Leaked)
	}
	if stack := strings.Join(got["TestLeaks"].Leak, "\n"); !strings.Contains(stack, "started from ") || !strings.Contains(stack, "TestLeaks") {
		t.Errorf("leak stack does not name the test that started it:\n%s", stack)
	}
}

// A package with its own TestMain cannot get flakegate's, so it is reported as not checked.
func TestLeakCheckSkipsOwnTestMain(t *testing.T) {
	rs, err := Run(context.Background(), Options{Pkg: "./testdata/testmain", Tests: []string{"TestLeaks"}, Count: 2, Leaks: newLeakCheck(t)})
	if err != nil {
		t.Fatal(err)
	}
	if r := rs[0]; r.Runs() != 2 || r.Leaked != 0 || !strings.Contains(r.LeakSkip, "own TestMain") {
		t.Errorf("got %d runs, leaked %d, skip %q; want 2 runs, not checked because of its own TestMain", r.Runs(), r.Leaked, r.LeakSkip)
	}
}

// The check must not change pass and fail counts, or be on without being asked for.
func TestLeakCheckKeepsResults(t *testing.T) {
	rs, err := Run(context.Background(), Options{
		Pkg: "./testdata/flaky", Tests: []string{"TestFoo", "TestStable"}, Count: 100, Leaks: newLeakCheck(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	foo, stable := rs[0], rs[1]
	if foo.Status() != "flaky" || foo.Runs() != 100 || stable.Status() != "stable" || stable.Runs() != 100 {
		t.Errorf("TestFoo %s %d runs, TestStable %s %d runs; want flaky and stable, 100 runs each", foo.Status(), foo.Runs(), stable.Status(), stable.Runs())
	}
	if foo.Leaked != 0 || stable.Leaked != 0 {
		t.Errorf("leaked: TestFoo %d, TestStable %d; want 0: TestFoo's worker always ends", foo.Leaked, stable.Leaked)
	}

	rs, err = Run(context.Background(), Options{Pkg: "./testdata/leaky", Tests: []string{"TestLeaks"}, Count: 2})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Leaked != 0 || rs[0].LeakSkip != "" {
		t.Errorf("without a LeakCheck: leaked %d, skip %q; want neither", rs[0].Leaked, rs[0].LeakSkip)
	}
}

func TestRunBudgetReportsLeaks(t *testing.T) {
	rs, err := RunBudget(context.Background(), []Target{
		{Pkg: "./testdata/leaky", Test: "TestLeaks"},
		{Pkg: "./testdata/leaky", Test: "TestClean"},
	}, Budget{Total: 4 * time.Second, MaxRuns: 20, Conditions: []Condition{{CPU: 1}, {CPU: 2}}, Leaks: newLeakCheck(t)})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Leaked == 0 || rs[0].Leaked != rs[0].LeakRuns || rs[1].Leaked != 0 {
		t.Errorf("TestLeaks leaked %d in %d runs, TestClean %d; want one per run, and none", rs[0].Leaked, rs[0].LeakRuns, rs[1].Leaked)
	}
}

func TestLeakCheckCloseRemovesFiles(t *testing.T) {
	l := NewLeakCheck()
	if _, err := Run(context.Background(), Options{Pkg: "./testdata/leaky", Tests: []string{"TestClean"}, Count: 1, Leaks: l}); err != nil {
		t.Fatal(err)
	}
	dir := l.dir
	if dir == "" {
		t.Fatal("no overlay files were written")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("%s still exists after Close: %v", dir, err)
	}
}

func TestLeakTestMainIsGoSource(t *testing.T) {
	if _, err := format.Source([]byte(leakTestMain("p"))); err != nil {
		t.Fatalf("injected TestMain does not parse: %v", err)
	}
}

func TestGodebugWith(t *testing.T) {
	cases := []struct{ env, want []string }{
		{[]string{"A=1"}, []string{"A=1", "GODEBUG=x=1"}},
		{[]string{"GODEBUG="}, []string{"GODEBUG=x=1"}},
		{[]string{"GODEBUG=y=2", "B=2"}, []string{"GODEBUG=y=2,x=1", "B=2"}},
	}
	for _, c := range cases {
		if got := godebugWith(c.env, "x=1"); !slices.Equal(got, c.want) {
			t.Errorf("godebugWith(%q) = %q, want %q", c.env, got, c.want)
		}
	}
}

func TestTrimStack(t *testing.T) {
	st := []string{
		"goroutine 6 [chan receive]:",
		"p.startWorker.func1()",
		"\t/x/p_test.go:20 +0x1c",
		"created by p.startWorker in goroutine 5",
		"\t/x/p_test.go:20 +0x24",
		"[originating from goroutine 5]:",
		"p.startWorker(...)",
		"\t/x/p_test.go:20 +0x24",
		"p.TestLeaks(...)",
		"\t/x/p_test.go:15 +0x1c",
		"testing.tRunner(...)",
		"p.TestMain(...)",
		"\t/x/zz_flakegate_leak_test.go:35 +0x140",
	}
	want := []string{st[0], st[1], st[2], st[3], st[4], "started from p.TestLeaks(...)", "\t/x/p_test.go:15 +0x1c"}
	if got := trimStack(st, 20); !slices.Equal(got, want) {
		t.Errorf("trimStack =\n%q\nwant\n%q", got, want)
	}

	std := []string{
		"goroutine 9 [sync.Mutex.Lock]:",
		"internal/sync.runtime_SemacquireMutex(0x1?)",
		"\t/go/src/runtime/sema.go:95 +0x28",
		"sync.(*Mutex).Lock(...)",
		"\t/go/src/sync/mutex.go:46",
		"go.uber.org/ratelimit.(*mutexLimiter).Take(0x1)",
		"\t/x/limiter.go:54 +0x80",
		"created by go.uber.org/ratelimit.(*runnerImpl).startTaking in goroutine 7",
		"\t/x/ratelimit_test.go:80 +0x1c",
	}
	want = []string{std[0], std[1], std[2], std[5], std[6], std[7], std[8]}
	if got := trimStack(std, 20); !slices.Equal(got, want) {
		t.Errorf("trimStack =\n%q\nwant\n%q", got, want)
	}
	if got := trimStack(st, 3); len(got) != 3 {
		t.Errorf("trimStack with max 3 kept %d lines", len(got))
	}
}

func TestIsStd(t *testing.T) {
	for frame, want := range map[string]bool{
		"sync.(*Mutex).Lock(...)":                         true,
		"internal/sync.runtime_SemacquireMutex(0x1?)":     true,
		"net/http.(*persistConn).readLoop(0xc0)":          true,
		"go.uber.org/ratelimit.(*mutexLimiter).Take(0x1)": false,
		"github.com/a/b.TestX.func1()":                    false,
		"main.worker()":                                   false,
		"example/v2/pkg.f()":                              true, // a module path with no dot looks like the standard library
	} {
		if got := isStd(frame); got != want {
			t.Errorf("isStd(%q) = %v, want %v", frame, got, want)
		}
	}
}
