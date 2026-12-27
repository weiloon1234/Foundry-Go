// Package generate owns declaration analysis and deterministic Go generation.
package generate

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/publication"
)

const framework = frameworkinfo.ModulePath
const generatedHeader = publication.Header

type listedPackage struct {
	Dir, ImportPath, Name, Export string
	GoFiles, CgoFiles             []string
	IgnoredGoFiles                []string
	Imports, Match                []string
	CompiledGoFiles               []string
	ImportMap                     map[string]string
	DepOnly                       bool
	// Deps lists every transitive dependency.
	Deps   []string
	Module *listedModule
	Error  *struct{ Pos, Err string }
}
type source struct {
	name   string
	data   []byte
	syntax *ast.File
}
type packageInput struct {
	dir, path, name string
	// display is the module-relative directory used in diagnostics.
	display   string
	testFiles []source
	files     []source
	previous  map[string][]byte
	defined   map[string]bool
	// definedAt and methods locate handwritten declarations that generated
	// symbols must not redeclare.
	definedAt map[string]token.Pos
	methods   map[string]map[string]token.Pos
	goNames   []string
	fset      *token.FileSet
	importer  types.Importer
	types     *types.Package
	checked   *types.Package

	httpDependency   bool
	frameworkPackage bool
	testDefinedAt    map[string]token.Pos
	// persistenceDependent reports that the package's imports reach
	// database/orm or that it declares a model; persistence then retains its
	// complete check for recognition.
	persistenceDependent bool
	persistence          *persistenceSource
	enumTypes            map[*types.Named]bool
	unionTypes           map[*types.Named]*unionDeclaration
	documentation        *sourceDocumentation
	documentationInputs  []documentationInput
	// declarationsOnly is set for read-only analysis, which emits nothing.
	declarationsOnly bool
}

