package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Some conditions change the code a test runs to bring out flakiness, such as
// cutting the waits in its test files short. The change goes through go test
// -overlay, which compiles a rewritten copy in place of a file, so the user's
// files are never touched. Edits only insert text within a line, so line
// numbers in failures still match the user's files.

// rewrites reports whether c changes the code the test runs.
func (c Condition) rewrites() bool { return c.Waits > 1 || c.Shake }

// edit inserts text at a byte offset in a file.
type edit struct {
	off  int
	text string
}

// applyEdits returns src with the edits made.
func applyEdits(src []byte, edits []edit) []byte {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].off < edits[j].off })
	var b strings.Builder
	last := 0
	for _, e := range edits {
		b.Write(src[last:e.off])
		b.WriteString(e.text)
		last = e.off
	}
	b.Write(src[last:])
	return []byte(b.String())
}

// listedPkg is what go list says about a package's files.
type listedPkg struct {
	Dir, Name                          string
	GoFiles, TestGoFiles, XTestGoFiles []string
}

// rewrite returns, for the overlay, the files of pkg that condition c
// changes, each mapped to its rewritten copy, plus the helper files the
// copies call. It returns none when c changes nothing in pkg, for example
// when its test files have no waits to cut. Worked out once per package and
// condition.
func (b *Binaries) rewrite(ctx context.Context, dir, pkg string, c Condition) (map[string]string, error) {
	return b.rewriteFiles(ctx, dir, pkg, c, false)
}

// rewriteFiles is rewrite, and with testOnly it leaves the package's own
// files alone and rewrites only its test files. A coverage build needs that:
// go test -cover reads the package's own files from disk, not the overlay
// (as of Go 1.26), so it would compile the original code and miss the helpers.
func (b *Binaries) rewriteFiles(ctx context.Context, dir, pkg string, c Condition, testOnly bool) (map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := rewriteKey{dir, pkg, c.Waits, c.Shake, testOnly}
	if r, ok := b.rewritten[key]; ok {
		return r.files, r.err
	}
	files, err := b.newRewrite(ctx, dir, pkg, c, testOnly)
	if ctx.Err() == nil { // a cancelled go list says nothing about the package
		b.rewritten[key] = rewriteResult{files, err}
	}
	return files, err
}

type rewriteKey struct {
	dir, pkg string
	waits    int
	shake    bool
	testOnly bool
}

type rewriteResult struct {
	files map[string]string
	err   error
}

func (b *Binaries) newRewrite(ctx context.Context, dir, pkg string, c Condition, testOnly bool) (map[string]string, error) {
	if err := b.makeDir(); err != nil {
		return nil, err
	}
	out, err := goCmd(ctx, dir, "list", "-json=Dir,Name,GoFiles,TestGoFiles,XTestGoFiles", pkg)
	if err != nil {
		return nil, fmt.Errorf("go list %s: %v\n%s", pkg, err, out)
	}
	var p listedPkg
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return nil, fmt.Errorf("go list %s: %v", pkg, err)
	}
	files := map[string]string{}
	helpers := map[string]bool{} // package names that need the helpers
	nonTest := false             // a file of the package itself, not its tests, was rewritten
	groups := []struct {
		names []string
		pkg   string
		test  bool
	}{{p.TestGoFiles, p.Name, true}, {p.XTestGoFiles, p.Name + "_test", true}}
	if c.Shake && !testOnly { // the timing between goroutines is mostly in the code under test
		groups = append(groups, struct {
			names []string
			pkg   string
			test  bool
		}{p.GoFiles, p.Name, false})
	}
	for _, group := range groups {
		for _, name := range group.names {
			path := filepath.Join(p.Dir, name)
			src, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			var edits []edit
			if c.Waits > 1 && group.test { // the test's waits, not the code's own timeouts
				edits = append(edits, waitEdits(fset, f)...)
			}
			if c.Shake {
				edits = append(edits, shakeEdits(fset, f)...)
			}
			if len(edits) == 0 {
				continue
			}
			copyPath, err := b.writeFile(name, applyEdits(src, edits))
			if err != nil {
				return nil, err
			}
			files[path] = copyPath
			helpers[group.pkg] = true
			nonTest = nonTest || !group.test
		}
	}
	for name := range helpers {
		copyPath, err := b.writeFile("helpers.go", []byte(helperFile(name, c)))
		if err != nil {
			return nil, err
		}
		files[filepath.Join(p.Dir, helperName(name, nonTest))] = copyPath
	}
	return files, nil
}

