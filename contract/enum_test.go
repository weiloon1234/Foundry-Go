package contract

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/enum"
	"github.com/weiloon1234/Foundry-Go/fault"
)

type State string
type NumberState int16
type FailingState string

func (v FailingState) MarshalJSON() ([]byte, error) {
	if v == "exit" {
		runtime.Goexit()
	}
	panic("private enum panic")
}

func TestEnumContractReusesTypedDescriptor(t *testing.T) {
	descriptor := enum.Describe("sample.test/domain", "State", enum.Case[State]{Name: "Active", Value: "active"}, enum.Case[State]{Name: "Paused", Value: "paused"})
	schema := compileForTest(t, Schema{Root: "state", Types: []Type{EnumType("state", descriptor)}})
	issues, err := schema.check(context.Background(), "active", shapeLimits{steps: 10, issues: 10})
	if err != nil || len(issues) != 0 {
		t.Fatalf("declared enum rejected: %v %v", issues, err)
	}
	issues, err = schema.check(context.Background(), "other", shapeLimits{steps: 10, issues: 10})
	if err != nil || !reflect.DeepEqual(issues, []Issue{{Path: "", Code: ValueIssue}}) {
		t.Fatalf("undeclared enum accepted: %v %v", issues, err)
	}
	if schema.snapshot().Types[0].enumType != nil {
		t.Fatal("export retained executable enum metadata")
	}
	integer := EnumType("number", enum.Describe("sample.test/domain", "NumberState", enum.Case[NumberState]{Name: "Minus", Value: -5}))
	if integer.Kind != IntegerKind || integer.Bits != 16 || !integer.Signed {
		t.Fatal("enum lost concrete numeric width")
	}
	compileForTest(t, Schema{Root: "number", Types: []Type{integer}})
}

func TestEnumContractContainsInvalidMetadataAndCodecFailures(t *testing.T) {
	for _, descriptor := range []enum.Descriptor[FailingState]{
		enum.Describe("sample.test/domain", "FailingState", enum.Case[FailingState]{Name: "Panic", Value: "panic"}),
		enum.Describe("sample.test/domain", "FailingState", enum.Case[FailingState]{Name: "Exit", Value: "exit"}),
	} {
		schema, err := compileSchema(Schema{Root: "state", Types: []Type{EnumType("state", descriptor)}})
		if schema != nil || !errors.Is(err, fault.Invalid) || !errors.Is(err, fault.Panicked) {
			t.Fatalf("enum codec failure escaped: %v", err)
		}
	}
	schema, err := compileSchema(Schema{Root: "state", Types: []Type{EnumType("state", enum.Descriptor[State]{})}})
	if schema != nil || !errors.Is(err, fault.Invalid) {
		t.Fatalf("invalid enum accepted: %v", err)
	}
}

func TestLabeledEnumsFollowTheirTypes(t *testing.T) {
	const id TypeID = "sample.test/domain.State"
	cases := []enum.Case[State]{{Name: "Paused", Value: "paused & <waiting>", LabelKey: "state.paused"}, {Name: "Active", Value: "active"}}
	withLabel := EnumType(id, enum.Describe("sample.test/domain", "State", cases...))
	withoutLabel := EnumType(id, enum.Describe("sample.test/domain", "State", enum.Case[State]{Name: "Active", Value: "active"}, enum.Case[State]{Name: "Paused", Value: "paused & <waiting>"}))
	object := Type{ID: "sample.test/domain.Row", Kind: ObjectKind, Properties: []Property{{Name: "state", Type: id}}}
	labels := func(schema Schema) []enum.Definition {
		t.Helper()
		definitions, err := schema.LabeledEnums()
		if err != nil {
			t.Fatal(err)
		}
		return definitions
	}
	want := func(schema Schema) []enum.Definition {
		t.Helper()
		definitions := labels(schema)
		if len(definitions) != 1 || definitions[0].Name != "State" || len(definitions[0].Cases) != 2 || definitions[0].Cases[0].LabelKey != "state.paused" || definitions[0].Cases[1].Name != "Active" {
			t.Fatalf("labels = %+v", definitions)
		}
		return definitions
	}
	none := func(name string, schema Schema) {
		t.Helper()
		if definitions := labels(schema); len(definitions) != 0 {
			t.Fatalf("%s has labels: %+v", name, definitions)
		}
	}

	want(Schema{Root: object.ID, Types: []Type{object, withLabel}})
	resolved := compileForTest(t, Schema{Root: object.ID, Types: []Type{object, withLabel}}).snapshot()
	want(resolved)[0].Cases[0].Value[1] = 'x'
	want(resolved)
	// Generic contracts share their graph nodes, in either order.
	for _, types := range [][]Type{{withLabel, withoutLabel}, {withoutLabel, withLabel}} {
		shared, err := compileSchemaGraph(Schema{Root: id, Types: types}, true, true)
		if err != nil {
			t.Fatal(err)
		}
		want(shared.snapshot())
	}

	none("an enum without label keys", Schema{Root: id, Types: []Type{withoutLabel}})
	normalized, err := resolved.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	none("a normalized schema", normalized)
	data, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Schema
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	none("a schema read from JSON", decoded)
	state := slices.IndexFunc(resolved.Types, func(typ Type) bool { return typ.ID == id })
	if !reflect.DeepEqual(decoded.Types[state], normalized.Types[state]) {
		t.Fatalf("the enum read from JSON is not the normalized one: %+v, %+v", decoded.Types[state], normalized.Types[state])
	}
	changed := resolved
	changed.Types = slices.Clone(resolved.Types)
	changed.Types[state].Cases = changed.Types[state].Cases[:1]
	none("a type with fewer cases", changed)
	changed.Types[state] = resolved.Types[state]
	changed.Types[state].ID = "sample.test/domain.Other"
	none("a type with another ID", changed)

	key, err := EnumJSONKey(enum.Describe("sample.test/domain", "State", cases...)).Description()
	if err != nil {
		t.Fatal(err)
	}
	none("a map key", Schema{Root: id, Types: []Type{key.Value}})
}
