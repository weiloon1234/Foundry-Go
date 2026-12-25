// Package funcalias resolves the function that an expression names in
// type-checked source, also through local function values.
package funcalias

import (
	"context"
	"go/ast"
	"go/types"
)

// Index holds the values assigned to each variable of a package.
type Index map[types.Object][]ast.Expr

// Add records the declarations and assignments of file that give each variable
// its own value. A multi-value assignment is not recorded.
func (x Index) Add(ctx context.Context, info *types.Info, file *ast.File) {
	if ctx.Err() != nil {
		return
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		switch n := n.(type) {
		case *ast.ValueSpec:
			if len(n.Names) == len(n.Values) {
				for i, id := range n.Names {
					if obj := info.ObjectOf(id); obj != nil {
						x[obj] = append(x[obj], n.Values[i])
					}
				}
			}
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i, left := range n.Lhs {
					if id, ok := left.(*ast.Ident); ok {
						if obj := info.ObjectOf(id); obj != nil {
							x[obj] = append(x[obj], n.Rhs[i])
						}
					}
				}
			}
		}
		return true
	})
}

// Function resolves direct references, import aliases, dot imports, and
// function values whose assignments all select the same function. Ambiguous
// function values are not guessed: the result is nil.
func (x Index) Function(ctx context.Context, info *types.Info, expr ast.Expr) *types.Func {
	return x.function(ctx, info, expr, make(map[types.Object]bool))
}

func (x Index) function(ctx context.Context, info *types.Info, expr ast.Expr, seen map[types.Object]bool) *types.Func {
	if ctx.Err() != nil {
		return nil
	}
	switch e := expr.(type) {
	case *ast.CallExpr:
		if len(e.Args) == 1 && info.Types[e.Fun].IsType() {
			if typ := info.TypeOf(e); typ != nil {
				if _, ok := typ.Underlying().(*types.Signature); ok {
					return x.function(ctx, info, e.Args[0], seen)
				}
			}
		}
	case *ast.ParenExpr:
		return x.function(ctx, info, e.X, seen)
	case *ast.IndexExpr:
		return x.function(ctx, info, e.X, seen)
	case *ast.IndexListExpr:
		return x.function(ctx, info, e.X, seen)
	case *ast.SelectorExpr:
		fn, _ := info.ObjectOf(e.Sel).(*types.Func)
		return fn
	case *ast.Ident:
		object := info.ObjectOf(e)
		if fn, ok := object.(*types.Func); ok {
			return fn
		}
		if object == nil || seen[object] {
			return nil
		}
		seen[object] = true
		defer delete(seen, object)
		var fn *types.Func
		for _, value := range x[object] {
			next := x.function(ctx, info, value, seen)
			if next == nil || (fn != nil && fn != next) {
				return nil
			}
			fn = next
		}
		return fn
	}
	return nil
}
