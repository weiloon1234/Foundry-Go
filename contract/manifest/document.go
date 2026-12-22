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
const MaxBytes = contractmeta.MaxDocumentBytes
const MaxOperations = contractmeta.MaxDeclarations

// Sources contains actual registered descriptors. Schemas adds explicitly
// public DTOs with no operation; persistence models are never inspected.
type Sources struct {
	// HTTP is the router whose endpoints, raw routes and error definitions the manifest describes.
	HTTP          *foundryhttp.Router
	Realtime      *websocket.ClientDescription
	Notifications *notifications.Registry
	Tables        *datatable.Registry
	Catalog       *i18n.Catalog
	Locales       i18n.LocaleCatalog
	Frontend      fs.FS
	Enums         []enum.Definition
	Permissions   []auth.PermissionDescription
	// Schemas lists public DTO schemas to include even when no operation uses them.
	Schemas []contract.Schema
	// PublicConfig lists the browser-visible settings; each needs a unique name and env key, and an empty kind means PublicString.
	PublicConfig []PublicSetting
	// RequireFieldLabels makes Build, and so contract export and its check mode,
	// refuse a validated request field that has no label key. It is off by
	// default and does not change the manifest.
	RequireFieldLabels bool
}

// Document is the serialized inspection boundary. All payload references point
// into Types. Use Build or Decode to validate and freeze it before exporting.
type Document struct {
	Version       int                           `json:"version"`
	Types         []contract.Type               `json:"types"`
	Roots         []contract.TypeID             `json:"roots"`
	HTTP          []Operation                   `json:"http"`
	RawRoutes     []foundryhttp.RouteInfo       `json:"raw_routes,omitempty"`
	ErrorType     contract.TypeID               `json:"error_type"`
	Errors        []foundryhttp.ErrorDefinition `json:"errors"`
	Realtime      *Realtime                     `json:"realtime,omitempty"`
	Notifications []Notification                `json:"notifications,omitempty"`
	Tables        []Table                       `json:"tables,omitempty"`
	Locales       *Locales                      `json:"locales,omitempty"`
	Enums         []enum.Definition             `json:"enums,omitempty"`
	Permissions   []auth.PermissionDescription  `json:"permissions,omitempty"`
	PublicConfig  []PublicSetting               `json:"public_config,omitempty"`
}

// Operation describes an HTTP operation's route, inputs, response, limits, and errors.
type Operation struct {
	// TableOperation binds this operation to one registered table and role.
	TableOperation    *contract.TableOperationBinding `json:"table_operation,omitempty"`
	Route             foundryhttp.RouteInfo           `json:"route"`
	Name              string                          `json:"name"`
	Path              []Parameter                     `json:"path"`
	Query             []Parameter                     `json:"query"`
	Headers           []Parameter                     `json:"headers"`
	Body              *Payload                        `json:"body,omitempty"`
	Response          *Payload                        `json:"response,omitempty"`
	Status            int                             `json:"status"`
	Statuses          []int                           `json:"statuses,omitempty"`
	Redirect          bool                            `json:"redirect,omitempty"`
	FileTransferBytes int64                           `json:"file_transfer_bytes,omitempty"`
	Limits            foundryhttp.EndpointLimits      `json:"limits"`
	Idempotency       *foundryhttp.IdempotencyInfo    `json:"idempotency,omitempty"`
	Preparation       bool                            `json:"preparation,omitempty"`
	Validation        *validation.Description         `json:"validation,omitempty"`
	Errors            []foundryhttp.ErrorCode         `json:"errors,omitempty"`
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
	Presentation contract.Presentation  `json:"presentation,omitzero"`
	Name         string                 `json:"name"`
	Type         contract.TypeID        `json:"type,omitempty"`
	Syntax       foundryhttp.URLSyntax  `json:"syntax,omitempty"`
	Required     bool                   `json:"required"`
	Repeated     bool                   `json:"repeated"`
	CatchAll     bool                   `json:"catch_all,omitempty"`
	DefaultURL   value.Optional[string] `json:"default_url,omitzero"`
}

// Part describes a multipart parameter and its content restrictions.
type Part struct {
	Parameter
	Kind         foundryhttp.MultipartKind `json:"kind"`
	ContentTypes []string                  `json:"content_types,omitempty"`
	Extensions   []string                  `json:"extensions,omitempty"`
	MaxBytes     int64                     `json:"max_bytes,omitempty"`
}

