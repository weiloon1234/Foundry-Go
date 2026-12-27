// Package contract owns typed transport descriptions shared by runtime adapters
// and client exporters. Persistence models do not implicitly become public DTOs.
package contract

import (
	"encoding/json"

	"github.com/weiloon1234/Foundry-Go/enum"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/value"
)

// TypeID identifies a declaration or derived wire shape within a schema graph.
// Generated identities use qualified Go names; exporters own target-language
// naming and must not mistake these identifiers for OpenAPI component names.
type TypeID string

// Kind selects one wire-shape operation. References are explicit graph edges,
// so recursive DTOs do not require cyclic Go pointers in a schema declaration.
type Kind string

const (
	// BooleanKind is JSON true or false.
	BooleanKind Kind = "boolean"
	// StringKind is a JSON string, optionally narrowed by Format, Cases or NonEmpty.
	StringKind Kind = "string"
	// IntegerKind is a JSON number written without fraction or exponent, within the range set by Bits and Signed.
	IntegerKind Kind = "integer"
	// NumberKind is any JSON number; a Bits of 32 or 64 limits it to that floating-point size.
	NumberKind Kind = "number"
	// ObjectKind is a JSON object holding only the declared Properties.
	ObjectKind Kind = "object"
	// ArrayKind is a JSON array whose items all have the Element type.
	ArrayKind Kind = "array"
	// MapKind is a JSON object with open names, checked by Key when set, whose values have the Element type.
	MapKind Kind = "map"
	// AliasKind gives the Element type's shape another ID; the alias's own Nullable decides whether null is
	// accepted.
	AliasKind Kind = "alias"
	// QuotedKind is a JSON string whose content is the JSON text of the Element scalar, as with the `,string` tag.
	QuotedKind Kind = "quoted"
	// DynamicKind is unrestricted JSON that DynamicJSON accepts after the parser's syntax and limit checks; no shape is checked beyond them.
	DynamicKind Kind = "dynamic"
	// UnionKind is a JSON object whose Discriminator member selects one of the Variants.
	UnionKind Kind = "union"
)

// Format is a supported scalar representation whose parser belongs to the
// corresponding framework value type. Empty format means an ordinary string.
type Format string

const (
	// UUIDFormat is 8-4-4-4-12 hexadecimal UUID text, in either case, as model.ID reads it.
	UUIDFormat Format = jsonshape.UUIDFormat
	// DecimalFormat is exact decimal text without an exponent, such as "12.50", as decimal.Decimal reads it.
	DecimalFormat Format = jsonshape.DecimalFormat
	// DateFormat is a YYYY-MM-DD calendar date, as temporal.Date reads it.
	DateFormat Format = jsonshape.DateFormat
	// TimeFormat is an HH:MM:SS wall-clock time with an optional fraction, as temporal.Time reads it.
	TimeFormat Format = jsonshape.TimeFormat
	// DateTimeFormat is an RFC 3339 date-time with an explicit offset, used by temporal.DateTime and time.Time.
	DateTimeFormat Format = jsonshape.DateTimeFormat
	// LocalDateTimeFormat is a date and time without a zone, such as 2026-01-31T09:30:00, as temporal.LocalDateTime
	// reads it.
	LocalDateTimeFormat Format = jsonshape.LocalDateTimeFormat
	// IntervalFormat is interval text that temporal.ParseInterval accepts, including ISO 8601 designators.
	IntervalFormat Format = jsonshape.IntervalFormat
	// Base64Format is padded standard base64 in canonical form, used for byte slices.
	Base64Format Format = jsonshape.Base64Format
)

// Property binds an exact, case-sensitive JSON name to its declared wire type.
// Required describes presence independently of the target type's nullability.
type Property struct {
	// Name is the exact JSON member name.
	Name string `json:"name"`
	// Type is the ID in Schema.Types of the member's value.
	Type TypeID `json:"type"`
	// Required reports that the object is refused when the member is absent.
	Required bool `json:"required"`
	// Presentation holds the member's public display hints; zero when none are declared.
	Presentation Presentation `json:"presentation,omitzero"`
}

// Variant binds one closed discriminator literal to an ordinary object payload.
// Payload properties come from that object's existing schema.
type Variant struct {
	// Tag is the discriminator value that selects this variant.
	Tag string `json:"tag"`
	// Type is the ID of a non-nullable object type with the variant's other members; it must not declare the
	// discriminator.
	Type TypeID `json:"type"`
}

// Type is one normalized wire shape. Only fields appropriate for Kind may be
// set. Element describes array/map elements or an alias/quoted target. Integer
// Bits==0 is normalized to the Go target's native int width. Number Bits==0
// preserves json.Number lexemes; 32/64 describe concrete floating point.
// Length, when set, describes an exact array length, including an empty array.
// Cases are exact JSON string/integer constants, never floating-point metadata.
// NonEmpty marks a StringKind whose codec rejects the empty wire string "".
// Built-in formats whose codec rejects "" normalize NonEmpty to true; custom
// string codecs may declare it explicitly through DefineJSONValue or
// DefineScalar.
type Type struct {
	// ID names this type; Schema.Root, Element, Property.Type and Variant.Type refer to it.
	ID TypeID `json:"id"`
	// Kind selects which of the other fields apply to this type.
	Kind Kind `json:"kind"`
	// Nullable allows JSON null as the wire value.
	Nullable bool `json:"nullable"`
	// NonEmpty refuses the empty string; only a StringKind may set it.
	NonEmpty bool `json:"non_empty,omitempty"`
	// Discriminator is the member whose string value selects the variant; a UnionKind requires it.
	Discriminator string `json:"discriminator,omitempty"`
	// Variants is the closed set of a UnionKind, at least one; normalization sorts it by Tag.
	Variants []Variant `json:"variants,omitempty"`
	// Properties lists the members of an ObjectKind; normalization sorts them by Name.
	Properties []Property `json:"properties,omitempty"`
	// Key describes the names of a MapKind; nil accepts any name.
	Key *JSONKeyInfo `json:"key,omitempty"`
	// Element is the ID of the array item, map value, alias target or quoted scalar; empty for other kinds.
	Element TypeID `json:"element,omitempty"`
	// Length is the exact item count of an ArrayKind, zero included; unset allows any count.
	Length value.Optional[int] `json:"length,omitzero"`
	// Bits is the width of an IntegerKind (8, 16, 32 or 64; 0 becomes the native int width) or of a NumberKind (32
	// or 64; 0 keeps the number's text).
	Bits uint8 `json:"bits,omitempty"`
	// Signed lets an IntegerKind hold negative values.
	Signed bool `json:"signed,omitempty"`
	// Format narrows a StringKind to one scalar text format; empty is an ordinary string.
	Format Format `json:"format,omitempty"`
	// Cases lists, as JSON literals, the only values a StringKind or IntegerKind accepts; empty does not restrict.
	Cases        []json.RawMessage `json:"cases,omitempty"`
	byteElement  TypeID            // construction-only check: base64 must not discard element rules
	enumType     func() (enum.Definition, error)
	labeledEnum  *enum.Definition // of a resolved enum with label keys; never changed
	jsonContract func() (Schema, error)
	jsonKey      *jsonKeyRuntime
}

// Schema is the normalized description at a serialization boundary. Construct
// typed JSON descriptors through generated code; definitions are validated and
// copied before use. Description returns another owned snapshot.
type Schema struct {
	// Root is the ID of the Type that describes the whole document.
	Root TypeID `json:"root"`
	// Types holds every Type the document uses, each identified by its ID.
	Types []Type `json:"types"`
}
