package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Line is a line of code that runs in a different share of a flaky test's
// failing runs than of its passing ones: say in every failing run and almost
// no passing one. Such a line is on the path to the failure, and is often its
// cause, such as a timeout branch or an error return.
//
// This is spectrum-based fault localization (Jones and Harrold, "Empirical
// Evaluation of the Tarantula Automatic Fault-Localization Technique", ASE
// 2005), applied to the runs of one test instead of to many tests.
type Line struct {
	File     string // path from the module root, e.g. "orders/worker.go"
	Line     int
	Code     string // the line's source, trimmed
	Fails    int    // failing runs
	InFails  int    // failing runs that ran the line
	Passes   int    // passing runs
	InPasses int    // passing runs that ran the line
}

// FailShare is the share of failing runs that ran the line.
func (l Line) FailShare() float64 { return float64(l.InFails) / float64(max(l.Fails, 1)) }

// PassShare is the share of passing runs that ran the line.
func (l Line) PassShare() float64 { return float64(l.InPasses) / float64(max(l.Passes, 1)) }

// String says where the line is and how its runs split, e.g.
// "worker.go:88  return errTimeout  (ran in 4/4 failing runs, 0/96 passing)".
func (l Line) String() string {
	return fmt.Sprintf("%s:%d  %s  (ran in %d/%d failing runs, %d/%d passing)", l.File, l.Line, l.Code, l.InFails, l.Fails, l.InPasses, l.Passes)
}

const (
	// maxLines is how many lines Lines returns.
	maxLines = 5
	// minLineGap is how much the share of failing runs that ran a line must
	// differ from the share of passing runs for the line to be reported.
	minLineGap = 0.5
	// linesMaxRuns caps the runs Lines makes, and linesEnough is how many
	// failing and passing runs each it stops at.
	linesMaxRuns = 500
	linesEnough  = 20
	// linesMinFails and linesMinPasses are how many failing and passing runs
	// Lines needs before it compares them: one failing run says little about
	// which of its lines go with failing.
	linesMinFails  = 2
	linesMinPasses = 5
)

// Lines finds the lines of code that go with a flaky test failing. It reruns
// the test, one run per process so each run gets its own coverage profile,
// under cond for about share (with cond.Copies processes at a time), and compares the lines the failing runs ran
// with those the passing runs ran. Coverage covers the packages of the main
// module the test's package uses; test files are not covered.
//
// It returns nil when it saw too few failing or passing runs to compare, or no
// line differs by much. The Binaries builds the coverage binary, once.
func Lines(ctx context.Context, t Target, cond Condition, share time.Duration, bins *Binaries) ([]Line, error) {
	if bins == nil {
		return nil, errors.New("lines need Binaries")
	}
	pkg := t.Pkg
	if pkg == "" {
		pkg = "."
	}
	deadline := time.Now().Add(share)
	mod, err := modulePackages(ctx, t.Dir, pkg)
	if err != nil {
		return nil, err
	}
	bd := build{race: cond.Race, coverPkg: strings.Join(mod.paths, ",")}
	if cond.rewrites() { // run the code the test failed with, as far as coverage allows
		files, err := bins.rewriteFiles(ctx, t.Dir, pkg, cond, true)
		if err != nil {
			return nil, err
		}
		if bd.overlay, err = bins.overlayFile(files); err != nil {
			return nil, err
		}
	}
	bin, _, err := bins.get(ctx, t.Dir, pkg, bd)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "flakegate-lines-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	if cond.Stress {
		defer Stress(runtime.NumCPU())()
	}
	var fails, passes []map[string]bool // lines each run ran, by "file:line"
	batch := max(cond.Copies, 1)        // runs started together, as copies side by side
	for i := 0; i < linesMaxRuns && time.Now().Before(deadline); i += batch {
		if len(fails) >= linesEnough && len(passes) >= linesEnough {
			break
		}
		cmds := make([]*exec.Cmd, batch)
		profiles := make([]string, batch)
		runErrs := make([]error, batch)
		var wg sync.WaitGroup
		for j := range batch {
			profiles[j] = filepath.Join(tmp, fmt.Sprintf("run%d.out", i+j))
			args := []string{"-test.run=" + RunPattern([]string{t.Test}), "-test.count=1", "-test.coverprofile=" + profiles[j],
				"-test.timeout=" + max(2*share, time.Minute).String()}
			if cond.CPU > 0 {
				args = append(args, fmt.Sprintf("-test.cpu=%d", cond.CPU))
			}
			cmds[j] = exec.CommandContext(ctx, bin.path, args...)
			cmds[j].Dir = bin.pkgDir
			cmds[j].Env = cond.env()
			wg.Add(1)
			go func() {
				defer wg.Done()
				runErrs[j] = cmds[j].Run()
			}()
		}
		wg.Wait()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for j := range batch {
			ran, err := readProfile(profiles[j])
			if err != nil {
				continue // it crashed before writing coverage; nothing to compare
			}
			var exit *exec.ExitError
			switch {
			case runErrs[j] == nil:
				passes = append(passes, ran)
			case errors.As(runErrs[j], &exit):
				fails = append(fails, ran)
			default:
				return nil, runErrs[j]
			}
		}
	}
	if len(fails) < linesMinFails || len(passes) < linesMinPasses {
		return nil, nil
	}
	return mod.lines(compareRuns(fails, passes)), nil
}

