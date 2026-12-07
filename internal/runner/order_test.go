package runner

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestFindOrderDeps(t *testing.T) {
	deps, err := Order{Binaries: newBinaries(t)}.FindOrderDeps(context.Background(), "", "./testdata/order", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 {
		t.Fatalf("found %d order-dependent tests, want 1: %+v", len(deps), deps)
	}
	d := deps[0]
	if d.Victim != "TestVictim" || d.Polluter != "TestPolluter" {
		t.Errorf("victim %q, polluter %q; want TestVictim after TestPolluter", d.Victim, d.Polluter)
	}
	if !strings.Contains(strings.Join(d.Failure, "\n"), "cache not empty") {
		t.Errorf("failure = %q", d.Failure)
	}
	if !strings.HasPrefix(d.Repro, "go test -run '^(TestPolluter|TestVictim)$' -count=1 -shuffle=") {
		t.Errorf("repro = %q", d.Repro)
	}
}

// The reproduce command must make the victim fail: same tests, same seed, same order.
func TestOrderDepReproFails(t *testing.T) {
	o := Order{Binaries: newBinaries(t)}
	deps, err := o.FindOrderDeps(context.Background(), "", "./testdata/order", 10*time.Second)
	if err != nil || len(deps) != 1 {
		t.Fatalf("deps %+v, err %v", deps, err)
	}
	seed := deps[0].Repro[strings.Index(deps[0].Repro, "-shuffle=")+len("-shuffle="):]
	seed, _, _ = strings.Cut(seed, " ")
	run, err := o.runOnce(context.Background(), "", "./testdata/order", []string{"TestPolluter", "TestVictim"}, seed)
	if err != nil {
		t.Fatal(err)
	}
	if !run.fails("TestVictim") {
		t.Errorf("repro seed %s: order %v, TestVictim passed", seed, run.order)
	}
}

// A test that is just flaky fails on its own too, so it is not order-dependent.
func TestFindOrderDepsIgnoresFlaky(t *testing.T) {
	deps, err := Order{Binaries: newBinaries(t), Isolated: 60}.FindOrderDeps(context.Background(), "", "./testdata/flaky", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range deps {
		if d.Victim == "TestFoo" {
			t.Errorf("flaky TestFoo reported as order-dependent: %+v", d)
		}
	}
}

// A package whose run takes longer than the share is cut off at the share, without an error.
func TestFindOrderDepsKeepsToShare(t *testing.T) {
	start := time.Now()
	_, err := Order{Binaries: newBinaries(t)}.FindOrderDeps(context.Background(), "", "./testdata/leaky", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	// The first build is not cut off by much; the share bounds the runs after it.
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v for a 300ms share", took)
	}
}
