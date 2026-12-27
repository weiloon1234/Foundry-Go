package modelcheck

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

// insertTraits says for which models the generated declaration does not tell what
// an insert must supply.
type insertTraits struct {
	observed map[modelKey]bool
	// anyObserved is set by generic observer code, which can serve any model.
	anyObserved bool
	// redeclared holds the models with a second table or a changed generated one.
	redeclared map[modelKey]bool
}

func newInsertTraits() insertTraits {
	return insertTraits{observed: make(map[modelKey]bool), redeclared: make(map[modelKey]bool)}
}

// fills reports that an insert of the model may succeed without a required field.
// hooked says that the call runs observers.
func (t *insertTraits) fills(model modelKey, hooked bool) bool {
	return t.observed[model] || t.redeclared[model] || hooked && t.anyObserved
}

// add reads the observers of a package and, with its analysis, its own tables.
func (t *insertTraits) add(pkg *generate.AnalysisPackage, a *Analysis) {
	if inPackageTree(pkg.Types, ormPath) {
		return
	}
	inTest := func(at token.Pos) bool { return isTestFile(pkg.Fset.Position(at).Filename) }
	for expr, value := range pkg.TypesInfo.Types {
		if named, ok := ormType(value.Type, "Hooks"); ok {
			t.observe(named.TypeArgs().At(0), inTest(expr.Pos()))
		}
	}
	for ident, instance := range pkg.TypesInfo.Instances {
		if fn, ok := pkg.TypesInfo.Uses[ident].(*types.Func); ok {
			t.instance(fn, instance, inTest(ident.Pos()))
		}
	}
	if a == nil {
		return
	}
	for _, file := range pkg.Syntax {
		filename := a.Files.Position(file.Pos()).Filename
		if !isTestFile(filename) && !a.isGeneratedOwned(filename, file) {
			t.tables(a, file)
		}
	}
}

// observe records an observer of model. Generic observer code of a test serves only
// the models that the test names, and each of those is read at its own call.
func (t *insertTraits) observe(model types.Type, inTest bool) {
	if _, generic := types.Unalias(model).(*types.TypeParam); generic {
		t.anyObserved = t.anyObserved || !inTest
	} else if key, ok := keyOfModel(model); ok {
		t.observed[key] = true
	}
}

// instance reads a generic function outside the framework that takes a registrar,
// and so can register an observer, or that returns a table.
func (t *insertTraits) instance(fn *types.Func, instance types.Instance, inTest bool) {
	if fn.Pkg() == nil {
		return
	}
	if fn.Pkg().Path() == ormPath {
		if fn.Name() == "RegisterObserver" || fn.Name() == "NewObserver" {
			t.observe(instance.TypeArgs.At(0), inTest)
		}
		return
	}
	signature, ok := instance.Type.(*types.Signature)
	if !ok || inFramework(fn.Pkg()) {
		return
	}
	for i := 0; i < signature.Params().Len(); i++ {
		if isRegistrar(signature.Params().At(i).Type()) {
			for j := 0; j < instance.TypeArgs.Len(); j++ {
				t.observe(instance.TypeArgs.At(j), inTest)
			}
		}
	}
	for i := 0; i < signature.Results().Len(); i++ {
		t.redeclare(embeddedTable(signature.Results().At(i).Type(), make(map[types.Type]bool)))
	}
}

// tables reads handwritten declarations and writes to the members of a table.
func (t *insertTraits) tables(a *Analysis, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if isDeclarationFunction(a.Function(n.Fun)) {
				if model, _ := a.extractDefineTypes(n); model != nil {
					if key, ok := keyOfModel(model); ok {
						t.redeclared[key] = true
					}
				}
			}
		case *ast.CompositeLit:
			t.generatedTable(a.Info.TypeOf(n))
		case *ast.AssignStmt:
			t.written(a, n.Lhs...)
		case *ast.RangeStmt:
			t.written(a, n.Key, n.Value)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				t.written(a, n.X)
			}
		}
		return true
	})
}

// written reads expressions that may be members of a table that code writes to.
func (t *insertTraits) written(a *Analysis, expressions ...ast.Expr) {
	for _, expr := range expressions {
		if selector, ok := unparen(expr).(*ast.SelectorExpr); ok {
			if selection := a.Info.Selections[selector]; selection != nil && selection.Kind() == types.FieldVal {
				t.redeclare(embeddedTable(selection.Recv(), make(map[types.Type]bool)))
			}
		}
	}
}

// generatedTable reads a handwritten literal of the generated table type of a
// model, whose members can bind other fields.
func (t *insertTraits) generatedTable(literal types.Type) {
	table := embeddedTable(literal, make(map[types.Type]bool))
	if table == nil || table.TypeArgs().Len() == 0 {
		return
	}
	model, ok := keyOfModel(table.TypeArgs().At(0))
	if own, named := keyOfModel(literal); ok && named && own == (modelKey{model.path, model.name + "Table"}) {
		t.redeclared[model] = true
	}
}

func (t *insertTraits) redeclare(table *types.Named) {
	if table != nil && table.TypeArgs().Len() != 0 {
		if key, ok := keyOfModel(table.TypeArgs().At(0)); ok {
			t.redeclared[key] = true
		}
	}
}

// ormType is the named type of orm that t instantiates.
func ormType(t types.Type, name string) (*types.Named, bool) {
	if t == nil {
		return nil, false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != ormPath || named.Obj().Name() != name || named.TypeArgs().Len() == 0 {
		return nil, false
	}
	return named, true
}

func inFramework(pkg *types.Package) bool {
	return inPackageTree(pkg, frameworkinfo.ModulePath)
}

func isRegistrar(t types.Type) bool {
	pointer, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(pointer.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == frameworkinfo.ModulePath+"/foundation" && named.Obj().Name() == "Registrar"
}
