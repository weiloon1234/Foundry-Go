package contract

import "github.com/weiloon1234/Foundry-Go/i18n"

// IssueCode identifies a wire-shape failure independently of a public message.
// Business validation rules add their own metadata at the validation boundary.
type IssueCode string

const (
	// TypeIssue reports a value of the wrong JSON type, a multipart part sent as the wrong kind or with a refused
	// media type or encoding, or an import cell that does not convert to its column.
	TypeIssue IssueCode = "type"
	// KeyIssue reports a map object name that the declared key type refuses (Path is the map itself), or a column
	// heading that occurs twice in an import file.
	KeyIssue IssueCode = "key"
	// NullIssue reports null where the declared type is not nullable.
	NullIssue IssueCode = "null"
	// RequiredIssue reports a missing required member, parameter, multipart part or union discriminator.
	RequiredIssue IssueCode = "required"
	// UnknownIssue reports an undeclared member, parameter or part, once for the object that holds it.
	UnknownIssue IssueCode = "unknown"
	// ValueIssue reports a value of the right type that is refused, such as a bad format, an out-of-range number,
	// an unknown enum case or union tag, or text a parameter codec rejects.
	ValueIssue IssueCode = "value"
	// LengthIssue reports a fixed-size array with the wrong item count, a single-value parameter or part sent more
	// than once, one multipart part over its size limit, or request headers or an import cell over a size or count
	// limit.
	LengthIssue IssueCode = "length"
)

// Issue identifies a location by JSON Pointer (the empty string is the root).
// Unknown object fields produce one issue at the containing object; their
// submitted names are not reflected into diagnostics. Declared field names,
// array indices and the submitted keys of declared maps can appear in Path.
// Values never do.
type Issue struct {
	// Path is the JSON Pointer to the failing value. HTTP error responses start it with the request location, such
	// as /body or /query.
	Path string `json:"path"`
	// Code is one of the IssueCode constants for a decoding failure, or the rule ID, such as foundry.required, for
	// a validation rule.
	Code IssueCode `json:"code"`
	// Message is approved public text supplied by a declared validation rule.
	// Decoders leave it empty for wire-shape failures; an HTTP application with
	// locales fills in a generic text. Never copy input or error text here. A
	// location added through a validation Report, as Locales does for an
	// unsupported key, gives its last path segment to the message as the
	// attribute, so a submitted map key can appear here.
	Message string `json:"message,omitempty"`
	// Label is an optional, declared display name. Path remains the API field
	// location; labels never substitute for paths or contain submitted values.
	Label string `json:"label,omitempty"`
	// LabelKey is the message key that translates Label; it is empty when the field declares none.
	LabelKey i18n.MessageKey `json:"label_key,omitempty"`
}
