package contract

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/value"
)

// acceptSchema extends the profile fixture with the remaining wire shapes.
func acceptSchema() Schema {
	schema := profileSchema()
	root := &schema.Types[0]
	root.Properties = append(root.Properties,
		Property{Name: "choice", Type: "choice"},
		Property{Name: "extra", Type: "extra"},
		Property{Name: "pair", Type: "pair"},
		Property{Name: "id", Type: "id"},
		Property{Name: "level", Type: "level"},
		Property{Name: "ratio", Type: "ratio"},
		Property{Name: "flag", Type: "flag"},
		Property{Name: "a~/b", Type: "text"},
	)
	schema.Types = append(schema.Types,
		Type{ID: "choice", Kind: UnionKind, Discriminator: "kind", Variants: []Variant{{Tag: "note", Type: "note"}}},
		Type{ID: "note", Kind: ObjectKind, Properties: []Property{{Name: "body", Type: "text", Required: true}, {Name: "nested", Type: "choice"}}},
		Type{ID: "extra", Kind: DynamicKind, Nullable: true},
		Type{ID: "pair", Kind: ArrayKind, Element: "age", Length: value.Set(2)},
		Type{ID: "id", Kind: StringKind, Format: UUIDFormat},
		Type{ID: "level", Kind: IntegerKind, Bits: 16, Signed: true, Cases: []json.RawMessage{json.RawMessage(`0`), json.RawMessage(`2`)}},
		Type{ID: "ratio", Kind: NumberKind, Bits: 32},
		Type{ID: "flag", Kind: BooleanKind},
	)
	return schema
}

func TestSchemaAcceptMatchesTreeCheck(t *testing.T) {
	schema := compileForTest(t, acceptSchema())
	const base = `"name":"N","status":"enabled"`
	documents := []string{
		`{` + base + `}`, `{}`, `[]`, `null`, `"text"`, `1`,
		`{"n\u0061me":"N","status":"en\u0061bled"}`,
		` { "name" : "N" , "status" : "disabled" , "age" : 255 } `,
		`{` + base + `,"age":256}`, `{` + base + `,"age":-1}`, `{` + base + `,"age":1.0}`, `{` + base + `,"age":"1"}`,
		`{` + base + `,"nickname":null}`, `{` + base + `,"nickname":1}`, `{"name":null,"status":"enabled"}`,
		`{` + base + `,"friends":null}`, `{` + base + `,"friends":[]}`, `{` + base + `,"friends":[{` + base + `,"friends":[{` + base + `}]}]}`,
		`{` + base + `,"friends":[{"name":null}]}`,
		`{` + base + `,"scores":{}}`, `{` + base + `,"scores":{"a":1,"b":2}}`, `{` + base + `,"scores":{"z":-1,"a~/":256}}`,
		`{` + base + `,"quoted":"7"}`, `{` + base + `,"quoted":"256"}`, `{` + base + `,"quoted":"null"}`, `{` + base + `,"quoted":""}`, `{` + base + `,"quoted":7}`,
		`{` + base + `,"choice":{"kind":"note","body":"b"}}`, `{` + base + `,"choice":{"body":"b","nested":{"body":"c","kind":"note"},"kind":"note"}}`,
		`{` + base + `,"choice":{"kind":"other"}}`, `{` + base + `,"choice":{"kind":1}}`, `{` + base + `,"choice":{"body":"b"}}`, `{` + base + `,"choice":{}}`, `{` + base + `,"choice":[]}`, `{` + base + `,"choice":{"kind":"note","body":"b","x":1}}`,
		`{` + base + `,"extra":{"deep":[1,{"a":"}]"},"\"",null,true]}}`, `{` + base + `,"extra":null}`,
		`{` + base + `,"pair":[1,2]}`, `{` + base + `,"pair":[1]}`, `{` + base + `,"pair":[1,2,3]}`,
		`{` + base + `,"id":"550e8400-e29b-41d4-a716-446655440000"}`, `{` + base + `,"id":""}`, `{` + base + `,"id":"nope"}`,
		`{` + base + `,"level":2}`, `{` + base + `,"level":-0}`, `{` + base + `,"level":1}`, `{` + base + `,"level":"2"}`,
		`{` + base + `,"ratio":1e3}`, `{` + base + `,"ratio":1e999}`, `{` + base + `,"ratio":true}`,
		`{` + base + `,"flag":true}`, `{` + base + `,"flag":false}`, `{` + base + `,"flag":"true"}`, `{` + base + `,"flag":{}}`,
		`{` + base + `,"a~/b":"x"}`, `{` + base + `,"unknown":1}`, `{` + base + `,"Name":"N"}`,
	}
	limits := jsonwire.Limits{Bytes: jsonwire.MaxBytes, Depth: jsonwire.MaxDepth, Nodes: jsonwire.MaxNodes}
	for _, document := range documents {
		data := []byte(document)
		node, err := jsonwire.Decode(data, limits)
		if err != nil || !jsonwire.Valid(data, limits) {
			t.Fatalf("fixture %s: %v", document, err)
		}
		for steps := 1; steps <= 90; steps++ {
			issues, used, err := schema.checkSteps(context.Background(), node, shapeLimits{steps: steps, issues: 20})
			accepted, ok := schema.accepts(context.Background(), data, steps)
			conforms := err == nil && len(issues) == 0
			if ok != conforms || ok && accepted != used {
				t.Fatalf("%s with %d steps: accepted %v (%d), tree check %v %v (%d)", document, steps, ok, accepted, issues, err, used)
			}
		}
	}
}

