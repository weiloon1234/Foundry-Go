package http

import (
	"context"
	"math"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/httpheader"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// HeaderParam declares one required request header on the endpoint's Q value.
// It reuses query scalar codecs without URL escaping. Reserved names are invalid;
// configured proxy and third-party middleware inputs must not be declared either.
// Example: HeaderParam("X-App-Version", StringQuery[string](), func(q *Params) *string { return &q.Version })
func HeaderParam[Q, V any](name HeaderName, codec QueryCodec[V], field func(*Q) *V) QueryParameter[Q] {
	return requestHeaderParameter(QueryParam(string(name), codec, field))
}

// Decode into the query value already owned by the request. Failure returns zero
// and the endpoint never exposes the partially populated value to request hooks.
func decodeRequestHeaders[Q any](d Query[Q], ctx context.Context, values map[int][]string, query Q) (Q, error) {
	var failed *queryBindingFailure
	var name string
	err := callback.Invoke("decode request headers", func() error {
		for _, field := range d.headerFields {
			if ctx.Err() != nil {
				break
			}
			name = field.name
			failed = d.parameters[field.index].decode(ctx, &query, values[field.index])
			if failed != nil {
				break
			}
		}
		return nil
	})
	if err := requestHeaderCallbackResult(ctx, err, failed, name); err != nil {
		return *new(Q), err
	}
	return query, nil
}

// EncodeRequestHeaders formats only declared headers into an owned native map.
// Optional omission differs from a present empty value. No URL escaping applies;
// non-ASCII, controls, outer whitespace and exceeded limits reject the output.
// Callers keep input unchanged until return; custom formatters own their work.
// Example: headers, err := EncodeRequestHeaders(parameters, ctx, input, limits.Headers)
func EncodeRequestHeaders[Q any](d Query[Q], ctx context.Context, input Q, limits RequestHeaderLimits) (stdhttp.Header, error) {
	if err := ValidateQueryDescriptor(d); err != nil {
		return nil, err
	}
	if limits != (RequestHeaderLimits{}) || len(d.headerFields) != 0 {
		if err := limits.Validate(); err != nil {
			return nil, err
		}
	}
	if err := validateRequestHeaderDeclarations(d, limits); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "request header encoding requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	headers := make(stdhttp.Header, len(d.headerFields))
	budget := requestHeaderBudget{limits: limits}
	var failed *queryBindingFailure
	var name string
	var wireErr error
	err := callback.Invoke("encode request headers", func() error {
		for _, field := range d.headerFields {
			if ctx.Err() != nil {
				break
			}
			name = field.name
			// Reuse the typed scalar adapter; the header budget below owns framing.
			// As for query codecs, a custom formatter owns its allocation until return.
			scalarBudget := queryBudget{pairs: 1, bytes: math.MaxInt}
			var items []string
			items, failed = d.parameters[field.index].encode(ctx, &input, &scalarBudget)
			if failed != nil {
				break
			}
			if len(items) == 0 {
				continue
			}
			if wireErr = budget.take(name, items[0]); wireErr != nil {
				break
			}
			headers[name] = items
		}
		return nil
	})
	if err := requestHeaderCallbackResult(ctx, err, failed, name); err != nil {
		return nil, err
	}
	if wireErr != nil {
		return nil, wireErr
	}
	return headers, nil
}

// OptionalHeaderParam preserves omission separately from a supplied empty value.
// Header names are case-insensitive; metadata uses HeaderName's canonical casing.
// Example: OptionalHeaderParam("X-Device-ID", StringQuery[string](), func(q *Params) *value.Optional[string] { return &q.Device })
func OptionalHeaderParam[Q, V any](name HeaderName, codec QueryCodec[V], field func(*Q) *value.Optional[V]) QueryParameter[Q] {
	return requestHeaderParameter(OptionalQueryParam(string(name), codec, field))
}

func requestHeaderParameter[Q any](parameter QueryParameter[Q]) QueryParameter[Q] {
	parameter.source = headerParameterSource
	if err := httpheader.ValidateRequestName(parameter.info.Name); err != nil {
		parameter.err = err
		return parameter
	}
	parameter.info.Name, parameter.err = httpheader.CanonicalName(parameter.info.Name)
	return parameter
}

// RequestHeaderParameters returns an owned, canonical-name-sorted snapshot of
// the header bindings, excluding query bindings. Header defaults and repetition
// are unsupported; scalar metadata is shared with the actual typed codec.
// Example: headers, err := RequestHeaderParameters(parameters)
func RequestHeaderParameters[Q any](d Query[Q]) ([]QueryParameterInfo, error) {
	return queryParameterMetadata(d, headerParameterSource)
}

// RequestHeaderLimits bounds declared headers independently of query/body input.
// Bytes counts canonical-name and raw-value bytes per supplied field line;
// FieldBytes bounds the sum of raw value bytes for one declared name.
// Example: limits := DefaultEndpointLimits().Headers
type RequestHeaderLimits struct {
	// FieldBytes is the most value bytes of one declared header, at most MaxHeaderValueBytes and
	// Bytes. A longer value is 400.
	FieldBytes int
	// Bytes is the most name and value bytes over all supplied lines of the declared headers.
	Bytes int
	// Fields is the most headers one endpoint may declare, at most Values; more fails registration.
	Fields int
	// Values is the most lines of declared headers one request may send.
	Values int
	// Issues is the most field diagnostics one failure returns.
	Issues int
}

// Validate requires positive, consistent bounds within the header-value ceiling.
func (l RequestHeaderLimits) Validate() error {
	if l.FieldBytes <= 0 || l.Bytes <= 0 || l.Fields <= 0 || l.Values <= 0 || l.Issues <= 0 ||
		l.FieldBytes > MaxHeaderValueBytes || l.FieldBytes > l.Bytes || l.Fields > l.Values {
		return safeerror.NewFault(fault.Invalid, "invalid request header limits")
	}
	return nil
}

func validateRequestHeaderDeclarations[Q any](d Query[Q], limits RequestHeaderLimits) error {
	if len(d.headerIndexes) == 0 {
		return nil
	}
	if err := limits.Validate(); err != nil {
		return err
	}
	if len(d.headerIndexes) > limits.Fields {
		return safeerror.NewFault(fault.Invalid, "request header declarations exceed field limit")
	}
	remaining := limits.Bytes
	for name := range d.headerIndexes {
		if len(name) > remaining {
			return safeerror.NewFault(fault.Invalid, "request header declarations exceed byte limit")
		}
		remaining -= len(name)
	}
	return nil
}
