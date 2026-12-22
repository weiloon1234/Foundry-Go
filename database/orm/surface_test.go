//go:build !race

package orm

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type surfaceWalker struct {
	seen       map[types.Type]bool
	rootORM    bool
	field      bool
	layerOnly  bool
	violations []string
}

func (w *surfaceWalker) walk(typ types.Type, path string) {
	if typ == nil {
		return
	}
	typ = types.Unalias(typ)
	switch t := typ.(type) {
	case *types.Named:
		obj := t.Obj()
		if pkg := obj.Pkg(); pkg != nil {
			pathName := pkg.Path()
			if w.rootORM && (pathName == "github.com/weiloon1234/Foundry-Go/database/orm/rows" || pathName == "github.com/weiloon1234/Foundry-Go/database/orm/expr") {
				w.violations = append(w.violations, path+" violates R4: reaches "+t.String())
				return
			}
			if !w.layerOnly && w.field && pathName == "github.com/weiloon1234/Foundry-Go/database/orm" && (obj.Name() == "Query" || obj.Name() == "LockedQuery" || obj.Name() == "Table") {
				w.violations = append(w.violations, path+" stores engine-sized orm type "+t.String())
				return
			}
		}
		if w.seen[typ] {
			return
		}
		w.seen[typ] = true

		generic := t.TypeParams().Len() > 0 || t.TypeArgs().Len() > 0
		if pkg := obj.Pkg(); pkg != nil && generic {
			heavy := pkg.Path() == "github.com/weiloon1234/Foundry-Go/database/codec" && obj.Name() == "Codec"
			if heavy && !w.layerOnly {
				w.violations = append(w.violations, path+" reaches "+t.String())
				return
			}
		}
		for _, receiver := range []types.Type{t, types.NewPointer(t)} {
			methods := types.NewMethodSet(receiver)
			exported := 0
			for i := 0; i < methods.Len(); i++ {
				if methods.At(i).Obj().Exported() {
					exported++
				}
			}
			if generic && exported > 25 && !w.layerOnly {
				w.violations = append(w.violations, fmt.Sprintf("%s has %d exported methods", path, exported))
			}
			for i := 0; i < methods.Len(); i++ {
				m := methods.At(i).Obj()
				w.walk(m.Type(), path+"."+m.Name())
			}
		}
		w.walk(t.Underlying(), path)
		for i := 0; i < t.TypeArgs().Len(); i++ {
			w.walk(t.TypeArgs().At(i), path+" type argument")
		}
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			f := t.Field(i)
			// Function-typed fields are intentionally exempt. Measured evidence:
			// The historical query.GlobalScope[M] callback probe added only four
			// functions (+4), unlike a heavy struct field or method signature.
			// The exemption applies only here, never to method parameters/results.
			if _, ok := types.Unalias(f.Type()).Underlying().(*types.Signature); ok {
				if w.rootORM && !w.layerOnly {
					layer := surfaceWalker{seen: map[types.Type]bool{}, rootORM: true, layerOnly: true}
					layer.walk(f.Type(), path+"."+f.Name())
					w.violations = append(w.violations, layer.violations...)
				} else if w.layerOnly {
					w.walk(f.Type(), path+"."+f.Name())
				}
				continue
			}
			old := w.field
			w.field = true
			w.walk(f.Type(), path+"."+f.Name())
			w.field = old
		}
	case *types.Signature:
		for _, tuple := range []*types.Tuple{t.Params(), t.Results()} {
			for i := 0; i < tuple.Len(); i++ {
				w.walk(tuple.At(i).Type(), path+" signature")
			}
		}
	case *types.Pointer:
		w.walk(t.Elem(), path+" pointer")
	case *types.Array:
		w.walk(t.Elem(), path+" array")
	case *types.Slice:
		w.walk(t.Elem(), path+" slice")
	case *types.Map:
		w.walk(t.Key(), path+" key")
		w.walk(t.Elem(), path+" value")
	case *types.Chan:
		w.walk(t.Elem(), path+" channel")
	case *types.Interface:
		for i := 0; i < t.NumMethods(); i++ {
			w.walk(t.Method(i).Type(), path+"."+t.Method(i).Name())
		}
		for i := 0; i < t.NumEmbeddeds(); i++ {
			w.walk(t.EmbeddedType(i), path+" embedded")
		}
	}
}
func surfacePackage(t *testing.T, extra string) *types.Package {
	return surfacePackageIn(t, ".", extra)
}
func surfacePackageIn(t *testing.T, dir, extra string) *types.Package {
	pkg, _, _ := surfacePackageSources(t, dir, extra)
	return pkg
}

