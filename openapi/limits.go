package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// limits are the plain bounds that an operation's rule tree puts on one value,
// as standard JSON Schema keywords, so that tools which do not know
// x-foundry-validation see them too. Conditional rules, comparisons, rules of
// map keys and rules about a Go value that differs from what was sent, as after
// a custom URL codec or a preparation hook, have no keyword here; the extension
// keeps the complete tree.
type limits struct {
	bounds     map[string]json.Number
	properties map[string]*limits
	// elements are the bounds of every list item or map value.
	elements *limits
}

// inputLimits returns the bounds of what a caller sends to op, by input source.
func inputLimits(op manifest.Operation) *limits {
	result := new(limits)
	if op.Validation != nil {
		result.read(*op.Validation)
	}
	if op.Preparation {
		// The rules judge the query, header and body values that the hook
		// returns. Only the path is always as it was sent.
		result.properties = map[string]*limits{"path": result.at("path")}
	}
	return result
}

// at returns the bounds of a property, nil without any.
func (l *limits) at(name string) *limits {
	if l == nil {
		return nil
	}
	return l.properties[name]
}

// with adds the bounds of rule to l. The result is nil without any, so that a rule
// without a keyword makes no difference between two requests.
func (l *limits) with(rule validation.Description) *limits {
	if l == nil {
		l = new(limits)
	}
	l.read(rule)
	if l.bounds == nil && l.properties == nil && l.elements == nil {
		return nil
	}
	return l
}

func (l *limits) read(rule validation.Description) {
	if rule.Transformed {
		return
	}
	switch rule.Kind {
	case validation.AllKind, validation.BailKind, validation.OptionalKind, validation.NullableKind, validation.PointerKind:
		for _, child := range rule.Children {
			l.read(child)
		}
	case validation.FieldKind:
		if property := l.at(rule.Field).with(rule.Children[0]); property != nil {
			if l.properties == nil {
				l.properties = make(map[string]*limits)
			}
			l.properties[rule.Field] = property
		}
	case validation.EachKind, validation.EachValueKind:
		l.elements = l.elements.with(rule.Children[0])
	case validation.LeafKind:
		l.readLeaf(*rule.Spec)
	}
}

func (l *limits) readLeaf(spec validation.Spec) {
	parameters := make(map[string]string, len(spec.Parameters))
	for _, parameter := range spec.Parameters {
		parameters[parameter.Name] = string(parameter.Value)
	}
	switch spec.ID {
	case "foundry.min":
		l.bound("minimum", parameters["min"])
	case "foundry.max":
		l.bound("maximum", parameters["max"])
	case "foundry.min_length":
		l.bound("minLength", parameters["min"])
	case "foundry.max_length", "foundry.max_bytes":
		// A character has at least one byte, so a byte limit also bounds characters.
		l.bound("maxLength", parameters["max"])
	case "foundry.password":
		l.bound("minLength", parameters["min"])
		l.bound("maxLength", parameters["max"])
	case "foundry.min_items":
		l.bound("minItems", parameters["min"])
	case "foundry.max_items":
		l.bound("maxItems", parameters["max"])
	case "foundry.non_blank":
		l.bound("minLength", "1")
	case "foundry.non_empty", "foundry.required":
		if parameters["empty_kind"] == `"text"` && parameters["locales"] == "" {
			l.bound("minLength", "1")
		}
	}
}

// bound keeps the stricter of two bounds of one kind.
func (l *limits) bound(keyword, value string) {
	if _, number := new(big.Rat).SetString(value); !number {
		return
	}
	if present, exists := l.bounds[keyword]; exists && !stricter(keyword, value, string(present)) {
		return
	}
	if l.bounds == nil {
		l.bounds = make(map[string]json.Number)
	}
	l.bounds[keyword] = json.Number(value)
}

func stricter(keyword, value, present string) bool {
	next, valid := new(big.Rat).SetString(value)
	current, comparable := new(big.Rat).SetString(present)
	if !valid || !comparable {
		return false
	}
	if strings.HasPrefix(keyword, "min") {
		return next.Cmp(current) > 0
	}
	return next.Cmp(current) < 0
}

// apply writes the bounds into schema, keeping a stricter one that is there.
func (l *limits) apply(schema object) {
	for keyword, value := range l.bounds {
		if present, exists := schema[keyword]; !exists || stricter(keyword, string(value), fmt.Sprint(present)) {
			schema[keyword] = value
		}
	}
}

// limitParameter adds l to the schema of a named parameter.
func (r renderer) limitParameter(schema object, p manifest.Parameter, l *limits) {
	if l != nil && p.Repeated {
		l.apply(schema)
		schema, l = schema["items"].(object), l.elements
	}
	if p.Syntax != foundryhttp.CustomURLSyntax {
		r.limit(schema, p.Type, l, false)
	}
}

// limit adds l to schema, which declares a value of type id. The bounds of a
// property belong into the object's component, so they are written only when
// owned: when nothing else in the document refers to the components from here on.
func (r renderer) limit(schema object, id contract.TypeID, l *limits, owned bool) {
	if l == nil {
		return
	}
	typ := r.types[id]
	for typ.Kind == contract.AliasKind {
		typ = r.types[typ.Element]
		owned = owned && r.sole(typ.ID)
	}
	if typ.Kind == contract.QuotedKind {
		// The bounds are about the value inside the text.
		return
	}
	l.apply(schema)
	if keyword := map[contract.Kind]string{contract.ArrayKind: "items", contract.MapKind: "additionalProperties"}[typ.Kind]; keyword != "" && l.elements != nil {
		element := r.ref(typ.Element)
		r.limit(element, typ.Element, l.elements, owned && r.sole(typ.Element))
		if len(element) != 1 {
			schema[keyword] = element
		}
	}
	if typ.Kind != contract.ObjectKind || !owned {
		return
	}
	component := r.schemas[r.names[typ.ID]].(object)
	if typ.Nullable {
		component = component["anyOf"].([]any)[0].(object)
	}
	for _, p := range typ.Properties {
		r.limit(component["properties"].(object)[p.Name].(object), p.Type, l.at(p.Name), r.sole(p.Type))
	}
}

// sole reports whether one place of the document refers to a component.
func (r renderer) sole(id contract.TypeID) bool { return r.references[r.names[id]] == 1 }

// limitedBody is the schema of one JSON request body and the bounds of its value.
type limitedBody struct {
	schema object
	limits *limits
}

// limitBodies adds the bounds of JSON request bodies. A component that several
// operations send gets bounds only when all of them declare the same ones.
func (r renderer) limitBodies(bodies map[contract.TypeID][]limitedBody) {
	for _, id := range slices.Sorted(maps.Keys(bodies)) {
		uses := bodies[id]
		owned := r.references[r.names[id]] == len(uses)
		for _, use := range uses {
			owned = owned && reflect.DeepEqual(use.limits, uses[0].limits)
		}
		for _, use := range uses {
			r.limit(use.schema, id, use.limits, owned)
		}
	}
}
