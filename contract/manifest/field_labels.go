package manifest

import (
	"fmt"
	"maps"
	"slices"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// maxFieldLabelFindings bounds one report; a last finding counts the rest.
const maxFieldLabelFindings = 100

// checkFieldLabels refuses validated request fields without a label key, one
// finding per route, location and field path.
func checkFieldLabels(document Document) error {
	missing := make(map[string]bool)
	var walk func(validation.Description, string, string, string)
	walk = func(rule validation.Description, route, location, path string) {
		require := func(field, key string) {
			if key == "" {
				missing[fmt.Sprintf("route %s %s field %s/%s", route, location, path, field)] = true
			}
		}
		switch rule.Kind {
		case validation.FieldKind:
			// The first field level of an endpoint names the request location,
			// which is not a field a person fills in.
			if path == "" && location == "request" && slices.Contains([]string{"path", "query", "headers", "body"}, rule.Field) {
				location = rule.Field
				break
			}
			require(rule.Field, string(rule.LabelKey))
			path += "/" + rule.Field
		case validation.CompareKind:
			require(rule.Field, string(rule.LabelKey))
			require(rule.OtherField, string(rule.OtherLabelKey))
		}
		for _, child := range rule.Children {
			walk(child, route, location, path)
		}
	}
	for _, operation := range document.HTTP {
		if operation.Validation != nil {
			walk(*operation.Validation, string(operation.Route.ID), "request", "")
		}
	}
	subjects := slices.Sorted(maps.Keys(missing))
	var findings []diagnostic.Diagnostic
	for _, subject := range subjects[:min(len(subjects), maxFieldLabelFindings)] {
		findings = append(findings, diagnostic.LabelUntranslated.At("contracts", 0, 0).
			Say(subject, "has no label").
			To("add `client:\"label=<message key>\"` to the field's struct tag, or wrap a handwritten field with validation.WithLabelKey"))
	}
	if omitted := len(subjects) - len(findings); omitted > 0 {
		findings = append(findings, diagnostic.LabelUntranslated.At("contracts", 0, 0).
			Say("field labels", fmt.Sprintf("%d more unlabeled fields are not listed", omitted)).
			To("label the listed fields and check again"))
	}
	return diagnostic.Join(findings)
}
