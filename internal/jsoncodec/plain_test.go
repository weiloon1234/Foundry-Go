package jsoncodec

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"math"
	"reflect"
	"testing"
	"time"
)

type plainName string

type plainChild struct {
	Note string `json:"note,omitempty"`
}

type plainDocument struct {
	*plainChild
	Name     plainName         `json:"name"`
	Count    int               `json:"count,string"`
	Ratio    float64           `json:"ratio"`
	Wait     time.Duration     `json:"wait"`
	Raw      []byte            `json:"raw"`
	Fixed    [2]uint8          `json:"fixed"`
	Pointer  *uint             `json:"pointer"`
	Empty    []int             `json:"empty,omitempty"`
	Zero     plainChild        `json:"zero,omitzero"`
	Labels   map[plainName]int `json:"labels"`
	Numbers  map[int]*string   `json:"numbers"`
	Excluded any               `json:"-"`
}

type hookedPointer struct{}

func (*hookedPointer) MarshalText() ([]byte, error) { return []byte("hooked"), nil }

type recursivePlain struct {
	Next *recursivePlain `json:"next"`
}

func TestPlainTypesAreRecognizedConservatively(t *testing.T) {
	for _, test := range []struct {
		value any
		plain bool
	}{
		{plainDocument{}, true}, {&plainDocument{}, true}, {[]plainChild{}, true}, {1, true},
		{nil, false}, {any(time.Time{}), false}, {[]any{}, false}, {struct{ V any }{}, false},
		{hookedPointer{}, false}, {[]hookedPointer{}, false}, {map[hookedPointer]int{}, false},
		{recursivePlain{}, false}, {map[*int]int{}, false}, {map[bool]int{}, false},
		{jsontext.Value(nil), false}, {make(chan int), false}, {func() {}, false},
		{struct {
			V map[string]int `json:",inline"`
		}{}, false},
	} {
		if got := plainType(reflect.TypeOf(test.value)); got != test.plain {
			t.Fatalf("%T: plain %v", test.value, got)
		}
	}
}

// hookedMarshalWrite is the previous encoding, with the hook on every value.
func hookedMarshalWrite(input any, options ...jsonv2.Options) ([]byte, error) {
	var output bytes.Buffer
	state := marshalState{rootAddressable: reflect.ValueOf(input).IsValid() && reflect.TypeOf(input).Kind() == reflect.Pointer}
	err := jsonv2.MarshalWrite(&output, input, marshalOptions(&state, options)...)
	return output.Bytes(), err
}

func TestHooklessEncodingMatchesHookedEncoding(t *testing.T) {
	number, text := uint(7), "seven"
	full := plainDocument{
		plainChild: &plainChild{"note"}, Name: "<&>\u2028", Count: 3, Ratio: 1e21, Wait: time.Second,
		Raw: []byte("raw"), Fixed: [2]uint8{1, 2}, Pointer: &number, Empty: []int{1}, Zero: plainChild{"z"},
		Labels: map[plainName]int{"b": 2, "a": 1, "\u00e9": 3}, Numbers: map[int]*string{10: &text, 2: nil, -1: &text},
	}
	strict := []jsonv2.Options{jsontext.AllowInvalidUTF8(false), jsontext.AllowDuplicateNames(false)}
	inputs := []any{
		full, &full, plainDocument{}, []plainDocument{full}, map[string]plainDocument{"k": full},
		plainName("bad\xff"), map[plainName]int{"bad\xff": 1}, math.NaN(), []float32{1.5, float32(math.Inf(1))},
	}
	for index, input := range inputs {
		if !hookless(input, strict) {
			t.Fatalf("input %d does not take the hookless path", index)
		}
		want, wantErr := hookedMarshalWrite(input, strict...)
		var got bytes.Buffer
		gotErr := MarshalWrite(&got, input, strict...)
		if (gotErr == nil) != (wantErr == nil) || gotErr == nil && got.String() != string(want) {
			t.Fatalf("input %d: %s (%v), previously %s (%v)", index, got.String(), gotErr, want, wantErr)
		}
	}
	custom := jsonv2.WithMarshalers(jsonv2.MarshalFunc[int](func(int) ([]byte, error) { return []byte(`1`), nil }))
	if hookless(1, nil) || hookless(1, []jsonv2.Options{jsontext.AllowInvalidUTF8(true)}) || hookless(1, append(strict[:2:2], custom)) {
		t.Fatal("lenient or caller-customized encoding lost its hook")
	}
}