type surfaceListed struct {
	// exports maps an import path to its export data file.
	exports map[string]string
	// dirs maps a source directory to its import path.
	dirs map[string]string
}

// surfaceListing lists every package the source analyses import, once.
var surfaceListing = sync.OnceValues(func() (surfaceListed, error) {
	listed := surfaceListed{exports: map[string]string{}, dirs: map[string]string{}}
	data, err := exec.Command("go", "list", "-export", "-deps", "-json", ".", "./rows", "./expr", "../../internal/ormcore").Output()
	if err != nil {
		return listed, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var pkg struct{ ImportPath, Export, Dir string }
		err := decoder.Decode(&pkg)
		if err == io.EOF {
			return listed, nil
		}
		if err != nil {
			return listed, err
		}
		listed.exports[pkg.ImportPath] = pkg.Export
		listed.dirs[pkg.Dir] = pkg.ImportPath
	}
})

// SurfaceExports returns the export data files of the analyzed packages and
// their dependencies. Callers must not change the map.
func SurfaceExports(t *testing.T) map[string]string {
	t.Helper()
	listed, err := surfaceListing()
	if err != nil {
		t.Fatal(err)
	}
	return listed.exports
}

func surfaceImporter(t *testing.T, fset *token.FileSet, dir string) (types.Importer, string) {
	t.Helper()
	listed, err := surfaceListing()
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(listed.exports[path]) }), listed.dirs[absolute]
}

type surfaceChecked struct {
	pkg   *types.Package
	files []*ast.File
	info  *types.Info
}

// surfaceSources keeps the checked result of each unmodified directory.
var surfaceSources = struct {
	sync.Mutex
	byDir map[string]surfaceChecked
}{byDir: map[string]surfaceChecked{}}

// surfacePackageSources type-checks dir, with extra as an additional source
// file. Results without extra are shared, so callers must only read them.
func surfacePackageSources(t *testing.T, dir, extra string) (*types.Package, []*ast.File, *types.Info) {
	t.Helper()
	if extra != "" {
		checked := checkSurfaceSources(t, dir, extra)
		return checked.pkg, checked.files, checked.info
	}
	surfaceSources.Lock()
	defer surfaceSources.Unlock()
	checked, ok := surfaceSources.byDir[dir]
	if !ok {
		checked = checkSurfaceSources(t, dir, "")
		surfaceSources.byDir[dir] = checked
	}
	return checked.pkg, checked.files, checked.info
}

