package contract

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// EncodeError reports a value that could not satisfy its response contract.
// Its safe message contains no output fields or codec details. Issues returns
// an owned slice. Unwrap preserves internal cause inspection.
type EncodeError struct {
	issues []Issue
	cause  error
}

// Error returns a fixed message without exposing JSON output.
func (*EncodeError) Error() string { return "invalid JSON output" }

// GoString returns the same safe message as Error.
func (e *EncodeError) GoString() string { return e.Error() }

// Is reports whether the target is fault.Internal.
func (*EncodeError) Is(target error) bool { return target == fault.Internal }

// Unwrap returns the underlying encoding cause.
func (e *EncodeError) Unwrap() error { return e.cause }

// Issues returns a copy of the encoding issues.
func (e *EncodeError) Issues() []Issue { return slices.Clone(e.issues) }

func encodeFailure(issues []Issue, cause error) error {
	failure := &EncodeError{issues: issues, cause: cause}
	return safeerror.Owned(failure.Error(), failure)
}

// Encode prepares an owned response body and checks the same schema used by
// Decode and Description. No bytes are returned until encoding and every schema
// check succeed. Transport adapters can therefore set success headers only after
// this operation finishes. Keep input unchanged until return. Native inspection
// and schema validation each receive the declared Steps budget; custom codecs
// own their internal work and must return bounded, owned representations.
func (d JSON[T]) Encode(ctx context.Context, input T, limits JSONLimits) ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return encodeJSON(ctx, input, limits, d.schema)
}

func encodeJSON(ctx context.Context, input any, limits JSONLimits, schema *compiledSchema) ([]byte, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "JSON encoding requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := value.EncodeJSON(ctx, input, value.JSONEncodingLimits{
		Bytes: limits.Bytes, Depth: limits.Depth, Nodes: limits.Nodes, Steps: limits.Steps,
	})
	if err != nil {
		return nil, encodeFailure(nil, err)
	}
	// Conforming output is confirmed in place. Otherwise the tree check below
	// reports the refusal.
	if jsonwire.Valid(data, jsonwire.Limits{Bytes: limits.Bytes, Depth: limits.Depth, Nodes: limits.Nodes}) {
		if _, ok := schema.accepts(ctx, data, limits.Steps); ok {
			return data, nil
		}
	}
	node, err := jsonwire.Decode(data, jsonwire.Limits{Bytes: limits.Bytes, Depth: limits.Depth, Nodes: limits.Nodes})
	if err != nil {
		return nil, encodeFailure(nil, err)
	}
	issues, err := schema.check(ctx, node, shapeLimits{steps: limits.Steps, issues: limits.Issues})
	if err != nil {
		return nil, encodeFailure(issues, err)
	}
	if len(issues) != 0 {
		return nil, encodeFailure(issues, nil)
	}
	return data, nil
}
