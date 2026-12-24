package jsoncodec_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	"github.com/weiloon1234/Foundry-Go/decimal"
	"github.com/weiloon1234/Foundry-Go/decimal/money"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/goroutinetest"
	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestOwnTypesAreExactDeclarations(t *testing.T) {
	listed := []reflect.Type{
		reflect.TypeFor[json.RawMessage](), reflect.TypeFor[session.ID[int]](), reflect.TypeFor[token.ID[int]](),
		reflect.TypeFor[money.Currency](), reflect.TypeFor[money.Money](), reflect.TypeFor[email.Address](),
		reflect.TypeFor[model.ID[int]](), reflect.TypeFor[model.Identity](), reflect.TypeFor[storage.ObjectKey](),
		reflect.TypeFor[value.JSON[int]](), reflect.TypeFor[value.List[int]](),
		reflect.TypeFor[value.Nullable[value.List[int]]](), reflect.TypeFor[value.Optional[int]](),
	}
	if len(listed) != jsoncodec.OwnTypeCount() {
		t.Fatalf("%d examples of %d listed types", len(listed), jsoncodec.OwnTypeCount())
	}
	scalars := []reflect.Type{
		reflect.TypeFor[time.Time](), reflect.TypeFor[decimal.Decimal](), reflect.TypeFor[temporal.Date](), reflect.TypeFor[temporal.DateTime](),
		reflect.TypeFor[temporal.Interval](), reflect.TypeFor[temporal.LocalDateTime](), reflect.TypeFor[temporal.Time](),
	}
	for _, typ := range append(listed, scalars...) {
		if !jsoncodec.Own(typ) {
			t.Errorf("%v is not Own", typ)
		}
		if jsonshape.Streams(typ) && typ.Kind() != reflect.Slice {
			t.Errorf("%v writes with the encoder of its caller, and only a list is known to do so", typ)
		}
	}

	type embedded struct{ value.Nullable[string] }
	type renamed value.Optional[string]
	type Time struct{ time.Time }
	for _, typ := range []reflect.Type{
		reflect.TypeFor[embedded](), reflect.TypeFor[renamed](), reflect.TypeFor[Time](), reflect.TypeFor[*time.Time](),
		reflect.TypeFor[applicationText](), reflect.TypeFor[string](), reflect.TypeFor[any](),
	} {
		if jsoncodec.Own(typ) {
			t.Errorf("%v is Own", typ)
		}
	}
}

// applicationText is a type of an application whose methods work, panic or end
// their goroutine.
type applicationText struct{ mode string }

func (v applicationText) MarshalText() ([]byte, error) { return []byte("text"), v.misbehave() }
func (v *applicationText) UnmarshalText(data []byte) error {
	v.mode = string(data)
	return v.misbehave()
}
func (v applicationText) misbehave() error {
	switch v.mode {
	case "panic":
		panic("private")
	case "goexit":
		runtime.Goexit()
	}
	return nil
}

type applicationZero struct{ applicationText }

func (v applicationZero) IsZero() bool { return v.misbehave() != nil }

type fewMethods struct {
	Before string
	Value  applicationText
}
type manyMethods struct{ A, B, C, D, E, F applicationText }

// applicationPart and applicationOwner have the same method, so that a struct with
// both has none. Native JSON takes their fields.
type applicationPart struct {
	V applicationZero `json:",omitzero"`
}
type applicationOwner struct{ Name string }
type applicationParts struct {
	applicationPart
	applicationOwner
}

func (applicationPart) MarshalText() ([]byte, error)  { return []byte("part"), nil }
func (applicationOwner) MarshalText() ([]byte, error) { return []byte("owner"), nil }

// applicationPointer has a method that native JSON calls only with an address.
type applicationPointer applicationPart

func (*applicationPointer) MarshalJSON() ([]byte, error) { return []byte(`1`), nil }