func checkSurfaceSources(t *testing.T, dir, extra string) surfaceChecked {
	t.Helper()
	fset := token.NewFileSet()
	imp, packagePath := surfaceImporter(t, fset, dir)
	var files []*ast.File
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	if extra != "" {
		file, err := parser.ParseFile(fset, "injected.go", extra, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	config := types.Config{Importer: imp}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Instances: map[*ast.Ident]types.Instance{}}
	pkg, err := config.Check(packagePath, fset, files, info)
	if err != nil {
		t.Fatal(err)
	}
	return surfaceChecked{pkg: pkg, files: files, info: info}
}
func checkSurface(pkg *types.Package) []string {
	w := surfaceWalker{seen: map[types.Type]bool{}}
	for _, name := range pkg.Scope().Names() {
		obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		switch typ := obj.Type().(type) {
		case *types.Named:
			if typ.TypeParams().Len() == 0 {
				continue
			}
		case *types.Alias:
			if typ.TypeParams().Len() == 0 {
				continue
			}
		default:
			continue
		}
		w.seen = map[types.Type]bool{}
		w.rootORM = pkg.Path() == "github.com/weiloon1234/Foundry-Go/database/orm" && obj.Exported()
		w.walk(obj.Type(), name)
	}
	return w.violations
}
func TestGenericSurfaceHasNoHeavyEngineTypes(t *testing.T) {
	for _, dir := range []string{".", "./expr", "./rows"} {
		t.Run(dir, func(t *testing.T) {
			pkg := surfacePackageIn(t, dir, "")
			if violations := checkSurface(pkg); len(violations) > 0 {
				t.Fatal(strings.Join(violations, "\n"))
			}
			for _, name := range pkg.Scope().Names() {
				obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
				if !ok {
					continue
				}
				typ := types.Unalias(obj.Type())
				n, ok := typ.(*types.Named)
				if !ok || n.TypeParams().Len() == 0 {
					continue
				}
				t.Logf("%s: value=%d pointer=%d", name, types.NewMethodSet(typ).Len(), types.NewMethodSet(types.NewPointer(typ)).Len())
			}
		})
	}
}

func TestSurfaceWalkerRejectsTransitivePrivateViolations(t *testing.T) {
	pkg := surfacePackage(t, `package orm
 import "github.com/weiloon1234/Foundry-Go/database/codec"
 type codecAlias[V any] = codec.Codec[V]
 type hiddenHolder[V any] struct { bad codecAlias[V] }
 type leak[V any] struct { hidden *hiddenHolder[V] }
 type privateMethodLeak[V any] struct{}
 func (*privateMethodLeak[V]) hidden() codecAlias[V] { return codecAlias[V]{} }
 `)
	violations := strings.Join(checkSurface(pkg), "\n")
	if !strings.Contains(violations, "hiddenHolder") || !strings.Contains(violations, "privateMethodLeak") {
		t.Fatalf("walker missed private transitive violations: %s", violations)
	}
}

func TestSurfaceWalkerBudgetsAndFunctionFieldExemption(t *testing.T) {
	source := `package orm
 type functionField[V any] struct { allowed func() Query[V] }
 type tooMany[V any] struct{}
 type atLimit[V any] struct{}
 func (atLimit[V]) orderedColumn() {}
 `
	for i := 0; i < 26; i++ {
		source += fmt.Sprintf("func (tooMany[V]) M%d() {}\n", i)
		if i < 25 {
			source += fmt.Sprintf("func (atLimit[V]) M%d() {}\n", i)
		}
	}
	pkg := surfacePackage(t, source)
	violations := strings.Join(checkSurface(pkg), "\n")
	if !strings.Contains(violations, "tooMany has 26 exported methods") || strings.Contains(violations, "functionField") || strings.Contains(violations, "atLimit") {
		t.Fatalf("budget/exemption: %s", violations)
	}
}

func TestSurfaceWalkerRejectsORMEngineFieldsAndReverseLayers(t *testing.T) {
	pkg := surfacePackage(t, `package orm
 import "github.com/weiloon1234/Foundry-Go/database/orm/expr"
 import "github.com/weiloon1234/Foundry-Go/database/orm/rows"
 type EngineField[M any] struct{ stored Query[M] }
 type LockedField[M any] struct{ stored *LockedQuery[M] }
 type TableField[M any] struct{ stored Table[M,int] }
 type ReverseField[M any] struct{ stored expr.Predicate[M] }
 type ReverseMethod[M any] struct{}
 func(ReverseMethod[M]) hidden()rows.Field[M,int]{return rows.Field[M,int]{}}
 type ReverseFunction[M any] struct{ callback func()expr.Predicate[M] }
 `)
	violations := strings.Join(checkSurface(pkg), "\n")
	for _, name := range []string{"EngineField", "LockedField", "TableField", "ReverseField", "ReverseMethod", "ReverseFunction"} {
		if !strings.Contains(violations, name) {
			t.Fatalf("missed %s: %s", name, violations)
		}
	}
}

func TestSurfaceWalkerCursorTransportIsThinButBuildersRemainForbidden(t *testing.T) {
	pkg := surfacePackage(t, `package orm
 import "github.com/weiloon1234/Foundry-Go/database/orm/rows"
 type CursorTransportProbe[R any] struct{Position Cursor[R];Request CursorRequest[R];Page CursorPage[R]}
 type CursorEngineProbe[R any] struct{Builder rows.CursorQuery[R]}
 type cursorModelEngine[R any] struct{Builder Query[R]}
 `)
	violations := strings.Join(checkSurface(pkg), "\n")
	if strings.Contains(violations, "CursorTransportProbe") || !strings.Contains(violations, "CursorEngineProbe") || !strings.Contains(violations, "cursorModelEngine") {
		t.Fatal(violations)
	}
}

func TestSurfaceWalkerAllowsWireAliasesButStillWalksTheirModels(t *testing.T) {
	pkg := surfacePackage(t, `package orm
 type wireOnly[M any] struct{ token Cursor[M]; request CursorRequest[M]; page CursorPage[M] }
 type wireEngineModel[M any] struct{ query Query[M] }
 type wireEngineLeak[M any] struct{ page CursorPage[wireEngineModel[M]] }
 `)
	violations := strings.Join(checkSurface(pkg), "\n")
	if strings.Contains(violations, "wireOnly") || !strings.Contains(violations, "wireEngineLeak") {
		t.Fatalf("wire alias traversal: %s", violations)
	}
}
