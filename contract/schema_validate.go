package contract

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jsonpointer"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// shapeLimits is separate from the parser's accounting: aliases consume work
// without consuming wire nodes. The adapter supplies both bounds explicitly.
type shapeLimits struct{ steps, issues int }

type shapeCheck struct {
	ctx    context.Context
	schema *compiledSchema
	limits shapeLimits
	steps  int
	issues []Issue
	err    error
	// path holds the segments to the node being visited. A JSON pointer is
	// built from them only when an issue is recorded.
	path []pathSegment
}

// pathSegment is an object name, or an array index when indexed is set.
type pathSegment struct {
	name    string
	index   int
	indexed bool
}

// check inspects a tree already accepted by jsonwire. Syntax and wire resource
// validation must precede it. Each graph visit consumes work, including aliases
// and absent declared fields; no recursive alias expansion uses the Go stack.
func (s *compiledSchema) check(ctx context.Context, node any, limits shapeLimits) ([]Issue, error) {
	issues, _, err := s.checkSteps(ctx, node, limits)
	return issues, err
}

func (s *compiledSchema) checkSteps(ctx context.Context, node any, limits shapeLimits) ([]Issue, int, error) {
	if ctx == nil || limits.steps <= 0 || limits.issues <= 0 {
		return nil, 0, safeerror.NewFault(fault.Invalid, "invalid JSON contract validation bounds")
	}
	check := shapeCheck{ctx: ctx, schema: s, limits: limits}
	check.visit(s.description.Root, node, 0)
	if check.err != nil {
		return check.issues, check.steps, check.err
	}
	if err := ctx.Err(); err != nil {
		return nil, check.steps, err
	}
	return check.issues, check.steps, nil
}

func (c *shapeCheck) take() bool {
	if c.err != nil || len(c.issues) >= c.limits.issues {
		return false
	}
	if err := c.ctx.Err(); err != nil {
		c.err = err
		return false
	}
	if c.steps >= c.limits.steps {
		c.err = safeerror.NewFault(fault.Invalid, "JSON contract validation work bound exceeded")
		return false
	}
	c.steps++
	return true
}

// issue records code at the current path, extended by the given names.
func (c *shapeCheck) issue(code IssueCode, names ...string) {
	if len(c.issues) >= c.limits.issues {
		return
	}
	path := ""
	for _, segment := range c.path {
		name := segment.name
		if segment.indexed {
			name = strconv.Itoa(segment.index)
		}
		path = jsonpointer.Append(path, name)
	}
	for _, name := range names {
		path = jsonpointer.Append(path, name)
	}
	c.issues = append(c.issues, Issue{Path: path, Code: code})
}

func (c *shapeCheck) child(segment pathSegment, id TypeID, node any, depth int) {
	c.path = append(c.path, segment)
	c.visit(id, node, depth)
	c.path = c.path[:len(c.path)-1]
}

func (c *shapeCheck) visit(id TypeID, node any, depth int) {
	if depth > jsonwire.MaxDepth {
		c.err = safeerror.NewFault(fault.Invalid, "JSON contract validation depth bound exceeded")
		return
	}
	var typ Type
	for {
		if !c.take() {
			return
		}
		typ = c.schema.types[id]
		if node == nil {
			if !typ.Nullable {
				c.issue(NullIssue)
			}
			return
		}
		if typ.Kind != AliasKind {
			break
		}
		id = typ.Element
	}
	switch typ.Kind {
	case DynamicKind:
		// The wire parser already bounded and validated this explicit dynamic tree.
	case ObjectKind:
		object, ok := node.(map[string]any)
		if !ok {
			c.issue(TypeIssue)
			return
		}
		c.object(typ, object, depth, "")
	case UnionKind:
		object, ok := node.(map[string]any)
		if !ok {
			c.issue(TypeIssue)
			return
		}
		raw, exists := object[typ.Discriminator]
		if !exists {
			c.issue(RequiredIssue, typ.Discriminator)
			return
		}
		tag, ok := raw.(string)
		if !ok {
			c.issue(TypeIssue, typ.Discriminator)
			return
		}
		variant := c.schema.variants[id][tag]
		if variant == "" {
			c.issue(ValueIssue, typ.Discriminator)
			return
		}
		if !c.take() {
			return
		}
		c.object(c.schema.types[variant], object, depth, typ.Discriminator)
	case ArrayKind:
		array, ok := node.([]any)
		if !ok {
			c.issue(TypeIssue)
			return
		}
		if size, fixed := typ.Length.Get(); fixed && len(array) != size {
			c.issue(LengthIssue)
			return
		}
		for i, child := range array {
			if c.err != nil || len(c.issues) >= c.limits.issues {
				return
			}
			c.child(pathSegment{index: i, indexed: true}, typ.Element, child, depth+1)
		}
	case MapKind:
		object, ok := node.(map[string]any)
		if !ok {
			c.issue(TypeIssue)
			return
		}
		keys := make([]string, 0, len(object))
		for key := range object {
			if !c.take() {
				return
			}
			keys = append(keys, key)
		}
		slices.Sort(keys)
		if !c.checkMapKeys(typ, keys) {
			return
		}
		for _, key := range keys {
			if c.err != nil || len(c.issues) >= c.limits.issues {
				return
			}
			c.child(pathSegment{name: key}, typ.Element, object[key], depth+1)
		}
	case QuotedKind:
		text, ok := node.(string)
		if !ok {
			c.issue(TypeIssue)
			return
		}
		inner, err := jsonwire.Decode([]byte(text), jsonwire.Limits{Bytes: len(text), Depth: 0, Nodes: 1})
		if err != nil || inner == nil {
			c.issue(ValueIssue)
			return
		}
		c.visit(typ.Element, inner, depth)
	default:
		if !scalarType(typ.Kind, node) {
			c.issue(TypeIssue)
			return
		}
		if !scalarValid(typ, node) {
			c.issue(ValueIssue)
			return
		}
		if len(typ.Cases) != 0 {
			key, err := scalarCase(typ, node)
			if err != nil || !c.schema.cases[id][string(key)] {
				c.issue(ValueIssue)
			}
		}
	}
}

func scalarType(kind Kind, node any) bool {
	switch kind {
	case BooleanKind:
		_, ok := node.(bool)
		return ok
	case StringKind:
		_, ok := node.(string)
		return ok
	case IntegerKind, NumberKind:
		_, ok := node.(json.Number)
		return ok
	default:
		return false
	}
}

func (c *shapeCheck) object(typ Type, object map[string]any, depth int, discriminator string) {
	unknown := false
	for key := range object {
		if !c.take() {
			return
		}
		if _, known := c.schema.properties[typ.ID][key]; !known && (discriminator == "" || key != discriminator) {
			unknown = true
		}
	}
	if unknown {
		c.issue(UnknownIssue)
	}
	for _, property := range typ.Properties {
		if !c.take() {
			return
		}
		child, exists := object[property.Name]
		if !exists {
			if property.Required {
				c.issue(RequiredIssue, property.Name)
			}
			continue
		}
		c.child(pathSegment{name: property.Name}, property.Type, child, depth+1)
	}
}
