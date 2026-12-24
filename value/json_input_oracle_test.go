package value

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
)

// oracleCheck is the input walk before per-type and tag facts were cached. It
// is kept unchanged, except for its step budget, so the cached walk can be
// compared against it.
func (b *jsonInputBudget) oracleCheck(input reflect.Value, depth int) error {
	limits := JSONEncodingLimits{Bytes: JSONMaxBytes, Depth: JSONMaxDepth, Nodes: JSONMaxNodes, Steps: jsonwire.GraphSteps}
	if b.limits != nil {
		limits = *b.limits
	}
	pending := []jsonInputFrame{{input, depth}}
	add := func(v reflect.Value, depth int) error {
		if len(pending) >= limits.Steps-b.steps {
			return invalidJSON()
		}
		pending = append(pending, jsonInputFrame{v, depth})
		return nil
	}
	account := func(n int) error {
		if n > limits.Bytes-b.bytes {
			return invalidJSON()
		}
		b.bytes += n
		return nil
	}
	for len(pending) != 0 {
		if b.ctx != nil {
			if err := b.ctx.Err(); err != nil {
				return err
			}
		}
		if b.steps >= limits.Steps {
			return invalidJSON()
		}
		b.steps++
		frame := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		v, depth := frame.value, frame.depth
		if b.limits == nil && depth > limits.Depth {
			return invalidJSON()
		}
		if v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && !v.IsNil() {
			if err := add(v.Elem(), depth); err != nil {
				return err
			}
			continue
		}
		// Nil pointers retain JSON null; do not invoke promoted value methods on them.
		if v.IsValid() && v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface && v.CanInterface() {
			if wrapper, ok := v.Interface().(jsonInputWrapper); ok {
				if err := add(wrapper.jsonInput(), depth); err != nil {
					return err
				}
				continue
			}
		}
		b.nodes++
		if b.limits == nil && b.nodes > limits.Nodes {
			return invalidJSON()
		}
		if !v.IsValid() || ((v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil()) {
			continue
		}
		typ := v.Type()
		if v.Kind() == reflect.String {
			text := v.String()
			if err := account(len(text)); err != nil {
				return err
			}
			if !utf8.ValidString(text) || (!b.allowNUL && strings.ContainsRune(text, 0)) {
				return invalidJSON()
			}
		}
		bytes := (v.Kind() == reflect.Slice || v.Kind() == reflect.Array) && typ.Elem().Kind() == reflect.Uint8
		if bytes {
			if err := account(v.Len()); err != nil {
				return err
			}
		}
		if jsonshape.HasEncoder(typ, v.CanAddr()) {
			continue
		}
		switch v.Kind() {
		case reflect.Map:
			if v.Len() > (limits.Steps-b.steps-len(pending))/2 {
				return invalidJSON()
			}
			iter := v.MapRange()
			for iter.Next() {
				if err := add(iter.Key(), depth+1); err != nil {
					return err
				}
				if err := add(iter.Value(), depth+1); err != nil {
					return err
				}
			}
		case reflect.Slice, reflect.Array:
			if bytes && v.Kind() == reflect.Slice && !jsonshape.HasEncoder(typ.Elem(), true) {
				continue
			}
			if v.Len() > limits.Steps-b.steps-len(pending) {
				return invalidJSON()
			}
			for i := 0; i < v.Len(); i++ {
				if err := add(v.Index(i), depth+1); err != nil {
					return err
				}
			}
		case reflect.Struct:
			fields, err := jsonFields(typ)
			if err != nil {
				return err
			}
			if len(fields) > (limits.Steps-b.steps-len(pending))/2 {
				return invalidJSON()
			}
			for name, field := range fields {
				child, exists := jsonInputField(v, field.index)
				if !exists {
					continue
				}
				omitted, err := oracleOmitted(child, typ.FieldByIndex(field.index).Tag.Get("json"))
				if err != nil {
					return err
				}
				if omitted {
					continue
				}
				// A declared name is a static string: account its work, node and
				// bytes inline rather than queueing a boxed reflect.Value.
				if len(pending) >= limits.Steps-b.steps {
					return invalidJSON()
				}
				b.steps++
				b.nodes++
				if b.limits == nil && (depth+1 > limits.Depth || b.nodes > limits.Nodes) {
					return invalidJSON()
				}
				if err := account(len(name)); err != nil {
					return err
				}
				if !utf8.ValidString(name) || (!b.allowNUL && strings.ContainsRune(name, 0)) {
					return invalidJSON()
				}
				if err := add(child, depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// oracleOmitted splits the tag for every value, as the previous walk did.
func oracleOmitted(v reflect.Value, tag string) (bool, error) {
	_, options, _ := strings.Cut(tag, ",")
	for _, option := range strings.Split(options, ",") {
		switch option {
		case "omitempty":
			switch v.Kind() {
			case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
				if v.Len() == 0 {
					return true, nil
				}
			case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
				reflect.Uintptr, reflect.Float32, reflect.Float64, reflect.Interface, reflect.Pointer:
				if v.IsZero() {
					return true, nil
				}
			}
		case "omitzero":
			zero, err := jsonInputIsZero(jsoncodec.Within{}, v)
			if zero || err != nil {
				return zero, err
			}
		}
	}
	return false, nil
}

type oracleText string

func (v oracleText) MarshalText() ([]byte, error) { return []byte(v), nil }

type oracleZero struct{ N int }

func (v *oracleZero) IsZero() bool { return v.N == 0 }

type oracleEmbedded struct {
	Note string `json:"note,omitempty"`
}

type oracleNode struct {
	*oracleEmbedded
	Name     string                     `json:"name"`
	Empty    []int                      `json:"empty,omitempty"`
	Both     int                        `json:"both,omitempty,omitzero"`
	Zero     oracleZero                 `json:"zero,omitzero"`
	Optional Optional[Nullable[string]] `json:"optional,omitzero"`
	Items    List[int]                  `json:"items"`
	Codec    oracleText                 `json:"codec"`
	Raw      []byte                     `json:"raw"`
	Fixed    [2]uint8                   `json:"fixed"`
	Data     any                        `json:"data"`
	Children map[string]*oracleNode     `json:"children"`
}

// oracleFilled omits no field, so the step precheck of a nested struct does not
// depend on random map order and a limited walk is comparable.
type oracleFilled struct {
	Name  string        `json:"name"`
	Leaf  oracleLeaf    `json:"leaf"`
	Items []oracleLeaf  `json:"items"`
	Next  *oracleFilled `json:"next"`
}

type oracleLeaf struct {
	A string `json:"a"`
	B int    `json:"b"`
}

func TestJSONInputWalkMatchesPreviousWalk(t *testing.T) {
	leaf := oracleLeaf{"a", 1}
	filled := oracleFilled{"root", leaf, []oracleLeaf{leaf, leaf}, &oracleFilled{"next", leaf, []oracleLeaf{leaf}, nil}}
	full := oracleNode{
		oracleEmbedded: &oracleEmbedded{"note"}, Name: "root", Empty: []int{1}, Both: 2,
		Zero: oracleZero{1}, Optional: Set(Of("present")), Items: List[int]{1, 2}, Codec: "c",
		Raw: []byte("raw"), Fixed: [2]uint8{1, 2}, Data: []any{Null[int](), Of(1), oracleText("x"), nil},
		Children: map[string]*oracleNode{"a": {Name: "child", Optional: Set(Null[string]())}, "nil": nil},
	}
	cycle := &oracleNode{}
	cycle.Children = map[string]*oracleNode{"self": cycle}
	inputs := []any{
		nil, 1, "text", "bad\xff", "nul\x00", oracleNode{}, cycle,
		Set(1), Optional[int]{}, Null[int](),
		[]Optional[string]{Set("a"), {}}, map[oracleText]int{"k": 1}, (*oracleNode)(nil), filled, &filled,
	}
	// Nested structs with omitted fields: only their step refusals depend on map order.
	stepsComparable := len(inputs)
	inputs = append(inputs, full, &full, Of(full), List[oracleNode]{full})
	for index, input := range inputs {
		for limit := 1; limit <= 160; limit++ {
			for _, limits := range []*JSONEncodingLimits{
				nil,
				{Bytes: limit, Depth: JSONMaxDepth, Nodes: JSONMaxNodes, Steps: JSONMaxNodes},
				{Bytes: JSONMaxBytes, Depth: JSONMaxDepth, Nodes: JSONMaxNodes, Steps: limit},
			} {
				if index >= stepsComparable && limits != nil && limits.Steps < JSONMaxNodes {
					continue
				}
				got, want := jsonInputBudget{limits: limits}, jsonInputBudget{limits: limits}
				gotErr := got.check(reflect.ValueOf(input), 0)
				wantErr := want.oracleCheck(reflect.ValueOf(input), 0)
				if (gotErr == nil) != (wantErr == nil) {
					t.Fatalf("input %d limit %d: %v, previously %v", index, limit, gotErr, wantErr)
				}
				// Map order is random, so partial counts of a refusal are not comparable.
				if gotErr == nil && (got.nodes != want.nodes || got.bytes != want.bytes || got.steps != want.steps) {
					t.Fatalf("input %d limit %d: counted %d/%d/%d, previously %d/%d/%d", index, limit, got.nodes, got.bytes, got.steps, want.nodes, want.bytes, want.steps)
				}
			}
		}
	}
}