func TestApplicationMethodsNeverEndTheCallersGoroutine(t *testing.T) {
	check := func(name, mode string, run func() error) {
		t.Helper()
		var err error
		returned, ended := false, make(chan struct{})
		go func() {
			defer close(ended)
			err = run()
			returned = true
		}()
		if <-ended; !returned {
			t.Errorf("%s: %q ended the goroutine of its caller", name, mode)
		} else if (err == nil) != (mode == "fine") || errors.Is(err, fault.Panicked) != (mode != "fine") {
			t.Errorf("%s: %q gave %v", name, mode, err)
		}
	}
	type omission struct {
		V applicationZero `json:",omitzero"`
	}
	limits := value.JSONEncodingLimits{Bytes: 1 << 12, Depth: 16, Nodes: 100, Steps: 100}
	for _, mode := range []string{"fine", "panic", "goexit"} {
		v := applicationText{mode}
		list := value.List[fewMethods]{{}, {Value: v}}
		for name, input := range map[string]any{
			"root": v, "few": fewMethods{Value: v}, "many": manyMethods{F: v}, "slice": []applicationText{{}, v},
			"map key": map[applicationText]int{v: 1}, "interface": map[string]any{"v": v},
			"list": list, "list field": struct{ Items value.List[fewMethods] }{list}, "list in an interface": []any{list},
			"nullable": value.Of(v), "nullables": value.List[value.Nullable[applicationText]]{value.Of(v)},
			"optional": struct {
				V value.Optional[applicationText]
			}{value.Set(v)}, "nested": value.Set(value.Of(list)),
			"omission": omission{applicationZero{v}}, "omission in a wrapper": value.Of(omission{applicationZero{v}}),
			"omission in an interface with a method":  struct{ V json.Marshaler }{value.List[omission]{{applicationZero{v}}}},
			"omission in embedded structs":            value.Of(applicationParts{applicationPart: applicationPart{applicationZero{v}}}),
			"omission behind a method of the pointer": value.Of(applicationPointer{applicationZero{v}}),
		} {
			check(name+" lenient", mode, func() error { _, err := jsoncodec.Marshal(input); return err })
			check(name+" strict", mode, func() error { _, err := jsoncodec.Marshal(input, jsontext.AllowInvalidUTF8(false)); return err })
			check(name+" EncodeJSON", mode, func() error { _, err := value.EncodeJSON(t.Context(), input, limits); return err })
			if wrapper, ok := input.(json.Marshaler); ok {
				// Native JSON calls the wrapper, and that calls this package.
				check(name+" native", mode, func() error { _, err := json.Marshal(wrapper); return err })
			}
		}
		check("omission by an option", mode, func() error {
			_, err := jsonv2.Marshal(value.List[struct{ V applicationZero }]{{applicationZero{v}}}, jsonv2.OmitZeroStructFields(true))
			return err
		})
		for name, output := range map[string]struct {
			target any
			data   string
		}{
			"root": {new(applicationText), `"MODE"`}, "few": {new(fewMethods), `{"Value":"MODE"}`},
			"many": {new(manyMethods), `{"A":"a","B":"b","F":"MODE"}`}, "slice": {new([]applicationText), `["a","MODE"]`},
			"map key": {new(map[applicationText]int), `{"MODE":1}`}, "interface": {&struct{ V any }{new(applicationText)}, `{"V":"MODE"}`},
			"list": {new(value.List[fewMethods]), `[{"Value":"a"},{"Value":"MODE"}]`}, "nullable": {new(value.Nullable[applicationText]), `"MODE"`},
			"nested": {new(value.Optional[value.Nullable[value.List[fewMethods]]]), `[{"Value":"MODE"}]`},
			"JSON":   {new(value.JSON[fewMethods]), `{"Before":"","Value":"MODE"}`},
		} {
			data := []byte(strings.ReplaceAll(output.data, "MODE", mode))
			check(name+" Unmarshal", mode, func() error { return jsoncodec.Unmarshal(data, output.target) })
			check(name+" UnmarshalExact", mode, func() error { return jsoncodec.UnmarshalExact(data, output.target) })
		}
	}
}

func TestGoroutinesOfAnOperation(t *testing.T) {
	type item struct {
		ID      model.ID[int]                     `json:"id"`
		Name    string                            `json:"name"`
		Note    value.Nullable[string]            `json:"note"`
		Price   decimal.Decimal                   `json:"price"`
		Created temporal.DateTime                 `json:"created"`
		Deleted value.Nullable[temporal.DateTime] `json:"deleted"`
		Changed value.Optional[temporal.DateTime] `json:"changed,omitzero"`
		Labels  map[string]string                 `json:"labels"`
		At      time.Time                         `json:"at,omitzero"`
	}
	type itemWithEnum struct {
		item
		State applicationText `json:"state"`
	}
	created, err := temporal.NewDateTime(time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	one := item{Name: "a", Note: value.Of("b"), Created: created, Labels: map[string]string{"a": "b"}}
	own, mixed := make(value.List[item], 100), make(value.List[itemWithEnum], 100)
	for i := range own {
		own[i], mixed[i] = one, itemWithEnum{one, applicationText{"fine"}}
	}
	for _, test := range []struct {
		name   string
		input  any
		output any
		most   int
	}{
		{"own types", own, new(value.List[item]), 0},
		{"a list with an application type", mixed, new(value.List[itemWithEnum]), 1},
		{"an object with an application type", mixed[0], new(itemWithEnum), 1},
		{"an object with several", manyMethods{}, new(manyMethods), 1},
	} {
		data, err := value.EncodeJSON(t.Context(), test.input, value.JSONEncodingLimits{Bytes: 1 << 20, Depth: 16, Nodes: 1 << 16, Steps: 1 << 16})
		if err != nil {
			t.Fatal(test.name, err)
		}
		if got := goroutinetest.Started(func() {
			_, err = value.EncodeJSON(t.Context(), test.input, value.JSONEncodingLimits{Bytes: 1 << 20, Depth: 16, Nodes: 1 << 16, Steps: 1 << 16})
		}); got > test.most || err != nil {
			t.Errorf("encoding %s started %d goroutines, want at most %d (%v)", test.name, got, test.most, err)
		}
		// The list decodes its elements in an operation of its own.
		if got := goroutinetest.Started(func() { err = jsoncodec.UnmarshalExact(data, test.output) }); got > test.most || err != nil {
			t.Errorf("decoding %s started %d goroutines, want at most %d (%v)", test.name, got, test.most, err)
		}
	}
}
