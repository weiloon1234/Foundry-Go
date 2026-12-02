package http

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
)

// ErrorPresentationInfo is an owned snapshot of the mapping applicable to an endpoint.
type ErrorPresentationInfo struct {
	// Shape describes the closed DTO used to encode failure responses.
	Shape contract.Schema
	// Map maps each applicable framework failure to its wire code.
	Map map[ErrorCode]ErrorCode
	// Targets lists the distinct definitions referenced by the mapping.
	Targets []ErrorDefinition
	// NoStore reports whether the endpoint enforces Cache-Control: no-store.
	NoStore bool
}

// ErrorProducer records a source and the retry delay its transport can advertise.
type ErrorProducer struct {
	// Source identifies the failure before the operation maps its wire code.
	Source ErrorCode
	// RetryAfterMaximum bounds Retry-After in seconds. Zero means no hint and a negative value means no upper bound.
	RetryAfterMaximum int
}

// ErrorVariant groups all producers of one legal status and wire code.
type ErrorVariant struct {
	// Status is the HTTP response status for this variant.
	Status int
	// Code is the error code sent in the response body.
	Code ErrorCode
	// Producers lists the failures that can produce this status and code.
	Producers []ErrorProducer
}

// NormalizedErrorPresentation is the operation's wire contract after validation.
type NormalizedErrorPresentation struct {
	// Shape identifies the closed error DTO in the schema.
	Shape contract.TypeID
	// Field is the JSON property carrying the wire code.
	Field string
	// NoStore reports whether this operation enforces Cache-Control: no-store.
	NoStore bool
	// Variants lists the distinct status and code pairs this operation can return.
	Variants []ErrorVariant
}

func errorShapeField(schema contract.Schema) (string, bool) {
	if len(schema.Types) != 2 {
		return "", false
	}
	var root, scalar contract.Type
	for _, node := range schema.Types {
		if node.ID == schema.Root {
			root = node
		} else {
			scalar = node
		}
	}
	if root.Kind != contract.ObjectKind || root.Nullable || len(root.Properties) != 1 {
		return "", false
	}
	p := root.Properties[0]
	validName, ok := jsonshape.RequiredFieldName("json:" + strconv.Quote(p.Name))
	codeType := contractmeta.TypeID(reflect.TypeFor[ErrorCode]())
	return p.Name, ok && p.Name == validName && p.Required && p.Type == codeType &&
		scalar.ID == codeType && scalar.Kind == contract.StringKind && !scalar.Nullable && !scalar.NonEmpty && scalar.Format == "" && len(scalar.Cases) == 0
}

func applicableFailureDefinitions(idempotent bool) []ErrorDefinition {
	defs := errorDefinitions[:]
	if idempotent {
		return append(slices.Clip(defs), idempotencyDefinitions[:]...)
	}
	return defs
}

func (p ErrorPolicy) inspection(idempotent, noStore bool) *ErrorPresentationInfo {
	schema, _ := p.schema.Normalize()
	result := &ErrorPresentationInfo{Shape: schema, Map: map[ErrorCode]ErrorCode{}, NoStore: noStore}
	seen := map[ErrorCode]bool{}
	for _, source := range applicableFailureDefinitions(idempotent) {
		target := p.targets[source.Code]
		result.Map[source.Code] = target.Code
		if !seen[target.Code] {
			seen[target.Code] = true
			result.Targets = append(result.Targets, target)
		}
	}
	return result
}

// NormalizeErrorPresentation validates a manifest's direct errors and mappings
// and checks each distinct response body against the operation's JSON limits.
func NormalizeErrorPresentation(shape contract.Schema, sources map[ErrorCode]ErrorCode, direct []ErrorDefinition, catalogue map[ErrorCode]ErrorDefinition, idempotent bool, limits contract.JSONLimits, noStore bool) (NormalizedErrorPresentation, error) {
	p, err := normalizeErrorVariants(shape, sources, direct, catalogue, idempotent, limits, noStore)
	if err != nil {
		return p, err
	}
	codec := contract.DefineJSONField[map[string]ErrorCode](shape)
	checked := make(map[ErrorCode]bool)
	for _, variant := range p.Variants {
		if !checked[variant.Code] {
			if _, err := codec.Encode(context.Background(), map[string]ErrorCode{p.Field: variant.Code}, limits); err != nil {
				return NormalizedErrorPresentation{}, safeerror.WrapFault(fault.Invalid, "error body exceeds the operation response budget", err)
			}
			checked[variant.Code] = true
		}
	}
	return p, nil
}

