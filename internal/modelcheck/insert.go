package modelcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

const ormPath = frameworkinfo.ModulePath + "/database/orm"

// insertFunction is a judged function of orm.
type insertFunction struct {
	at   int  // index of the first assignment, or of the rows
	rows bool // the argument is one list per row
	// hooked says the call runs the hooks and observers of the model.
	hooked bool
}

// insertFunctions leaves out the lookup writes: their query filters supply fields.
var insertFunctions = map[string]insertFunction{
	"Insert":     {at: 3, hooked: true},
	"InsertMany": {at: 3, rows: true},
	"InsertEach": {at: 3, rows: true, hooked: true},
	"CreateEach": {at: 3, rows: true, hooked: true},
	"Upsert":     {at: 4},
	"UpsertMany": {at: 4, rows: true},
}

// judgedCall is the judged function that call names, also through a function value.
func (a *Analysis) judgedCall(call *ast.CallExpr) (string, insertFunction, bool) {
	fn := a.Function(call.Fun)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != ormPath || fn.Signature().Recv() != nil {
		return "", insertFunction{}, false
	}
	spec, ok := insertFunctions[fn.Name()]
	return fn.Name(), spec, ok
}

type modelKey struct{ path, name string }

func keyOfModel(t types.Type) (modelKey, bool) {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.TypeArgs().Len() != 0 {
		return modelKey{}, false
	}
	return modelKey{named.Obj().Pkg().Path(), named.Obj().Name()}, true
}

// insertCall is one judged call of a declared model.
type insertCall struct {
	model    modelKey
	hooked   bool
	compared bool
	at       token.Position
	found    []diagnostic.Diagnostic
}

type insertCalls []insertCall

func (c insertCalls) findings() []diagnostic.Diagnostic {
	var result []diagnostic.Diagnostic
	for _, call := range c {
		result = append(result, call.found...)
	}
	return result
}

func (c insertCalls) compared() int {
	count := 0
	for _, call := range c {
		if call.compared {
			count++
		}
	}
	return count
}

// insertCheck resolves the models of one run.
type insertCheck struct {
	byPath map[string]*generate.AnalysisPackage
	load   func(path string) (*generate.AnalysisPackage, error)
	traits insertTraits
}

// checkInserts finds inserts that omit a field which nothing else fills, so that
// they fail each time they run. It over-approximates what a call assigns and leaves
// a call that it cannot read uncompared. module loads the whole module: it is asked
// only before a finding is reported, because a package that the patterns left out
// can register an observer that fills the field.
func checkInserts(all []*generate.AnalysisPackage, analyses []*Analysis, load func(path string) (*generate.AnalysisPackage, error), module func() ([]*generate.AnalysisPackage, []*Analysis, error)) insertCalls {
	c := &insertCheck{byPath: make(map[string]*generate.AnalysisPackage), load: load, traits: newInsertTraits()}
	byPackage := make(map[*generate.AnalysisPackage]*Analysis, len(all))
	for i, pkg := range all {
		byPackage[pkg] = analyses[i]
		c.traits.add(pkg, analyses[i])
	}
	pkgs := distinctPackages(all)
	for _, pkg := range pkgs {
		c.byPath[pkg.Types.Path()] = pkg
	}
	var calls insertCalls
	for _, pkg := range pkgs {
		if inPackageTree(pkg.Types, ormPath) {
			continue
		}
		a := byPackage[pkg]
		for _, file := range pkg.Syntax {
			if a.Context.Err() != nil {
				return nil
			}
			if !isTestFile(a.Files.Position(file.Pos()).Filename) {
				calls = append(calls, c.file(a, file)...)
			}
		}
	}
	return c.confirm(calls, module)
}

