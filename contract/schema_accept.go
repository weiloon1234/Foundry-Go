package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"math"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
)

// shapeAccept confirms conforming bytes against the schema in place. It only
// ever says yes: a false result means the tree check must decide, so this walk
// records no issue, path or error and runs no application codec.
//
// The bytes must already be one well-formed document with unique object names,
// valid UTF-8 and bounded depth and nodes. Steps are counted exactly as
// shapeCheck counts them for an accepted document.
type shapeAccept struct {
	ctx          context.Context
	schema       *compiledSchema
	data         []byte
	offset       int
	steps, limit int
	lookahead    int // bytes read ahead for discriminators
}

// accepts reports whether data conforms within limit steps, and the steps used.
func (s *compiledSchema) accepts(ctx context.Context, data []byte, limit int) (int, bool) {
	walk := shapeAccept{ctx: ctx, schema: s, data: data, limit: limit}
	if !walk.visit(s.description.Root, 0) || ctx.Err() != nil {
		return 0, false
	}
	return walk.steps, true
}

func (w *shapeAccept) take() bool {
	if w.steps >= w.limit || w.ctx.Err() != nil {
		return false
	}
	w.steps++
	return true
}

// peek returns the next significant byte, or zero at the end.
func (w *shapeAccept) peek() byte {
	for w.offset < len(w.data) {
		switch c := w.data[w.offset]; c {
		case ' ', '\t', '\n', '\r', ',', ':':
			w.offset++
		default:
			return c
		}
	}
	return 0
}

// text consumes a string and returns its quoted bytes.
func (w *shapeAccept) text() ([]byte, bool) {
	if w.peek() != '"' {
		return nil, false
	}
	start := w.offset
	for i := start + 1; i < len(w.data); i++ {
		switch w.data[i] {
		case '\\':
			i++
		case '"':
			w.offset = i + 1
			return w.data[start:w.offset], true
		}
	}
	return nil, false
}

// unquote returns the decoded content, borrowing data when nothing is escaped.
func unquote(quoted []byte) ([]byte, bool) {
	if bytes.IndexByte(quoted, '\\') < 0 {
		return quoted[1 : len(quoted)-1], true
	}
	decoded, err := jsontext.AppendUnquote(nil, quoted)
	return decoded, err == nil
}

// name consumes an object name.
func (w *shapeAccept) name() ([]byte, bool) {
	quoted, ok := w.text()
	if !ok {
		return nil, false
	}
	return unquote(quoted)
}

// literal consumes a number, true, false or null.
func (w *shapeAccept) literal() []byte {
	w.peek()
	start := w.offset
	for w.offset < len(w.data) {
		switch w.data[w.offset] {
		case ',', ']', '}', ':', ' ', '\t', '\n', '\r':
			return w.data[start:w.offset]
		}
		w.offset++
	}
	return w.data[start:w.offset]
}

// skip consumes one value of any shape.
func (w *shapeAccept) skip() bool {
	depth := 0
	for {
		switch w.peek() {
		case 0:
			return false
		case '{', '[':
			depth++
			w.offset++
		case '}', ']':
			depth--
			w.offset++
		case '"':
			if _, ok := w.text(); !ok {
				return false
			}
		default:
			w.literal()
		}
		if depth <= 0 {
			return depth == 0
		}
	}
}

// open consumes the expected opening delimiter.
func (w *shapeAccept) open(delimiter byte) bool {
	if w.peek() != delimiter {
		return false
	}
	w.offset++
	return true
}

// more reports another entry, consuming the closing delimiter otherwise.
func (w *shapeAccept) more(closing byte) (bool, bool) {
	switch w.peek() {
	case 0:
		return false, false
	case closing:
		w.offset++
		return false, true
	default:
		return true, true
	}
}

