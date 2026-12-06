package changes

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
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

// files is the module on main. TestFindInRepo then changes the lines marked
// CHANGE and checks which tests are picked.
var files = map[string]string{
	"go.mod": "module example.com/demo\n\ngo 1.26\n",

	"store/store.go": `package store

func Save(v int) int { return v } // CHANGE
`,

	"shop/shop.go": `package shop

import "example.com/demo/store"

type Order struct{ Items []int }

func (o *Order) Total() int {
	t := 0 // CHANGE
	for _, i := range o.Items {
		t += i
	}
	return t
}

func (o *Order) Count() int { return len(o.Items) }

func Checkout(o *Order) int { return o.Total() }

func Persist(v int) int { return store.Save(v) }

type Pricer interface{ Price() int }

type Fixed struct{}

func (Fixed) Price() int { return 5 } // CHANGE

func Charge(p Pricer) int { return p.Price() }
`,

	// External test package: uses shop only through its exported API.
	"shop/shop_test.go": `package shop_test

import (
	"testing"

	"example.com/demo/shop"
)

func TestCheckout(t *testing.T) { shop.Checkout(&shop.Order{}) }

func TestTotal(t *testing.T) { (&shop.Order{}).Total() }

func TestCount(t *testing.T) { (&shop.Order{}).Count() }

func TestCharge(t *testing.T) { shop.Charge(shop.Fixed{}) }

func TestPersist(t *testing.T) { shop.Persist(1) }

func TestUnrelated(t *testing.T) {}
`,

	// Internal test file: helpers and tables.
	"shop/helpers_test.go": `package shop

import "testing"

var cases = []int{1, 2} // CHANGE

func newOrder() *Order { return &Order{Items: []int{1}} } // CHANGE

func wrapper() *Order { return newOrder() }

func TestHelperChain(t *testing.T) { _ = wrapper() }

func TestTable(t *testing.T) {
	for range cases {
	}
}

func TestEdited(t *testing.T) {
	_ = 1 // CHANGE
}

func Testify(t *testing.T) { _ = newOrder() }
`,

	"shop/tagged_test.go": `//go:build never

package shop

import "testing"

func TestTagged(t *testing.T) { _ = 1 } // CHANGE
`,

	"shop/testdata/fix/f_test.go": `package fix

import "testing"

func TestFixture(t *testing.T) { _ = 1 } // CHANGE
`,
}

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
	for path, content := range files {
		write(path, content)
	}
	run("add", ".")
	run("commit", "-q", "-m", "base")
	run("switch", "-q", "-c", "feature")

	// Edit every CHANGE line: half committed, half left uncommitted.
	i := 0
	for path, content := range files {
		if !strings.Contains(content, "// CHANGE") {
			continue
		}
		write(path, strings.ReplaceAll(content, "// CHANGE", "// CHANGED"))
		if i%2 == 0 {
			run("commit", "-q", "-am", "edit "+path)
		}
		i++
	}
	write("other/new_test.go", "package other\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) {}\n") // untracked

	got, err := Find(context.Background(), repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	want := []Test{
		{Pkg: "./other", Name: "TestNew", Reason: "changed"},
		{Pkg: "./shop", Name: "TestHelperChain", Reason: "uses changed shop.newOrder"},
		{Pkg: "./shop", Name: "TestTable", Reason: "uses changed shop.cases"},
		{Pkg: "./shop", Name: "TestEdited", Reason: "changed"},
		{Pkg: "./shop", Name: "TestCheckout", Reason: "uses changed shop.Order.Total"},
		{Pkg: "./shop", Name: "TestTotal", Reason: "uses changed shop.Order.Total"},
		{Pkg: "./shop", Name: "TestCharge", Reason: "uses changed shop.Fixed.Price"},
		{Pkg: "./shop", Name: "TestPersist", Reason: "uses changed store.Save"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Find =\n%v\nwant\n%v", strings.ReplaceAll(join(got), "} {", "}\n{"), strings.ReplaceAll(join(want), "} {", "}\n{"))
	}
}

func join(ts []Test) string {
	var b strings.Builder
	for _, t := range ts {
		b.WriteString("{" + t.Pkg + " " + t.Name + " " + t.Reason + "} ")
	}
	return b.String()
}
