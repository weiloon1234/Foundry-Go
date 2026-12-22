package jsonwire

import "encoding/json/jsontext"

// Valid reports whether Decode would accept data under limits, without
// building its tree. False gives no reason; call Decode for the refusal.
func Valid(data []byte, limits Limits) bool {
	// Measure owns the byte, UTF-8, escape, depth and node bounds. The token
	// check adds syntax and duplicate names, which Measure assumes.
	return Measure(data, limits) == nil && jsontext.Value(data).IsValid()
}
