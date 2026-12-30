package runner

import (
	"go/ast"
	"go/token"
)

// waitFunc is the helper a rewritten test file calls to cut a wait short.
const waitFunc = "flakegateWait"

// waitArg says which argument of a function is a time to wait.
type waitArg struct {
	path, fn string
	arg      int
}

// waits are the functions whose duration argument a test passes to say how
// long to wait for work done elsewhere. Cutting it short brings out tests that
// wait a fixed time and only pass when the work is quick enough, the "async
// wait" root cause (Luo et al., FSE 2014): what a slower machine would do.
var waits = []waitArg{
	{"time", "Sleep", 0},
	{"time", "After", 0},
	{"time", "NewTimer", 0},
	{"time", "AfterFunc", 0},
	{"context", "WithTimeout", 1},
	{"context", "WithTimeoutCause", 1},
	{"github.com/stretchr/testify/assert", "Eventually", 2},
	{"github.com/stretchr/testify/assert", "EventuallyWithT", 2},
	{"github.com/stretchr/testify/require", "Eventually", 2},
	{"github.com/stretchr/testify/require", "EventuallyWithT", 2},
}

// waitEdits returns the edits that wrap each wait's duration in f in a call
// of waitFunc, e.g. time.Sleep(waitFunc(50 * time.Millisecond)).
func waitEdits(fset *token.FileSet, f *ast.File) []edit {
	names := map[string]string{} // import path -> name used in f
	for _, w := range waits {
		if _, ok := names[w.path]; !ok {
			names[w.path] = importName(f, w.path)
		}
	}
	file := fset.File(f.Pos())
	var edits []edit
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		pkg, fn := pkgCall(call)
		for _, w := range waits {
			if pkg == "" || names[w.path] != pkg || w.fn != fn || len(call.Args) <= w.arg || call.Ellipsis.IsValid() {
				continue
			}
			a := call.Args[w.arg]
			edits = append(edits,
				edit{file.Offset(a.Pos()), waitFunc + "("},
				edit{file.Offset(a.End()), ")"})
		}
		return true
	})
	return edits
}
