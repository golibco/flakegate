// Package changes finds the Go tests affected by a branch's changes.
//
// It does not read the diff as text. It parses the changed _test.go files and
// picks every test whose body changed, plus every test that uses (directly or
// through other helpers) a changed helper function, test table or fixture
// variable in the same package.
package changes

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Test is one test picked for rerunning.
type Test struct {
	Pkg    string // package path relative to the repo root, e.g. "./pkg/orders"
	Name   string // e.g. "TestFoo"
	Reason string // "changed", or "uses changed <name>"
}

// lineRange is an inclusive range of line numbers in the new version of a file.
type lineRange struct{ start, end int }

// Find returns the repo root and the tests affected by changes since the merge
// base of base and HEAD, including uncommitted and untracked test files.
// dir is any directory inside the repo.
func Find(ctx context.Context, dir, base string) (root string, tests []Test, err error) {
	root, err = git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, err
	}
	mergeBase, err := git(ctx, root, "merge-base", base, "HEAD")
	if err != nil {
		return "", nil, err
	}
	diff, err := git(ctx, root, "-c", "core.quotePath=false", "diff", "-U0",
		"--no-color", "--no-ext-diff", "--find-renames", mergeBase, "--", "*_test.go")
	if err != nil {
		return "", nil, err
	}
	changed := parseDiff(diff)

	untracked, err := git(ctx, root, "-c", "core.quotePath=false", "ls-files",
		"--others", "--exclude-standard", "--", "*_test.go")
	if err != nil {
		return "", nil, err
	}
	for _, f := range strings.Split(untracked, "\n") {
		if f != "" {
			changed[f] = []lineRange{{1, math.MaxInt}}
		}
	}

	// Group changed files by directory; skip directories the go tool ignores.
	byDir := map[string]map[string][]lineRange{}
	for file, ranges := range changed {
		d := filepath.Dir(filepath.FromSlash(file))
		if ignoredDir(d) {
			continue
		}
		if byDir[d] == nil {
			byDir[d] = map[string][]lineRange{}
		}
		byDir[d][filepath.Base(file)] = ranges
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	for _, d := range dirs {
		found, err := testsInDir(filepath.Join(root, d), byDir[d])
		if err != nil {
			return "", nil, err
		}
		pkg := "."
		if d != "." {
			pkg = "./" + filepath.ToSlash(d)
		}
		for _, t := range found {
			t.Pkg = pkg
			tests = append(tests, t)
		}
	}
	return root, tests, nil
}

var hunkRE = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

// parseDiff returns the changed line ranges, in the new version, of each file
// in a `git diff -U0` output. Paths are relative to the repo root.
func parseDiff(diff string) map[string][]lineRange {
	out := map[string][]lineRange{}
	var file string
	inHeader := false
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHeader, file = true, ""
		case inHeader && strings.HasPrefix(line, "+++ "):
			p := strings.TrimPrefix(line, "+++ ")
			if p == "/dev/null" { // file deleted
				file = ""
			} else {
				file = strings.TrimPrefix(p, "b/")
			}
		case strings.HasPrefix(line, "@@ "):
			inHeader = false
			m := hunkRE.FindStringSubmatch(line)
			if m == nil || file == "" {
				continue
			}
			start, _ := strconv.Atoi(m[1])
			count := 1
			if m[2] != "" {
				count, _ = strconv.Atoi(m[2])
			}
			if count == 0 {
				// Lines were only deleted, just after line `start`: count that line as touched.
				out[file] = append(out[file], lineRange{start, start})
			} else {
				out[file] = append(out[file], lineRange{start, start + count - 1})
			}
		}
	}
	return out
}

// decl is a top-level function, variable, constant or type in a test file.
type decl struct {
	name       string
	file       string
	start, end int
	isTest     bool
	refs       []string // identifiers used inside it
}

// testsInDir parses every _test.go file in dir that would be built, and returns
// the tests affected by the changed lines, in source order.
func testsInDir(dir string, changed map[string][]lineRange) ([]Test, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var decls []decl
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		if ok, err := build.Default.MatchFile(dir, name); err != nil || !ok {
			continue // excluded by build constraints, so go test would not run it
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		decls = append(decls, declsIn(fset, name, f)...)
	}

	// cause maps each affected name to the changed declaration it traces back to.
	cause := map[string]string{}
	for _, d := range decls {
		if overlaps(d, changed[d.file]) {
			cause[d.name] = d.name
		}
	}
	// Spread to everything that uses an affected name, until nothing new is added.
	for grew := true; grew; {
		grew = false
		for _, d := range decls {
			if _, done := cause[d.name]; done {
				continue
			}
			for _, r := range d.refs {
				if c, ok := cause[r]; ok && r != d.name {
					cause[d.name] = c
					grew = true
					break
				}
			}
		}
	}

	var tests []Test
	seen := map[string]bool{}
	for _, d := range decls {
		c, ok := cause[d.name]
		if !d.isTest || !ok || seen[d.name] {
			continue
		}
		seen[d.name] = true
		reason := "changed"
		if c != d.name {
			reason = "uses changed " + c
		}
		tests = append(tests, Test{Name: d.name, Reason: reason})
	}
	return tests, nil
}

func declsIn(fset *token.FileSet, file string, f *ast.File) []decl {
	var out []decl
	add := func(name string, node ast.Node, isTest bool) {
		out = append(out, decl{
			name:   name,
			file:   file,
			start:  fset.Position(node.Pos()).Line,
			end:    fset.Position(node.End()).Line,
			isTest: isTest,
			refs:   identsIn(node),
		})
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil {
				continue // methods are not tracked yet
			}
			add(d.Name.Name, d, isTestFunc(d))
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					for _, n := range s.Names {
						add(n.Name, s, false)
					}
				case *ast.TypeSpec:
					add(s.Name.Name, s, false)
				}
			}
		}
	}
	return out
}

// identsIn lists the distinct identifiers used in node, sorted. Shadowed local
// names may match a top-level name; that only makes the pick more cautious.
func identsIn(node ast.Node) []string {
	set := map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			set[id.Name] = true
		}
		return true
	})
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// isTestFunc reports whether f is a test go test would run: func TestXxx(t *testing.T).
func isTestFunc(f *ast.FuncDecl) bool {
	name := f.Name.Name
	if f.Recv != nil || !strings.HasPrefix(name, "Test") || name == "TestMain" {
		return false
	}
	if f.Type.Params == nil || len(f.Type.Params.List) != 1 {
		return false
	}
	if rest := name[len("Test"):]; rest != "" {
		r, _ := utf8.DecodeRuneInString(rest)
		if unicode.IsLower(r) {
			return false // e.g. "Testify" is not a test
		}
	}
	return true
}

func overlaps(d decl, ranges []lineRange) bool {
	for _, r := range ranges {
		if r.start <= d.end && d.start <= r.end {
			return true
		}
	}
	return false
}

// ignoredDir reports whether the go tool skips dir: testdata, or a name starting with "." or "_".
func ignoredDir(dir string) bool {
	for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
		if part == "testdata" || (part != "." && (strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_"))) {
			return true
		}
	}
	return false
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
