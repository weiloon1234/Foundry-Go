package jsoncodec

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/textvalue"
)

type callbackState struct {
	panicked   error
	diagnostic string
}

// Each returned capsule owns its metadata, including failures collected before
// a later sibling. Native JSON can traverse only the sealed error. Framework
// discovery uses one bounded, contained walk of the actual returned graph.
type callbackFailure struct {
	opaque   error
	metadata callbackState
}

func (*callbackFailure) Error() string   { return "JSON callback failed" }
func (e *callbackFailure) Unwrap() error { return e.opaque }

func callbackMetadata(err error) callbackState {
	var state callbackState
	complete := callback.ErrorWalk(err, func(current error) bool {
		if capsule, ok := current.(*callbackFailure); ok {
			if state.panicked == nil {
				state.panicked = capsule.metadata.panicked
			}
			if state.diagnostic == "" {
				state.diagnostic = capsule.metadata.diagnostic
			}
		}
		return true
	})
	if !complete {
		// An incomplete graph cannot establish malformed input. Preserve the
		// original graph below, with a trusted internal-failure classification.
		state.panicked = safeerror.NewFault(fault.Panicked, "JSON callback metadata inspection failed")
		state.diagnostic = ""
	}
	return state
}

func (s *callbackState) capturePanic(err error) {
	if safeerror.IsPanic(err) {
		s.panicked = err
	} else if failure, ok := err.(*fault.Error); ok && failure != nil && failure.Code() == fault.Panicked {
		s.panicked = safeerror.WrapFailure(fault.Panicked, "JSON callback failed", err)
	}
}

// finish turns the failure of a whole operation into a safe, inspectable one.
func finish(message string, err error) error {
	if err == nil {
		return nil
	}
	state := callbackMetadata(err)
	result := safeerror.Reveal(message, err)
	if state.panicked != nil {
		return safeerror.Retain(state.panicked, safeerror.Reveal(message, safeerror.Join(message, state.panicked, err)))
	}
	if state.diagnostic != "" {
		return safeerror.Owned(state.diagnostic, result)
	}
	return callback.RetainDiagnostic(err, result)
}

type marshalFrame struct {
	kind        reflect.Kind
	addressable bool
	index       int64
	pending     bool
}

// marshalPlaces keeps track of what has an address in one operation.
type marshalPlaces struct {
	frames          map[int]marshalFrame
	rootDepth       int
	rootAddressable bool
}

// marshalState is what a hook knows. A shared hook has no places, is never
// changed and does not see a streaming method of an application.
type marshalState struct {
	within Within
	places *marshalPlaces
}

// The hook receives addressable copies too. Track the native container's
// addressability so legacy pointer methods still skip map values and value roots.
func (s *marshalState) receiver(enc *jsontext.Encoder, input any) (reflect.Value, any) {
	value := reflect.ValueOf(input).Elem()
	if s.places == nil {
		return value, input
	}
	places := s.places
	depth := enc.StackDepth()
	_, index := enc.StackIndex(depth)
	if places.frames == nil {
		places.frames = make(map[int]marshalFrame)
	}
	addressable := depth == places.rootDepth && places.rootAddressable
	if parent, ok := places.frames[depth-1]; ok && depth > places.rootDepth {
		addressable = parent.kind == reflect.Slice || parent.kind != reflect.Map && parent.addressable
	}
	current := places.frames[depth]
	if current.pending && current.index == index {
		addressable = current.addressable
	}
	if value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		// The next call is for the value behind it, unless there is none.
		places.frames[depth] = marshalFrame{index: index, pending: !value.IsNil(), addressable: value.Kind() == reflect.Pointer}
		return value, nil
	}
	places.frames[depth] = marshalFrame{kind: value.Kind(), addressable: addressable, index: index}
	legacy, _ := jsonv2.GetOption(enc.Options(), json.CallMethodsWithLegacySemantics)
	if !legacy || addressable {
		return value, input
	}
	return value, value.Interface()
}

