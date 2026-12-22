package http

import "github.com/weiloon1234/Foundry-Go/internal/httpheader"

// HeaderValue is an HTTP field value, distinct from a field name or method.
// Validation checks its byte bound and rejects control bytes except horizontal
// tab. A header-specific grammar, such as cookies or CSP, is a separate contract.
type HeaderValue string

// MaxHeaderValueBytes is the longest HeaderValue that Validate accepts, 8192 bytes.
const MaxHeaderValueBytes = httpheader.MaxValueBytes

// Validate checks the byte bound and rejects control bytes other than horizontal tabs.
func (v HeaderValue) Validate() error {
	return httpheader.ValidateValue(string(v))
}

// ResponseHeader is one explicit, typed native response-header declaration.
// SecurityHeaders validates names/values and rejects duplicates and framing
// headers; it does not infer header-specific semantics from arbitrary strings.
type ResponseHeader struct {
	// Name is the header's field name, at most 256 bytes. SecurityHeaders refuses a repeated name, a
	// framing header and a header its typed settings own. EndpointHeaders accepts only its listed
	// metadata headers and application X- headers.
	Name HeaderName
	// Value is sent as written; control bytes other than tab are refused.
	Value HeaderValue
}

// Validate checks the header's name and value.
func (h ResponseHeader) Validate() error {
	if err := h.Name.Validate(); err != nil {
		return err
	}
	return h.Value.Validate()
}
