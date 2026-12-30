// Package diagnose names the likely cause of a flaky test from how it failed.
//
// The categories follow the root causes most often found in studies of flaky
// tests (Luo et al., "An Empirical Analysis of Flaky Tests", FSE 2014): async
// wait, concurrency, and test order dependence, plus network and resource
// problems. The evidence is what flakegate already collects: whether the race
// detector fired, the words in the failure output (Pinto et al., "What is the
// Vocabulary of Flaky Tests?", MSR 2020), and which run conditions it fails under.
package diagnose

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/golibco/flakegate/internal/runner"
)

// Diagnosis is a likely cause and the evidence for it.
type Diagnosis struct {
	Cause    string   // short name, e.g. "async wait"
	Advice   string   // what to look at
	Evidence []string // why flakegate thinks so
}

func (d Diagnosis) String() string {
	if len(d.Evidence) == 0 {
		return d.Cause
	}
	return d.Cause + ": " + strings.Join(d.Evidence, "; ")
}

var (
	timeoutWords = regexp.MustCompile(`(?i)time(d)?[ -]?out|deadline exceeded|did not (finish|complete|return)|within \d+ ?(ns|µs|us|ms|s|m)\b|took too long|waited`)
	// exhaustedWords are errors from the machine running out of local ports or
	// file handles. Many fast reruns of tests that open connections can cause
	// this themselves: closed TCP connections hold their port for a while.
	exhaustedWords = regexp.MustCompile(`(?i)can'?t assign requested address|cannot assign requested address|too many open files|no buffer space available`)
	networkWords   = regexp.MustCompile(`(?i)connection refused|address already in use|no such host|connection reset|broken pipe|network is unreachable|dial (tcp|udp)`)
	orderWords     = regexp.MustCompile(`(?i)already exists|duplicate|not found|unexpected count|expected \d+ (rows|items|entries)`)
)

// Explain returns the likely cause of r's failures, or false if r never failed.
func Explain(r runner.Result) (Diagnosis, bool) {
	if r.Fails == 0 {
		return Diagnosis{}, false
	}
	text := strings.Join(r.FirstFailure, "\n")
	var cond []string // what the run conditions show
	parallelOnly, serialOnly, worseUnderStress, worseWithShortWaits, worseShaken, worseSideBySide, worseInZone := compare(r.Tallies)
	if parallelOnly != "" {
		cond = append(cond, parallelOnly)
	}
	if serialOnly != "" {
		cond = append(cond, serialOnly)
	}
	if worseUnderStress != "" {
		cond = append(cond, worseUnderStress)
	}
	if worseWithShortWaits != "" {
		cond = append(cond, worseWithShortWaits)
	}
	if worseShaken != "" {
		cond = append(cond, worseShaken)
	}
	if worseSideBySide != "" {
		cond = append(cond, worseSideBySide)
	}
	if worseInZone != "" {
		cond = append(cond, worseInZone)
	}
	leaked := ""
	if r.Leaked > 0 {
		leaked = fmt.Sprintf("it leaves goroutines running after it ends (%d after %d runs)", r.Leaked, r.LeakRuns)
		cond = append(cond, leaked)
	}

	switch {
	case r.Race:
		return Diagnosis{
			Cause:    "data race",
			Advice:   "two goroutines use the same variable without synchronization; the race report shows both stacks",
			Evidence: append([]string{"the race detector reported a race"}, cond...),
		}, true
	case worseInZone != "":
		return Diagnosis{
			Cause:    "time zone or date",
			Advice:   "the test or its code assumes the machine's time zone, or that the local date is the UTC date, so it passes or fails by the hour of day and the CI machine's zone; use time.UTC or a fixed time.Location, and pass in the current time instead of calling time.Now",
			Evidence: cond,
		}, true
	case worseSideBySide != "":
		return Diagnosis{
			Cause:    "shared resource",
			Advice:   "copies of the test running at once collide, as they do when CI runs several jobs on one machine; it uses a fixed port, file, directory or database name: use a port chosen by the OS (\":0\"), t.TempDir, or a name unique to the run",
			Evidence: cond,
		}, true
	case exhaustedWords.MatchString(text):
		return Diagnosis{
			Cause:    "out of ports or file handles",
			Advice:   "the machine ran out of local ports or file handles, which many fast reruns can cause by themselves; rerun it with plain go test to see if it still fails, and check that the test closes its connections and files",
			Evidence: append([]string{"the failure mentions " + quote(exhaustedWords.FindString(text))}, cond...),
		}, true
	case networkWords.MatchString(text):
		return Diagnosis{
			Cause:    "network or port",
			Advice:   "use a port chosen by the OS (\":0\") or an in-memory listener instead of a fixed port or a real service",
			Evidence: append([]string{"the failure mentions " + quote(networkWords.FindString(text))}, cond...),
		}, true
	case timeoutWords.MatchString(text):
		return Diagnosis{
			Cause:    "async wait",
			Advice:   "the test waits a fixed time for work done elsewhere; wait for a signal (channel, WaitGroup) or poll with a longer deadline",
			Evidence: append([]string{"the failure is a timeout (" + quote(timeoutWords.FindString(text)) + ")"}, cond...),
		}, true
	case worseWithShortWaits != "":
		return Diagnosis{
			Cause:    "async wait",
			Advice:   "the test waits a fixed time for work done elsewhere, and fails when that time is shorter, as on a slower machine; wait for a signal (channel, WaitGroup) or poll with a longer deadline",
			Evidence: cond,
		}, true
	case worseShaken != "" || parallelOnly != "" || serialOnly != "":
		return Diagnosis{
			Cause:    "concurrency",
			Advice:   "the result depends on how goroutines are scheduled; look for unsynchronized ordering between goroutines",
			Evidence: cond,
		}, true
	case worseUnderStress != "":
		return Diagnosis{
			Cause:    "timing",
			Advice:   "the test is sensitive to how fast the machine is; look for sleeps, timers and fixed deadlines",
			Evidence: cond,
		}, true
	case leaked != "":
		return Diagnosis{
			Cause:    "leaked goroutine",
			Advice:   "a goroutine from this run or an earlier one is still running and can interfere; stop every goroutine the test starts before it returns",
			Evidence: cond,
		}, true
	case orderWords.MatchString(text):
		return Diagnosis{
			Cause:    "shared state or test order",
			Advice:   "the test may depend on state left by another test; reset shared state in the test or with t.Cleanup",
			Evidence: []string{"the failure mentions " + quote(orderWords.FindString(text))},
		}, true
	}
	return Diagnosis{
		Cause:    "unknown",
		Advice:   "no known pattern matched; look for randomness, the current time, map iteration order or shared state",
		Evidence: []string{"no run condition stands out"},
	}, true
}