func (s *marshalState) marshal(enc *jsontext.Encoder, input any) error {
	kind, n := enc.StackIndex(enc.StackDepth())
	legacy, _ := jsonv2.GetOption(enc.Options(), json.CallMethodsWithLegacySemantics)
	key := legacy && kind == '{' && n%2 == 0
	original := reflect.ValueOf(input).Elem()
	// encoding/json uses string-kind keys directly, before any text methods.
	// Non-string keys still enter the contained method path below.
	if key && original.Kind() == reflect.String {
		return enc.WriteToken(jsontext.String(original.String()))
	}
	if key && original.Kind() == reflect.Pointer {
		if operation := encoder(original.Interface(), key); operation != "" {
			if original.IsNil() {
				return enc.WriteToken(jsontext.String(""))
			}
			return s.write(enc, original.Interface(), operation, false)
		}
	}
	value, receiver := s.receiver(enc, input)
	if receiver == nil {
		return errors.ErrUnsupported
	}
	own, declined := Own(value.Type()), false
	if method, ok := receiver.(jsonv2.MarshalerTo); ok && !key {
		var err error
		if err, declined = s.stream(enc, method, own); !declined {
			return err
		}
	}
	if operation := encoder(receiver, key); operation != "" {
		return s.write(enc, receiver, operation, own)
	}
	if !declined {
		return errors.ErrUnsupported
	}
	bare, err := withoutMethods(value)
	if err != nil {
		return err
	}
	plain := bare.value.Interface()
	if reflect.TypeOf(receiver).Kind() == reflect.Pointer {
		plain = bare.value.Addr().Interface()
	}
	if s.places != nil {
		depth := enc.StackDepth()
		_, index := enc.StackIndex(depth)
		s.places.frames[depth] = marshalFrame{pending: true, index: index, addressable: reflect.TypeOf(plain).Kind() == reflect.Pointer}
	}
	return jsonv2.MarshalEncode(enc, plain)
}

// stream calls a method that writes with enc.
func (s *marshalState) stream(enc *jsontext.Encoder, method jsonv2.MarshalerTo, own bool) (result error, declined bool) {
	depth := enc.StackDepth()
	_, length := enc.StackIndex(depth)
	var cause error
	contained := Within{owned: own}.Call("MarshalJSONTo", func() error {
		if s.places != nil {
			outer := *s
			defer func() { *s = outer }()
			// A streaming callback owns native JSON calls made in its body.
			// Start their addressability frames independently of our caller;
			// native hooks do not expose their root's forced-address metadata.
			s.places = &marshalPlaces{rootDepth: enc.StackDepth()}
			if !own {
				// Its body goes on after the failure of a nested method.
				s.within = Within{}
			}
		}
		cause = method.MarshalJSONTo(enc)
		return nil
	})
	if result, declined = outcome("MarshalJSONTo", contained, cause, true); !declined {
		return result, false
	}
	_, after := enc.StackIndex(enc.StackDepth())
	if depth != enc.StackDepth() || length != after {
		return safeerror.New("JSON codec changed output before declining"), false
	}
	return nil, true
}

// encoder names the method that returns the representation of receiver.
func encoder(receiver any, key bool) string {
	if _, ok := receiver.(json.Marshaler); ok && !key {
		return "MarshalJSON"
	}
	switch receiver.(type) {
	case encoding.TextAppender:
		return "AppendText"
	case encoding.TextMarshaler:
		return "MarshalText"
	}
	return ""
}

func encode(receiver any, operation string) ([]byte, error) {
	switch operation {
	case "MarshalJSON":
		return receiver.(json.Marshaler).MarshalJSON()
	case "AppendText":
		return receiver.(encoding.TextAppender).AppendText(nil)
	}
	return receiver.(encoding.TextMarshaler).MarshalText()
}

// write calls the method that encoder has named.
func (s *marshalState) write(enc *jsontext.Encoder, receiver any, operation string, own bool) error {
	var data []byte
	var cause, contained error
	if own || s.within.owned {
		data, cause, contained = invokeEncode(receiver, operation)
	} else {
		data, cause, contained = isolateEncode(receiver, operation)
	}
	if err, _ := outcome(operation, contained, cause, false); err != nil {
		return err
	}
	if operation == "MarshalJSON" {
		return enc.WriteValue(data)
	}
	return enc.WriteToken(jsontext.String(string(data)))
}

// These two are apart because only the first keeps its variables on the stack.
func invokeEncode(receiver any, operation string) (data []byte, cause, contained error) {
	contained = callback.Invoke(operation, func() error { data, cause = encode(receiver, operation); return nil })
	return data, cause, contained
}

func isolateEncode(receiver any, operation string) (data []byte, cause, contained error) {
	contained = callback.Isolated(operation, func() error { data, cause = encode(receiver, operation); return nil })
	return data, cause, contained
}

