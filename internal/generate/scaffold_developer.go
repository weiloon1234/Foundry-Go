package generate

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
)

func (o ScaffoldOptions) hasSlots() bool {
	return len(o.Translated)+len(o.Attachment)+len(o.Attachments)+len(o.Metadata) != 0
}

// modelSlotImports validates the slot field names and disk of a model scaffold
// and returns the model, ORM, slot-kind and storage packages its file imports.
// developerScaffoldImports adds the slot binding packages.
func modelSlotImports(options ScaffoldOptions) ([]string, error) {
	imports := []string{framework + "/model", ormPackage}
	seen := map[string]bool{"ID": true}
	for _, kind := range []struct {
		names []string
		flag  string
		path  string
	}{{options.Translated, "--translated", "/translations"}, {options.Attachment, "--attachment", "/attachments"}, {options.Attachments, "--attachments", "/attachments"}, {options.Metadata, "--metadata", "/metadata"}} {
		for _, name := range kind.names {
			if len(name) > 128 || !token.IsIdentifier(name) || !ast.IsExported(name) || reservedExtensionSlotNames[name] || seen[name] {
				return nil, fmt.Errorf("%s needs distinct exported Go field names other than ID, From and All", kind.flag)
			}
			seen[name] = true
		}
		if len(kind.names) != 0 && !strings.HasSuffix(imports[len(imports)-1], kind.path) {
			imports = append(imports, framework+kind.path)
		}
	}
	attachments := len(options.Attachment)+len(options.Attachments) != 0
	if attachments != (options.Disk != "") {
		return nil, fmt.Errorf("--disk names the storage disk of attachment slots; use it exactly when --attachment or --attachments is set")
	}
	if attachments {
		// storage.DiskID accepts semantic identifiers.
		if !identifier.Semantic(options.Disk) {
			return nil, fmt.Errorf("--disk needs a semantic storage disk ID")
		}
		imports = append(imports, framework+"/storage")
	}
	return imports, nil
}

func developerScaffoldImports(options ScaffoldOptions) ([]string, error) {
	switch options.Kind {
	case ModelScaffold:
		if !sqlname.Table(options.Table) || options.ID != "" {
			return nil, fmt.Errorf("model scaffold requires --table; --id is not a model option")
		}
		imports, err := modelSlotImports(options)
		if err != nil || !options.hasSlots() {
			return imports, err
		}
		// Handwritten slot handles use the ordinary framework binding packages.
		return append(imports, framework+"/extensions", framework+"/extensions/slots"), nil
	case DTOScaffold:
		if options.ID != "" {
			return nil, fmt.Errorf("DTO identity comes from its Go type; omit --id")
		}
		if options.HTTP == routecontract.HTTPError {
			return []string{framework + "/http"}, nil
		}
		return nil, nil
	case JobScaffold:
		if !identifier.Semantic(options.Queue) {
			return nil, fmt.Errorf("job scaffold requires a semantic --queue")
		}
		return []string{framework + "/jobs", framework + "/fault"}, nil
	case CommandScaffold:
		return []string{framework + "/cli", framework + "/foundation", framework + "/fault"}, nil
	}
	return nil, fmt.Errorf("unsupported developer scaffold")
}

func renderDeveloperScaffold(pkg string, options ScaffoldOptions) (string, error) {
	switch options.Kind {
	case ModelScaffold:
		return renderORMModel(pkg, options)
	case DTOScaffold:
		if options.HTTP == routecontract.HTTPError {
			return fmt.Sprintf("package %s\n\nimport foundryhttp %q\n\n//foundry:dto http=%s\ntype %s struct {\n Code foundryhttp.ErrorCode `json:\"code\"`\n}\n", pkg, framework+"/http", options.HTTP, options.Name), nil
		}
		directive := "//foundry:dto"
		if options.Role != "" {
			directive += " role=" + options.Role
		}
		if options.HTTP != "" {
			directive += " http=" + options.HTTP
		}
		return fmt.Sprintf(`package %s

%s
type %s struct {}
`, pkg, directive, options.Name), nil
	case JobScaffold:
		return fmt.Sprintf(`package %s

import (
	"context"
	%q
	%q
)

type %s struct {}

func %sJob() jobs.Definition[%s] {
	return jobs.Define[%s](%q, 1, jobs.DefaultPolicy(%q))
}

func Handle%s(ctx context.Context, input %s) error {
	return fault.New(fault.Invalid, %q)
}
`, pkg, framework+"/jobs", framework+"/fault", options.Name, options.Name, options.Name, options.Name, options.ID, options.Queue, options.Name, options.Name, "job "+options.ID+" has not been implemented"), nil
	case CommandScaffold:
		return fmt.Sprintf(`package %s

import (
	"context"
	"flag"
	%q
	%q
	%q
)

type %sArguments struct {}

func %sCommand() cli.Command[%sArguments] {
	return cli.Define(%q, %q, cli.Flags(func(flags *flag.FlagSet, args *%sArguments) {
	}, nil))
}

func New%s(resolver foundation.Resolver) (cli.Handler[%sArguments], error) {
	return func(ctx context.Context, args %sArguments, streams cli.Streams) error {
		return fault.New(fault.Invalid, %q)
	}, nil
}
`, pkg, framework+"/cli", framework+"/foundation", framework+"/fault", options.Name, options.Name, options.Name, options.ID, "Implement "+options.Name, options.Name, options.Name, options.Name, options.Name, "command "+options.ID+" has not been implemented"), nil
	}
	return "", fmt.Errorf("unsupported developer scaffold")
}
