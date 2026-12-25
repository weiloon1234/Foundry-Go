package modelcheck

import (
	"go/ast"
	"go/types"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
)

// discardedResults finds statements that call a query builder and drop its result. A
// builder returns a changed copy, so such a statement has no effect and its condition,
// order or limit is missing from the query. Test files are read too: a test that filters
// nothing proves nothing.
func (a *Analysis) discardedResults(syntax []*ast.File) []diagnostic.Diagnostic {
	var result []diagnostic.Diagnostic
	for _, file := range syntax {
		ast.Inspect(file, func(n ast.Node) bool {
			if a.Context != nil && a.Context.Err() != nil {
				return false
			}
			statement, ok := n.(*ast.ExprStmt)
			if !ok {
				return true
			}
			call, ok := unparen(statement.X).(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := a.Function(call.Fun)
			if !returnsChangedCopy(fn) {
				return true
			}
			pos := a.Files.Position(call.Pos())
			result = append(result, diagnostic.QueryDiscarded.At(pos.Filename, pos.Line, pos.Column).
				Say(builderName(fn), "returns a changed copy, and this statement drops it, so it has no effect").To(a.keepResult(fn, call)))
			return true
		})
	}
	return result
}

// returnsChangedCopy knows a builder by its types, not by a list of names: it is declared in
// orm, orm/expr or orm/rows, takes a value as its receiver or first parameter and returns
// exactly one value of the same type. An application's own function is never one, because it
// can have an effect besides its result.
func returnsChangedCopy(fn *types.Func) bool {
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	switch path, _ := strings.CutPrefix(fn.Pkg().Path(), frameworkinfo.ModulePath+"/database/orm"); path {
	case "", "/expr", "/rows":
	default:
		return false
	}
	signature := fn.Origin().Signature()
	input := signature.Recv()
	if input == nil && signature.Params().Len() > 0 {
		input = signature.Params().At(0)
	}
	if input == nil || signature.Results().Len() != 1 {
		return false
	}
	_, pointer := types.Unalias(input.Type()).(*types.Pointer)
	return !pointer && types.Identical(input.Type(), signature.Results().At(0).Type())
}

func builderName(fn *types.Func) string {
	name := fn.Name()
	if receiver := fn.Signature().Recv(); receiver != nil {
		if named, ok := types.Unalias(receiver.Type()).(*types.Named); ok {
			name = named.Obj().Name() + "." + name
		}
	}
	return fn.Pkg().Name() + "." + name
}

// keepResult writes the corrected assignment when the input is a local variable.
func (a *Analysis) keepResult(fn *types.Func, call *ast.CallExpr) string {
	arguments := "(...)"
	var input ast.Expr
	if selector, ok := unparen(call.Fun).(*ast.SelectorExpr); ok && fn.Signature().Recv() != nil {
		input = selector.X
	} else if fn.Signature().Recv() == nil && len(call.Args) > 0 {
		input = call.Args[0]
		arguments = "(" + types.ExprString(input) + ", ...)"
	}
	if name, ok := input.(*ast.Ident); ok {
		variable, ok := a.Info.ObjectOf(name).(*types.Var)
		if ok && variable.Parent() != variable.Pkg().Scope() && types.Identical(variable.Type(), a.Info.TypeOf(call)) {
			return "assign the result: " + name.Name + " = " + types.ExprString(call.Fun) + arguments
		}
	}
	return "use the returned value, for example in the call that runs the query"
}
