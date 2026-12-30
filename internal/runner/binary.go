package runner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// Binaries builds each package's test binary once and reuses it, so a rerun
// starts the binary directly instead of paying for a go test call: checking
// the build cache, linking and starting the go command, about 0.4s a call.
// A test rerun in many short rounds, under several conditions, pays that
// every round.
//
// Create one with NewBinaries, pass it in Options or Budget, and Close it when
// done to remove the binaries.
type Binaries struct {
	mu        sync.Mutex
	dir       string // temp dir for the binaries; "" until first used
	test2json string // path of the test2json tool built there
	byKey     map[binaryKey]binary
	rewritten map[rewriteKey]rewriteResult // files each rewriting condition changes, by package
}

type binaryKey struct {
	dir, pkg string
	build
}

// build is how a test binary is built.
type build struct {
	overlay  string // go test -overlay file; "" for none
	race     bool   // build with -race
	coverPkg string // build with -cover -coverpkg=coverPkg; "" for no coverage
}

type binary struct {
	path   string // the test binary; "" if the package has no tests to build
	pkgDir string // the package's directory, where go test runs its binary
	err    error
}

// NewBinaries returns a Binaries with nothing built yet.
func NewBinaries() *Binaries {
	return &Binaries{byKey: map[binaryKey]binary{}, rewritten: map[rewriteKey]rewriteResult{}}
}

// Close removes the binaries.
func (b *Binaries) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dir == "" {
		return nil
	}
	err := os.RemoveAll(b.dir)
	b.dir, b.test2json, b.byKey, b.rewritten = "", "", map[binaryKey]binary{}, map[rewriteKey]rewriteResult{}
	return err
}

// get returns the test binary for pkg, built as bd says, building it on first use. A build that fails is remembered too, so
// a package that does not compile is not rebuilt every round.
func (b *Binaries) get(ctx context.Context, dir, pkg string, bd build) (binary, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.makeDir(); err != nil {
		return binary{}, "", err
	}
	if b.test2json == "" {
		path := filepath.Join(b.dir, "test2json")
		if out, err := goCmd(ctx, dir, "build", "-o", path, "cmd/test2json"); err != nil {
			return binary{}, "", fmt.Errorf("building test2json: %v\n%s", err, out)
		}
		b.test2json = path
	}

	key := binaryKey{dir, pkg, bd}
	if bin, ok := b.byKey[key]; ok {
		return bin, b.test2json, bin.err
	}
	var bin binary
	out, err := goCmd(ctx, dir, "list", "-f", "{{.Dir}}", pkg)
	if err != nil {
		bin.err = fmt.Errorf("go list %s: %v\n%s", pkg, err, out)
	} else {
		bin.pkgDir = strings.TrimSpace(out)
		bin.path = filepath.Join(b.dir, fmt.Sprintf("pkg%d.test", len(b.byKey)))
		args := []string{"test", "-c", "-o", bin.path}
		if bd.race {
			args = append(args, "-race")
		}
		if bd.overlay != "" {
			args = append(args, "-overlay="+bd.overlay)
		}
		if bd.coverPkg != "" {
			args = append(args, "-cover", "-coverpkg="+bd.coverPkg)
		}
		if out, err := goCmd(ctx, dir, append(args, pkg)...); err != nil {
			bin.err = fmt.Errorf("go test failed before running any test: building %s: %v\n%s", pkg, err, out)
		} else if _, err := os.Stat(bin.path); err != nil {
			bin.err = fmt.Errorf("go test failed before running any test: %s has no test files", pkg)
		}
	}
	if ctx.Err() == nil { // a cancelled build says nothing about the package
		b.byKey[key] = bin
	}
	return bin, b.test2json, bin.err
}

// makeDir creates the temp dir for the binaries, once. b.mu must be held.
func (b *Binaries) makeDir() error {
	if b.dir != "" {
		return nil
	}
	d, err := os.MkdirTemp("", "flakegate-bin-")
	if err != nil {
		return err
	}
	b.dir = d
	return nil
}

// goCmd runs the go command in dir and returns its combined output.
func goCmd(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// binaryArgs are the test binary's flags matching go test's for opts: go test
// passes -run as -test.run and so on, and sets a 10 minute timeout by default.
func binaryArgs(opts Options) []string {
	args := []string{
		"-test.v=test2json",
		"-test.run=" + RunPattern(opts.Tests),
		fmt.Sprintf("-test.count=%d", opts.Count),
		"-test.shuffle=on",
	}
	if opts.Condition.CPU > 0 {
		args = append(args, fmt.Sprintf("-test.cpu=%d", opts.Condition.CPU))
	}
	timeout := "10m0s"
	if opts.Timeout > 0 {
		timeout = opts.Timeout.String()
	}
	return append(args, "-test.timeout="+timeout)
}
