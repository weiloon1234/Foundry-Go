package main

import (
	"cmp"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docrefs"
	"github.com/weiloon1234/Foundry-Go/internal/docsource"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
)

// goQualifier matches the package name of an exported selector, such as orm.Eq.
var goQualifier = regexp.MustCompile(`(?:^|[^\w.])([a-z]\w*)\.[A-Z]`)

// checkAgentEntry requires a guide's Agent entry to link every recipe of the
// guide, because a reader looks for the task there and opens only that section.
// A guide without an Agent entry promises no such list.
func checkAgentEntry(cache *markdown.Cache, document docsource.Document, anchors docrefs.Anchors) error {
	if len(document.AgentLines) == 0 {
		return nil
	}
	parsed, err := cache.Read(document.Path, document.Original)
	if err != nil {
		return err
	}
	missing := anchors.Lines()
	for _, node := range parsed.Inlines {
		if node.Kind == markdown.Link && slices.Contains(document.AgentLines, node.First) {
			delete(missing, strings.TrimPrefix(node.Destination, "#"))
		}
	}
	var failures []diagnostic.Diagnostic
	for id, line := range missing {
		if strings.HasPrefix(id, "recipe-") {
			failures = append(failures, diagnostic.DocAgentEntry.At(document.Path, line, 0).Say(fmt.Sprintf("recipe %q", id), "missing from the guide's Agent entry").To("add one line that links it there"))
		}
	}
	slices.SortFunc(failures, func(a, b diagnostic.Diagnostic) int { return cmp.Compare(a.Line, b.Line) })
	errs := make([]error, len(failures))
	for i, failure := range failures {
		errs[i] = failure.Err()
	}
	return errors.Join(errs...)
}

// checkGuideImports requires the framework's module path in a guide whose Go
// examples use a framework package. An excerpt shows no import list, so without
// the path a reader has to guess where the package lives.
func checkGuideImports(root string, document docsource.Document) error {
	if strings.Contains(string(document.Rendered), frameworkinfo.ModulePath) {
		return nil
	}
	for _, inclusion := range document.Inclusions {
		if path.Ext(inclusion.Source) != ".go" {
			continue
		}
		data, err := markdown.ReadFile(root, inclusion.Source, markdown.MaxSourceBytes)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), inclusion.Source, data, parser.ImportsOnly)
		if err != nil {
			return err
		}
		framework := make(map[string]bool)
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil || !strings.HasPrefix(imported, frameworkinfo.ModulePath+"/") {
				continue
			}
			name := path.Base(imported)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			framework[name] = true
		}
		block := strings.Join(strings.Split(string(data), "\n")[inclusion.First-1:inclusion.Last], "\n")
		for _, match := range goQualifier.FindAllStringSubmatch(block, -1) {
			if framework[match[1]] {
				return diagnostic.DocBinding.At(document.Path, inclusion.Line, 0).Say(fmt.Sprintf("framework package %q", match[1]), "used without its import path").
					To("add a line such as: Framework imports from `" + frameworkinfo.ModulePath + "`: `database/orm`.").Err()
			}
		}
	}
	return nil
}
