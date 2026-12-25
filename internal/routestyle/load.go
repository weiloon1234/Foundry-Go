// Package routestyle checks typed route declarations without changing request execution.
package routestyle

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"sort"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/funcalias"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

// Load includes test sources and honours the selected module's build configuration.
// Loading failures are errors, never an empty successful check.
func Load(ctx context.Context, dir string, patterns []string) ([]*generate.AnalysisPackage, error) {
	return generate.LoadAnalysis(ctx, dir, patterns)
}

func check(ctx context.Context, dir string, patterns []string) (result []diagnostic.Diagnostic, resultErr error) {
	defer func() {
		if ctx.Err() != nil {
			result = nil
			resultErr = ctx.Err()
		}
	}()
	pkgs, err := Load(ctx, dir, patterns)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for _, pkg := range pkgs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		a := NewAnalysis(pkg.TypesInfo, pkg.Fset)
		a.Context = ctx
		a.HTTPDependencies = pkg.HTTPDependencies
		a.Importer = pkg.Importer
		for _, file := range pkg.Syntax {
			a.Index(file)
		}
		a.Declarations = pkg.Declarations
		for _, file := range pkg.Syntax {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			for _, d := range a.CheckFile(file) {
				key := d.String()
				if !seen[key] {
					seen[key] = true
					result = append(result, d)
				}
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Rule.ID < b.Rule.ID
	})
	return result, nil
}

// Analysis retains one package's type information and function-alias definitions.
type Analysis struct {
	Context          context.Context
	Info             *types.Info
	Files            *token.FileSet
	aliases          funcalias.Index
	stages           map[*types.Package]map[*types.TypeName]bool
	HTTPDependencies map[string]bool
	Declarations     map[string]generate.TransportDeclaration
	Importer         types.Importer
}

func NewAnalysis(info *types.Info, files *token.FileSet) *Analysis {
	return &Analysis{Context: context.Background(), stages: make(map[*types.Package]map[*types.TypeName]bool), Info: info, Files: files, aliases: make(funcalias.Index), Declarations: make(map[string]generate.TransportDeclaration)}
}
func (a *Analysis) Index(file *ast.File) {
	if a.Context.Err() != nil {
		return
	}
	for _, d := range generate.TransportDeclarations(a.Info, a.Files, file) {
		a.Declarations[d.Key] = d
	}
	a.aliases.Add(a.Context, a.Info, file)
}

// Function is the function that expr names, see funcalias.Index.
func (a *Analysis) Function(expr ast.Expr) *types.Func {
	return a.aliases.Function(a.Context, a.Info, expr)
}
