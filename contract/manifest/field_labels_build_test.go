package manifest_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/validation"
)

func labelledBodySources(t *testing.T, labelled bool) manifest.Sources {
	t.Helper()
	field := validation.DefineField("name", func(body string) string { return body })
	if labelled {
		field = validation.WithLabelKey(field, "fields.name")
	}
	endpoint := foundryhttp.ValidateBody(
		foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "admins.create", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/admins")), foundryhttp.EmptyQuery(), foundryhttp.JSONBody(contract.StringJSON[string]()), foundryhttp.JSONResponse(201, contract.StringJSON[string]())),
		validation.Rules(field, validation.NonBlank[string]()))
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, string]) (string, error) {
		t.Fatal("metadata invoked handler")
		return "", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return manifest.Sources{HTTP: router, Catalog: englishCatalogue(t, "fields.name")}
}

func TestRequireFieldLabelsIsOptInAndKeepsManifestBytes(t *testing.T) {
	unlabeled := labelledBodySources(t, false)
	if _, err := manifest.Build(t.Context(), unlabeled); err != nil {
		t.Fatal(err)
	}
	unlabeled.RequireFieldLabels = true
	built, err := manifest.Build(t.Context(), unlabeled)
	findings, other := diagnostic.Findings(err)
	if built != nil || len(findings) != 1 || len(other) != 0 || findings[0].Subject != "route admins.create body field /name" {
		t.Fatal(findings, other, err)
	}

	sources := labelledBodySources(t, true)
	var exported [][]byte
	for _, required := range []bool{false, true} {
		sources.RequireFieldLabels = required
		built, err := manifest.Build(t.Context(), sources)
		if err != nil {
			t.Fatal(err)
		}
		data, err := built.JSON()
		if err != nil {
			t.Fatal(err)
		}
		exported = append(exported, data)
	}
	if !bytes.Equal(exported[0], exported[1]) {
		t.Fatal("the option changed the manifest")
	}
}
