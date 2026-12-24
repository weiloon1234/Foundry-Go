package jsoncodec

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"reflect"
)

// hook tells how native JSON reaches the methods of the values in one operation.
type hook struct {
	calls hookCalls
	// apart reports an operation with a goroutine of its own.
	apart bool
}

type hookCalls uint8

const (
	// everyValue calls a hook of the operation for each value. It is always right.
	everyValue hookCalls = iota
	// noValue leaves the hook out, because no value has a method.
	noValue
	// valuesWithMethods calls a shared hook for the values with methods.
	valuesWithMethods
)

func encodeHook(typ reflect.Type, options []jsonv2.Options) hook {
	strict := false
	for _, option := range options {
		// Functions of the caller can encode any other value. With the second option
		// native JSON calls IsZero for every field.
		_, installed := jsonv2.GetOption(option, jsonv2.WithMarshalers)
		if omitted, _ := jsonv2.GetOption(option, jsonv2.OmitZeroStructFields); installed || omitted {
			return hook{everyValue, true}
		}
		if allowed, set := jsonv2.GetOption(option, jsontext.AllowInvalidUTF8); set {
			strict = !allowed
		}
	}
	found := encodeReach(typ)
	if found.unknown || found.placed || found.names && !strict {
		return hook{everyValue, found.apart()}
	}
	return hook{found.hookCalls(), found.apart()}
}

func decodeHook(typ reflect.Type, options []jsonv2.Options) hook {
	for _, option := range options {
		if _, set := jsonv2.GetOption(option, jsonv2.WithUnmarshalers); set {
			return hook{everyValue, true}
		}
	}
	found := decodeReach(typ)
	if found.unknown {
		return hook{everyValue, true}
	}
	return hook{found.hookCalls(), found.apart()}
}

func (r reach) hookCalls() hookCalls {
	if r.codecs {
		return valuesWithMethods
	}
	return noValue
}

// The shared hooks keep nothing of an operation. Go looks up the hook of a type
// once for each set of hooks, so that sharing them also saves that work.
var (
	marshalers        = typedMarshalers(new(marshalState))
	apartMarshalers   = typedMarshalers(&marshalState{within: Within{owned: true}})
	unmarshalers      = typedUnmarshalers(&unmarshalState{shared: true})
	apartUnmarshalers = typedUnmarshalers(&unmarshalState{shared: true, within: Within{owned: true}})
)

// Native JSON calls a hook for an interface only for the types that have its
// methods. These are the interfaces that select a method.
func typedMarshalers(s *marshalState) *jsonv2.Marshalers {
	return jsonv2.JoinMarshalers(
		jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, input jsonv2.MarshalerTo) error { return s.marshal(enc, input) }),
		jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, input json.Marshaler) error { return s.marshal(enc, input) }),
		jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, input encoding.TextAppender) error { return s.marshal(enc, input) }),
		jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, input encoding.TextMarshaler) error { return s.marshal(enc, input) }),
	)
}

func typedUnmarshalers(s *unmarshalState) *jsonv2.Unmarshalers {
	return jsonv2.JoinUnmarshalers(
		jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, output jsonv2.UnmarshalerFrom) error { return s.unmarshal(dec, output) }),
		jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, output json.Unmarshaler) error { return s.unmarshal(dec, output) }),
		jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, output encoding.TextUnmarshaler) error { return s.unmarshal(dec, output) }),
	)
}

// marshalers returns nil when the operation needs no hook. depth is where input
// starts in the output.
func (h hook) marshalers(input any, depth int) *jsonv2.Marshalers {
	switch {
	case h.calls == noValue:
		return nil
	case h.calls == everyValue:
		typ := reflect.TypeOf(input)
		state := &marshalState{within: Within{owned: h.apart}, places: &marshalPlaces{
			rootDepth: depth, rootAddressable: typ != nil && typ.Kind() == reflect.Pointer,
		}}
		return jsonv2.MarshalToFunc[any](state.marshal)
	case h.apart:
		return apartMarshalers
	}
	return marshalers
}

func (h hook) marshalOptions(input any, options []jsonv2.Options) []jsonv2.Options {
	result := make([]jsonv2.Options, 0, len(options)+2)
	result = append(result, json.DefaultOptionsV1())
	result = append(result, options...)
	if marshalers := h.marshalers(input, 0); marshalers != nil {
		result = append(result, jsonv2.WithMarshalers(marshalers))
	}
	return result
}

func (h hook) unmarshalOptions(options []jsonv2.Options, exact bool) []jsonv2.Options {
	result := make([]jsonv2.Options, 0, len(options)+2)
	result = append(result, json.DefaultOptionsV1())
	result = append(result, options...)
	switch {
	case h.calls == noValue:
		return result
	case h.calls == everyValue:
		methods := jsonv2.UnmarshalFromFunc[any]((&unmarshalState{within: Within{owned: h.apart}}).unmarshal)
		if exact {
			methods = jsonv2.JoinUnmarshalers(methods, jsonv2.UnmarshalFromFunc[*any](unmarshalNumber))
		}
		return append(result, jsonv2.WithUnmarshalers(methods))
	case h.apart:
		return append(result, jsonv2.WithUnmarshalers(apartUnmarshalers))
	}
	return append(result, jsonv2.WithUnmarshalers(unmarshalers))
}
