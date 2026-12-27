package contract

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/weiloon1234/Foundry-Go/enum"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
)

// EnumType uses an enum's existing typed descriptor as the source of its wire
// cases. Generated DTO declarations use this for local and imported enums.
// DefineJSON resolves and validates cases once, containing codec failures and
// retaining only owned normalized metadata. The returned Type is a declaration;
// use a validated JSON descriptor's Description for client export.
func EnumType[E enum.Scalar](id TypeID, descriptor enum.Descriptor[E]) Type {
	typ := Type{ID: id}
	goType := reflect.TypeFor[E]()
	switch goType.Kind() {
	case reflect.String:
		typ.Kind = StringKind
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		typ.Kind, typ.Bits, typ.Signed = IntegerKind, uint8(goType.Bits()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		typ.Kind, typ.Bits = IntegerKind, uint8(goType.Bits())
	}
	typ.enumType = func() (enum.Definition, error) {
		definition, err := descriptor.Definition()
		if err == nil && len(definition.Cases) > jsonwire.MaxNodes {
			err = invalidSchema()
		}
		return definition, err
	}
	return typ
}

func enumCases(definition enum.Definition) []json.RawMessage {
	cases := make([]json.RawMessage, len(definition.Cases))
	for i, entry := range definition.Cases {
		cases[i] = entry.Value
	}
	return cases
}

func labeled(definition enum.Definition) bool {
	return slices.ContainsFunc(definition.Cases, func(c enum.WireCase) bool { return c.LabelKey != "" })
}

// LabeledEnums returns the definition of each enum type of the schema whose cases have
// label keys. The type keeps what EnumType received, with the cases in source order.
// Neither Normalize nor the schema's JSON keeps it.
func (s Schema) LabeledEnums() ([]enum.Definition, error) {
	// Only a schema written by hand is unresolved; the Description of a descriptor is not.
	if slices.ContainsFunc(s.Types, func(typ Type) bool { return typ.enumType != nil || typ.jsonContract != nil }) {
		compiled, err := compileSchemaMode(s, true)
		if err != nil {
			return nil, err
		}
		s = compiled.snapshot()
	}
	var result []enum.Definition
	for _, typ := range s.Types {
		if typ.labeledEnum == nil {
			continue
		}
		definition := *typ.labeledEnum
		definition.Cases = slices.Clone(definition.Cases)
		for i := range definition.Cases {
			definition.Cases[i].Value = bytes.Clone(definition.Cases[i].Value)
		}
		cases := enumCases(definition)
		slices.SortFunc(cases, func(a, b json.RawMessage) int { return bytes.Compare(a, b) })
		// A caller may have changed its copy of the type.
		if string(typ.ID) == definition.PackagePath+"."+definition.Name && slices.EqualFunc(cases, typ.Cases, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			result = append(result, definition)
		}
	}
	return result, nil
}