// outcome keeps the original error opaque even while JSON checks ErrUnsupported.
func outcome(operation string, contained, cause error, maySkip bool) (result error, declined bool) {
	if contained == nil && cause == nil {
		return nil, false
	}
	var state callbackState
	defer func() {
		if result != nil {
			result = &callbackFailure{opaque: result, metadata: state}
		}
	}()
	if contained != nil {
		state.capturePanic(contained)
		return safeerror.Seal(operation+" failed", contained), false
	}
	if stream, ok := cause.(*streamFailure); ok {
		if message, owned := safeerror.OwnedMessage(cause); owned {
			state.diagnostic = message
		}
		state.capturePanic(stream.panicked)
		return safeerror.Seal(operation+" failed", cause), false
	}
	// Native JSON inspects every method error for ErrUnsupported, including
	// non-streaming methods that cannot decline their representation.
	var skipped bool
	inspected := callback.Isolated("inspect JSON fallback", func() error { skipped = errorgraph.Is(cause, errors.ErrUnsupported); return nil })
	if inspected != nil {
		failure := safeerror.WrapFailure(fault.Panicked, "JSON error inspection failed", cause)
		state.capturePanic(failure)
		return safeerror.Seal(operation+" failed", failure), false
	}
	if maySkip && skipped {
		return nil, true
	}
	state = callbackMetadata(cause)
	state.capturePanic(cause)
	if message, owned := safeerror.OwnedMessage(cause); owned {
		state.diagnostic = message
	}
	return safeerror.Seal(operation+" failed", cause), false
}

// unmarshalState is what a hook knows. A shared hook is never changed and does
// not see a streaming method of an application.
type unmarshalState struct {
	within Within
	shared bool
}

func (s *unmarshalState) unmarshal(dec *jsontext.Decoder, input any) error {
	value := reflect.ValueOf(input).Elem()
	if value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		return errors.ErrUnsupported
	}
	kind, n := dec.StackIndex(dec.StackDepth())
	legacy, _ := jsonv2.GetOption(dec.Options(), json.CallMethodsWithLegacySemantics)
	key := legacy && kind == '{' && n%2 == 0
	_, jsonMethod := input.(json.Unmarshaler)
	_, textMethod := input.(encoding.TextUnmarshaler)
	if method, ok := input.(jsonv2.UnmarshalerFrom); ok && !key {
		if err, declined := s.stream(dec, method); !declined {
			return err
		}
		if !jsonMethod && !textMethod {
			bare, err := withoutMethods(value)
			if err != nil {
				return err
			}
			if err := jsonv2.UnmarshalDecode(dec, bare.value.Addr().Interface()); err != nil {
				return err
			}
			return bare.restore()
		}
	}
	if jsonMethod && !key {
		data, err := dec.ReadValue()
		if err != nil {
			return err
		}
		return s.read(input, "UnmarshalJSON", data, Own(value.Type()))
	}
	if !textMethod {
		return errors.ErrUnsupported
	}
	data, err := dec.ReadValue()
	if err != nil {
		return err
	}
	if string(data) == "null" {
		legacy, _ := jsonv2.GetOption(dec.Options(), json.MergeWithLegacySemantics)
		if !legacy {
			value.SetZero()
		}
		return nil
	}
	text, plain := textvalue.Plain(data)
	if !plain && json.Unmarshal(data, &text) != nil {
		return safeerror.New("JSON text codec requires a string")
	}
	return s.read(input, "UnmarshalText", []byte(text), Own(value.Type()))
}

// stream calls a method that reads with dec.
func (s *unmarshalState) stream(dec *jsontext.Decoder, method jsonv2.UnmarshalerFrom) (result error, declined bool) {
	depth := dec.StackDepth()
	_, length := dec.StackIndex(depth)
	var cause error
	contained := callback.Isolated("UnmarshalJSONFrom", func() error {
		if !s.shared {
			// Its body goes on after the failure of a nested method.
			outer := s.within
			defer func() { s.within = outer }()
			s.within = Within{}
		}
		cause = method.UnmarshalJSONFrom(dec)
		return nil
	})
	if result, declined = outcome("UnmarshalJSONFrom", contained, cause, true); !declined {
		return result, false
	}
	_, after := dec.StackIndex(dec.StackDepth())
	if depth != dec.StackDepth() || length != after {
		return safeerror.New("JSON codec changed input before declining"), false
	}
	return nil, true
}

func decode(receiver any, operation string, data []byte) error {
	if operation == "UnmarshalJSON" {
		return receiver.(json.Unmarshaler).UnmarshalJSON(data)
	}
	return receiver.(encoding.TextUnmarshaler).UnmarshalText(data)
}

// read calls the named method.
func (s *unmarshalState) read(receiver any, operation string, data []byte, own bool) error {
	var cause, contained error
	if own || s.within.owned {
		cause, contained = invokeDecode(receiver, operation, data)
	} else {
		cause, contained = isolateDecode(receiver, operation, data)
	}
	err, _ := outcome(operation, contained, cause, false)
	return err
}

func invokeDecode(receiver any, operation string, data []byte) (cause, contained error) {
	contained = callback.Invoke(operation, func() error { cause = decode(receiver, operation, data); return nil })
	return cause, contained
}

func isolateDecode(receiver any, operation string, data []byte) (cause, contained error) {
	contained = callback.Isolated(operation, func() error { cause = decode(receiver, operation, data); return nil })
	return cause, contained
}
