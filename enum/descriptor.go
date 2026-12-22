// Package enum describes generated named string and integer values without
// erasing their Go type. Transport manifests are an explicit serialization boundary.
package enum

import (
	"encoding/json"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Scalar is the set of supported enum underlying types. Platform pointers and
// floating-point values are not enum values.
type Scalar interface {
	~string | ~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// Case retains a declared constant's Go name and concrete enum value.
type Case[E Scalar] struct {
	// Name is the constant's Go name, for example "StatusDraft". Validate requires a Go identifier that is
	// unique in the enum.
	Name string
	// Value is the constant itself. Validate requires it to be unique and to survive a JSON round trip as a
	// string for string enums, or as an exact integer for integer enums.
	Value E
	// LabelKey is the message key of the case's display label. Empty means no label, so Descriptor.LabelKey and
	// Label report fault.Missing for the value. Several cases may share a key.
	LabelKey i18n.MessageKey
}

// Descriptor is an immutable enum declaration. Its zero value is invalid.
// Copies share one validation result, so retained descriptors validate once.
type Descriptor[E Scalar] struct {
	packagePath, name string
	cases             []Case[E]
	checked           *validationResult
}

// validationResult caches Validate for one immutable Describe result. A
// validation that panics leaves errValidationIncomplete rather than success.
type validationResult struct {
	once sync.Once
	err  error
}

var errValidationIncomplete = safeerror.New("enum declaration validation did not complete")

// Describe is a declaration boundary used by generated code. It copies cases;
// registries and custom declarations must Validate before accepting a descriptor.
// Retain the result to reuse its cached validation across label lookups.
func Describe[E Scalar](packagePath, name string, cases ...Case[E]) Descriptor[E] {
	return Descriptor[E]{packagePath, name, slices.Clone(cases), new(validationResult)}
}

// PackagePath returns the enum package path.
func (d Descriptor[E]) PackagePath() string { return d.packagePath }

// Name returns the enum type name.
func (d Descriptor[E]) Name() string { return d.name }

// Cases returns a copy of the enum case slice.
func (d Descriptor[E]) Cases() []Case[E] { return slices.Clone(d.cases) }

// Contains reports whether the value matches a declared case.
func (d Descriptor[E]) Contains(value E) bool {
	for _, c := range d.cases {
		if c.Value == value {
			return true
		}
	}
	return false
}

// Validate checks descriptor names, values and their actual JSON representation.
// It does not infer public API exposure from a persistence model. The result is
// computed once per Describe call, so validation runs custom enum marshalers
// only that once. Definition marshals the case values again on every call.
func (d Descriptor[E]) Validate() error {
	if d.checked == nil {
		return d.validate()
	}
	d.checked.once.Do(func() {
		d.checked.err = errValidationIncomplete
		d.checked.err = d.validate()
	})
	return d.checked.err
}

func (d Descriptor[E]) validate() error {
	if strings.TrimSpace(d.packagePath) == "" || strings.ContainsAny(d.packagePath, " \t\r\n\\") || !token.IsIdentifier(d.name) || !token.IsExported(d.name) || len(d.cases) == 0 {
		return safeerror.New("invalid enum declaration")
	}
	names := make(map[string]bool)
	values := make(map[E]bool)
	wireValues := make(map[string]bool)
	for _, c := range d.cases {
		if !token.IsIdentifier(c.Name) || names[c.Name] || values[c.Value] {
			return safeerror.New("invalid or duplicate enum case")
		}
		if c.LabelKey != "" && c.LabelKey.Validate() != nil {
			return safeerror.New("invalid enum label key")
		}
		data, err := jsoncodec.Marshal(c.Value)
		if err != nil {
			return safeerror.Wrap("invalid enum wire value", err)
		}
		if string(data) == "null" || wireValues[string(data)] {
			return safeerror.New("invalid or duplicate serialized enum value")
		}
		// A custom marshaler must not turn a named scalar into an object, a
		// stringified number, a lossy number, or a different enum value.
		if reflect.TypeFor[E]().Kind() == reflect.String {
			if len(data) == 0 || data[0] != '"' {
				return safeerror.New("string enum must serialize as a JSON string")
			}
		} else {
			for i, b := range data {
				if (b < '0' || b > '9') && !(i == 0 && b == '-') {
					return safeerror.New("integer enum must serialize as an exact JSON integer")
				}
			}
		}
		var decoded E
		if err := jsoncodec.Unmarshal(data, &decoded); err != nil {
			return safeerror.Diagnostic("enum serialization does not preserve its value", err)
		}
		if decoded != c.Value {
			return safeerror.New("enum serialization does not preserve its value")
		}
		names[c.Name] = true
		values[c.Value] = true
		wireValues[string(data)] = true
	}
	return nil
}

// Definition is the normalized serialized enum boundary for contract emitters.
// Values retain exact JSON numbers instead of passing through float64.
type Definition struct {
	// PackagePath is the import path of the package that declares the enum. With Name it identifies the type in a
	// client manifest, as "<PackagePath>.<Name>".
	PackagePath string `json:"package"`
	// Name is the enum's exported Go type name, without the package.
	Name string `json:"name"`
	// Cases lists the enum's cases in declaration order; a valid definition has at least one.
	Cases []WireCase `json:"cases"`
}

// WireCase describes an enum case's name, JSON value, and optional label key.
type WireCase struct {
	// Name is the constant's Go name, also when its label key drops the type prefix.
	Name string `json:"name"`
	// Value is the case's JSON value as sent on the wire: a quoted string, or an exact integer.
	Value json.RawMessage `json:"value"`
	// LabelKey is the message key of the case's display label; empty, and left out of the JSON, without one.
	LabelKey i18n.MessageKey `json:"label_key,omitempty"`
}

// Definition validates the descriptor and builds its wire definition with JSON-encoded case
// values.
func (d Descriptor[E]) Definition() (Definition, error) {
	if err := d.Validate(); err != nil {
		return Definition{}, err
	}
	result := Definition{PackagePath: d.packagePath, Name: d.name, Cases: make([]WireCase, 0, len(d.cases))}
	for _, c := range d.cases {
		data, err := jsoncodec.Marshal(c.Value)
		if err != nil {
			return Definition{}, err
		}
		result.Cases = append(result.Cases, WireCase{Name: c.Name, Value: data, LabelKey: c.LabelKey})
	}
	return result, nil
}
