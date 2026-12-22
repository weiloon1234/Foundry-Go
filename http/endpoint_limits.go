package http

import (
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// EndpointLimits bounds query parsing, URL-encoded forms, multipart and JSON independently.
// The HTTP kernel's MaxBodyBytes, or the route's BodyLimit in its place, remains
// an additional input ceiling.
type EndpointLimits struct {
	// Multipart bounds a MultipartBody request. It must be valid on every endpoint, so start
	// from DefaultEndpointLimits.
	Multipart MultipartLimits
	// Files bounds a download or stream response: its length and the ranges one request may ask for.
	Files FileResponseLimits
	// Query bounds the URL query, both when a request is decoded and when a URL or client call encodes it.
	Query QueryLimits
	// Headers bounds the request headers declared with HeaderParam; zero is allowed when none are declared.
	Headers RequestHeaderLimits
	// Form bounds a FormBody request; a larger body is 413. Zero is allowed on other endpoints.
	Form QueryLimits
	// Body bounds a JSON request body (default 2 MiB; a larger body is 413) and each multipart JSON part.
	Body contract.JSONLimits
	// Response bounds the encoded JSON response (a larger one is a 500), declared error details and
	// the data of each server-sent event.
	Response contract.JSONLimits
	// Validation bounds one run of the endpoint's validation rules.
	Validation validation.Limits
	// Raw bounds a RawRequestBody. Zero is allowed on other endpoints.
	Raw RawBodyLimits
}

// DefaultResponseBytes and DefaultResponseNodes bound a typed JSON response by
// default: large enough for ordinary list pages (tens of thousands of rows),
// still bounded. Nodes count values and object names; Steps allow four visits per node.
const (
	// DefaultResponseBytes is the default Response.Bytes of EndpointLimits, 32 MiB.
	DefaultResponseBytes = 32 << 20
	// DefaultResponseNodes is the default Response.Nodes of EndpointLimits, 1,048,576.
	DefaultResponseNodes = 1 << 20
)

// DefaultEndpointLimits returns independent defaults without allocating payload
// buffers. Request body bytes use the framework's default HTTP body size. A
// response that exceeds its limits is an internal error whose redacted
// diagnostic names EndpointLimits.Response and the exceeded bound.
func DefaultEndpointLimits() EndpointLimits {
	json := contract.JSONLimits{Bytes: int(DefaultServerConfig().MaxBodyBytes), Depth: 32, Nodes: 65536, Steps: 262144, Issues: 16}
	response := contract.JSONLimits{Bytes: DefaultResponseBytes, Depth: 32, Nodes: DefaultResponseNodes, Steps: 4 * DefaultResponseNodes, Issues: 16}
	return EndpointLimits{Form: QueryLimits{Bytes: json.Bytes, Pairs: 1024, Issues: json.Issues}, Files: DefaultFileResponseLimits(), Multipart: DefaultMultipartLimits(), Query: QueryLimits{Bytes: 16 << 10, Pairs: 128, Issues: 16}, Headers: RequestHeaderLimits{FieldBytes: MaxHeaderValueBytes, Bytes: 16 << 10, Fields: 32, Values: 64, Issues: 16}, Body: json, Response: response, Validation: validation.DefaultLimits(), Raw: RawBodyLimits{Bytes: DefaultServerConfig().MaxBodyBytes}}
}

// Validate checks endpoint budgets; zero form, header and raw budgets are inactive
// here, with declaration-specific requirements enforced at registration.
func (l EndpointLimits) Validate() error {
	if l.Headers != (RequestHeaderLimits{}) {
		if err := l.Headers.Validate(); err != nil {
			return err
		}
	}
	// An inactive zero form budget preserves existing explicit limit literals.
	// Form endpoints additionally require a positive form budget at registration.
	if l.Form != (QueryLimits{}) {
		if err := l.Form.Validate(); err != nil {
			return err
		}
	}
	if l.Raw != (RawBodyLimits{}) {
		if err := l.Raw.Validate(); err != nil {
			return err
		}
	}
	for _, err := range []error{l.Files.Validate(), l.Multipart.Validate(), l.Query.Validate(), l.Body.Validate(), l.Response.Validate(), l.Validation.Validate()} {
		if err != nil {
			return err
		}
	}
	return nil
}
