package validation_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/weiloon1234/Foundry-Go/validation"
)

func TestSerializedValidationPreservesCompositionAndOwnsParameters(t *testing.T) {
	rule := validation.When(validation.Min(1), validation.Bail(validation.Max(9), validation.OneOf(2, 4, 6)))
	info, err := validation.DescribeRule(rule)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var restored validation.Description
	if err := json.Unmarshal(wire, &restored); err != nil {
		t.Fatal(err)
	}
	normalized, err := restored.Normalize()
	if err != nil || !reflect.DeepEqual(normalized, info) {
		t.Fatal("description changed", err)
	}
	normalized.Children[0].Spec.Parameters[0].Value[0] = '8'
	if string(restored.Children[0].Spec.Parameters[0].Value) != "1" {
		t.Fatal("metadata aliases input")
	}
	for _, invalid := range []validation.Description{{}, {Kind: validation.LeafKind}, {Kind: validation.AllKind}, {Kind: validation.WhenKind, Children: []validation.Description{info}}, {Kind: validation.FieldKind, Children: []validation.Description{info}}} {
		if _, err := invalid.Normalize(); err == nil {
			t.Fatal("malformed rule metadata accepted")
		}
	}
}

func TestSerializedValidationBoundIgnoresIndentation(t *testing.T) {
	// The compact values stay under the declaration bound; the indented values
	// of an encoded document exceed it.
	names := make([]string, 600)
	for i := range names {
		names[i] = fmt.Sprintf("Region/City%03d", i)
	}
	info, err := validation.DescribeRule(validation.OneOf(names...))
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.MarshalIndent(info, "                    ", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var restored validation.Description
	if err := json.Unmarshal(wire, &restored); err != nil {
		t.Fatal(err)
	}
	normalized, err := restored.Normalize()
	if err != nil || !reflect.DeepEqual(normalized, info) {
		t.Fatal("description changed", err)
	}
}
