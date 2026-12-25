package generate

import (
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/publication"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Options targets an existing consumer Go package or a recursive package tree. Check validates output
// without creating locks, stage directories, or modifying any project file.
type Options struct {
	Dir       string
	Check     bool
	Recursive bool
	// Framework identifies the framework release rendering output, normally the
	// running tool's build. A known version that differs from the consumer's
	// selected framework fails before any output is published, though an
	// interrupted publication is recovered first unless Check is set. Leave it
	// empty in development builds, where no release version is available.
	Framework   frameworkinfo.Build
	listExports exportLister
}

// Report and Recovery stay in this package because the v1 signatures of
// plugin/assets and plugin/scaffold name them.
type Report struct {
	Written, Removed []string
	// Stale explains each difference found by a check, without file contents.
	Stale []StaleFile
}

// Recovery reports whether an interrupted publication was kept or rolled back.
type Recovery publication.Recovery

// StaleFile is one generation-owned or managed target that differs.
type StaleFile struct {
	Path   string
	Reason StaleReason
}

// StaleReason distinguishes absent/obsolete output from content, comment and
// layout-only differences and ownership manifests.
type StaleReason string

const (
	StaleMissing    StaleReason = "missing"
	StaleObsolete   StaleReason = "obsolete"
	StaleContent    StaleReason = "content differs"
	StaleComments   StaleReason = "comments differ"
	StaleFormatting StaleReason = "formatting differs"
	StaleManifest   StaleReason = "ownership manifest differs"
)

const maxReportedStale = 50

// Generate analyzes declarations, renders deterministic output and type-checks
// the complete package overlay before publishing any generated source.
func Generate(ctx context.Context, options Options) (result Report, resultErr error) {
	// Diagnostics here are produced by our source parser, compiler and publisher;
	// no application callbacks execute during generation.
	defer func() {
		resultErr = ownSourceDiagnostic(resultErr)
	}()
	var report Report
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if options.Dir == "" {
		options.Dir = "."
	}
	tree, err := prepareRecovery(ctx, options)
	if err != nil {
		return report, err
	}
	graph, err := loadGraph(ctx, options.Dir, options.Recursive, tree, nil, options.listExports)
	if err != nil {
		return report, err
	}
	if err := graph.checkFramework(options.Framework); err != nil {
		return report, err
	}
	writes, err := graph.prepare(ctx)
	if err != nil {
		return report, err
	}
	return finishGeneration(ctx, options, graph, writes)
}

func finishGeneration(ctx context.Context, options Options, graph *packageGraph, writes []packageWrite) (Report, error) {
	var report Report
	targets := publicationWrites(writes)
	plan, err := publication.Combine(graph.root, targets)
	if err != nil {
		return report, err
	}
	for _, name := range sortedNames(plan.Changes) {
		report.Stale = append(report.Stale, StaleFile{Path: name, Reason: staleReason(name, plan)})
		if filepath.Base(name) == frameworkinfo.GenerationManifest {
			continue
		}
		if plan.Changes[name] == nil {
			report.Removed = append(report.Removed, name)
		} else {
			report.Written = append(report.Written, name)
		}
	}
	if len(plan.Changes) == 0 || options.Check {
		// No publication rechecks the tree under its lock; verify the inputs
		// did not change while this result was prepared.
		for _, target := range targets {
			if err := publication.Check(target.Package, target.Plan); err != nil {
				return report, err
			}
		}
		if err := graph.checkSourceTree(); err != nil {
			return report, err
		}
	}
	if len(plan.Changes) == 0 {
		return report, nil
	}
	if options.Check {
		return report, staleError(graph.scope.display(graph.root), report.Stale)
	}
	if err := publication.Publish(ctx, graph.root, targets, graph.checkSourceTree, nil); err != nil {
		return Report{}, err
	}
	return report, nil
}

// checkFramework rejects a verified difference between the rendering tool and
// the framework version the consumer compiles against.
func (g *packageGraph) checkFramework(build frameworkinfo.Build) error {
	if g.framework == nil {
		return nil
	}
	selection := frameworkinfo.Selection{Path: g.framework.Path, Main: g.framework.Main, Version: g.framework.Version}
	if replace := g.framework.Replace; replace != nil {
		selection.Path = replace.Path
		selection.Version, selection.Local = replace.Version, replace.Version == ""
	}
	_, err := build.Check(selection)
	return err
}

func staleError(root string, stale []StaleFile) error {
	const fix = "run foundry generate"
	failures := make([]error, 0, min(len(stale), maxReportedStale+1)+1)
	for i, file := range stale {
		if i == maxReportedStale {
			failures = append(failures, diagnostic.GeneratedStale.At(root, 0, 0).Say("", fmt.Sprintf("%d more generated files are stale", len(stale)-i)).To(fix).Err())
			break
		}
		failures = append(failures, diagnostic.GeneratedStale.At(file.Path, 0, 0).Say("", fmt.Sprintf("generated output is stale (%s)", file.Reason)).To(fix).Err())
	}
	failures = append(failures, safeerror.New("scope: "+root+"; run foundry generate with the same --dir and --recursive as this check"))
	return safeerror.Join("check failed", failures...)
}

func staleReason(name string, plan publication.Plan) StaleReason {
	before, after := plan.Before[name], plan.Changes[name]
	switch {
	case filepath.Base(name) == frameworkinfo.GenerationManifest:
		return StaleManifest
	case after == nil:
		return StaleObsolete
	case !before.Exists:
		return StaleMissing
	}
	withComments, err := sameGoTokens(before.Data, after, true)
	if err == nil && withComments {
		return StaleFormatting
	}
	withoutComments, err := sameGoTokens(before.Data, after, false)
	if err == nil && withoutComments {
		return StaleComments
	}
	return StaleContent
}

// sameGoTokens compares scanned Go tokens, ignoring layout and optionally
// comments. Non-Go targets compare as content.
func sameGoTokens(before, after []byte, comments bool) (bool, error) {
	a, err := goTokens(before, comments)
	if err != nil {
		return false, err
	}
	b, err := goTokens(after, comments)
	if err != nil {
		return false, err
	}
	if len(a) != len(b) {
		return false, nil
	}
	for i := range a {
		if a[i] != b[i] {
			return false, nil
		}
	}
	return true, nil
}

func goTokens(data []byte, comments bool) ([]string, error) {
	fset := token.NewFileSet()
	file := fset.AddFile("output.go", -1, len(data))
	var failed bool
	var scan scanner.Scanner
	mode := scanner.Mode(0)
	if comments {
		mode = scanner.ScanComments
	}
	scan.Init(file, data, func(token.Position, string) { failed = true }, mode)
	var result []string
	for {
		_, kind, literal := scan.Scan()
		if kind == token.EOF {
			break
		}
		if kind == token.SEMICOLON && literal == "\n" {
			literal = ";"
		}
		if kind == token.COMMENT {
			literal = strings.TrimRight(literal, "\r")
		}
		result = append(result, kind.String()+":"+literal)
	}
	if failed {
		return nil, fmt.Errorf("unscannable Go source")
	}
	return result, nil
}

// prepareRecovery recovers interrupted publications below the target, then
// returns the source walk shared with package discovery. A recovered tree may
// differ from the first walk, so it is walked again only in that case.
func prepareRecovery(ctx context.Context, options Options) (*generationTree, error) {
	dir, err := filepath.Abs(options.Dir)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if err := publication.RejectAncestor(dir); err != nil {
		return nil, err
	}
	tree, err := walkGenerationTree(ctx, dir, options.Recursive)
	if err != nil {
		return nil, err
	}
	recovered := false
	// Parents sort before descendants; a root graph journal is recovered first.
	for _, path := range sortedNames(tree.dirs) {
		if _, err := os.Lstat(filepath.Join(path, publication.LockName)); err == nil {
			if options.Check {
				return nil, fmt.Errorf("generation publication is active or interrupted; retry after it completes or run foundry generate --recover --dir %s", path)
			}
			if _, err := publication.Recover(ctx, path); err != nil {
				return nil, err
			}
			recovered = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if recovered {
		return walkGenerationTree(ctx, dir, options.Recursive)
	}
	return tree, nil
}

// ownSourceDiagnostic marks parser, compiler and publication errors at their
// source-tooling boundary. These operations do not invoke application callbacks.
func ownSourceDiagnostic(err error) error {
	if err == nil {
		return nil
	}
	return safeerror.Owned(err.Error(), err)
}