// confirm reads the traits of the whole module and withdraws the findings that
// they contradict. Without the module, no finding can be trusted.
func (c *insertCheck) confirm(calls insertCalls, module func() ([]*generate.AnalysisPackage, []*Analysis, error)) insertCalls {
	if len(calls.findings()) == 0 {
		return calls
	}
	pkgs, analyses, err := module()
	inModule := make(map[string]bool, len(pkgs))
	for i, pkg := range pkgs {
		inModule[pkg.Types.Path()] = true
		c.traits.add(pkg, analyses[i])
	}
	for i := range calls {
		call := &calls[i]
		// Observers of a model from another module can stand anywhere in that module.
		if len(call.found) != 0 && (err != nil || c.traits.fills(call.model, call.hooked) || call.hooked && !inModule[call.model.path]) {
			call.found, call.compared = nil, false
		}
	}
	return calls
}

func (c *insertCheck) file(a *Analysis, file *ast.File) insertCalls {
	var result insertCalls
	for _, decl := range file.Decls {
		var body *declarationBody
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, spec, ok := a.judgedCall(call)
			if !ok {
				return true
			}
			if body == nil {
				body = a.declarationBody(decl)
			}
			if judged, ok := c.judge(a, body, call, name, spec); ok {
				result = append(result, judged)
			}
			return true
		})
	}
	return result
}

// judge compares one call. ok is false for a call of no declared model: a type
// parameter, or a type without a model directive.
func (c *insertCheck) judge(a *Analysis, body *declarationBody, call *ast.CallExpr, name string, spec insertFunction) (insertCall, bool) {
	key, ok := a.insertedModel(call)
	if !ok {
		return insertCall{}, false
	}
	result := insertCall{model: key, hooked: spec.hooked, at: a.Files.Position(call.Pos())}
	pkg := c.byPath[key.path]
	if pkg == nil {
		var err error
		// A package that cannot be loaded leaves its inserts uncompared.
		if pkg, err = c.load(key.path); err != nil {
			return result, true
		}
		c.traits.add(pkg, nil)
		c.byPath[key.path] = pkg
	}
	model, ok := pkg.InsertModel(key.name)
	if !ok {
		return insertCall{}, false
	}
	if model.Hooks || c.traits.fills(key, spec.hooked) {
		return result, true
	}
	reader := &listReader{a: a, body: body, key: key, model: model}
	if !reader.fixed(call.Fun) {
		return result, true
	}
	lists, ok := reader.lists(call, spec)
	if !ok {
		return result, true
	}
	result.compared = true
	for _, list := range lists {
		var missing []string
		for _, field := range model.Required {
			if !list.fields[field] {
				missing = append(missing, field)
			}
		}
		if len(missing) != 0 {
			at := a.Files.Position(list.at)
			result.found = append(result.found, omission(at, name, key.name, missing, spec.rows))
		}
	}
	return result, true
}

// insertedModel is M of the called instance, whose third parameter is the table
// or the query of the model. A type parameter is not a model.
func (a *Analysis) insertedModel(call *ast.CallExpr) (modelKey, bool) {
	signature, ok := a.Info.TypeOf(call.Fun).(*types.Signature)
	if !ok || signature.Params().Len() < 3 {
		return modelKey{}, false
	}
	target, ok := types.Unalias(signature.Params().At(2).Type()).(*types.Named)
	if !ok || target.TypeArgs().Len() == 0 {
		return modelKey{}, false
	}
	return keyOfModel(target.TypeArgs().At(0))
}

func omission(at token.Position, function, model string, missing []string, row bool) diagnostic.Diagnostic {
	last := len(missing) - 1
	names, noun, pronoun := missing[last], "field", "it"
	if last > 0 {
		names, noun, pronoun = strings.Join(missing[:last], ", ")+" and "+names, "fields", "each"
	}
	problem := fmt.Sprintf("omits the required %s %s, so it fails each time it runs", noun, names)
	if row {
		problem = fmt.Sprintf("this row omits the required %s %s, so each insert with it fails", noun, names)
	}
	return diagnostic.InsertIncomplete.At(at.Filename, at.Line, at.Column).
		Say(fmt.Sprintf("orm.%s of %s", function, model), problem).
		To(fmt.Sprintf("add orm.Set for %s, or declare default=database for a field that the database fills", pronoun))
}