func TestJSONValidRefusesWhatDecodeRefuses(t *testing.T) {
	limits := jsonwire.Limits{Bytes: 64, Depth: 2, Nodes: 6}
	for _, document := range []string{
		``, ` `, `{`, `{}}`, `{} {}`, `{"a":1,"a":2}`, `{"a":1,"\u0061":2}`, `[1,]`, `[01]`, `{"a" 1}`,
		`"\ud800"`, "\"\xff\"", `[[[1]]]`, `[1,2,3,4,5,6]`, `"` + strings.Repeat("x", 64) + `"`,
		`{}`, `[[1]]`, `{"a":[true,null]}`, `"\u0000"`,
	} {
		_, err := jsonwire.Decode([]byte(document), limits)
		if got := jsonwire.Valid([]byte(document), limits); got != (err == nil) {
			t.Fatalf("%q: valid %v, decode %v", document, got, err)
		}
	}
}

func TestSchemaIssuePathsAreBuiltFromTheVisitedSegments(t *testing.T) {
	schema := compileForTest(t, acceptSchema())
	got, err := checkForTest(t, schema, `{"name":"N","status":"enabled","friends":[{"name":"M","status":"enabled"},{"name":1,"status":"enabled","scores":{"a~/b":256},"choice":{"kind":"note"}}],"a~/b":1}`, shapeLimits{steps: 1000, issues: 20})
	// Properties are visited in their normalized name order.
	want := []Issue{
		{Path: "/a~0~1b", Code: TypeIssue},
		{Path: "/friends/1/choice/body", Code: RequiredIssue},
		{Path: "/friends/1/name", Code: TypeIssue},
		{Path: "/friends/1/scores/a~0~1b", Code: ValueIssue},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
}

type acceptItem struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type AcceptReply struct {
	Items []acceptItem `json:"items"`
}

func TestJSONEncodeAndDecodeKeepRefusalsOnTheDirectPath(t *testing.T) {
	root := dtoRoot[AcceptReply]()
	descriptor := DefineJSON[AcceptReply](Schema{Root: root, Types: []Type{
		{ID: root, Kind: ObjectKind, Properties: []Property{{Name: "items", Type: "items", Required: true}}},
		{ID: "items", Kind: ArrayKind, Element: "item"},
		{ID: "item", Kind: ObjectKind, Properties: []Property{{Name: "id", Type: "id", Required: true}, {Name: "label", Type: "label", Required: true}}},
		{ID: "id", Kind: IntegerKind},
		{ID: "label", Kind: StringKind, NonEmpty: true},
	}})
	input := AcceptReply{Items: []acceptItem{{1, "one"}, {2, "<two>"}}}
	data, err := descriptor.Encode(t.Context(), input, dtoLimits())
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := descriptor.Decode(t.Context(), data, dtoLimits())
	if err != nil || !reflect.DeepEqual(decoded, input) {
		t.Fatalf("round trip: %v %v", decoded, err)
	}
	for index, test := range []struct {
		input AcceptReply
		want  Issue
	}{
		{AcceptReply{}, Issue{Path: "/items", Code: NullIssue}},
		{AcceptReply{Items: []acceptItem{{1, "one"}, {2, ""}}}, Issue{Path: "/items/1/label", Code: ValueIssue}},
	} {
		data, err := descriptor.Encode(t.Context(), test.input, dtoLimits())
		var failure *EncodeError
		if data != nil || !errors.As(err, &failure) || !reflect.DeepEqual(failure.Issues(), []Issue{test.want}) {
			t.Fatalf("output %d: %v", index, err)
		}
	}
}
