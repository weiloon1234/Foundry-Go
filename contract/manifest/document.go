// Package manifest assembles feature-owned transport metadata into one
// versioned client contract. OpenAPI and language SDKs are output adapters.
package manifest

import (
	"encoding/json"
	"io/fs"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/datatable"
	"github.com/weiloon1234/Foundry-Go/enum"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/notifications"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// Version 14 carries realtime protocol 2 (resume, subscription statuses and the
// resync response). Earlier formats must be regenerated; older readers reject
// unsupported versions.
const Version = 14

// MaxBytes bounds a serialized manifest; Build, Decode and Project refuse one that reaches it. OpenAPI output has the
// same bound.
const MaxBytes = contractmeta.MaxDocumentBytes

// MaxOperations bounds each catalogue of a manifest, such as routes, errors, tables, notifications, enums and
// projection entries.
const MaxOperations = contractmeta.MaxDeclarations

// Sources contains actual registered descriptors. Schemas adds explicitly
// public DTOs with no operation; persistence models are never inspected.
type Sources struct {
	// HTTP is the router whose endpoints, raw routes and error definitions the manifest describes.
	HTTP *foundryhttp.Router
	// Realtime is the result of websocket.DescribeClient and needs at least one channel; nil leaves realtime out.
	Realtime *websocket.ClientDescription
	// Notifications exports inbox and realtime payloads; each realtime one must match a server event in Realtime.
	// Nil exports none.
	Notifications *notifications.Registry
	// Tables is the datatable registry to describe; table-bound operations in HTTP need their table here.
	Tables *datatable.Registry
	// Catalog supplies the locales and backend messages, and is what label keys are checked against.
	Catalog *i18n.Catalog
	// Locales is read only with Frontend: it names the locales the frontend files must cover, in place of
	// Catalog's.
	Locales i18n.LocaleCatalog
	// Frontend holds frontend message files, under frontend/ or at its root. Their keys must not repeat Catalog
	// keys, and Catalog or Locales is required.
	Frontend fs.FS
	// Enums adds enum case names and label keys to export; one that names a schema type must list that type's
	// values. With a Catalog, Build adds each enum with label keys that an exported type or table uses, so
	// only an enum that nothing uses is listed here.
	Enums []enum.Definition
	// Permissions lists the permission names and label keys to export; names must be unique.
	Permissions []auth.PermissionDescription
	// Schemas lists public DTO schemas to include even when no operation uses them.
	Schemas []contract.Schema
	// PublicConfig lists the browser-visible settings; each needs a unique name and a unique env key, both
	// JavaScript identifiers, and an empty kind means PublicString.
	PublicConfig []PublicSetting
	// RequireFieldLabels makes Build, and so contract export and its check mode,
	// refuse a validated request field that has no label key. It is off by
	// default and does not change the manifest.
	RequireFieldLabels bool
}

// Document is the serialized inspection boundary. All payload references point
// into Types. Use Build or Decode to validate and freeze it before exporting.
type Document struct {
	// Version is the manifest format; only the value of the Version constant is accepted.
	Version int `json:"version"`
	// Types holds the schema types that the rest of the document refers to by ID, sorted by ID.
	Types []contract.Type `json:"types"`
	// Roots lists the IDs of the public schemas added with Sources.Schemas.
	Roots []contract.TypeID `json:"roots"`
	// HTTP lists the typed operations, sorted by route ID.
	HTTP []Operation `json:"http"`
	// RawRoutes lists the routes without generated request and response types, such as raw handlers and asset
	// mounts.
	RawRoutes []foundryhttp.RouteInfo `json:"raw_routes,omitempty"`
	// ErrorType is the type ID of the JSON error envelope.
	ErrorType contract.TypeID `json:"error_type"`
	// Errors lists the built-in and application error definitions, sorted by code.
	Errors []foundryhttp.ErrorDefinition `json:"errors"`
	// Realtime describes the WebSocket channels; nil without a realtime source.
	Realtime *Realtime `json:"realtime,omitempty"`
	// Notifications lists the client-visible notifications, sorted by recipient, name and version.
	Notifications []Notification `json:"notifications,omitempty"`
	// Tables lists the datatables, sorted by ID.
	Tables []Table `json:"tables,omitempty"`
	// Locales holds the locale set and message declarations; nil without a catalogue or frontend messages.
	Locales *Locales `json:"locales,omitempty"`
	// Enums holds the definitions from Sources.Enums and those that Build found, sorted by package path and name.
	Enums []enum.Definition `json:"enums,omitempty"`
	// Permissions lists the exported permissions, sorted by name.
	Permissions []auth.PermissionDescription `json:"permissions,omitempty"`
	// PublicConfig lists the browser-visible settings, sorted by environment variable name.
	PublicConfig []PublicSetting `json:"public_config,omitempty"`
}

// Operation describes an HTTP operation's route, inputs, response, limits, and errors.
type Operation struct {
	// TableOperation binds this operation to one registered table and role.
	TableOperation *contract.TableOperationBinding `json:"table_operation,omitempty"`
	// Route is the route's own metadata, such as its ID, method, path pattern, access and authentication.
	Route foundryhttp.RouteInfo `json:"route"`
	// Name is the client method name: the route ID without dots, hyphens and underscores, each later part
	// capitalized. A name that would start with a digit gets the prefix "operation".
	Name string `json:"name"`
	// Path lists the path parameters in the order of the route pattern.
	Path []Parameter `json:"path"`
	// Query lists the URL query parameters.
	Query []Parameter `json:"query"`
	// Headers lists the declared request headers, sorted by canonical name.
	Headers []Parameter `json:"headers"`
	// Body describes the request payload; nil when the operation takes none.
	Body *Payload `json:"body,omitempty"`
	// Response describes the success payload; nil for empty and redirect responses.
	Response *Payload `json:"response,omitempty"`
	// Status is the primary success status: 2xx, or the 3xx status of a redirect.
	Status int `json:"status"`
	// Statuses lists every success status, primary first, when the response declares alternatives; empty otherwise.
	Statuses []int `json:"statuses,omitempty"`
	// Redirect marks a response with a 3xx status and no body.
	Redirect bool `json:"redirect,omitempty"`
	// FileTransferBytes is the largest body a file response may send, range framing included; zero for other
	// responses.
	FileTransferBytes int64 `json:"file_transfer_bytes,omitempty"`
	// Limits holds the budgets the endpoint applies to requests and responses.
	Limits foundryhttp.EndpointLimits `json:"limits"`
	// Idempotency describes the idempotency key policy; nil when the operation has none.
	Idempotency *foundryhttp.IdempotencyInfo `json:"idempotency,omitempty"`
	// Preparation reports a request preparation hook that runs before full validation, so generated clients do not
	// enforce Validation themselves.
	Preparation bool `json:"preparation,omitempty"`
	// Validation is the endpoint's rule tree; nil without rules.
	Validation *validation.Description `json:"validation,omitempty"`
	// Errors lists every error code of the operation, the built-in ones and its declared ones, sorted.
	Errors []foundryhttp.ErrorCode `json:"errors,omitempty"`
	// ErrorPresentation is present on operations with a strict error policy.
	ErrorPresentation *ErrorPresentation `json:"error_presentation,omitempty"`
	// ErrorVariants contains the validated status/code pairs and their producers.
	ErrorVariants *foundryhttp.NormalizedErrorPresentation `json:"-"`
	// RefreshCookie marks a browser refresh-token cookie the operation reads,
	// sets or clears; clients send it with same-origin or include credentials.
	RefreshCookie *foundryhttp.RefreshCookieInfo `json:"refresh_cookie,omitempty"`
}

// ErrorPresentation declares the closed failure shape and the applicable
// framework source-to-wire-code mappings for one operation.
type ErrorPresentation struct {
	// Shape identifies the error DTO in the manifest schema.
	Shape contract.TypeID `json:"shape"`
	// Map maps each applicable framework failure to its wire code.
	Map map[foundryhttp.ErrorCode]foundryhttp.ErrorCode `json:"map"`
	// NoStore reports whether the operation enforces Cache-Control: no-store.
	NoStore bool `json:"no_store,omitempty"`
}

// Parameter describes a typed transport parameter and its encoding requirements.
type Parameter struct {
	// Presentation holds the public display hints; zero when none are declared.
	Presentation contract.Presentation `json:"presentation,omitzero"`
	// Name is the wire name: a path parameter, query key, canonical header name, form field or part name, or
	// "room".
	Name string `json:"name"`
	// Type is the ID in Document.Types of one value; empty for a multipart file part.
	Type contract.TypeID `json:"type,omitempty"`
	// Syntax names the text form the codec reads and writes; empty for file and JSON parts.
	Syntax foundryhttp.URLSyntax `json:"syntax,omitempty"`
	// Required reports that input without this name is refused.
	Required bool `json:"required"`
	// Repeated reports that the name may occur several times; Type then describes one element.
	Repeated bool `json:"repeated"`
	// CatchAll marks a {name...} path parameter, which takes the rest of the path.
	CatchAll bool `json:"catch_all,omitempty"`
	// DefaultURL is the unescaped URL text the server uses when the name is absent; unset when there is no default.
	DefaultURL value.Optional[string] `json:"default_url,omitzero"`
}

// Part describes a multipart parameter and its content restrictions.
type Part struct {
	// Parameter holds the part's name, cardinality and hints and, for text and JSON parts, its type.
	Parameter
	// Kind says whether the part is sent as text, a file or JSON.
	Kind foundryhttp.MultipartKind `json:"kind"`
	// ContentTypes lists the media types named by a file part's content type rules; empty without such a rule. File
	// kind rules add only Extensions, and rules under When or Unless are left out.
	ContentTypes []string `json:"content_types,omitempty"`
	// Extensions lists the file extensions from a file part's extension and file kind rules; empty without such a
	// rule.
	Extensions []string `json:"extensions,omitempty"`
	// MaxBytes is the largest size of one file: the endpoint's multipart file limit, lowered by a file size rule.
	// Zero for other parts.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

// Payload describes one request or response body: a JSON type, form fields,
// multipart parts, a file response or a raw body.
type Payload struct {
	// MediaType is the body's content type; empty for a file or raw payload that declares several.
	MediaType string `json:"media_type,omitempty"`
	// Type is the ID of the JSON body, or of each server-sent event's data; empty for other payloads.
	Type contract.TypeID `json:"type,omitempty"`
	// Fields lists the fields of a URL-encoded form request.
	Fields []Parameter `json:"fields,omitempty"`
	// Parts lists the parts of a multipart request.
	Parts []Part `json:"parts,omitempty"`
	// File gives the media types and range support of a file response; nil for other payloads.
	File *foundryhttp.FileResponseInfo `json:"file,omitempty"`
	// Raw gives the accepted media types of a raw request body; nil for other payloads.
	Raw *foundryhttp.RawBodyInfo `json:"raw,omitempty"`
	// Example is a documented JSON example encoded by the payload's own contract.
	Example json.RawMessage `json:"example,omitempty"`
}

// Realtime describes the realtime protocol, client limits, and channels.
type Realtime struct {
	// Protocol is the wire vocabulary, such as version, subprotocol and codes; it must equal
	// websocket.ProtocolDescription.
	Protocol websocket.ProtocolInfo `json:"protocol"`
	// Limits are the connection limits a client must respect, taken from the server's WebSocket configuration.
	Limits websocket.ClientLimits `json:"limits"`
	// Channels lists the channels sorted by ID; a realtime section needs at least one.
	Channels []Channel `json:"channels"`
}

// Channel describes a realtime channel and its room, authentication, replay, and event contracts.
type Channel struct {
	// ID is the declared channel ID.
	ID websocket.ChannelID `json:"id"`
	// Name is the client name derived from ID, in the same way as Operation.Name.
	Name string `json:"name"`
	// Room describes the room value a client subscribes with; it is required when OwnedRooms is true.
	Room Parameter `json:"room"`
	// Private reports that a subscriber must authenticate with Guard.
	Private bool `json:"private"`
	// OwnedRooms reports that a subscriber may join only the room equal to its own model key.
	OwnedRooms bool `json:"owned_rooms"`
	// Guard is the authentication guard of a private channel; empty on a public one.
	Guard auth.GuardName `json:"guard,omitempty"`
	// Provider is the authentication provider of Guard; empty on a public channel.
	Provider auth.ProviderName `json:"provider,omitempty"`
	// RequiredScopes lists the sorted credential access scopes required to subscribe to this private channel.
	RequiredScopes []auth.AccessScopeName `json:"required_scopes,omitempty"`
	// Presence is the type ID of one presence member; empty when the channel has no presence.
	Presence contract.TypeID `json:"presence,omitempty"`
	// Replay bounds the event history kept for each room or channel; zero means no history.
	Replay websocket.ReplayConfig `json:"replay"`
	// Events lists the channel's events in both directions, sorted by ID.
	Events []Event `json:"events"`
}

// Event describes a realtime event's direction and payload contract.
type Event struct {
	// ID is the declared event ID.
	ID websocket.EventID `json:"id"`
	// Name is the client name derived from ID, in the same way as Operation.Name.
	Name string `json:"name"`
	// Direction says whether the client or the server sends the event.
	Direction websocket.Direction `json:"direction"`
	// Dynamic reports that the payload is unrestricted JSON.
	Dynamic bool `json:"dynamic"`
	// AcceptedAcknowledgement reports that the server also sends an accepted frame before it runs the handler of
	// this client event.
	AcceptedAcknowledgement bool `json:"accepted_acknowledgement"`
	// Payload is the type ID of the event's data.
	Payload contract.TypeID `json:"payload"`
}

// Notification describes a notification version and its delivery channels.
type Notification struct {
	// Recipient is the registered recipient the notification is for.
	Recipient notifications.RecipientName `json:"recipient"`
	// Name is the notification's declared name.
	Name notifications.Name `json:"name"`
	// Version is the declared payload version; a recipient and name appear once for each version.
	Version notifications.Version `json:"version"`
	// Channels lists only the inbox and realtime deliveries, sorted by ID.
	Channels []NotificationChannel `json:"channels"`
}

// NotificationChannel describes a notification channel's payload and optional realtime metadata.
type NotificationChannel struct {
	// ID is the delivery channel's declared ID.
	ID notifications.ChannelID `json:"id"`
	// Kind is "database" for an inbox delivery or "realtime" for a WebSocket event.
	Kind string `json:"kind"`
	// Payload is the type ID of the rendered data a client receives.
	Payload contract.TypeID `json:"payload"`
	// Realtime names the channel and event that carry a realtime delivery; nil for an inbox delivery.
	Realtime *notifications.ClientRealtimeInfo `json:"realtime,omitempty"`
}

// Table describes a datatable's row, request, page, columns, and filters.
type Table struct {
	// ID is the registered datatable's ID.
	ID contract.TableID `json:"id"`
	// Row is the type ID of one result row.
	Row contract.TypeID `json:"row"`
	// Request is the type ID of the request that pages, sorts and filters the table.
	Request contract.TypeID `json:"request"`
	// Page references the canonical numbered response for Row.
	Page contract.TypeID `json:"page"`
	// Columns describes the declared columns and what each one allows: sorting, searching, filtering and export.
	Columns []datatable.ColumnInfo `json:"columns"`
	// Filters lists the declared filters that are not columns; a column's own filter is in Columns.
	Filters []datatable.NamedFilterInfo `json:"filters,omitempty"`
	// DefaultSort is the order used when a request gives no sort.
	DefaultSort []datatable.Sort `json:"default_sort,omitempty"`
	// Exports reports that file export is enabled for the table.
	Exports bool `json:"exports"`
}

// Locales describes supported locales and registered message definitions.
type Locales struct {
	// Default is the application's default locale.
	Default i18n.LocaleID `json:"default"`
	// Supported lists the enabled locales, the default included.
	Supported []i18n.LocaleID `json:"supported"`
	// Messages lists the message catalogue's declarations sorted by key; empty without Sources.Catalog.
	Messages []i18n.MessageDefinition `json:"messages"`
	// FrontendMessages lists the declarations discovered in Sources.Frontend, sorted by key.
	FrontendMessages []i18n.MessageDefinition `json:"frontend_messages,omitempty"`
}

// PublicKind classifies the browser validation and decoding applied to a public setting.
type PublicKind = config.PublicKind

const (
	// PublicString accepts any text, limited by PublicSetting.MaxLength when that is positive.
	PublicString = config.PublicString
	// PublicBoolean accepts true, false, 1 or 0 and decodes to a TypeScript boolean.
	PublicBoolean = config.PublicBoolean
	// PublicNumber accepts finite number text and decodes to a TypeScript number.
	PublicNumber = config.PublicNumber
	// PublicLocale marks a public setting whose value must be a supported locale of the manifest, or a parseable locale when the manifest has no locale catalog.
	PublicLocale = config.PublicLocale
	// PublicFormatLocale accepts a locale tag for date and number formatting; it need not be in the locale
	// catalogue.
	PublicFormatLocale = config.PublicFormatLocale
	// PublicCurrency accepts an upper-case ISO 4217 currency code.
	PublicCurrency = config.PublicCurrency
	// PublicTimeZone accepts a time zone name such as Asia/Kuala_Lumpur.
	PublicTimeZone = config.PublicTimeZone
	// PublicEnum accepts only one of PublicSetting.EnumCases.
	PublicEnum = config.PublicEnum
)

// PublicSetting is a browser-visible configuration setting declared in Go.
type PublicSetting = config.PublicSetting

// Manifest owns its canonical serialized document. Neither source mutation nor
// mutation of a Snapshot can change another exporter or a concurrent reader.
type Manifest struct {
	data          []byte
	presentations map[foundryhttp.RouteID]*foundryhttp.NormalizedErrorPresentation
}