// helperName names the helper file of package name. An external test package
// (name_test) needs its own, in a _test.go file like its other files. The
// package's own helper is a _test.go file unless a file of the package itself
// calls it.
func helperName(name string, nonTest bool) string {
	switch {
	case strings.HasSuffix(name, "_test"):
		return "zz_flakegate_" + strings.TrimSuffix(name, "_test") + "_x_test.go"
	case nonTest:
		return "zz_flakegate_" + name + ".go"
	}
	return "zz_flakegate_" + name + "_test.go"
}

// helperFile is the Go file, in package name, that defines the functions the
// rewritten files call. Its imports are renamed so they cannot clash with the
// package's own names.
func helperFile(name string, c Condition) string {
	var b strings.Builder
	b.WriteString("// Code generated by flakegate to bring out flaky tests. DO NOT EDIT.\n\npackage " + name + "\n\n")
	b.WriteString("import (\n\tflakegatetime \"time\"\n")
	if c.Shake {
		b.WriteString("\tflakegaterand \"math/rand/v2\"\n\tflakegateruntime \"runtime\"\n")
	}
	b.WriteString(")\n\nvar _ = flakegatetime.Second\n")
	if c.Waits > 1 {
		fmt.Fprintf(&b, "\n// %s cuts a wait in a test to 1/%d of its time.\n", waitFunc, c.Waits)
		fmt.Fprintf(&b, "func %s(d flakegatetime.Duration) flakegatetime.Duration { return d / %d }\n", waitFunc, c.Waits)
	}
	if c.Shake {
		fmt.Fprintf(&b, "\n// %s varies the timing where goroutines meet: one call in 5 yields the\n", shakeFunc)
		b.WriteString("// CPU to other goroutines, and one in 50 sleeps up to a millisecond.\n")
		fmt.Fprintf(&b, "func %s() {\n", shakeFunc)
		b.WriteString("\tswitch n := flakegaterand.IntN(100); {\n\tcase n < 2:\n")
		b.WriteString("\t\tflakegatetime.Sleep(flakegatetime.Duration(flakegaterand.IntN(1000)) * flakegatetime.Microsecond)\n")
		b.WriteString("\tcase n < 22:\n\t\tflakegateruntime.Gosched()\n\t}\n}\n")
	}
	return b.String()
}

// writeFile writes content into the binaries' temp dir, named by its hash so
// the same content is written once, and returns its path.
func (b *Binaries) writeFile(name string, content []byte) (string, error) {
	sum := sha256.Sum256(content)
	path := filepath.Join(b.dir, "rewrite-"+hex.EncodeToString(sum[:8])+"-"+name)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	return path, os.WriteFile(path, content, 0o644)
}

// overlayFile writes a go test -overlay file that replaces the given files,
// and returns its path. The same files give the same path, so a binary built
// with it is reused.
func (b *Binaries) overlayFile(replace map[string]string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.makeDir(); err != nil {
		return "", err
	}
	data, err := json.Marshal(map[string]map[string]string{"Replace": replace}) // map keys are sorted
	if err != nil {
		return "", err
	}
	return b.writeFile("overlay.json", data)
}

// importName returns the name file f uses for the package with the given
// import path, or "" if it does not import it (or imports it as _ or .).
func importName(f *ast.File, path string) string {
	for _, s := range f.Imports {
		p, err := strconv.Unquote(s.Path.Value)
		if err != nil || p != path {
			continue
		}
		if s.Name != nil {
			if s.Name.Name == "_" || s.Name.Name == "." {
				return ""
			}
			return s.Name.Name
		}
		return path[strings.LastIndex(path, "/")+1:]
	}
	return ""
}

// pkgCall returns the package name and function of a call such as
// time.Sleep(d), or "" if it is not a call of a package-level function.
func pkgCall(call *ast.CallExpr) (pkg, fn string) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", ""
	}
	return id.Name, sel.Sel.Name
}
