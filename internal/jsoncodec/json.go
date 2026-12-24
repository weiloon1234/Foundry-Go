// Package jsoncodec contains application JSON methods before native JSON error
// inspection. Foreign codecs receive opaque failures; callers receive safe,
// inspectable causes after the codec has returned.
package jsoncodec

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
)

// Within tells where an operation runs. The zero value is the goroutine of any
// caller, on which no method of an application may run, because such a method can
// end its goroutine (runtime.Goexit).
type Within struct {
	// owned reports a goroutine of an operation, which may end.
	owned bool
}

// Run calls fn for an operation that encodes a value of typ and does more than
// one call of this package.
func Run(operation string, typ reflect.Type, fn func(Within) error) error {
	within := Within{owned: encodeReach(typ).apart()}
	return Within{}.run(operation, within.owned, func() error { return fn(within) })
}

// Call runs a method of an application.
func (w Within) Call(operation string, fn func() error) error {
	if w.owned {
		return callback.Invoke(operation, fn)
	}
	return callback.Isolated(operation, fn)
}

func (w Within) run(operation string, apart bool, fn func() error) error {
	if apart && !w.owned {
		return callback.Isolated(operation, func() error { callback.ReserveStack(); return fn() })
	}
	return callback.Invoke(operation, fn)
}

func Marshal(input any, options ...jsonv2.Options) ([]byte, error) {
	return Within{}.Marshal(input, options...)
}

func (w Within) Marshal(input any, options ...jsonv2.Options) (data []byte, err error) {
	hook := encodeHook(reflect.TypeOf(input), options)
	hook.apart = hook.apart || w.owned
	err = w.run("marshal JSON", hook.apart, func() (err error) {
		data, err = jsonv2.Marshal(input, hook.marshalOptions(input, options)...)
		return finish("JSON encoding failed", err)
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func MarshalWrite(output io.Writer, input any, options ...jsonv2.Options) error {
	return Within{}.MarshalWrite(output, input, options...)
}

func (w Within) MarshalWrite(output io.Writer, input any, options ...jsonv2.Options) error {
	hook := encodeHook(reflect.TypeOf(input), options)
	hook.apart = hook.apart || w.owned
	return w.run("marshal JSON", hook.apart, func() error {
		return finish("JSON encoding failed", jsonv2.MarshalWrite(output, input, hook.marshalOptions(input, options)...))
	})
}

func Unmarshal(data []byte, output any, options ...jsonv2.Options) error {
	return unmarshal(data, output, options, false)
}

// UnmarshalExact retains json.Number at dynamic interface boundaries.
func UnmarshalExact(data []byte, output any, options ...jsonv2.Options) error {
	return unmarshal(data, output, options, true)
}

func unmarshal(data []byte, output any, options []jsonv2.Options, exact bool) error {
	hook := decodeHook(reflect.TypeOf(output), options)
	return Within{}.run("unmarshal JSON", hook.apart, func() error {
		return finish("JSON decoding failed", jsonv2.Unmarshal(data, output, hook.unmarshalOptions(options, exact)...))
	})
}

func unmarshalNumber(dec *jsontext.Decoder, output *any) error {
	if *output != nil {
		return errors.ErrUnsupported
	}
	data, err := dec.ReadValue()
	if err != nil {
		return err
	}
	native := json.NewDecoder(bytes.NewReader(data))
	native.UseNumber()
	return native.Decode(output)
}
