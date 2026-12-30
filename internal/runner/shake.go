package runner

import (
	"go/ast"
	"go/token"
)

// shakeFunc is the helper a rewritten file calls at each point where
// goroutines meet: with some chance it yields the CPU, or sleeps briefly.
const shakeFunc = "flakegateShake"

// syncMethods are methods whose calls are points where goroutines meet: on
// sync.Mutex, sync.RWMutex, sync.WaitGroup, sync.Cond, sync.Once, sync.Map
// and the sync/atomic types. Other types with methods of these names get a
// yield they do not need, which is harmless.
var syncMethods = map[string]bool{
	"Lock": true, "Unlock": true, "RLock": true, "RUnlock": true, "TryLock": true,
	"Wait": true, "Done": true, "Add": true, "Go": true,
	"Signal": true, "Broadcast": true, "Do": true,
	"Load": true, "Store": true, "Swap": true, "CompareAndSwap": true, "LoadOrStore": true,
}

// shakeEdits returns the edits that call shakeFunc before each statement in
// f where goroutines meet, a channel send, receive, close or select, a go
// statement, or a call of a sync method, and after each go statement, so the
// new goroutine sometimes runs first. Varying the timing at exactly these
// points brings out orderings a test only rarely sees, as concurrency
// testing tools such as IBM's ConTest do with noise.
func shakeEdits(fset *token.FileSet, f *ast.File) []edit {
	file := fset.File(f.Pos())
	call := shakeFunc + "(); "
	var edits []edit
	var visitList func(list []ast.Stmt)
	visit := func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BlockStmt:
			visitList(n.List)
		case *ast.CaseClause:
			visitList(n.Body)
		case *ast.CommClause:
			visitList(n.Body)
		}
		return true
	}
	visitList = func(list []ast.Stmt) {
		for _, s := range list {
			inner := s
			for {
				l, ok := inner.(*ast.LabeledStmt)
				if !ok {
					break
				}
				inner = l.Stmt
			}
			if meets(inner) {
				edits = append(edits, edit{file.Offset(s.Pos()), call})
			}
			if _, ok := inner.(*ast.GoStmt); ok {
				edits = append(edits, edit{file.Offset(s.End()), "; " + shakeFunc + "()"})
			}
		}
	}
	ast.Inspect(f, visit)
	return edits
}

// meets reports whether statement s, not counting the statements nested in
// its blocks, is a point where goroutines meet.
func meets(s ast.Stmt) bool {
	var parts []ast.Node // the parts of s that run before or as it, not its nested blocks
	switch s := s.(type) {
	case *ast.GoStmt, *ast.SendStmt, *ast.SelectStmt:
		return true
	case *ast.ExprStmt, *ast.AssignStmt, *ast.DeclStmt, *ast.ReturnStmt, *ast.IncDecStmt:
		parts = append(parts, s)
	case *ast.IfStmt:
		parts = append(parts, s.Init, s.Cond)
	case *ast.SwitchStmt:
		parts = append(parts, s.Init, s.Tag)
	case *ast.TypeSwitchStmt:
		parts = append(parts, s.Init, s.Assign)
	case *ast.ForStmt:
		parts = append(parts, s.Init, s.Cond)
	case *ast.RangeStmt:
		parts = append(parts, s.X)
	}
	found := false
	for _, p := range parts {
		if p == nil {
			continue
		}
		ast.Inspect(p, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false // runs later, if at all; its own statements get their calls
			case *ast.UnaryExpr:
				found = found || n.Op == token.ARROW
			case *ast.CallExpr:
				switch fn := n.Fun.(type) {
				case *ast.Ident:
					found = found || fn.Name == "close"
				case *ast.SelectorExpr:
					found = found || syncMethods[fn.Sel.Name]
				}
			}
			return !found
		})
	}
	return found
}
