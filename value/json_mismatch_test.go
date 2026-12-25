package value_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// The error names the declared member that does not fit, and nothing of the document.
func TestJSONMismatchNamesTheDeclaredMemberOnly(t *testing.T) {
	type step struct {
		Name  string `json:"name"`
		Count int64  `json:"count,string"`
	}
	type settings struct {
		Theme  string                 `json:"theme"`
		Steps  []step                 `json:"steps,omitzero"`
		Labels map[string]bool        `json:"labels,omitzero"`
		Limits map[int]string         `json:"limits,omitzero"`
		Size   value.Optional[int]    `json:"size,omitzero"`
		Note   value.Nullable[string] `json:"note,omitzero"`
	}
	type document struct {
		Settings settings `json:"settings"`
	}
	const secret = "s3cret"
	for text, want := range map[string]string{
		`{"settings":{"theme":7}}`:                                                  "$.settings.theme: expected a string",
		`{"settings":{"theme":null}}`:                                               "$.settings.theme: null is not allowed",
		`{"settings":{}}`:                                                           "$.settings.theme: the required member is missing",
		`{"settings":{"theme":"s3cret","s3cret":true}}`:                             "$.settings: the object has a member that the Go type does not declare",
		`{"settings":{"theme":"s3cret","steps":{"s3cret":1}}}`:                      "$.settings.steps: expected an array",
		`{"settings":{"theme":"s3cret","steps":[{"name":"s3cret","count":1}]}}`:     "$.settings.steps[].count: expected a value inside a string",
		`{"settings":{"theme":"s3cret","labels":{"s3cret":"s3cret"}}}`:              "$.settings.labels{}: expected true or false",
		`{"settings":{"theme":"s3cret","labels":{"other":null,"s3cret":"s3cret"}}}`: "$.settings.labels{}: expected true or false",
		`{"settings":{"theme":"s3cret","limits":{"s3cret":"s3cret"}}}`:              "$.settings.limits: a key does not fit the map key type",
		`{"settings":{"theme":"s3cret","size":"s3cret"}}`:                           "$.settings.size: expected a number",
		`{"settings":{"theme":7,"note":7,"size":"s3cret","labels":{"s3cret":7}}}`:   "$.settings.labels{}: expected true or false",
		`["s3cret"]`: "$: expected an object",
	} {
		t.Run(want, func(t *testing.T) {
			for range 20 { // The first mismatch must not depend on the map order.
				_, err := value.ParseJSON[document](text)
				if !errors.Is(err, fault.Invalid) || !strings.HasSuffix(err.Error(), "invalid typed JSON value or schema: "+want) || strings.Contains(err.Error(), secret) {
					t.Fatalf("unclear text for %s: %v", text, err)
				}
			}
		})
	}
}

type textStatus string

func (*textStatus) UnmarshalText(text []byte) error { return errors.New(string(text)) }

type jsonStatus string

func (*jsonStatus) UnmarshalJSON(data []byte) error { return errors.New(string(data)) }

// A value of the right shape that its Go type refuses has no member in the error, and
// neither the value nor the text of the decoder is in it.
func TestJSONValueRefusedByItsGoTypeStaysUnnamed(t *testing.T) {
	type document struct {
		Count int8                  `json:"count,omitzero"`
		At    temporal.DateTime     `json:"at,omitzero"`
		Text  textStatus            `json:"text,omitzero"`
		JSON  map[string]jsonStatus `json:"json,omitzero"`
	}
	for _, text := range []string{
		`{"count":300}`, `{"count":1.5}`, `{"at":"s3cret"}`, `{"at":7}`, `{"text":"s3cret"}`, `{"json":{"s3cret":"s3cret"}}`,
	} {
		_, err := value.ParseJSON[document](text)
		if !errors.Is(err, fault.Invalid) || err.Error() != "invalid: invalid typed JSON value or schema" {
			t.Errorf("%s: %v", text, err)
		}
	}
}

type refusedKey struct{ name string }

var errRefusedKey = errors.New("s3cret key")

func (refusedKey) MarshalText() ([]byte, error)     { return []byte("key"), nil }
func (*refusedKey) UnmarshalText(text []byte) error { return errRefusedKey }

// A key that its own codec refuses keeps the cause of that codec, but not its text.
func TestJSONMismatchKeepsTheCauseOfAMapKeyCodec(t *testing.T) {
	type document struct {
		Limits map[refusedKey]int `json:"limits"`
	}
	_, err := value.ParseJSON[document](`{"limits":{"s3cret":1}}`)
	if !errors.Is(err, errRefusedKey) {
		t.Fatal("the cause of the key codec was lost", err)
	}
	if want := "invalid: invalid typed JSON value or schema: $.limits: a key does not fit the map key type"; err.Error() != want {
		t.Fatalf("%q, want %q", err, want)
	}
}
