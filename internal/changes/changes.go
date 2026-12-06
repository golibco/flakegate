// Package changes finds the Go tests affected by a branch's changes.
//
// It does not read the diff as text. It type-checks the module and builds a
// graph of which declarations use which: functions, methods, variables,
// constants and types, in test and non-test files, across packages. A change
// to any declaration marks every test that reaches it, directly or through
// other code, including calls through an interface the changed type implements.
package changes

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"math"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/packages"
)

// Test is one test picked for rerunning.
type Test struct {
	Pkg    string // package path relative to the directory given to Find, e.g. "./orders"
	Name   string // e.g. "TestFoo"
	Reason string // "changed", or "uses changed <pkg.Name>"
}

// lineRange is an inclusive range of line numbers in the new version of a file.
type lineRange struct{ start, end int }

// Find returns the tests affected by changes since the merge base of base and
// HEAD, including uncommitted edits and untracked .go files. dir must be inside
// a Go module; the module's packages under dir are analyzed, and Test.Pkg is
// relative to dir.
func Find(ctx context.Context, dir, base string) ([]Test, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// Resolve symlinks so paths from git and from go list agree (e.g. /var vs /private/var on macOS).
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	root, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	mergeBase, err := git(ctx, root, "merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	diff, err := git(ctx, root, "-c", "core.quotePath=false", "diff", "-U0",
		"--no-color", "--no-ext-diff", "--find-renames", mergeBase, "--", "*.go")
	if err != nil {
		return nil, err
	}
	untracked, err := git(ctx, root, "-c", "core.quotePath=false", "ls-files",
		"--others", "--exclude-standard", "--", "*.go")
	if err != nil {
		return nil, err
	}

	changed := map[string][]lineRange{} // absolute path -> ranges
	for file, ranges := range parseDiff(diff) {
		changed[filepath.Join(root, filepath.FromSlash(file))] = ranges
	}
	for _, f := range strings.Split(untracked, "\n") {
		if f != "" {
			changed[filepath.Join(root, filepath.FromSlash(f))] = []lineRange{{1, math.MaxInt}}
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}

	cfg := &packages.Config{
		Context: ctx,
		Dir:     dir,
		Fset:    token.NewFileSet(),
		Tests:   true,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports |
			packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("loading packages: %w", err)
	}
	g := buildGraph(cfg.Fset, pkgs)

	var tests []Test
	for _, a := range g.affectedTests(changed) {
		rel, err := filepath.Rel(dir, a.test.dir)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		pkg := "."
		if rel != "." {
			pkg = "./" + filepath.ToSlash(rel)
		}
		reason := "changed"
		if a.cause != a.test {
			reason = "uses changed " + a.cause.name
		}
		tests = append(tests, Test{Pkg: pkg, Name: a.test.ident, Reason: reason})
	}
	return tests, nil
}

// node is one top-level declaration: a function, method, or one var, const or type spec.
type node struct {
	key        string // file:offset, shared by every package variant that parses the file
	name       string // display name, e.g. "orders.Order.Total"
	ident      string // bare name, e.g. "Total"
	file       string
	dir        string
	start, end int // lines
	startOff   int
	endOff     int
	isTest     bool
	uses       map[*node]bool
}

type graph struct {
	fset  *token.FileSet
	nodes map[string]*node
	spans map[string][]*node // file -> nodes sorted by startOff
}

// buildGraph records every top-level declaration in pkgs and the declarations each one uses.
func buildGraph(fset *token.FileSet, pkgs []*packages.Package) *graph {
	g := &graph{fset: fset, nodes: map[string]*node{}, spans: map[string][]*node{}}

	// Pass 1: nodes. With Tests: true a package is loaded up to three times
	// (p, p [p.test], p_test); nodes are keyed by position so the copies merge.
	type pending struct {
		n    *node
		body ast.Node
		info *types.Info
	}
	var work []pending
	for _, p := range pkgs {
		if p.TypesInfo == nil {
			continue
		}
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					name, ident := p.Name+"."+d.Name.Name, d.Name.Name
					if d.Recv != nil && len(d.Recv.List) > 0 {
						name = p.Name + "." + recvTypeName(d.Recv.List[0].Type) + "." + d.Name.Name
					}
					n := g.add(d, name, ident)
					n.isTest = strings.HasSuffix(n.file, "_test.go") && isTestFunc(d)
					// Skip the receiver: using a type's fields, not merely having it
					// as receiver, is what ties a method to a change in the type.
					var body ast.Node = d.Type
					work = append(work, pending{n, body, p.TypesInfo})
					if d.Body != nil {
						work = append(work, pending{n, d.Body, p.TypesInfo})
					}
				case *ast.GenDecl:
					if d.Tok == token.IMPORT {
						continue
					}
					for _, spec := range d.Specs {
						switch s := spec.(type) {
						case *ast.ValueSpec:
							names := make([]string, len(s.Names))
							for i, id := range s.Names {
								names[i] = id.Name
							}
							n := g.add(s, p.Name+"."+strings.Join(names, ", "), names[0])
							work = append(work, pending{n, s, p.TypesInfo})
						case *ast.TypeSpec:
							n := g.add(s, p.Name+"."+s.Name.Name, s.Name.Name)
							work = append(work, pending{n, s, p.TypesInfo})
						}
					}
				}
			}
		}
	}
	for _, list := range g.spans {
		sort.Slice(list, func(i, j int) bool { return list[i].startOff < list[j].startOff })
	}

	// Pass 2: edges from every identifier to the declaration of what it refers to.
	for _, w := range work {
		ast.Inspect(w.body, func(x ast.Node) bool {
			id, ok := x.(*ast.Ident)
			if !ok {
				return true
			}
			if obj := w.info.Uses[id]; obj != nil {
				if t := g.at(obj.Pos()); t != nil && t != w.n {
					w.n.uses[t] = true
				}
			}
			return true
		})
	}

	// Pass 3: a call through an interface method resolves to the interface's
	// declaration. Link each interface to the matching methods of every module
	// type that implements it, so changing a concrete method reaches those callers.
	var ifaces, concrete []*types.TypeName
	seen := map[types.Object]bool{}
	for _, p := range pkgs {
		if p.TypesInfo == nil {
			continue
		}
		for _, obj := range p.TypesInfo.Defs {
			tn, ok := obj.(*types.TypeName)
			if !ok || seen[tn] || g.at(tn.Pos()) == nil || tn.Parent() != tn.Pkg().Scope() {
				continue
			}
			seen[tn] = true
			if it, ok := tn.Type().Underlying().(*types.Interface); ok {
				if it.NumMethods() > 0 {
					ifaces = append(ifaces, tn)
				}
			} else if _, ok := tn.Type().(*types.Named); ok {
				concrete = append(concrete, tn)
			}
		}
	}
	for _, i := range ifaces {
		it := i.Type().Underlying().(*types.Interface)
		in := g.at(i.Pos())
		for _, c := range concrete {
			ptr := types.NewPointer(c.Type())
			if !types.Implements(c.Type(), it) && !types.Implements(ptr, it) {
				continue
			}
			for k := 0; k < it.NumMethods(); k++ {
				m := it.Method(k)
				obj, _, _ := types.LookupFieldOrMethod(ptr, true, m.Pkg(), m.Name())
				if obj == nil {
					continue
				}
				if t := g.at(obj.Pos()); t != nil && t != in {
					in.uses[t] = true
				}
			}
		}
	}
	return g
}

