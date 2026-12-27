package generate

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
)

// AnalysisPackage retains complete function bodies for read-only source tooling.
// Generation's declaration-only pass remains independent of this check.
type AnalysisPackage struct {
	Types            *types.Package
	TypesInfo        *types.Info
	Fset             *token.FileSet
	Syntax           []*ast.File
	HTTPDependencies map[string]bool
	Declarations     map[string]TransportDeclaration
	// Importer completes a package that Types knows only through another one.
	Importer types.Importer
}

// LoadAnalysis type-checks the selected packages and their tests from source. Like
// generation, it needs compiled export data only for what the consumer's module
// imports from outside, so that the packages of the module are never compiled.
// A project with syntax or type errors fails with those of every package whose
// imports are correct. Mistakes that only the compiler finds are not reported.
func LoadAnalysis(ctx context.Context, dir string, patterns []string) ([]*AnalysisPackage, error) {
	return loadAnalysis(ctx, dir, patterns, true)
}

// LoadModule type-checks every package of the module that dir is in, and of the
// other modules of its workspace, without tests, for a check that must know what
// the whole application declares.
func LoadModule(ctx context.Context, dir string) ([]*AnalysisPackage, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	scope, err := loadModuleScope(ctx, root)
	if err != nil {
		return nil, err
	}
	patterns := []string{"work"}
	if scope.vendor {
		// work would also select the vendored packages.
		if patterns, err = mainModules(ctx, root); err != nil {
			return nil, err
		}
	}
	return loadAnalysis(ctx, root, patterns, false)
}

// LoadDependency loads one package the module in dir depends on, by import path
// and without its tests, so that tooling can read declarations its own patterns
// did not select. The tests of a dependency may need modules the consumer lacks.
func LoadDependency(ctx context.Context, dir, path string) (*AnalysisPackage, error) {
	packages, err := loadAnalysis(ctx, dir, []string{path}, false)
	if err != nil {
		return nil, err
	}
	return packages[0], nil
}

