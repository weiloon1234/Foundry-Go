package database

import "github.com/weiloon1234/Foundry-Go/internal/safeerror"

import "github.com/weiloon1234/Foundry-Go/fault"

// JSONKind identifies a JSON value's top-level shape. JSONNull is distinct from SQL NULL.
type JSONKind string

const (
	// JSONObject is the kind of a JSON object, a set of named members, as expr.JSONType reports it.
	JSONObject JSONKind = "object"
	// JSONArray is the kind of a JSON array; expr.JSONLength gives a length only for this kind.
	JSONArray JSONKind = "array"
	// JSONString is the kind of a JSON string, also when its text looks like a number or a boolean.
	JSONString JSONKind = "string"
	// JSONNumber is the kind of a JSON number, whole or fractional.
	JSONNumber JSONKind = "number"
	// JSONBoolean is the kind of the JSON literals true and false.
	JSONBoolean JSONKind = "boolean"
	// JSONNull is the kind of the JSON literal null; a SQL NULL value has no kind at all.
	JSONNull JSONKind = "null"
)

// Validate returns fault.Invalid unless the kind is a recognized JSON shape.
func (k JSONKind) Validate() error {
	switch k {
	case JSONObject, JSONArray, JSONString, JSONNumber, JSONBoolean, JSONNull:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "invalid JSON kind")
}
