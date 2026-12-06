package changes

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseDiff(t *testing.T) {
	diff := `diff --git a/pkg/a_test.go b/pkg/a_test.go
index 1111111..2222222 100644
--- a/pkg/a_test.go
+++ b/pkg/a_test.go
@@ -10,0 +11,3 @@ func TestA(t *testing.T) {
+++ an added line that looks like a header
+b
+c
@@ -20,2 +23 @@ func TestB(t *testing.T) {
-x
-y
+z
@@ -40,2 +40,0 @@ func TestC(t *testing.T) {
-gone
-gone
diff --git a/pkg/old_test.go b/pkg/old_test.go
deleted file mode 100644
--- a/pkg/old_test.go
+++ /dev/null
@@ -1,5 +0,0 @@
-package pkg
`
	got := parseDiff(diff)
	want := map[string][]lineRange{
		"pkg/a_test.go": {{11, 13}, {23, 23}, {40, 40}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseDiff = %v, want %v", got, want)
	}
}

const before = `package pkg

import "testing"

var cases = []int{1, 2}

func newThing() int { return 1 }

func wrapper() int { return newThing() }

func TestUnchanged(t *testing.T) {}

func TestEdited(t *testing.T) {
	_ = 1
}

func TestUsesHelper(t *testing.T) { _ = newThing() }

func TestChain(t *testing.T) { _ = wrapper() }

func TestTable(t *testing.T) {
	for range cases {
	}
}

func TestSubtestHelper(t *testing.T) { t.Run("x", checkSub) }

func checkSub(t *testing.T) {}

func Testify(t *testing.T) { _ = newThing() }
`

const after = `package pkg

import "testing"

var cases = []int{1, 2, 3}

func newThing() int { return 2 }

func wrapper() int { return newThing() }

func TestUnchanged(t *testing.T) {}

func TestEdited(t *testing.T) {
	_ = 2
}

func TestUsesHelper(t *testing.T) { _ = newThing() }

func TestChain(t *testing.T) { _ = wrapper() }

func TestTable(t *testing.T) {
	for range cases {
	}
}

func TestSubtestHelper(t *testing.T) { t.Run("x", checkSub) }

func checkSub(t *testing.T) { t.Log("changed") }

func Testify(t *testing.T) { _ = newThing() }
`

func TestFindInRepo(t *testing.T) {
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
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	run("init", "-q", "-b", "main")
	write("pkg/a_test.go", before)
	write("pkg/tagged_test.go", "//go:build never\n\npackage pkg\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {}\n")
	write("pkg/testdata/fix/f_test.go", "package fix\n\nimport \"testing\"\n\nfunc TestFixture(t *testing.T) {}\n")
	run("add", ".")
	run("commit", "-q", "-m", "base")
	run("switch", "-q", "-c", "feature")

	write("pkg/a_test.go", after) // committed change
	run("commit", "-q", "-am", "edit")
	write("pkg/tagged_test.go", "//go:build never\n\npackage pkg\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) { t.Log() }\n") // uncommitted, but never built
	write("pkg/testdata/fix/f_test.go", "package fix\n\nimport \"testing\"\n\nfunc TestFixture(t *testing.T) { t.Log() }\n")            // ignored dir
	write("other/new_test.go", "package other\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) {}\n")                                // untracked

	_, got, err := Find(context.Background(), repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	want := []Test{
		{Pkg: "./other", Name: "TestNew", Reason: "changed"},
		{Pkg: "./pkg", Name: "TestEdited", Reason: "changed"},
		{Pkg: "./pkg", Name: "TestUsesHelper", Reason: "uses changed newThing"},
		{Pkg: "./pkg", Name: "TestChain", Reason: "uses changed newThing"},
		{Pkg: "./pkg", Name: "TestTable", Reason: "uses changed cases"},
		{Pkg: "./pkg", Name: "TestSubtestHelper", Reason: "uses changed checkSub"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Find =\n%v\nwant\n%v", got, want)
	}
}