func loadAnalysis(ctx context.Context, dir string, patterns []string, tests bool) (result []*AnalysisPackage, resultErr error) {
	defer func() {
		if ctx.Err() != nil {
			result = nil
			resultErr = ctx.Err()
		}
		resultErr = ownSourceDiagnostic(resultErr)
	}()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if dir == "" {
		dir = "."
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	scope, err := loadModuleScope(ctx, root)
	if err != nil {
		return nil, err
	}
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	for _, pattern := range patterns {
		if strings.HasPrefix(pattern, "-") {
			return nil, fmt.Errorf("package patterns cannot be flags")
		}
	}
	g := &packageGraph{root: root, scope: scope, fset: token.NewFileSet(), exports: make(map[string]string), checked: make(map[string]*types.Package)}
	// A failed listing still names the packages that it could load. Their errors are
	// reported beside its own.
	sources, fromSource, listing := g.listSources(ctx, patterns, tests)
	problems, err := g.listExports(ctx, sources, fromSource)
	if err != nil {
		return nil, err
	}
	reported := make(map[string]bool)
	declarations := make(map[string]TransportDeclaration)
	for _, pkg := range sources {
		// The errors of a package without its imports only follow from reported ones.
		if (listing != nil || len(problems) != 0) && slices.ContainsFunc(pkg.Imports, g.unavailable) {
			continue
		}
		analysis, found, err := g.checkSource(ctx, pkg)
		if err != nil {
			return nil, err
		}
		if len(found) != 0 {
			var messages []string
			for _, e := range found {
				// Like the compiler, name an error once for a line. The check of a
				// package with its tests also repeats the errors of the package alone.
				key := fmt.Sprintf("%s:%d: %s", e.Pos.Filename, e.Pos.Line, e.Msg)
				if !reported[key] {
					reported[key] = true
					messages = append(messages, e.Error())
				}
			}
			if len(messages) != 0 {
				problems = append(append(problems, "# "+pkg.ImportPath), messages...)
			}
			continue
		}
		g.checked[pkg.ImportPath] = analysis.Types
		analysis.Declarations = declarations
		if g.owns(pkg) && scope.path != framework {
			for _, file := range analysis.Syntax {
				for _, d := range transportDeclarations(analysis.Types.Path(), g.fset, file) {
					declarations[d.Key] = d
				}
			}
		}
		if !pkg.DepOnly {
			result = append(result, analysis)
		}
	}
	switch text := strings.Join(problems, "\n"); {
	case listing != nil && text != "":
		return nil, fmt.Errorf("%w\n%s", listing, text)
	case listing != nil:
		return nil, listing
	case text != "":
		return nil, fmt.Errorf("load consumer Go packages: %s", text)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("no Go packages matched")
	}
	return result, nil
}

// owns reports whether a listed package belongs to the consumer's module.
func (g *packageGraph) owns(pkg listedPackage) bool {
	return pkg.Module != nil && pkg.Module.Path == g.scope.path
}

// listSources lists the packages to check from source, dependencies first: the
// selected ones, those of the consumer's module, and each package outside that
// imports one of them. Export data of the last kind would describe the types of
// the module a second time, and Go would not treat the two as identical.
// fromSource tells for each package that loaded without an error whether it is one
// of them.
func (g *packageGraph) listSources(ctx context.Context, patterns []string, tests bool) (sources []listedPackage, fromSource map[string]bool, err error) {
	arguments := append([]string{"list"}, g.scope.listFlags()...)
	if tests {
		arguments = append(arguments, "-test")
	}
	// A profile changes no type, but go list would repeat every dependency for it.
	// EmbedFiles is requested because a missing embedded file is then an error.
	arguments = append(arguments, "-pgo=off", "-deps", "-json=Dir,ImportPath,Name,GoFiles,CgoFiles,CompiledGoFiles,EmbedFiles,Imports,ImportMap,DepOnly,Deps,Module,Error")
	list := func(flags ...string) error {
		sources, fromSource = nil, make(map[string]bool)
		return g.goList(ctx, slices.Concat(arguments, flags, []string{"--"}, patterns), func(pkg listedPackage) {
			if pkg.ImportPath == framework+"/http" {
				g.httpDependencies = httpDependencySet(pkg.Deps)
			}
			if pkg.Error != nil || generatedTestMain(pkg) {
				return
			}
			// A package that has only tests has no export data to ask for.
			fromSource[pkg.ImportPath] = !pkg.DepOnly || g.owns(pkg) || len(pkg.GoFiles)+len(pkg.CgoFiles) == 0 ||
				slices.ContainsFunc(pkg.Imports, func(path string) bool { return fromSource[path] })
			if fromSource[pkg.ImportPath] {
				sources = append(sources, pkg)
			}
		})
	}
	err = list()
	// Only cgo can say which Go files it writes for a package with C code. When it
	// cannot, the packages without C code are still checked.
	usesCgo := func(pkg listedPackage) bool { return len(pkg.CgoFiles) != 0 }
	if slices.ContainsFunc(sources, usesCgo) {
		loaded, known := sources, fromSource
		if err = list("-compiled"); err != nil {
			sources, fromSource = slices.DeleteFunc(loaded, usesCgo), known
		}
	}
	return sources, fromSource, err
}

// listExports locates the export data of the other packages that sources import and
// of everything that these import. problems holds the errors of those that do not
// compile.
func (g *packageGraph) listExports(ctx context.Context, sources []listedPackage, fromSource map[string]bool) (problems []string, err error) {
	g.compiled = g.exportImporter()
	outside := make(map[string]bool)
	for _, pkg := range sources {
		for _, path := range pkg.Imports {
			if source, loaded := fromSource[path]; loaded && !source && path != "unsafe" {
				outside[path] = true
			}
		}
	}
	if len(outside) == 0 {
		return nil, nil
	}
	arguments := append([]string{"list"}, g.scope.listFlags()...)
	arguments = append(arguments, "-e", "-deps", "-export", "-json=ImportPath,Export,Error", "--")
	err = g.goList(ctx, append(arguments, sortedNames(outside)...), func(pkg listedPackage) {
		if pkg.Export != "" {
			g.exports[pkg.ImportPath] = pkg.Export
		}
		// listSources already returned the error of a package that did not load.
		if _, loaded := fromSource[pkg.ImportPath]; loaded && pkg.Error != nil {
			problems = append(problems, strings.TrimSpace(pkg.Error.Err))
		}
	})
	return problems, err
}

// unavailable reports whether an import was not found or did not compile.
func (g *packageGraph) unavailable(path string) bool {
	return path != "C" && path != "unsafe" && g.checked[path] == nil && g.exports[path] == ""
}

// checkSource type-checks one listed package from its files. It returns the syntax
// or type errors of a package that has any in found, in source order.
func (g *packageGraph) checkSource(ctx context.Context, pkg listedPackage) (analysis *AnalysisPackage, found scanner.ErrorList, err error) {
	analysis = &AnalysisPackage{Fset: g.fset, HTTPDependencies: g.httpDependencies, Importer: variantImporter{g, pkg.ImportMap}, TypesInfo: &types.Info{
		Types: make(map[ast.Expr]types.TypeAndValue), Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object),
		Instances: make(map[*ast.Ident]types.Instance), Selections: make(map[*ast.SelectorExpr]*types.Selection), Implicits: make(map[ast.Node]types.Object),
	}}
	files := pkg.CompiledGoFiles
	if len(files) == 0 {
		files = pkg.GoFiles
	}
	for _, name := range files {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if !filepath.IsAbs(name) {
			name = filepath.Join(pkg.Dir, name)
		}
		file, err := parser.ParseFile(g.fset, name, nil, parser.ParseComments)
		var invalid scanner.ErrorList
		if errors.As(err, &invalid) {
			// Later syntax errors in a file mostly follow from its first.
			found.Add(g.sourcePosition(invalid[0].Pos), invalid[0].Msg)
		} else if err != nil {
			return nil, nil, err
		}
		analysis.Syntax = append(analysis.Syntax, file)
	}
	if len(found) == 0 {
		config := types.Config{Importer: analysis.Importer, Error: func(err error) {
			e := err.(types.Error)
			// A tab marks a second place that belongs to the error before it.
			if place, ok := strings.CutPrefix(e.Msg, "\t"); ok {
				found[len(found)-1].Msg += "\n\t" + g.sourcePosition(e.Fset.Position(e.Pos)).String() + ": " + place
				return
			}
			found.Add(g.sourcePosition(e.Fset.Position(e.Pos)), e.Msg)
		}}
		if pkg.Module != nil && pkg.Module.GoVersion != "" {
			config.GoVersion = "go" + pkg.Module.GoVersion
		}
		path, _, _ := strings.Cut(pkg.ImportPath, " [")
		analysis.Types, err = config.Check(path, g.fset, analysis.Syntax, analysis.TypesInfo)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err != nil && len(found) == 0 {
			return nil, nil, fmt.Errorf("check %s: %w", path, err)
		}
	}
	found.Sort()
	return analysis, found, nil
}

// sourcePosition makes the file name of position relative to the module.
func (g *packageGraph) sourcePosition(position token.Position) token.Position {
	position.Filename = g.scope.display(position.Filename)
	return position
}

// variantImporter resolves the imports of one package. For a test, Go can compile a
// package again with the test files; the import path then means that variant.
type variantImporter struct {
	graph    *packageGraph
	variants map[string]string
}

func (i variantImporter) Import(path string) (*types.Package, error) {
	if variant, ok := i.variants[path]; ok {
		path = variant
	}
	pkg, err := i.graph.Import(path)
	if err == nil && pkg.Name() == "" {
		return nil, fmt.Errorf("no non-test Go files in %s", path)
	}
	return pkg, err
}

// generatedTestMain reports the main package that go list writes for a test binary.
// A command in a directory named like app.test is an ordinary package.
func generatedTestMain(pkg listedPackage) bool {
	return pkg.Name == "main" && strings.HasSuffix(pkg.ImportPath, ".test") &&
		slices.ContainsFunc(pkg.GoFiles, filepath.IsAbs)
}