// A selected package can lack compiled exports on a fresh checkout. Analyze its
// handwritten declarations using already checked in-memory dependencies first.
// Full syntax is parsed once with module-relative names, so every diagnostic names
// the actual source path rather than an ambiguous basename.
func (g *packageGraph) loadPackage(ctx context.Context, path string) (*packageInput, error) {
	target := g.packages[path]
	absolute := target.Dir
	input := &packageInput{dir: absolute, path: target.ImportPath, name: target.Name, display: g.scope.display(absolute), fset: g.fset, previous: make(map[string][]byte), goNames: g.snapshot[absolute], importer: g}
	target.GoFiles = slices.Clone(target.GoFiles)
	sort.Strings(target.GoFiles)
	declared := false
	for _, name := range target.GoFiles {
		data, err := os.ReadFile(filepath.Join(absolute, name))
		if err != nil {
			return nil, err
		}
		if bytes.HasPrefix(data, []byte(generatedHeader+"\n")) {
			input.previous[name] = data
			continue
		}
		full, err := parser.ParseFile(input.fset, input.displayName(name), data, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		declared = declared || mayDeclare(data)
		input.files = append(input.files, source{name, data, full})
	}
	for _, path := range sortedNames(g.overlay) {
		name := filepath.Base(path)
		if filepath.Dir(path) != absolute {
			continue
		}
		if slices.Contains(target.GoFiles, name) {
			return nil, fmt.Errorf("proposed file %s already exists", input.displayName(name))
		}
		full, err := parser.ParseFile(input.fset, input.displayName(name), g.overlay[path], parser.ParseComments)
		if err != nil {
			return nil, err
		}
		declared = declared || mayDeclare(g.overlay[path])
		input.files = append(input.files, source{name, g.overlay[path], full})
	}
	input.httpDependency = g.httpDependencies[path]
	input.frameworkPackage = g.scope.path == framework
	input.persistenceDependent = g.importsPersistence(input.files)
	input.persistenceDependent = input.persistenceDependent || len(modelTypeSpecs(input.files)) != 0
	if !declared {
		// Without directives there is nothing to discover. The complete overlay
		// check still validates the package and supplies it to dependents.
		input.defined = make(map[string]bool)
		return input, nil
	}
	if err := input.testSymbols(ctx, g); err != nil {
		return nil, err
	}
	declarations, err := input.declarationFiles()
	if err != nil {
		return nil, err
	}
	config := types.Config{Importer: input.importer, IgnoreFuncBodies: true, DisableUnusedImportCheck: true}
	input.types, err = input.checkTypes(config, declarations, nil)
	if err != nil {
		return nil, fmt.Errorf("check source declarations: %w", err)
	}
	return input, nil
}

// displayName is a module-relative source or output path for diagnostics.
func (p *packageInput) displayName(name string) string { return p.output().DisplayName(name) }

// output is the package as the publisher sees it.
func (p *packageInput) output() publication.Package {
	return publication.Package{Dir: p.dir, Display: p.display, Previous: p.previous, Verify: p.verify}
}

// verify reports a handwritten or documentation input that changed since it was read.
func (p *packageInput) verify() error {
	if p.goNames != nil {
		names, err := goSourceNames(p.dir)
		if err != nil {
			return err
		}
		if !slices.Equal(names, p.goNames) {
			return fmt.Errorf("Go source file set changed during generation; retry")
		}
	}
	for _, file := range slices.Concat(p.files, p.testFiles) {
		current, err := os.ReadFile(filepath.Join(p.dir, file.name))
		if err != nil {
			return err
		}
		if !bytes.Equal(current, file.data) {
			return fmt.Errorf("source %s changed during generation; retry", p.displayName(file.name))
		}
	}
	for _, input := range p.documentationInputs {
		if err := checkDocumentationInput(input); err != nil {
			return err
		}
	}
	return nil
}

// check parses generated outputs once, rejects collisions with handwritten
// declarations at their source positions, then type-checks the full overlay.
// A package that can reach database/orm keeps that complete check's types for
// run-wide persistence-model recognition.
func (p *packageInput) check(outputs map[string][]byte, origins map[string]token.Position) error {
	files := make([]*ast.File, 0, len(p.files)+len(outputs))
	for _, file := range p.files {
		files = append(files, file.syntax)
	}
	names := sortedNames(outputs)
	generated := make(map[string]*ast.File, len(outputs))
	for _, name := range names {
		syntax, err := parser.ParseFile(p.fset, p.displayName(name), outputs[name], parser.ParseComments)
		if err != nil {
			return err
		}
		generated[name] = syntax
		files = append(files, syntax)
	}
	if err := p.checkGeneratedNames(generated, origins); err != nil {
		return err
	}
	config := types.Config{Importer: p.importer}
	var info *types.Info
	if p.persistenceDependent {
		info = persistenceInfo()
	}
	checked, err := p.checkTypes(config, files, info)
	if err != nil {
		return fmt.Errorf("check generated package overlay: %w", err)
	}
	p.checked = checked
	if info != nil {
		p.persistence = collectPersistenceSource(checked, info)
	}
	return nil
}

// maxTypeErrors bounds the mistakes one failed check lists.
const maxTypeErrors = 20

// checkTypes type-checks files as this package. Its error lists the mistakes in
// source order, one line each, so that one run shows all that this check finds.
func (p *packageInput) checkTypes(config types.Config, files []*ast.File, info *types.Info) (*types.Package, error) {
	// The checker reports the further places of a mistake as indented errors
	// right after it; mistakes keeps them together.
	var mistakes [][]types.Error
	config.Error = func(err error) {
		found := err.(types.Error)
		if last := len(mistakes) - 1; last >= 0 && strings.HasPrefix(found.Msg, "\t") {
			mistakes[last] = append(mistakes[last], found)
			return
		}
		mistakes = append(mistakes, []types.Error{found})
	}
	checked, err := config.Check(p.path, p.fset, files, info)
	if err == nil || len(mistakes) == 1 && len(mistakes[0]) == 1 {
		return checked, err
	}
	// Function bodies are checked after the declarations of every file.
	slices.SortStableFunc(mistakes, func(a, b []types.Error) int { return cmp.Compare(a[0].Pos, b[0].Pos) })
	var lines strings.Builder
	for i, mistake := range mistakes {
		if i == maxTypeErrors {
			fmt.Fprintf(&lines, "\n%d more type errors", len(mistakes)-i)
			break
		}
		for _, found := range mistake {
			lines.WriteString("\n" + found.Error())
		}
	}
	return nil, errors.New(lines.String())
}

// mayDeclare accepts both directives and likely misspellings for discovery.
func mayDeclare(data []byte) bool {
	for _, line := range bytes.Split(data, []byte("\n")) {
		if i := bytes.Index(line, []byte("//")); i >= 0 {
			if _, ok := directiveComment(string(line[i:])); ok {
				return true
			}
		}
	}
	return false
}

// hasDeclarationDirective reports whether a file attaches a Foundry directive to
// a type declaration. Directive validation remains owned by discovery.
func hasDeclarationDirective(name string, data []byte) (bool, error) {
	syntax, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return false, err
	}
	for _, decl := range syntax.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			comments := spec.(*ast.TypeSpec).Doc
			if comments == nil {
				comments = gen.Doc
			}
			if comments == nil {
				continue
			}
			for _, comment := range comments.List {
				if _, candidate := directiveComment(comment.Text); candidate {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func goSourceNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func sortedNames[V any](items map[string]V) []string {
	names := make([]string, 0, len(items))
	for name := range items {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