func (w *shapeAccept) visit(id TypeID, depth int) bool {
	if depth > jsonwire.MaxDepth {
		return false
	}
	var typ Type
	for {
		if !w.take() {
			return false
		}
		typ = w.schema.types[id]
		if w.peek() == 'n' {
			w.literal()
			return typ.Nullable
		}
		if typ.Kind != AliasKind {
			break
		}
		id = typ.Element
	}
	switch typ.Kind {
	case DynamicKind:
		return w.skip()
	case ObjectKind:
		return w.object(typ, depth, "")
	case UnionKind:
		variant, ok := w.variant(id, typ.Discriminator)
		if !ok || !w.take() {
			return false
		}
		return w.object(w.schema.types[variant], depth, typ.Discriminator)
	case ArrayKind:
		if !w.open('[') {
			return false
		}
		count := 0
		for {
			more, ok := w.more(']')
			if !ok {
				return false
			}
			if !more {
				break
			}
			if !w.visit(typ.Element, depth+1) {
				return false
			}
			count++
		}
		size, fixed := typ.Length.Get()
		return !fixed || count == size
	case MapKind:
		// Declared key rules may run application codecs; leave them to the tree check.
		if typ.jsonKey != nil || !w.open('{') {
			return false
		}
		for {
			more, ok := w.more('}')
			if !ok {
				return false
			}
			if !more {
				return true
			}
			if _, ok := w.text(); !ok || !w.take() || !w.visit(typ.Element, depth+1) {
				return false
			}
		}
	case QuotedKind:
		quoted, ok := w.text()
		if !ok {
			return false
		}
		text, ok := unquote(quoted)
		if !ok {
			return false
		}
		inner, err := jsonwire.Decode(text, jsonwire.Limits{Bytes: len(text), Depth: 0, Nodes: 1})
		if err != nil || inner == nil {
			return false
		}
		check := shapeCheck{ctx: w.ctx, schema: w.schema, limits: shapeLimits{steps: w.limit, issues: 1}, steps: w.steps}
		check.visit(typ.Element, inner, depth)
		w.steps = check.steps
		return check.err == nil && len(check.issues) == 0
	default:
		return w.scalar(id, typ)
	}
}

// variant reads the discriminator of the object ahead without consuming it.
func (w *shapeAccept) variant(id TypeID, discriminator string) (TypeID, bool) {
	start := w.offset
	defer func() { w.offset = start }()
	if !w.open('{') {
		return "", false
	}
	for {
		more, ok := w.more('}')
		if !ok || !more {
			return "", false
		}
		name, ok := w.name()
		if !ok {
			return "", false
		}
		if string(name) != discriminator {
			before := w.offset
			if !w.skip() {
				return "", false
			}
			// Nested unions read these bytes again. Past this bound the tree check decides.
			if w.lookahead += w.offset - before; w.lookahead > 2*len(w.data) {
				return "", false
			}
			continue
		}
		quoted, ok := w.text()
		if !ok {
			return "", false
		}
		tag, ok := unquote(quoted)
		if !ok {
			return "", false
		}
		variant := w.schema.variants[id][string(tag)]
		return variant, variant != ""
	}
}

func (w *shapeAccept) object(typ Type, depth int, discriminator string) bool {
	if !w.open('{') {
		return false
	}
	properties := w.schema.properties[typ.ID]
	present := 0
	for {
		more, ok := w.more('}')
		if !ok {
			return false
		}
		if !more {
			break
		}
		name, ok := w.name()
		if !ok || !w.take() {
			return false
		}
		property, known := properties[string(name)]
		switch {
		case known:
			if property.Required {
				present++
			}
			if !w.visit(property.Type, depth+1) {
				return false
			}
		case discriminator != "" && string(name) == discriminator:
			if !w.skip() {
				return false
			}
		default:
			return false
		}
	}
	for _, property := range typ.Properties {
		if !w.take() {
			return false
		}
		if property.Required {
			present--
		}
	}
	// Names are unique, so equal counts mean every required name was present.
	return present == 0
}

func (w *shapeAccept) scalar(id TypeID, typ Type) bool {
	var node any
	switch typ.Kind {
	case BooleanKind:
		text := string(w.literal())
		return (text == "true" || text == "false") && len(typ.Cases) == 0
	case StringKind:
		quoted, ok := w.text()
		if !ok {
			return false
		}
		// An unconstrained string needs no decoded copy.
		if typ.Format == "" && !typ.NonEmpty && len(typ.Cases) == 0 {
			return true
		}
		content, ok := unquote(quoted)
		if !ok {
			return false
		}
		text := string(content)
		if typ.NonEmpty && text == "" || !stringValid(typ.Format, text) {
			return false
		}
		if len(typ.Cases) == 0 {
			return true
		}
		node = text
	case IntegerKind, NumberKind:
		if c := w.peek(); c != '-' && (c < '0' || c > '9') {
			return false
		}
		number := w.literal()
		if len(typ.Cases) == 0 {
			return numberValid(typ, number)
		}
		if !numberValid(typ, number) {
			return false
		}
		node = json.Number(number)
	default:
		return false
	}
	key, err := scalarCase(typ, node)
	return err == nil && w.schema.cases[id][string(key)]
}

// numberValid is scalarValid's numeric rule over the undecoded lexeme.
func numberValid(typ Type, number []byte) bool {
	switch {
	case typ.Kind == IntegerKind && typ.Signed:
		_, err := strconv.ParseInt(string(number), 10, integerBits(typ))
		return err == nil
	case typ.Kind == IntegerKind:
		_, err := strconv.ParseUint(string(number), 10, integerBits(typ))
		return err == nil
	case typ.Bits == 0:
		return true
	default:
		decoded, err := strconv.ParseFloat(string(number), int(typ.Bits))
		return err == nil && !math.IsInf(decoded, 0) && !math.IsNaN(decoded)
	}
}
