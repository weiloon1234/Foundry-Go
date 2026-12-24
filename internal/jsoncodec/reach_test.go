package jsoncodec

import (
	"bytes"
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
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

// text is a value of an application, such as an enum.
type text string

func (v text) MarshalText() ([]byte, error)     { return []byte("<" + string(v) + ">"), nil }
func (v *text) UnmarshalText(data []byte) error { *v = text(data); return nil }

// zeroed tells the encoder itself whether it is empty.
type zeroed struct{ Note string }

func (v zeroed) IsZero() bool { return v.Note == "zero" }

// streamed writes with the encoder of its caller.
type streamed struct{ Values any }

func (v streamed) MarshalJSONTo(enc *jsontext.Encoder) error {
	return jsonv2.MarshalEncode(enc, v.Values)
}

// moment embeds an Own type and promotes its methods.
type moment struct{ time.Time }

// level is text as a value and an object where it has an address.
type level int

func (level) MarshalText() ([]byte, error)  { return []byte("level"), nil }
func (*level) MarshalJSON() ([]byte, error) { return []byte(`{"level":1}`), nil }

// audited and owned have the same methods. A struct that embeds both has none of
// them, and native JSON takes the fields of both.
type audited struct {
	Levels map[string]level
	Extra  any
}
type owned struct{ Name string }
type record struct {
	audited
	*owned
}

func (audited) MarshalText() ([]byte, error)   { return []byte("audited"), nil }
func (*audited) UnmarshalText([]byte) error    { return nil }
func (*owned) MarshalText() ([]byte, error)    { return []byte("owned"), nil }
func (*owned) UnmarshalText([]byte) error      { return nil }
func (*unplaced) MarshalJSON() ([]byte, error) { return []byte(`"unplaced"`), nil }

// unplaced shows its content where it has no address.
type unplaced struct {
	Content zeroed `json:",omitzero"`
}

// pair refers to a type twice, so that 32 of them have more than four thousand
// million paths to the innermost type.
type (
	pair[T any]    struct{ A, B *T }
	pairs4[T any]  = pair[pair[pair[pair[T]]]]
	pairs16[T any] = pairs4[pairs4[pairs4[pairs4[T]]]]
)

func TestReachOfAType(t *testing.T) {
	for _, test := range []struct {
		value any
		want  reach
	}{
		{1, reach{}}, {plainDocument{}, reach{names: true}}, {&plainDocument{}, reach{names: true}}, {[]plainChild{}, reach{}},
		{recursivePlain{}, reach{recursive: true}}, {map[int]plainChild{}, reach{}}, {map[plainName]int{}, reach{names: true}},
		{time.Time{}, reach{codecs: true}}, {[]*time.Time{}, reach{codecs: true}}, {jsontext.Value(nil), reach{codecs: true}},
		{struct {
			At time.Time `json:"at,omitzero"`
		}{}, reach{codecs: true}},
		{text(""), reach{codecs: true, calls: 1}}, {[3]text{}, reach{codecs: true, calls: 3}}, {[]text{}, reach{codecs: true, calls: many}},
		{map[text]int{}, reach{codecs: true, calls: many}}, {map[int]text{}, reach{codecs: true, calls: many}}, {[0]text{}, reach{codecs: true, calls: 1}},
		{moment{}, reach{codecs: true, calls: 1}},
		{struct {
			Next *recursivePlain
			Name text
		}{}, reach{codecs: true, calls: many, recursive: true}},
		{hookedPointer{}, reach{codecs: true, calls: 1, placed: true}},
		{map[hookedPointer]int{}, reach{codecs: true, calls: many, placed: true}},
		{struct {
			Value zeroed `json:",omitzero"`
		}{}, reach{omission: true}},
		{struct{ Value zeroed }{}, reach{}},
		{nil, reach{unknown: true}}, {struct{ V any }{}, reach{unknown: true}}, {[]any{}, reach{unknown: true}},
		{streamed{}, reach{unknown: true, codecs: true, calls: 1}},
		{make(chan int), reach{unknown: true}}, {func() {}, reach{unknown: true}},
		{struct {
			V map[string]int `json:",inline"`
		}{}, reach{unknown: true}},
		{struct{ V json.Marshaler }{}, reach{unknown: true}}, {[]encoding.TextMarshaler{}, reach{unknown: true}},
		{map[encoding.TextMarshaler]int{}, reach{unknown: true}},
		{record{}, reach{unknown: true, codecs: true, calls: many, placed: true, names: true}},
		{unplaced{}, reach{codecs: true, calls: 1, omission: true, placed: true}},
		{pairs16[pairs16[text]]{}, reach{codecs: true, calls: many}},
	} {
		if got := encodeReach(reflect.TypeOf(test.value)); got != test.want {
			t.Fatalf("%T: %+v", test.value, got)
		}
	}
	if got := encodeReach(reflect.TypeFor[map[*int]int]()); !got.unknown {
		t.Fatalf("pointer key: %+v", got)
	}
	if got := encodeReach(reflect.TypeFor[map[bool]int]()); !got.unknown {
		t.Fatalf("boolean key: %+v", got)
	}
	if got := decodeReach(reflect.TypeFor[*record]()); got != (reach{unknown: true}) {
		t.Fatalf("decoding embedded structs: %+v", got)
	}
	if got := decodeReach(reflect.TypeFor[*struct {
		At   time.Time
		Name text
		Map  map[string]zeroed `json:",omitzero"`
	}]()); got != (reach{codecs: true, calls: 1}) {
		t.Fatalf("decoding: %+v", got)
	}
}

// Each operation picks the cheapest hook for the type of its value. The hook on
// every value is the one that does not depend on the type, so both must agree.
func TestChosenHookMatchesTheHookOnEveryValue(t *testing.T) {
	number, label, now := uint(7), "seven", time.Date(2026, 12, 24, 9, 15, 30, 5000, time.UTC)
	full := plainDocument{
		plainChild: &plainChild{"note"}, Name: "<&>\u2028", Count: 3, Ratio: 1e21, Wait: time.Second,
		Raw: []byte("raw"), Fixed: [2]uint8{1, 2}, Pointer: &number, Empty: []int{1}, Zero: plainChild{"z"},
		Labels: map[plainName]int{"b": 2, "a": 1, "\u00e9": 3}, Numbers: map[int]*string{10: &label, 2: nil, -1: &label},
	}
	type mixed struct {
		At     time.Time  `json:"at"`
		Seen   *time.Time `json:"seen"`
		Never  *time.Time `json:"never,omitempty"`
		State  text       `json:"state"`
		States []text     `json:"states"`
		Raw    jsontext.Value
		ByName map[text]time.Time `json:"by_name"`
		Later  time.Time          `json:"later,omitzero"`
		Zero   zeroed             `json:"zero,omitzero"`
	}
	all := mixed{At: now, Seen: &now, State: "on", States: []text{"b", "a"}, Raw: jsontext.Value(`{"b": [1, 2]}`), ByName: map[text]time.Time{"z": now, "a": now}, Zero: zeroed{"zero"}}
	strict := []jsonv2.Options{jsontext.AllowInvalidUTF8(false), jsontext.AllowDuplicateNames(false)}
	levels := record{audited{Levels: map[string]level{"a": 1}, Extra: map[string]level{"b": 1}}, &owned{"n"}}
	inputs := []any{
		full, &full, plainDocument{}, []plainDocument{full}, map[string]plainDocument{"k": full}, 1, "text", true, 1.5,
		plainName("bad\xff"), map[plainName]int{"\xff": 1, "\U0001f600": 2}, math.NaN(), []float32{1.5, float32(math.Inf(1))},
		now, &now, (*time.Time)(nil), []time.Time{now}, []*time.Time{nil, &now}, time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC),
		text("t"), []text{"b", "a"}, map[text]int{"b": 1, "a": 2}, all, &all, []mixed{all, {}}, mixed{Raw: jsontext.Value(`{`)},
		map[time.Time]int{now: 1}, map[time.Time]int{time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC): 1}, map[text]text{"k": "v"},
		recursivePlain{Next: &recursivePlain{}}, moment{now}, zeroed{"zero"}, hookedPointer{}, &hookedPointer{}, map[string]hookedPointer{"k": {}}, []hookedPointer{{}},
		struct{ V any }{now}, streamed{[]any{text("s"), now, hookedPointer{}}}, map[string]any{"b": now, "a": text("t")},
		struct{ V json.Marshaler }{jsontext.Value(`{"b": 1}`)}, []encoding.TextMarshaler{level(1), now}, map[encoding.TextMarshaler]int{now: 1, text("t"): 2},
		struct{ V jsonv2.MarshalerTo }{streamed{map[string]level{"a": 1}}}, levels, &levels, []record{levels}, unplaced{zeroed{"zero"}}, &unplaced{}, unplaced{},
	}
	for index, input := range inputs {
		for _, options := range [][]jsonv2.Options{nil, strict} {
			var want []byte
			wantErr := callback.Isolated("marshal JSON", func() (err error) {
				want, err = jsonv2.Marshal(input, hook{}.marshalOptions(input, options)...)
				return finish("JSON encoding failed", err)
			})
			got, gotErr := Marshal(input, options...)
			if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || gotErr == nil && !bytes.Equal(got, want) {
				t.Fatalf("input %d %T: %s (%v), want %s (%v)", index, input, got, gotErr, want, wantErr)
			}
			var written bytes.Buffer
			if err := MarshalWrite(&written, input, options...); fmt.Sprint(err) != fmt.Sprint(wantErr) || err == nil && !bytes.Equal(written.Bytes(), want) {
				t.Fatalf("input %d %T: wrote %s (%v), want %s (%v)", index, input, written.Bytes(), err, want, wantErr)
			}
			if gotErr != nil || reflect.TypeOf(input).Kind() == reflect.Pointer {
				continue
			}
			for _, data := range [][]byte{got, []byte(`null`), []byte(`{}`), []byte(`[]`), []byte(`"x"`), []byte(`[null]`), []byte(`{"unknown":1}`), []byte(`{"Extra":9007199254740993}`), []byte(`1`), []byte(``)} {
				expected, actual := reflect.New(reflect.TypeOf(input)), reflect.New(reflect.TypeOf(input))
				for _, exact := range []bool{false, true} {
					wantErr := callback.Isolated("unmarshal JSON", func() error {
						return finish("JSON decoding failed", jsonv2.Unmarshal(data, expected.Interface(), hook{}.unmarshalOptions(options, exact)...))
					})
					gotErr := unmarshal(data, actual.Interface(), options, exact)
					if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || !reflect.DeepEqual(actual.Interface(), expected.Interface()) {
						t.Fatalf("input %d: %s into %T: %#v (%v), want %#v (%v)", index, data, input, actual, gotErr, expected, wantErr)
					}
				}
			}
		}
	}
}

// The options of the caller can make native JSON reach what the type does not show.
func TestOptionsOfTheCallerKeepTheHookOnEveryValue(t *testing.T) {
	marshalers := jsonv2.WithMarshalers(jsonv2.MarshalFunc[int](func(int) ([]byte, error) { return []byte(`1`), nil }))
	for _, option := range []jsonv2.Options{marshalers, jsonv2.OmitZeroStructFields(true)} {
		if got := encodeHook(reflect.TypeFor[int](), []jsonv2.Options{option}); got != (hook{everyValue, true}) {
			t.Fatalf("encoding: %+v", got)
		}
	}
	unmarshalers := jsonv2.WithUnmarshalers(jsonv2.UnmarshalFunc[*int](func([]byte, *int) error { return nil }))
	if got := decodeHook(reflect.TypeFor[*int](), []jsonv2.Options{unmarshalers}); got != (hook{everyValue, true}) {
		t.Fatalf("decoding: %+v", got)
	}
}