// normalizeErrorVariants validates the schema and producer table. Each caller
// proves the operation budget with its own encoder (manifest or concrete DTO).
func normalizeErrorVariants(shape contract.Schema, sources map[ErrorCode]ErrorCode, direct []ErrorDefinition, catalogue map[ErrorCode]ErrorDefinition, idempotent bool, limits contract.JSONLimits, noStore bool) (NormalizedErrorPresentation, error) {
	var out NormalizedErrorPresentation
	required := applicableFailureDefinitions(idempotent)
	invalid := func() error { return safeerror.NewFault(fault.Invalid, "invalid operation error presentation") }
	if len(catalogue) > contractmeta.MaxDeclarations || len(sources) != len(required) || len(direct) > contractmeta.MaxDeclarations-len(required) || len(shape.Types) != 2 {
		return out, invalid()
	}
	schema, err := shape.Normalize()
	if err != nil {
		return out, err
	}
	field, ok := errorShapeField(schema)
	if !ok {
		return out, invalid()
	}
	if err := limits.Validate(); err != nil {
		return out, err
	}
	type pair struct {
		status int
		code   ErrorCode
	}
	variants := map[pair][]ErrorProducer{}
	add := func(source, target ErrorDefinition) {
		key := pair{source.Status, target.Code}
		producer := ErrorProducer{Source: source.Code}
		switch source.Code {
		case RateLimited:
			producer.RetryAfterMaximum = -1
		case ErrorCode(idempotency.InProgress), ErrorCode(idempotency.Capacity), ErrorCode(idempotency.Unavailable):
			producer.RetryAfterMaximum = int(maxIdempotencyRetry / time.Second)
		case Unavailable:
			// The ordinary source may carry no hint. Overload and maintenance
			// also produce it and have independent bounds.
			variants[key] = append(variants[key], producer, ErrorProducer{source.Code, 1})
			producer.RetryAfterMaximum = int(maintenance.MaxRetryAfter / time.Second)
		}
		variants[key] = append(variants[key], producer)
	}
	for _, source := range required {
		if actual, ok := catalogue[source.Code]; !ok || actual != source {
			return out, invalid()
		}
		wire := sources[source.Code]
		target, ok := catalogue[wire]
		if !ok || wire != target.Code || target.DetailsType != "" {
			return out, invalid()
		}
		if canonical, reserved := canonicalFailure(wire); reserved {
			if canonical != target {
				return out, invalid()
			}
		} else if err := DefineError(target.Code, target.Status, target.Message).Validate(); err != nil {
			return out, err
		}
		add(source, target)
	}
	seen := make(map[ErrorCode]bool, len(direct))
	for _, d := range direct {
		if _, reserved := canonicalFailure(d.Code); reserved {
			return out, safeerror.NewFault(fault.Invalid, "strict operation cannot redeclare "+string(d.Code))
		}
		if seen[d.Code] || catalogue[d.Code] != d || d.DetailsType != "" {
			return out, invalid()
		}
		if err := DefineError(d.Code, d.Status, d.Message).Validate(); err != nil {
			return out, err
		}
		seen[d.Code] = true
		add(d, d)
	}
	out = NormalizedErrorPresentation{Shape: schema.Root, Field: field, NoStore: noStore, Variants: make([]ErrorVariant, 0, len(variants))}
	for key, producers := range variants {
		out.Variants = append(out.Variants, ErrorVariant{key.status, key.code, producers})
	}
	slices.SortFunc(out.Variants, func(a, b ErrorVariant) int {
		return cmp.Or(cmp.Compare(a.Status, b.Status), cmp.Compare(a.Code, b.Code))
	})
	return out, nil
}
