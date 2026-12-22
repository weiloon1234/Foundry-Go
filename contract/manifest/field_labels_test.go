package manifest

import (
	"strings"
	"testing"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/validation"
)

func TestRequiredFieldLabelsNameRouteLocationAndPath(t *testing.T) {
	field := func(name string, label string, children ...validation.Description) validation.Description {
		rule := validation.Description{Kind: validation.FieldKind, Field: name, Children: children}
		if label != "" {
			rule.LabelKey = "fields.name"
		}
		return rule
	}
	rules := validation.Description{Kind: validation.AllKind, Children: []validation.Description{
		field("body", "", field("email", ""), field("email", ""), field("profile", "yes", field("body", ""))),
		field("query", "", field("q", "yes")),
		{Kind: validation.CompareKind, Field: "from", OtherField: "to", LabelKey: "fields.from"},
	}}
	document := Document{HTTP: []Operation{{Route: foundryhttp.RouteInfo{ID: "admins.create"}, Validation: &rules}}}
	findings, other := diagnostic.Findings(checkFieldLabels(document))
	if len(other) != 0 {
		t.Fatal(other)
	}
	var subjects []string
	for _, finding := range findings {
		subjects = append(subjects, finding.Subject)
		if !strings.Contains(finding.Fix, `client:"label=`) {
			t.Fatal("fix does not name the tag", finding.Fix)
		}
	}
	want := []string{
		"route admins.create body field /email",
		"route admins.create body field /profile/body",
		"route admins.create request field /to",
	}
	if strings.Join(subjects, "\n") != strings.Join(want, "\n") {
		t.Fatalf("subjects = %q", subjects)
	}
	if err := checkFieldLabels(Document{HTTP: []Operation{{Route: foundryhttp.RouteInfo{ID: "a.b"}}}}); err != nil {
		t.Fatal(err)
	}
}
