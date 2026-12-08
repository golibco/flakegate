package basecheck

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golibco/flakegate/internal/runner"
)

func TestJudge(t *testing.T) {
	res := func(passes, fails int) runner.Result { return runner.Result{Passes: passes, Fails: fails} }
	for _, c := range []struct {
		name         string
		branch, base runner.Result
		want         Kind
	}{
		{"never failed on base", res(990, 10), res(1000, 0), NotOnBase},
		{"same rate on base", res(990, 10), res(988, 12), Already},
		{"fails every run on both", res(0, 3), res(0, 3), Already},
		{"much worse than base", res(500, 500), res(990, 10), Worse},
		{"a little worse is not clearly worse", res(985, 15), res(990, 10), Already},
	} {
		if got := judge(c.branch, c.base); got != c.want {
			t.Errorf("%s: judge = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestOutcomeBlames(t *testing.T) {
	for k, want := range map[Kind]bool{NewTest: true, NotOnBase: true, Worse: true, Already: false, Unchecked: true} {
		if got := (Outcome{Kind: k}).Blames(); got != want {
			t.Errorf("Kind %v: Blames = %v, want %v", k, got, want)
		}
	}
}

// TestCheckInRepo makes a repo whose main has TestOld failing and TestFixed
// passing, then a branch that breaks TestFixed and adds TestNew and a new
// package, and checks what base shows for each.
func TestCheckInRepo(t *testing.T) {
	repo := newRepo(t, map[string]string{
		"go.mod": "module example.com/demo\n\ngo 1.26\n",
		"a/a_test.go": `package a

import "testing"

func TestOld(t *testing.T)   { t.Fatal("broken on main too") }
func TestFixed(t *testing.T) {}
`,
	})
	gitT(t, repo, "checkout", "-q", "-b", "branch")
	write(t, repo, "a/a_test.go", `package a

import "testing"

func TestOld(t *testing.T)   { t.Fatal("broken on main too") }
func TestFixed(t *testing.T) { t.Fatal("broken by the branch") }
func TestNew(t *testing.T)   { t.Fatal("new") }
`)
	write(t, repo, "b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { t.Fatal(\"new package\") }\n")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "branch")

	ctx := context.Background()
	wt, err := Open(ctx, repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	bins := runner.NewBinaries()
	defer bins.Close()

	failing := func(pkg, name string) runner.Result {
		return runner.Result{Pkg: pkg, Name: name, Fails: 3, Tallies: []runner.Tally{{Condition: runner.Condition{CPU: 1}, Fails: 3}}}
	}
	for _, c := range []struct {
		r    runner.Result
		want Kind
	}{
		{failing("./a", "TestOld"), Already},
		{failing("./a", "TestFixed"), NotOnBase},
		{failing("./a", "TestNew"), NewTest},
		{failing("./b", "TestB"), NewTest},
	} {
		o := wt.Check(ctx, c.r, 20*time.Second, bins)
		if o.Kind != c.want {
			t.Errorf("%s: %v (%s), want %v", c.r.Name, o.Kind, o, c.want)
		}
	}
	if o := wt.Check(ctx, failing("./a", "TestOld"), 20*time.Second, bins); !strings.Contains(o.String(), "fails as often on base "+wt.Commit+" (3/3)") {
		t.Errorf("TestOld: %q, want it to say it fails as often on base", o)
	}

	if err := wt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt.root); !os.IsNotExist(err) {
		t.Errorf("worktree %s still there after Close", wt.root)
	}
	if out := gitT(t, repo, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Errorf("git still lists other worktrees:\n%s", out)
	}
}

// newRepo makes a git repo with files committed on main.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	repo := t.TempDir()
	gitT(t, repo, "init", "-q", "-b", "main")
	for path, content := range files {
		write(t, repo, path, content)
	}
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "main")
	return repo
}

func write(t *testing.T, repo, path, content string) {
	t.Helper()
	full := filepath.Join(repo, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
