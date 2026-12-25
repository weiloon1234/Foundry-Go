package httpquery

import (
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
)

// doc-example:begin model-generation-1

// RequestParameters keeps URL inputs and application headers in one typed input.
//
//foundry:query
type RequestParameters struct {
	Search     value.Optional[string] `query:"q"`
	AppVersion string                 `header:"X-App-Version"`
	DeviceID   value.Optional[string] `header:"X-Device-ID"`
}

// doc-example:end model-generation-1

//foundry:dto http=response
type RequestHeadersResponse struct {
	Search     value.Optional[string] `json:"search,omitzero"`
	AppVersion string                 `json:"app_version"`
	DeviceID   value.Optional[string] `json:"device_id,omitzero"`
}

func RequestHeadersEndpoint() foundryhttp.Endpoint[foundryhttp.NoPath, RequestParameters, foundryhttp.NoBody, RequestHeadersResponse] {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{
		ID: "headers.inspect", Method: foundryhttp.GET, Access: foundryhttp.Public,
	}, foundryhttp.StaticPath("/headers"))
	return foundryhttp.DefineEndpoint(route, RequestParametersDescriptor(), foundryhttp.EmptyBody(), RequestHeadersResponseResponse(200))
}

// doc-example:begin request-parameter-rules

// ValidatedRequestHeadersEndpoint adds rules to one query parameter and one header.
func ValidatedRequestHeadersEndpoint() foundryhttp.Endpoint[foundryhttp.NoPath, RequestParameters, foundryhttp.NoBody, RequestHeadersResponse] {
	fields := RequestParametersValidationFields()
	endpoint := RequestHeadersEndpoint()
	endpoint = foundryhttp.ValidateQuery(endpoint, validation.Rules(fields.Search, validation.Optional(validation.MaxLength[string](80))))
	return foundryhttp.ValidateHeaders(endpoint, validation.Rules(fields.AppVersion, validation.NonBlank[string]()))
}

// doc-example:end request-parameter-rules
