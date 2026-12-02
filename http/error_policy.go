package http

import (
	"context"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/idempotency"

	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ErrorShape retains the concrete DTO used to encode a scope's failure bodies.
type ErrorShape[T any] struct {
	dto contract.JSON[T]
	err error
}

// DefineErrorShape checks the generated DTO against its actual Go field and JSON tag.
func DefineErrorShape[T any](dto contract.JSON[T]) ErrorShape[T] {
	shape := ErrorShape[T]{dto: dto}
	typ := reflect.TypeFor[T]()
	schema, err := dto.Description()
	if err != nil {
		shape.err = err
		return shape
	}
	shape.err = safeerror.NewFault(fault.Invalid, "HTTP error shape requires one explicitly named required ErrorCode field")
	if typ.Kind() != reflect.Struct || typ.NumField() != 1 || contract.DefineJSON[T](schema).Validate() != nil || jsonshape.HasEncoder(typ, true) || jsonshape.HasDecoder(typ, true) {
		return shape
	}
	field := typ.Field(0)
	name, named := jsonshape.RequiredFieldName(string(field.Tag))
	if !field.IsExported() || field.Anonymous || field.Type != reflect.TypeFor[ErrorCode]() || !named {
		return shape
	}
	if fieldName, ok := errorShapeField(schema); ok && fieldName == name {
		shape.err = nil
	}
	return shape
}

// FailureSource identifies a built-in HTTP or canonical idempotency failure.
type FailureSource interface{ failureSource() }

// FailureTarget supplies the public code sent for a mapped source.
type FailureTarget interface{ failureTarget() }

// IdempotencyFailure identifies an idempotency outcome on either side of a mapping.
type IdempotencyFailure struct{ code idempotency.Code }

// IdempotencySource retains a canonical operation outcome for MapFailures.
func IdempotencySource(code idempotency.Code) IdempotencyFailure { return IdempotencyFailure{code} }

func (ErrorCode) failureSource()          {}
func (IdempotencyFailure) failureSource() {}
func (ErrorCode) failureTarget()          {}
func (IdempotencyFailure) failureTarget() {}
func (ErrorDeclaration) failureTarget()   {}

const failureSourceCount = len(errorDefinitions) + len(idempotencyDefinitions)

func canonicalFailure(code ErrorCode) (ErrorDefinition, bool) {
	if definition, ok := code.definition(); ok {
		return definition, true
	}
	for _, definition := range idempotencyDefinitions {
		if definition.Code == code {
			return definition, true
		}
	}
	return ErrorDefinition{}, false
}

func (f IdempotencyFailure) definition() (ErrorDefinition, bool) {
	for _, definition := range idempotencyDefinitions {
		if definition.Code == ErrorCode(f.code) {
			return definition, true
		}
	}
	return ErrorDefinition{}, false
}

// FailureMapping assigns one target code to one or more canonical sources.
type FailureMapping struct {
	target  ErrorDefinition
	sources []ErrorCode
	err     error
}

// MapFailures preserves the HTTP status of every source and uses the target's code.
func MapFailures(target FailureTarget, first FailureSource, more ...FailureSource) FailureMapping {
	var row FailureMapping
	if len(more) >= failureSourceCount {
		row.err = safeerror.NewFault(fault.Invalid, "too many sources in HTTP failure mapping")
		return row
	}
	var ok bool
	switch t := target.(type) {
	case ErrorCode:
		row.target, ok = t.definition()
	case IdempotencyFailure:
		row.target, ok = t.definition()
	case ErrorDeclaration:
		row.target, row.err = t.Description()
		_, reserved := canonicalFailure(row.target.Code)
		ok = row.err == nil && !reserved
	}
	if !ok {
		row.err = safeerror.NewFault(fault.Invalid, "invalid HTTP failure mapping target")
		return row
	}
	row.sources = make([]ErrorCode, 0, 1+len(more))
	source := first
	for i := 0; ; i++ {
		var definition ErrorDefinition
		switch s := source.(type) {
		case ErrorCode:
			definition, ok = s.definition()
		case IdempotencyFailure:
			definition, ok = s.definition()
		default:
			ok = false
		}
		if !ok {
			row.err = safeerror.NewFault(fault.Invalid, "invalid HTTP failure mapping source")
			return row
		}
		row.sources = append(row.sources, definition.Code)
		if i == len(more) {
			return row
		}
		source = more[i]
	}
}

// ErrorPolicy is an immutable, exhaustive mapping for an error DTO.
type ErrorPolicy struct {
	schema  contract.Schema
	shape   contract.TypeID
	targets map[ErrorCode]ErrorDefinition
	encode  func(ErrorCode, contract.JSONLimits) ([]byte, error)
	err     error
}

// DefineErrorPolicy binds every HTTP and idempotency source exactly once.
func DefineErrorPolicy[T any](shape ErrorShape[T], rows ...FailureMapping) ErrorPolicy {
	p := ErrorPolicy{err: shape.err}
	if p.err == nil {
		p.err = shape.dto.Validate()
	}
	if p.err != nil {
		return p
	}
	if len(rows) > failureSourceCount {
		p.err = safeerror.NewFault(fault.Invalid, "too many HTTP failure mapping rows")
		return p
	}
	total := 0
	for _, row := range rows {
		if row.err != nil {
			p.err = row.err
			return p
		}
		if len(row.sources) == 0 || len(row.sources) > failureSourceCount-total {
			p.err = safeerror.NewFault(fault.Invalid, "invalid HTTP failure mapping count")
			return p
		}
		total += len(row.sources)
	}
	p.targets = make(map[ErrorCode]ErrorDefinition, total)
	byTarget := make(map[ErrorCode]ErrorDefinition, len(rows))
	for _, row := range rows {
		if prior, exists := byTarget[row.target.Code]; exists && prior != row.target {
			p.err = safeerror.NewFault(fault.Conflict, "conflicting failure target definitions for "+string(row.target.Code))
			return p
		}
		byTarget[row.target.Code] = row.target
		for _, code := range row.sources {
			if _, exists := p.targets[code]; exists {
				p.err = safeerror.NewFault(fault.Duplicate, "duplicate failure mapping for "+string(code))
				return p
			}
			p.targets[code] = row.target
		}
	}
	for _, definitions := range [][]ErrorDefinition{errorDefinitions[:], idempotencyDefinitions[:]} {
		for _, d := range definitions {
			if _, ok := p.targets[d.Code]; !ok {
				p.err = safeerror.NewFault(fault.Invalid, "missing failure mapping for "+string(d.Code))
				return p
			}
		}
	}
	schema, _ := shape.dto.Description()
	p.schema, p.shape = schema, schema.Root
	p.encode = func(code ErrorCode, limits contract.JSONLimits) ([]byte, error) {
		var value T
		reflect.ValueOf(&value).Elem().Field(0).SetString(string(code))
		return shape.dto.Encode(context.Background(), value, limits)
	}
	return p
}
