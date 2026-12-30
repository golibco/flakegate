package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/golibco/flakegate/internal/basecheck"
	"github.com/golibco/flakegate/internal/diagnose"
	"github.com/golibco/flakegate/internal/runner"
)

// mdMarker starts every Markdown report, so the GitHub Action can find and
// update its own PR comment instead of adding a new one each push.
const mdMarker = "<!-- flakegate -->"

// mdReport is the Markdown version of a run, for a PR comment or job summary.
type mdReport struct {
	Base    string // git ref the tests were found against; empty when named by hand
	Budget  time.Duration
	Count   int               // fixed runs per test; 0 when the budget was used
	Reasons map[string]string // "pkg name" -> why the test was picked
	Results []runner.Result
	Order   []runner.OrderDep            // tests that fail after another test
	OnBase  map[string]basecheck.Outcome // "pkg name" -> the failing test rerun on the base commit
	Lines   map[string][]runner.Line     // "pkg name" -> code that runs when the flaky test fails and not when it passes
	Elapsed time.Duration
	Stopped string // why the run ended before every test was checked; empty if it did not
}

func (m mdReport) String() string {
	var b strings.Builder
	b.WriteString(mdMarker + "\n")

	if len(m.Results) == 0 {
		fmt.Fprintf(&b, "### Flake check: no affected tests\n\nNo test reaches code changed since `%s`.\n", m.Base)
		return b.String()
	}

	bad, already, skipped, errored, leaking := 0, 0, 0, 0, 0
	for _, r := range m.Results {
		if r.Fails > 0 {
			if o, ok := m.OnBase[r.Pkg+" "+r.Name]; ok && !o.Blames() {
				already++
			} else {
				bad++
			}
		}
		if r.Leaked > 0 {
			leaking++
		}
		switch r.Status() {
		case "skipped":
			skipped++
		case "error":
			errored++
		}
	}
	var notes []string
	if already > 0 {
		notes = append(notes, fmt.Sprintf("%d more failed as often before this change", already))
	}
	if errored > 0 {
		notes = append(notes, fmt.Sprintf("%d could not be run", errored))
	}
	if skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d skipped", skipped))
	}
	if leaking == 1 {
		notes = append(notes, "1 leaves goroutines running")
	} else if leaking > 1 {
		notes = append(notes, fmt.Sprintf("%d leave goroutines running", leaking))
	}
	note := ""
	if len(notes) > 0 {
		note = " (" + strings.Join(notes, ", ") + ")"
	}
	order := ""
	if len(m.Order) == 1 {
		order = ", 1 fails after another test"
	} else if len(m.Order) > 1 {
		order = fmt.Sprintf(", %d fail after other tests", len(m.Order))
	}
	switch {
	case len(m.Order) > 0 && bad == 0:
		fmt.Fprintf(&b, "### Flake check: %s%s%s\n\n", plural(len(m.Results), "test"), order, note)
	case bad > 0:
		note = order + note
		fmt.Fprintf(&b, "### Flake check: %d of %s failed at least once%s\n\n", bad, plural(len(m.Results), "test"), note)
	case already > 0:
		fmt.Fprintf(&b, "### Flake check: %s, none made flaky by this change%s\n\n", plural(len(m.Results), "test"), note)
	case note != "":
		fmt.Fprintf(&b, "### Flake check: %s, none failed%s\n\n", plural(len(m.Results), "test"), note)
	default:
		fmt.Fprintf(&b, "### Flake check: %s, all stable\n\n", plural(len(m.Results), "test"))
	}
	if m.Stopped != "" {
		b.WriteString("**Stopped early:** " + cell(m.Stopped) + ". The results below are partial.\n\n")
	}

	withWhy := len(m.Reasons) > 0
	if withWhy {
		b.WriteString("| Test | Package | Why picked | Failed runs | Result |\n| --- | --- | --- | --- | --- |\n")
	} else {
		b.WriteString("| Test | Package | Failed runs | Result |\n| --- | --- | --- | --- |\n")
	}
	for _, r := range sortedBad(m.Results) {
		o, checked := m.OnBase[r.Pkg+" "+r.Name]
		result := cell(r.Status() + ": " + verdict(r))
		if (r.Fails > 0 && (!checked || o.Blames())) || r.Err != "" {
			result = "**" + result + "**"
		}
		if r.Fails > 0 {
			if d, ok := diagnose.Explain(r); ok && d.Cause != "unknown" {
				result += ", likely " + d.Cause
			}
			if checked {
				result += "; " + cell(o.String())
			}
		}
		cells := []string{"`" + r.Name + "`", "`" + r.Pkg + "`"}
		if withWhy {
			cells = append(cells, cell(m.Reasons[r.Pkg+" "+r.Name]))
		}
		cells = append(cells, fmt.Sprintf("%d/%d", r.Fails, r.Runs()), result)
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}

	for _, r := range m.Results {
		if !needsDetails(r) {
			continue
		}
		what := "details and reproduce command"
		if r.Repro == "" {
			what = "details"
		}
		fmt.Fprintf(&b, "\n<details><summary><code>%s</code> %s: %s</summary>\n\n", r.Name, r.Status(), what)
		if o, ok := m.OnBase[r.Pkg+" "+r.Name]; ok {
			b.WriteString("**Compared with base:** " + cell(o.String()) + ".\n\n")
		}
		if r.Err != "" {
			b.WriteString("Could not finish running it:\n\n```text\n" + strings.TrimSpace(r.Err) + "\n```\n\n")
		}
		if d, ok := diagnose.Explain(r); ok && r.Fails > 0 {
			ev := cell(strings.Join(d.Evidence, "; "))
			if ev != "" {
				ev = strings.ToUpper(ev[:1]) + ev[1:] + "."
			}
			b.WriteString("**Likely cause: " + d.Cause + ".** " + ev + "\n\n")
			b.WriteString("What to check: " + d.Advice + ".\n\n")
		}
		if len(r.Tallies) > 1 {
			parts := make([]string, len(r.Tallies))
			for i, t := range r.Tallies {
				parts[i] = fmt.Sprintf("%s: %d/%d failed", t.Condition, t.Fails, t.Passes+t.Fails)
			}
			b.WriteString("By condition: " + strings.Join(parts, " · ") + "\n\n")
		}
		if len(r.FirstFailure) > 0 {
			b.WriteString("First failure:\n\n```text\n")
			for _, l := range r.FirstFailure {
				b.WriteString(strings.TrimSpace(l) + "\n")
			}
			b.WriteString("```\n\n")
		}
		if ls := m.Lines[r.Pkg+" "+r.Name]; len(ls) > 0 {
			b.WriteString("Code that runs differently when it fails:\n\n| Line | Code | Failing runs that ran it | Passing runs that ran it |\n| --- | --- | --- | --- |\n")
			for _, l := range ls {
				fmt.Fprintf(&b, "| `%s:%d` | `%s` | %d/%d | %d/%d |\n", l.File, l.Line, cell(strings.ReplaceAll(l.Code, "`", "'")), l.InFails, l.Fails, l.InPasses, l.Passes)
			}
			b.WriteString("\n")
		}
		if r.Leaked > 0 {
			b.WriteString("**Leaves goroutines running:** " + leakSummary(r) + ". To fix it, " + leakAdvice + ".\n\n")
			b.WriteString("First goroutine left running:\n\n```text\n")
			for _, l := range r.Leak {
				b.WriteString(strings.TrimSpace(l) + "\n")
			}
			b.WriteString("```\n\n")
		}
		if r.Repro != "" {
			b.WriteString("Reproduce:\n\n```sh\n" + r.Repro + "\n```\n\n")
		}
		b.WriteString("</details>\n")
	}

	if len(m.Order) > 0 {
		b.WriteString("\n#### Tests that fail after another test\n\nEach passes on its own, and fails when run in the same process after the other test.\n")
		for _, d := range m.Order {
			fmt.Fprintf(&b, "\n<details><summary><code>%s</code> (<code>%s</code>)</summary>\n\n", cell(orderTitle(d)), d.Pkg)
			b.WriteString("What to check: " + cell(orderAdvice(d)) + ".\n\n")
			if len(d.Failure) > 0 {
				b.WriteString("Failure:\n\n```text\n")
				for _, l := range d.Failure {
					b.WriteString(strings.TrimSpace(l) + "\n")
				}
				b.WriteString("```\n\n")
			}
			b.WriteString("Reproduce:\n\n```sh\n" + d.Repro + "\n```\n\n</details>\n")
		}
	}

	var how string
	if m.Count > 0 {
		how = fmt.Sprintf("%d runs per test", m.Count)
	} else {
		how = "budget " + m.Budget.String()
	}
	fmt.Fprintf(&b, "\n<sub>%s, took %s", how, m.Elapsed.Round(time.Second))
	if m.Base != "" {
		fmt.Fprintf(&b, ", tests affected since `%s`", m.Base)
	}
	b.WriteString(". Stable means no failure seen; the bound is how often it could still fail.")
	for _, n := range leakSkips(m.Results) {
		fmt.Fprintf(&b, " Goroutine leaks not checked in `%s`: %s.", n.pkg, cell(n.why))
	}
	b.WriteString("</sub>\n")
	return b.String()
}

// needsDetails reports whether a test gets a details section: it failed,
// errored or left goroutines running.
func needsDetails(r runner.Result) bool { return r.Fails > 0 || r.Err != "" || r.Leaked > 0 }

// sortedBad lists failing, flaky, errored and leaking tests first, keeping the order within each group.
func sortedBad(rs []runner.Result) []runner.Result {
	out := make([]runner.Result, 0, len(rs))
	for _, r := range rs {
		if needsDetails(r) {
			out = append(out, r)
		}
	}
	for _, r := range rs {
		if !needsDetails(r) {
			out = append(out, r)
		}
	}
	return out
}

// cell makes text safe inside a Markdown table cell.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s)
}