// compareRuns returns the lines whose share of failing runs that ran them
// differs from their share of passing runs by at least minLineGap, most
// different first, with File holding the profile's import path form.
func compareRuns(fails, passes []map[string]bool) []Line {
	inFails, inPasses := map[string]int{}, map[string]int{}
	all := map[string]bool{}
	for _, run := range fails {
		for l := range run {
			inFails[l]++
			all[l] = true
		}
	}
	for _, run := range passes {
		for l := range run {
			inPasses[l]++
			all[l] = true
		}
	}
	var out []Line
	for key := range all {
		i := strings.LastIndex(key, ":")
		line, _, _ := strings.Cut(key[i+1:], ".") // "line.col"
		n, err := strconv.Atoi(line)
		if err != nil {
			continue
		}
		l := Line{File: key[:i], Line: n, Fails: len(fails), InFails: inFails[key], Passes: len(passes), InPasses: inPasses[key]}
		if gap(l) >= minLineGap {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if gi, gj := gap(out[i]), gap(out[j]); gi != gj {
			return gi > gj
		}
		// Of lines as different, those that run when it fails come first: they are on the failure's path.
		if fi, fj := out[i].FailShare() > out[i].PassShare(), out[j].FailShare() > out[j].PassShare(); fi != fj {
			return fi
		}
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	// Blocks on next lines that split the same way are one stretch of code;
	// keep the first. Blocks further apart are often different branches.
	var kept []Line
	for _, l := range out {
		dup := false
		for _, k := range kept {
			if k.File == l.File && k.InFails == l.InFails && k.InPasses == l.InPasses && abs(k.Line-l.Line) <= 1 {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, l)
		}
		if len(kept) == maxLines {
			break
		}
	}
	return kept
}

func gap(l Line) float64 {
	d := l.FailShare() - l.PassShare()
	if d < 0 {
		return -d
	}
	return d
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// readProfile returns the blocks of code a coverage profile shows ran, by
// "importpath/file.go:line.col", where they start. Two blocks can start on one
// line, such as an if's condition, which always runs, and its body, which
// may not, so the column tells them apart.
func readProfile(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ran := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// file.go:startLine.startCol,endLine.endCol numStmts count
		l := sc.Text()
		if strings.HasPrefix(l, "mode:") {
			continue
		}
		fields := strings.Fields(l)
		if len(fields) != 3 || fields[2] == "0" {
			continue
		}
		file, pos, ok := cutLast(fields[0], ":")
		if !ok {
			continue
		}
		start, _, _ := strings.Cut(pos, ",")
		ran[file+":"+start] = true
	}
	return ran, sc.Err()
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// modPkgs are the main module's packages a test uses.
type modPkgs struct {
	root  string            // the module's directory
	paths []string          // import paths
	dirs  map[string]string // import path -> directory
}

// modulePackages lists the packages of the main module that pkg and its tests import, pkg included.
func modulePackages(ctx context.Context, dir, pkg string) (modPkgs, error) {
	root, err := goCmd(ctx, dir, "list", "-m", "-f", "{{.Dir}}")
	if err != nil {
		return modPkgs{}, fmt.Errorf("finding the module: %v\n%s", err, root)
	}
	root, _, _ = strings.Cut(root, "\n") // a workspace lists several; the first is enough to name paths
	out, err := goCmd(ctx, dir, "list", "-deps", "-test", "-f", "{{if and .Module .Module.Main}}{{.ImportPath}}|{{.Dir}}{{end}}", pkg)
	if err != nil {
		return modPkgs{}, fmt.Errorf("listing the packages %s uses: %v\n%s", pkg, err, out)
	}
	m := modPkgs{root: root, dirs: map[string]string{}}
	for _, l := range strings.Split(out, "\n") {
		path, d, ok := strings.Cut(l, "|")
		// Test variants are listed as "p [p.test]", and the test main as "p.test".
		if !ok || strings.Contains(path, " ") || strings.HasSuffix(path, ".test") || m.dirs[path] != "" {
			continue
		}
		m.paths = append(m.paths, path)
		m.dirs[path] = d
	}
	if len(m.paths) == 0 {
		return modPkgs{}, fmt.Errorf("%s uses no package of the main module", pkg)
	}
	return m, nil
}

// lines turns the import path form of each line's file into a path from the
// module root, and fills in its source.
func (m modPkgs) lines(ls []Line) []Line {
	for i, l := range ls {
		path, base, _ := cutLast(l.File, "/")
		d, ok := m.dirs[path]
		if !ok {
			continue
		}
		full := filepath.Join(d, base)
		if rel, err := filepath.Rel(m.root, full); err == nil && !strings.HasPrefix(rel, "..") {
			ls[i].File = filepath.ToSlash(rel)
		}
		ls[i].Code = sourceLine(full, l.Line)
	}
	return ls
}

// sourceLine returns line n of the file at path, trimmed, or "" if it cannot be read.
func sourceLine(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for i := 1; sc.Scan(); i++ {
		if i == n {
			return strings.TrimSpace(sc.Text())
		}
	}
	return ""
}

// WorstCondition returns the condition r failed most often under, by share of
// runs, or false if it never failed. The race detector's condition is used
// only when nothing else failed: it reports a race once per process, so it is
// no help to tell runs apart.
func WorstCondition(r Result) (Condition, bool) {
	best, found, bestRate := Condition{}, false, -1.0
	for _, race := range []bool{false, true} {
		for _, t := range r.Tallies {
			if t.Race != race || t.Fails == 0 {
				continue
			}
			if rate := float64(t.Fails) / float64(t.Passes+t.Fails); rate > bestRate {
				best, found, bestRate = t.Condition, true, rate
			}
		}
		if found {
			return best, true
		}
	}
	return best, false
}
