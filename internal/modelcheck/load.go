// Package modelcheck checks that table-backed models are declared only through the generator,
// that the migrations' CHECK constraints on enum columns accept the enum's cases, that
// migration functions are registered, that no statement drops the result of a query builder
// and that no model insert omits a required field.
package modelcheck

import (
	"context"
	"maps"
	"path/filepath"
	"sort"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

// Load includes test sources and honours the selected module's build configuration.
// Loading failures are errors, never an empty successful check.
func Load(ctx context.Context, dir string, patterns []string) ([]*generate.AnalysisPackage, error) {
	return generate.LoadAnalysis(ctx, dir, patterns)
}

// Report is what Check found and what it examined.
type Report struct {
	Findings []diagnostic.Diagnostic
	// EnumColumns is the number of enum columns of the models, without those whose
	// enum or values= option already has a finding; EnumCompared those whose CHECK
	// constraints the rule read and compared with the enum.
	EnumColumns, EnumCompared int
	// Inserts is the number of judged insert calls of declared models outside test
	// files; InsertsCompared those whose assignment lists the rule read completely.
	Inserts, InsertsCompared int
}

// Check inspects packages below dir matching patterns for handwritten table declarations,
// enum CHECK lists that disagree with their enum, unregistered migration functions,
// dropped results of query builders and inserts that omit a required field.
func Check(ctx context.Context, dir string, patterns []string) (report Report, resultErr error) {
	defer func() {
		if ctx.Err() != nil {
			report = Report{}
			resultErr = ctx.Err()
		}
	}()
	var result []diagnostic.Diagnostic
	pkgs, err := Load(ctx, dir, patterns)
	if err != nil {
		return Report{}, err
	}
	analyses, err := analyse(ctx, pkgs)
	if err != nil {
		return Report{}, err
	}
	seen := make(map[string]bool)
	for i, pkg := range pkgs {
		if ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		a := analyses[i]
		for _, d := range a.CheckPackage(pkg.Syntax) {
			key := d.String()
			if !seen[key] {
				seen[key] = true
				result = append(result, d)
			}
		}
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Report{}, err
	}
	analysisByPackage := make(map[*generate.AnalysisPackage]*Analysis, len(pkgs))
	for i, pkg := range pkgs {
		analysisByPackage[pkg] = analyses[i]
	}
	load := cachedLoad(func(path string) (*generate.AnalysisPackage, error) {
		return generate.LoadDependency(ctx, root, path)
	})
	enumFindings, stats := checkEnumLists(root, pkgs, analysisByPackage, load)
	inserts := checkInserts(pkgs, analyses, load, func() ([]*generate.AnalysisPackage, []*Analysis, error) {
		module, err := generate.LoadModule(ctx, root)
		if err != nil {
			return nil, nil, err
		}
		analyses, err := analyse(ctx, module)
		return module, analyses, err
	})
	for _, d := range append(enumFindings, inserts.findings()...) {
		key := d.String()
		if !seen[key] {
			seen[key] = true
			result = append(result, d)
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
		return a.Subject < b.Subject
	})
	return Report{Findings: result, EnumColumns: stats.Fields, EnumCompared: stats.Compared, Inserts: len(inserts), InsertsCompared: inserts.compared()}, nil
}

// analyse prepares one Analysis for each package. They share the parameters that
// reach a table name, so a helper of one package is known in every other.
func analyse(ctx context.Context, pkgs []*generate.AnalysisPackage) ([]*Analysis, error) {
	analyses := make([]*Analysis, len(pkgs))
	nameParameters := make(map[declarationFunction][]int)
	for i, pkg := range pkgs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		a := NewAnalysis(pkg.TypesInfo, pkg.Fset)
		a.Package = pkg.Types
		a.Context = ctx
		for _, file := range pkg.Syntax {
			a.Index(file)
		}
		maps.Copy(nameParameters, a.declarationNameParameters(pkg.Syntax))
		a.nameParameters = nameParameters
		analyses[i] = a
	}
	return analyses, nil
}

// cachedLoad loads each package once, also one that fails to load.
func cachedLoad(load func(path string) (*generate.AnalysisPackage, error)) func(path string) (*generate.AnalysisPackage, error) {
	type result struct {
		pkg *generate.AnalysisPackage
		err error
	}
	loaded := make(map[string]result)
	return func(path string) (*generate.AnalysisPackage, error) {
		r, done := loaded[path]
		if !done {
			r.pkg, r.err = load(path)
			loaded[path] = r
		}
		return r.pkg, r.err
	}
}
