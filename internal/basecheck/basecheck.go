// Package basecheck reruns failing tests on the base commit, to tell whether
// a branch made a test flaky or it already was.
//
// A test that fails on a branch is not always the branch's fault: it may have
// been flaky on the base branch for months. Blaming every pull request that
// touches it teaches people to ignore the check. So each test that failed is
// rerun on the merge base, in a separate git worktree, under the conditions it
// failed under, and the two failure rates are compared.
package basecheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/golibco/flakegate/internal/diagnose"
	"github.com/golibco/flakegate/internal/runner"
)

// Worktree is a checkout of the base commit, next to the branch's.
type Worktree struct {
	Commit string // short hash of the merge base
	dir    string // module directory inside the worktree: where go test runs
	root   string // the worktree's root
	repo   string // the branch's repository root, which owns the worktree
}

// Open checks out the merge base of base and HEAD into a temporary worktree.
// dir is the module directory on the branch; the same directory is used in the
// worktree. Close removes the worktree.
func Open(ctx context.Context, dir, base string) (*Worktree, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	repo, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(repo, dir)
	if err != nil {
		return nil, err
	}
	commit, err := git(ctx, repo, "merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	short, err := git(ctx, repo, "rev-parse", "--short", commit)
	if err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp("", "flakegate-base-")
	if err != nil {
		return nil, err
	}
	if _, err := git(ctx, repo, "worktree", "add", "--detach", "--quiet", root, commit); err != nil {
		os.RemoveAll(root)
		return nil, err
	}
	return &Worktree{Commit: short, dir: filepath.Join(root, rel), root: root, repo: repo}, nil
}

// Close removes the worktree and git's record of it.
func (w *Worktree) Close() error {
	// Not the caller's context: a cancelled run must still clean up.
	ctx := context.Background()
	_, err := git(ctx, w.repo, "worktree", "remove", "--force", w.root)
	if rmErr := os.RemoveAll(w.root); err == nil {
		err = rmErr
	}
	git(ctx, w.repo, "worktree", "prune")
	return err
}

// Kind is what the base commit shows about a failing test.
type Kind int

const (
	NewTest   Kind = iota // the test does not exist on base: the branch added it
	NotOnBase             // it never failed on base in as many runs
	Worse                 // it fails on base too, but clearly less often
	Already               // it fails on base about as often: the branch did not cause it
	Unchecked             // it could not be run on base, e.g. base does not build
)

// Outcome is the result of rerunning one failing test on base.
type Outcome struct {
	Kind   Kind
	Commit string        // short hash of the base commit
	Base   runner.Result // the runs on base; empty for NewTest and some Unchecked
	Err    string        // why it could not be checked, for Unchecked
}

// Blames reports whether the branch is to blame for the failures: every
// outcome except Already. A test that could not be checked on base is
// blamed, since nothing shows the failures came from before the branch.
func (o Outcome) Blames() bool { return o.Kind != Already }

// String says what base shows, e.g. "never failed on base abc1234 (0/200)".
func (o Outcome) String() string {
	runs := fmt.Sprintf("%d/%d", o.Base.Fails, o.Base.Runs())
	switch o.Kind {
	case NewTest:
		return "new test, not on base " + o.Commit
	case NotOnBase:
		return "never failed on base " + o.Commit + " (" + runs + ")"
	case Worse:
		return "fails more than on base " + o.Commit + " (" + runs + ")"
	case Already:
		return "fails as often on base " + o.Commit + " (" + runs + "), so not caused by this change"
	}
	msg, _, _ := strings.Cut(o.Err, "\n")
	return "could not check it on base " + o.Commit + ": " + msg
}

// Check reruns the failing test r on base, spending at most share, and says
// whether the branch made it fail. It uses the conditions r was run under, up
// to as many runs as r had, so the two failure rates are comparable.
func (w *Worktree) Check(ctx context.Context, r runner.Result, share time.Duration, bins *runner.Binaries) Outcome {
	out := Outcome{Commit: w.Commit}
	pkg := r.Pkg
	if pkg == "" {
		pkg = "."
	}
	if _, err := os.Stat(filepath.Join(w.dir, pkg)); errors.Is(err, os.ErrNotExist) {
		out.Kind = NewTest // the whole package is new
		return out
	}
	missing, err := runner.Missing(ctx, w.dir, pkg, []string{r.Name})
	if err != nil {
		out.Kind, out.Err = Unchecked, err.Error()
		return out
	}
	if len(missing) > 0 {
		out.Kind = NewTest
		return out
	}

	var conds []runner.Condition
	for _, t := range r.Tallies {
		conds = append(conds, t.Condition)
	}
	rs, err := runner.RunBudget(ctx, []runner.Target{{Dir: w.dir, Pkg: pkg, Test: r.Name}}, runner.Budget{
		Total: share, MaxRuns: max(r.Runs(), 1), Conditions: conds, Binaries: bins,
	})
	if len(rs) > 0 {
		out.Base = rs[0]
	}
	switch {
	case err != nil:
		out.Kind, out.Err = Unchecked, err.Error()
	case out.Base.Err != "":
		out.Kind, out.Err = Unchecked, out.Base.Err
	case out.Base.Runs() == 0:
		out.Kind, out.Err = Unchecked, "it skipped itself every run"
	default:
		out.Kind = judge(r, out.Base)
	}
	return out
}

// judge compares a test's runs on the branch with its runs on base.
func judge(branch, base runner.Result) Kind {
	if base.Fails == 0 {
		return NotOnBase
	}
	if diagnose.Worse(
		runner.Tally{Passes: branch.Passes, Fails: branch.Fails},
		runner.Tally{Passes: base.Passes, Fails: base.Fails},
	) {
		return Worse
	}
	return Already
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v\n%s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
