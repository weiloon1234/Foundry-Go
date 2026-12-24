// Package textvalue shares strict JSON string decoding for scalar value types.
package textvalue

import (
	"encoding/json"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Decode accepts a JSON string, never null, numbers, or composite values.
func Decode[T any](data []byte, parse func(string) (T, error)) (T, error) {
	text, err := decodeString(data)
	if err != nil {
		return *new(T), err
	}
	return parse(text)
}

func decodeString(data []byte) (string, error) {
	if text, ok := Plain(data); ok {
		return text, nil
	}
	var text *string
	if err := json.Unmarshal(data, &text); err != nil {
		return "", safeerror.WrapFault(fault.Invalid, "expected a JSON string", err)
	}
	if text == nil {
		return "", safeerror.NewFault(fault.Invalid, "non-nullable value cannot decode null")
	}
	return *text, nil
}

// Plain returns a JSON string of printable ASCII without escapes, as identifiers,
// numbers and times are. It needs no decoder.
func Plain(data []byte) (string, bool) {
	if len(data) < 2 || data[0] != '"' || data[len(data)-1] != '"' {
		return "", false
	}
	text := data[1 : len(data)-1]
	for _, b := range text {
		if b < ' ' || b > '~' || b == '"' || b == '\\' {
			return "", false
		}
	}
	return string(text), true
}