func (g *graph) add(decl ast.Node, name, ident string) *node {
	start, end := g.fset.Position(decl.Pos()), g.fset.Position(decl.End())
	key := fmt.Sprintf("%s:%d", start.Filename, start.Offset)
	if n, ok := g.nodes[key]; ok {
		return n
	}
	n := &node{
		key: key, name: name, ident: ident,
		file: start.Filename, dir: filepath.Dir(start.Filename),
		start: start.Line, end: end.Line,
		startOff: start.Offset, endOff: end.Offset,
		uses: map[*node]bool{},
	}
	g.nodes[key] = n
	g.spans[n.file] = append(g.spans[n.file], n)
	return n
}

// at returns the declaration whose source contains pos, or nil (e.g. for the standard library).
func (g *graph) at(pos token.Pos) *node {
	if !pos.IsValid() {
		return nil
	}
	p := g.fset.Position(pos)
	list := g.spans[p.Filename]
	i := sort.Search(len(list), func(i int) bool { return list[i].startOff > p.Offset }) - 1
	if i >= 0 && p.Offset < list[i].endOff {
		return list[i]
	}
	return nil
}

type affected struct{ test, cause *node }

// affectedTests walks back from the changed declarations to every test that uses
// them, and returns those tests in file and line order with the change each reaches.
func (g *graph) affectedTests(changed map[string][]lineRange) []affected {
	users := map[*node][]*node{}
	for _, n := range g.nodes {
		for t := range n.uses {
			users[t] = append(users[t], n)
		}
	}
	for _, list := range users {
		sortNodes(list)
	}

	var queue []*node
	cause := map[*node]*node{}
	for file, ranges := range changed {
		for _, n := range g.spans[file] {
			for _, r := range ranges {
				if r.start <= n.end && n.start <= r.end {
					cause[n] = n
					queue = append(queue, n)
					break
				}
			}
		}
	}
	sortNodes(queue)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, u := range users[n] {
			if _, ok := cause[u]; !ok {
				cause[u] = cause[n]
				queue = append(queue, u)
			}
		}
	}

	var out []affected
	for n, c := range cause {
		if n.isTest {
			out = append(out, affected{n, c})
		}
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i].test, out[j].test) })
	return out
}

func sortNodes(list []*node) { sort.Slice(list, func(i, j int) bool { return less(list[i], list[j]) }) }

func less(a, b *node) bool {
	if a.dir != b.dir {
		return a.dir < b.dir
	}
	if a.file != b.file {
		return a.file < b.file
	}
	return a.startOff < b.startOff
}

func recvTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvTypeName(t.X)
	case *ast.IndexExpr: // generic receiver T[K]
		return recvTypeName(t.X)
	case *ast.IndexListExpr: // T[K, V]
		return recvTypeName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "?"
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
