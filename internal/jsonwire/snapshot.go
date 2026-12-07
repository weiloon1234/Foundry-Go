package jsonwire

import "encoding/json"

// Snapshot holds canonical storage JSON with its decoded type. The value package
// defines its public JSON type over this representation and owns schema validation.
type Snapshot[T any] struct {
	_    [0]*T
	text string
}

// Text returns the canonical snapshot, or the empty string for a zero snapshot.
func (s Snapshot[T]) Text() string { return s.text }

// ParseSnapshot validates storage JSON and lets the typed value owner check its
// shape and codec before retaining the canonical snapshot.
func ParseSnapshot[T any](data []byte, validate func(string, any) error) (Snapshot[T], error) {
	text, node, err := Parse(data)
	if err != nil {
		return Snapshot[T]{}, err
	}
	if err := validate(text, node); err != nil {
		return Snapshot[T]{}, err
	}
	return Snapshot[T]{text: text}, nil
}

// ParseRawWithin tightens the default storage limits for raw JSON. Raw messages
// accept every JSON shape, so the storage parser validates the complete value.
func ParseRawWithin(data []byte, limits Limits) (Snapshot[json.RawMessage], error) {
	text, _, err := parseWithin(data, limits)
	if err != nil {
		return Snapshot[json.RawMessage]{}, err
	}
	return Snapshot[json.RawMessage]{text: text}, nil
}
