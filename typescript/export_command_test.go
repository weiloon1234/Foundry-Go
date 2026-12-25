package typescript_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

func TestExportCommandPublishesFromApplicationSources(t *testing.T) {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "notes.read", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/notes"))
	endpoint := foundryhttp.ConfigureEndpoint(foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(200, contract.StringJSON[string]())), foundryhttp.Documentation(foundryhttp.RouteDocumentation{Summary: "Read notes */ safely", Deprecated: true}))
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (string, error) {
		t.Fatal("export ran a handler")
		return "", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	sources := func(context.Context, foundation.Resolver) (manifest.Sources, error) {
		return manifest.Sources{HTTP: router}, nil
	}
	if _, err := typescript.ExportCommand("contracts.export", openapi.Options{Title: "Notes"}, sources); !errors.Is(err, fault.Invalid) {
		t.Fatal("missing API version accepted", err)
	}
	declaration, err := typescript.ExportCommand("contracts.export", openapi.Options{Title: "Notes", APIVersion: "1"}, sources)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cli.New(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func(args ...string) (string, error) {
		invocation, err := registry.Parse(append([]string{"contracts.export"}, args...), &bytes.Buffer{})
		if err != nil {
			return "", err
		}
		var out bytes.Buffer
		err = invocation.Run(t.Context(), nil, cli.Streams{In: strings.NewReader(""), Out: &out, Err: &bytes.Buffer{}})
		return out.String(), err
	}
	if _, err := run(); cli.Status(err) != cli.InvalidUsage {
		t.Fatal("missing --dir accepted", err)
	}
	if output, err := run("--dir", dir); err != nil || !strings.Contains(output, "Generated 5 client artifact(s)") {
		t.Fatalf("export = %q, %v", output, err)
	}
	if output, err := run("--dir", dir, "--check"); err != nil || !strings.Contains(output, "current") {
		t.Fatalf("check = %q, %v", output, err)
	}
	sdk, err := os.ReadFile(filepath.Join(dir, "contracts_foundry.gen.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sdk), "   * Read notes *\\/ safely\n   *\n   * GET /notes. Public.\n   * @deprecated\n") {
		t.Fatal("operation documentation is missing or can close its comment")
	}
	// The command has no form adapter flags.
	for _, flag := range []string{"--react", "--vue"} {
		if _, err := run("--dir", dir, flag); err == nil {
			t.Fatalf("export accepted the removed %s flag", flag)
		}
	}
}

func TestExportAndCheckRefuseUntranslatedLabelsBeforeWriting(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	schema := contract.Schema{Root: "Input", Types: []contract.Type{
		{ID: "Input", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "updated_at", Type: "label-string", Presentation: contract.Presentation{LabelKey: "identity.fields.updated_at"}}}},
		{ID: "label-string", Kind: contract.StringKind},
	}}
	declaration, err := typescript.ExportCommand("contracts:export", openapi.Options{Title: "Labels", APIVersion: "1"}, func(context.Context, foundation.Resolver) (manifest.Sources, error) {
		return manifest.Sources{Catalog: catalog, Schemas: []contract.Schema{schema}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cli.New(declaration)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []bool{false, true} {
		dir := t.TempDir()
		args := []string{"contracts:export", "--dir", dir}
		if check {
			args = append(args, "--check")
		}
		invocation, err := registry.Parse(args, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		err = invocation.Run(t.Context(), nil, cli.Streams{In: strings.NewReader(""), Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
		findings, other := diagnostic.Findings(err)
		if len(findings) != 1 || len(other) != 0 {
			t.Fatalf("check=%v: findings=%v, other=%v", check, findings, other)
		}
		want := "contracts: [label-untranslated] DTO Input field updated_at: label key \"identity.fields.updated_at\" is not declared in the message catalogue; declare `identity.fields.updated_at` in the catalogue with a template for each enabled locale, or use a declared key. Foundry guide: developer-tooling-and-testing#contract-labels"
		if findings[0].String() != want {
			t.Fatal(findings[0].String())
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 0 {
			t.Fatalf("refused export wrote files: %v, %v", files, err)
		}
	}
}
