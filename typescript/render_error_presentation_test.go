package typescript

import (
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

func TestStrictOperationErrorVariantsStayLocalToTheirOperation(t *testing.T) {
	source, err := manifest.Build(t.Context(), manifest.Sources{})
	if err != nil {
		t.Fatal(err)
	}
	document, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	names, err := newNaming(document)
	if err != nil {
		t.Fatal(err)
	}
	// Both operations use one DTO but have different normalized wire outcomes.
	document.HTTP = []manifest.Operation{
		{Name: "first", ErrorVariants: &foundryhttp.NormalizedErrorPresentation{Shape: document.ErrorType, Field: "reason", Variants: []foundryhttp.ErrorVariant{{Status: 409, Code: "busy"}, {Status: 503, Code: "busy"}}}},
		{Name: "second", ErrorVariants: &foundryhttp.NormalizedErrorPresentation{Shape: document.ErrorType, Field: "reason", Variants: []foundryhttp.ErrorVariant{{Status: 503, Code: "closed"}}}},
	}
	r := renderer{document: document, naming: names}
	r.strictErrors()
	if err := r.http(); err != nil {
		t.Fatal(err)
	}
	output := r.out.String()
	for _, want := range []string{
		`variants: [[409, "busy"], [503, "busy"]]`,
		`variants: [[503, "closed"]]`,
		`(typeof strictErrors)["first"]["variants"][number]`,
		`(typeof strictErrors)["second"]["variants"][number]`,
		`export function isOperationError`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(output, "OperationErrorVariants[") {
		t.Fatal("strict operation took its error from the shared envelope catalogue")
	}
}