// compare looks for failures concentrated in some conditions: only with many
// CPUs, only with one CPU, more under CPU stress, more with the test's waits
// cut short, more with the timing between goroutines shaken, or more with
// copies of it running side by side, or more in another time zone.
func compare(tallies []runner.Tally) (parallelOnly, serialOnly, worseUnderStress, worseWithShortWaits, worseShaken, worseSideBySide, worseInZone string) {
	var one, many, calm, stressed, plain, short, shaken, copies, zone runner.Tally
	zoneName := ""
	for _, t := range tallies {
		if t.Race {
			continue // race runs are slow and few; compare the others
		}
		// Runs with rewritten code, side by side copies or another time zone
		// are compared only with plain runs.
		if t.Waits > 1 {
			short.Passes += t.Passes
			short.Fails += t.Fails
		}
		if t.Shake {
			shaken.Passes += t.Passes
			shaken.Fails += t.Fails
		}
		if t.Copies > 1 {
			copies.Passes += t.Passes
			copies.Fails += t.Fails
		}
		if t.TZ != "" {
			zone.Passes += t.Passes
			zone.Fails += t.Fails
			zoneName = t.TZ
		}
		if t.Waits > 1 || t.Shake || t.Copies > 1 || t.TZ != "" {
			continue
		}
		plain.Passes += t.Passes
		plain.Fails += t.Fails
		if t.CPU == 1 {
			one.Passes += t.Passes
			one.Fails += t.Fails
		} else {
			many.Passes += t.Passes
			many.Fails += t.Fails
		}
		if t.Stress {
			stressed.Passes += t.Passes
			stressed.Fails += t.Fails
		} else {
			calm.Passes += t.Passes
			calm.Fails += t.Fails
		}
	}
	if one.Fails == 0 && Worse(many, one) {
		parallelOnly = fmt.Sprintf("fails only with several CPUs (%d/%d) and never with one (0/%d)", many.Fails, runs(many), runs(one))
	}
	if many.Fails == 0 && Worse(one, many) {
		serialOnly = fmt.Sprintf("fails only with one CPU (%d/%d) and never with several (0/%d)", one.Fails, runs(one), runs(many))
	}
	if Worse(stressed, calm) {
		worseUnderStress = fmt.Sprintf("fails more while the CPUs are busy (%d/%d vs %d/%d)", stressed.Fails, runs(stressed), calm.Fails, runs(calm))
	}
	if Worse(short, plain) {
		worseWithShortWaits = fmt.Sprintf("fails more with its waits cut short (%d/%d vs %d/%d)", short.Fails, runs(short), plain.Fails, runs(plain))
	}
	if Worse(shaken, plain) {
		worseShaken = fmt.Sprintf("fails more with the timing between goroutines shaken (%d/%d vs %d/%d)", shaken.Fails, runs(shaken), plain.Fails, runs(plain))
	}
	if Worse(copies, plain) {
		worseSideBySide = fmt.Sprintf("fails more with copies of it running side by side (%d/%d vs %d/%d)", copies.Fails, runs(copies), plain.Fails, runs(plain))
	}
	if Worse(zone, plain) {
		worseInZone = fmt.Sprintf("fails more in time zone %s, where the date is not UTC's (%d/%d vs %d/%d)", zoneName, zone.Fails, runs(zone), plain.Fails, runs(plain))
	}
	return parallelOnly, serialOnly, worseUnderStress, worseWithShortWaits, worseShaken, worseSideBySide, worseInZone
}

func runs(t runner.Tally) int { return t.Passes + t.Fails }

func rate(t runner.Tally) float64 { return float64(t.Fails) / float64(max(runs(t), 1)) }

// Worse reports whether a fails clearly more often than b: at least twice
// the rate, and so much more that if b really failed as often as a, seeing
// b's few failures would have a chance under 5% (a one-sided binomial test).
func Worse(a, b runner.Tally) bool {
	if a.Fails < 2 || runs(b) == 0 || rate(a) < 2*rate(b) {
		return false
	}
	return binomCDF(b.Fails, runs(b), rate(a)) < 0.05
}

// binomCDF is the chance of k or fewer successes in n trials with success chance p.
func binomCDF(k, n int, p float64) float64 {
	if p >= 1 {
		if k >= n {
			return 1
		}
		return 0
	}
	sum := 0.0
	for i := 0; i <= k; i++ {
		lc, _ := math.Lgamma(float64(n + 1))
		li, _ := math.Lgamma(float64(i + 1))
		lr, _ := math.Lgamma(float64(n - i + 1))
		sum += math.Exp(lc - li - lr + float64(i)*math.Log(p) + float64(n-i)*math.Log1p(-p))
	}
	return sum
}

func quote(s string) string { return `"` + strings.TrimSpace(s) + `"` }
