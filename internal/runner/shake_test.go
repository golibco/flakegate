package runner

import (
	"context"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"
)

func TestShakeEdits(t *testing.T) {
	src := `package p

func f() {
	mu.Lock()
	v := m[k]
	mu.Unlock()
	go worker(ch); x := 1
	ch <- v
	if r := <-ch; r > 0 {
		close(ch)
	}
	select {
	case v := <-ch:
		wg.Done()
	}
	go func() { done.Store(true) }()
	defer mu.Unlock()
	y := x + 1
loop:
	for v := <-ch; v > 0; v = <-ch {
		break loop
	}
	_ = y
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := string(applyEdits([]byte(src), shakeEdits(fset, f)))
	for _, want := range []string{
		"flakegateShake(); mu.Lock()",
		"\tv := m[k]\n", // not a meeting point
		"flakegateShake(); mu.Unlock()",
		"flakegateShake(); go worker(ch); flakegateShake(); x := 1",
		"flakegateShake(); ch <- v",
		"flakegateShake(); if r := <-ch; r > 0 {",
		"flakegateShake(); close(ch)",
		"flakegateShake(); select {",
		"case v := <-ch:", // a select's case cannot take a call
		"flakegateShake(); wg.Done()",
		"go func() { flakegateShake(); done.Store(true) }(); flakegateShake()",
		"\tdefer mu.Unlock()\n", // runs at return, not here
		"\ty := x + 1\n",
		"flakegateShake(); loop:\n\tfor v := <-ch; v > 0; v = <-ch {",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten file missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Errorf("rewriting changed the number of lines:\n%s", got)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "p.go", got, 0); err != nil {
		t.Errorf("rewritten file does not parse: %v\n%s", err, got)
	}
}

// A check-then-act bug between goroutines that one CPU almost never shows
// fails often once the timing where they meet is shaken.
func TestRunShake(t *testing.T) {
	bins := newBinaries(t)
	opts := Options{Pkg: "./testdata/shake", Tests: []string{"TestComputesOnce"}, Count: 300, Binaries: bins, Condition: Condition{CPU: 1}}
	plain, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Condition.Shake = true
	shaken, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cpu=1: %d/%d failed; cpu=1,shake: %d/%d failed", plain[0].Fails, plain[0].Runs(), shaken[0].Fails, shaken[0].Runs())
	if shaken[0].Fails < 30 || shaken[0].Fails < 5*plain[0].Fails {
		t.Errorf("shaking failed %d/%d runs, without %d/%d; want at least 30 and five times as many", shaken[0].Fails, shaken[0].Runs(), plain[0].Fails, plain[0].Runs())
	}
	if want := "flakegate -pkg ./testdata/shake -test 'TestComputesOnce' -count=300 -cpu=1 -shake"; shaken[0].Repro != want {
		t.Errorf("repro = %q, want %q", shaken[0].Repro, want)
	}
}

// Coverage builds cannot rewrite the package's own files (go test -cover
// reads them from disk), so Lines shakes only the test files; that still
// fails often enough to point at the check that lets both goroutines compute.
func TestLinesUnderShake(t *testing.T) {
	ls, err := Lines(context.Background(), Target{Pkg: "./testdata/shake", Test: "TestComputesOnce"}, Condition{CPU: 4, Shake: true}, 20*time.Second, newBinaries(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) == 0 || ls[0].File != "internal/runner/testdata/shake/cache.go" || ls[0].Code != "if ok {" || ls[0].InFails != 0 {
		t.Errorf("lines = %v; want cache.go's if ok, run only when it passes", ls)
	}
}