// Example is a documented JSON example encoded by the payload's own contract.
type Payload struct {
	MediaType string                        `json:"media_type,omitempty"`
	Type      contract.TypeID               `json:"type,omitempty"`
	Fields    []Parameter                   `json:"fields,omitempty"`
	Parts     []Part                        `json:"parts,omitempty"`
	File      *foundryhttp.FileResponseInfo `json:"file,omitempty"`
	Raw       *foundryhttp.RawBodyInfo      `json:"raw,omitempty"`
	Example   json.RawMessage               `json:"example,omitempty"`
}

// Realtime describes the realtime protocol, client limits, and channels.
type Realtime struct {
	Protocol websocket.ProtocolInfo `json:"protocol"`
	Limits   websocket.ClientLimits `json:"limits"`
	Channels []Channel              `json:"channels"`
}

// Channel describes a realtime channel and its room, authentication, replay, and event contracts.
type Channel struct {
	ID         websocket.ChannelID `json:"id"`
	Name       string              `json:"name"`
	Room       Parameter           `json:"room"`
	Private    bool                `json:"private"`
	OwnedRooms bool                `json:"owned_rooms"`
	Guard      auth.GuardName      `json:"guard,omitempty"`
	Provider   auth.ProviderName   `json:"provider,omitempty"`
	// RequiredScopes lists the sorted credential access scopes required to subscribe to this private channel.
	RequiredScopes []auth.AccessScopeName `json:"required_scopes,omitempty"`
	Presence       contract.TypeID        `json:"presence,omitempty"`
	Replay         websocket.ReplayConfig `json:"replay"`
	Events         []Event                `json:"events"`
}

// Event describes a realtime event's direction and payload contract.
type Event struct {
	ID                      websocket.EventID   `json:"id"`
	Name                    string              `json:"name"`
	Direction               websocket.Direction `json:"direction"`
	Dynamic                 bool                `json:"dynamic"`
	AcceptedAcknowledgement bool                `json:"accepted_acknowledgement"`
	Payload                 contract.TypeID     `json:"payload"`
}

// Notification describes a notification version and its delivery channels.
type Notification struct {
	Recipient notifications.RecipientName `json:"recipient"`
	Name      notifications.Name          `json:"name"`
	Version   notifications.Version       `json:"version"`
	Channels  []NotificationChannel       `json:"channels"`
}

// NotificationChannel describes a notification channel's payload and optional realtime metadata.
type NotificationChannel struct {
	ID       notifications.ChannelID           `json:"id"`
	Kind     string                            `json:"kind"`
	Payload  contract.TypeID                   `json:"payload"`
	Realtime *notifications.ClientRealtimeInfo `json:"realtime,omitempty"`
}

// Table describes a datatable's row, request, page, columns, and filters.
type Table struct {
	ID      contract.TableID `json:"id"`
	Row     contract.TypeID  `json:"row"`
	Request contract.TypeID  `json:"request"`
	// Page references the canonical numbered response for Row.
	Page        contract.TypeID             `json:"page"`
	Columns     []datatable.ColumnInfo      `json:"columns"`
	Filters     []datatable.NamedFilterInfo `json:"filters,omitempty"`
	DefaultSort []datatable.Sort            `json:"default_sort,omitempty"`
	Exports     bool                        `json:"exports"`
}

// Locales describes supported locales and registered message definitions.
type Locales struct {
	Default          i18n.LocaleID            `json:"default"`
	Supported        []i18n.LocaleID          `json:"supported"`
	Messages         []i18n.MessageDefinition `json:"messages"`
	FrontendMessages []i18n.MessageDefinition `json:"frontend_messages,omitempty"`
}

// PublicKind classifies the browser validation and decoding applied to a public setting.
type PublicKind = config.PublicKind

const (
	PublicString  = config.PublicString
	PublicBoolean = config.PublicBoolean
	PublicNumber  = config.PublicNumber
	// PublicLocale marks a public setting whose value must be a supported locale of the manifest, or a parseable locale when the manifest has no locale catalog.
	PublicLocale       = config.PublicLocale
	PublicFormatLocale = config.PublicFormatLocale
	PublicCurrency     = config.PublicCurrency
	PublicTimeZone     = config.PublicTimeZone
	PublicEnum         = config.PublicEnum
)

// PublicSetting is a browser-visible configuration setting declared in Go.
type PublicSetting = config.PublicSetting

// Manifest owns its canonical serialized document. Neither source mutation nor
// mutation of a Snapshot can change another exporter or a concurrent reader.
type Manifest struct {
	data          []byte
	presentations map[foundryhttp.RouteID]*foundryhttp.NormalizedErrorPresentation
}
