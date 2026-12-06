package main

import (
	"fmt"
	"strings"
	"time"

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
	Elapsed time.Duration
}

func (m mdReport) String() string {
	var b strings.Builder
	b.WriteString(mdMarker + "\n")

	if len(m.Results) == 0 {
		fmt.Fprintf(&b, "### Flake check: no affected tests\n\nNo test reaches code changed since `%s`.\n", m.Base)
		return b.String()
	}

	bad, skipped := 0, 0
	for _, r := range m.Results {
		if r.Fails > 0 {
			bad++
		}
		if r.Status() == "skipped" {
			skipped++
		}
	}
	switch {
	case bad == 0 && skipped > 0:
		fmt.Fprintf(&b, "### Flake check: %s, none failed (%d skipped)\n\n", plural(len(m.Results), "test"), skipped)
	case bad == 0:
		fmt.Fprintf(&b, "### Flake check: %s, all stable\n\n", plural(len(m.Results), "test"))
	default:
		fmt.Fprintf(&b, "### Flake check: %d of %s failed at least once\n\n", bad, plural(len(m.Results), "test"))
	}

	withWhy := len(m.Reasons) > 0
	if withWhy {
		b.WriteString("| Test | Package | Why picked | Failed runs | Result |\n| --- | --- | --- | --- | --- |\n")
	} else {
		b.WriteString("| Test | Package | Failed runs | Result |\n| --- | --- | --- | --- |\n")
	}
	for _, r := range sortedBad(m.Results) {
		result := r.Status() + ": " + verdict(r)
		if r.Fails > 0 {
			result = "**" + result + "**"
			if d, ok := diagnose.Explain(r); ok && d.Cause != "unknown" {
				result += ", likely " + d.Cause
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
		if r.Fails == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n<details><summary><code>%s</code> %s: details and reproduce command</summary>\n\n", r.Name, r.Status())
		if d, ok := diagnose.Explain(r); ok {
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
		if r.Repro != "" {
			b.WriteString("Reproduce:\n\n```sh\n" + r.Repro + "\n```\n\n")
		}
		b.WriteString("</details>\n")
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
	b.WriteString(". Stable means no failure seen; the bound is how often it could still fail.</sub>\n")
	return b.String()
}

// sortedBad lists failing and flaky tests first, keeping the order within each group.
func sortedBad(rs []runner.Result) []runner.Result {
	out := make([]runner.Result, 0, len(rs))
	for _, r := range rs {
		if r.Fails > 0 {
			out = append(out, r)
		}
	}
	for _, r := range rs {
		if r.Fails == 0 {
			out = append(out, r)
		}
	}
	return out
}

// cell makes text safe inside a Markdown table cell.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s)
}
