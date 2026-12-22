package websocket

import (
	"encoding/json"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/model"
)

// ProtocolVersion is the client wire protocol version carried in every frame.
const ProtocolVersion = 2

// Subprotocol is the WebSocket subprotocol a client must offer.
const Subprotocol = "foundry.v2"

// MaxRoomBytes is the longest room key in UTF-8 bytes. A longer or empty key, or one with control
// characters, is refused.
const MaxRoomBytes = 512

// MaxReplayMessages is the most events a channel may keep per scope and a subscribe may ask to replay.
const MaxReplayMessages = 1024

// ChannelID identifies a declared channel in the wire protocol.
type ChannelID string

// EventID identifies an event within a channel.
type EventID string

// RequestID correlates a client request with its response.
type RequestID string

// Connection identifies the model type for a WebSocket connection.
type Connection struct{}

// ConnectionID identifies a WebSocket connection.
type ConnectionID = model.ID[Connection]

// Publication identifies the model type for a publication.
type Publication struct{}

// MessageID identifies a publication.
type MessageID = model.ID[Publication]

// Action identifies a client request operation.
type Action string

const (
	// Subscribe asks to join a channel, or one room of it.
	Subscribe Action = "subscribe"
	// Unsubscribe ends a subscription the connection holds.
	Unsubscribe Action = "unsubscribe"
	// Message sends a client-to-server event on a subscription the connection holds.
	Message Action = "message"
)

// Request is the wire boundary only. Normal domain handlers receive typed
// MessageContext and payload values; no JSON map inspection is necessary.
type Request struct {
	// Version must be ProtocolVersion; another value gets unsupported_version.
	Version int `json:"v"`
	// Action says what the frame asks for.
	Action Action `json:"action"`
	// ID is required and is echoed in replies. Reusing one does not prevent a second execution.
	ID RequestID `json:"id"`
	// Channel is the ID of a declared channel; required.
	Channel ChannelID `json:"channel"`
	// Room is the canonical text of the room key, or nil for the whole channel. Unsubscribe and
	// message name the room that was subscribed.
	Room *string `json:"room,omitempty"`
	// Event is the event of a message; it is refused on subscribe and unsubscribe.
	Event EventID `json:"event,omitempty"`
	// Payload is the event's JSON; required on a message and refused on subscribe and unsubscribe.
	Payload json.RawMessage `json:"payload,omitempty"`
	// Replay asks a subscribe for up to this many retained events. Nil means the channel's
	// ReplayConfig.Messages, 0 means none, and a higher number is malformed.
	Replay *int `json:"replay,omitempty"`
	// Resume is the id of the last event of the subscribed scope that the
	// client processed. It is valid only on subscribe and excludes Replay.
	Resume *MessageID `json:"resume,omitempty"`
}

// Code identifies a protocol failure sent to clients.
type Code string

const (
	// Malformed reports a request the hub cannot accept: bad JSON, unknown or repeated members, a bad
	// identifier, a room that is not the canonical text of a key, or a replay above the channel's
	// count.
	Malformed Code = "malformed"
	// UnsupportedVersion reports a frame whose version is not ProtocolVersion.
	UnsupportedVersion Code = "unsupported_version"
	// UnknownChannel reports a channel ID that is not registered.
	UnknownChannel Code = "unknown_channel"
	// UnknownEvent reports an event ID that the channel does not register.
	UnknownEvent Code = "unknown_event"
	// WrongDirection reports a client sending a server-to-client event.
	WrongDirection Code = "wrong_direction"
	// Unauthenticated reports a missing or invalid credential for the channel's guard, or one that
	// still needs MFA.
	Unauthenticated Code = "unauthenticated"
	// Forbidden reports that authorization refused the subscribe or the message.
	Forbidden Code = "forbidden"
	// NotSubscribed reports a message or unsubscribe for a channel and room the connection does not
	// hold.
	NotSubscribed Code = "not_subscribed"
	// AlreadySubscribed reports a subscribe for a channel and room the connection already holds.
	AlreadySubscribed Code = "already_subscribed"
	// InvalidPayload reports a payload that fails the event's JSON contract.
	InvalidPayload Code = "invalid_payload"
	// CapacityExceeded reports a full limit, such as subscriptions per connection, connections per
	// subject, presence scopes or presence members.
	CapacityExceeded Code = "capacity_exceeded"
	// OperationFailed reports a panic, or an error from a handler, hook or policy that maps to no
	// other code.
	OperationFailed Code = "operation_failed"
	// OperationTimedOut reports that the request passed Config.OperationTimeout or was canceled before
	// its reply.
	OperationTimedOut Code = "operation_timed_out"
	// Stopping reports that the hub is shutting down, or that maintenance mode refuses a subscribe or
	// message. Server-side calls also return it on a stopping hub.
	Stopping Code = "stopping"
	// RateLimited reports a frame over Config.MessageRate; it was dropped unprocessed.
	RateLimited Code = "rate_limited"
	// Unavailable is a retryable transient failure, such as a cluster
	// authority timeout or exhausted management capacity.
	Unavailable Code = "unavailable"
)

// Error returns the protocol error code text.
func (c Code) Error() string { return string(c) }

// ResponseType identifies the kind of server wire response.
type ResponseType string

const (
	// Subscribed accepts a subscribe and carries its continuity status.
	Subscribed ResponseType = "subscribed"
	// Unsubscribed confirms an unsubscribe.
	Unsubscribed ResponseType = "unsubscribed"
	// Acknowledged reports that a message handler returned without error.
	Acknowledged ResponseType = "ack"
	// Accepted reports that a message passed decoding and authorization and its handler is about to
	// run; sent for events declared with AcknowledgeAccepted.
	Accepted ResponseType = "accepted"
	// ErrorResponse reports a failed request; Code says why.
	ErrorResponse ResponseType = "error"
	// EventResponse delivers a server-to-client event, live or replayed.
	EventResponse ResponseType = "event"
	// PresenceJoined reports that a subject's first connection entered the presence scope.
	PresenceJoined ResponseType = "presence_joined"
	// PresenceLeft reports that a subject's last connection left the presence scope.
	PresenceLeft ResponseType = "presence_left"
	// PresenceUpdated reports a change of a present subject's connection count or member data.
	PresenceUpdated ResponseType = "presence_updated"
	// ResyncResponse tells a subscriber that the hub cannot prove it delivered
	// every event of the subscription since the last frame; the client reloads
	// its state over HTTP.
	ResyncResponse ResponseType = "resync"
)

// SubscriptionStatus is the continuity answer of a subscribed response.
type SubscriptionStatus string

const (
	// SubscriptionFresh means the subscription started live from now.
	SubscriptionFresh SubscriptionStatus = "fresh"
	// SubscriptionResumed means every retained event after the resume position
	// was replayed in order, followed by live events without gap or duplicate.
	SubscriptionResumed SubscriptionStatus = "resumed"
	// SubscriptionResync means continuity cannot be proven; the subscription is
	// live from now and the client refetches its state.
	SubscriptionResync SubscriptionStatus = "resync"
)

// MemberID identifies a presence subject using an opaque digest.
type MemberID string

// MemberFrame carries a presence member's ID, JSON data and connection count on the
// wire.
type MemberFrame struct {
	// ID is a digest of the subject's guard, provider and stored identity, shared by all its
	// connections.
	ID MemberID `json:"id"`
	// Data is the member DTO that the channel's mapper returned, as JSON.
	Data json.RawMessage `json:"data"`
	// Connections is how many connections the subject has in this scope; 0 on presence_left.
	Connections int `json:"connections"`
}

// Response is the server wire envelope for acknowledgements, errors, events and
// presence updates.
type Response struct {
	// Version is ProtocolVersion on every frame the hub sends.
	Version int `json:"v"`
	// Type is the kind of frame and so says which fields are set.
	Type ResponseType `json:"type"`
	// ID echoes the request's ID on a reply. It is empty on event, resync and presence frames, and on
	// an error whose request ID could not be read.
	ID RequestID `json:"id,omitempty"`
	// Channel is the channel concerned. It is empty on the error for a frame that was rate limited or
	// could not be decoded.
	Channel ChannelID `json:"channel,omitempty"`
	// Room is the room concerned, or nil for the whole channel.
	Room *string `json:"room,omitempty"`
	// Event is the declared event, set on event frames.
	Event EventID `json:"event,omitempty"`
	// MessageID identifies the publication, set on event frames. A client sends it as resume.
	MessageID MessageID `json:"message_id,omitzero"`
	// Payload is the event's JSON, set on event frames.
	Payload json.RawMessage `json:"payload,omitempty"`
	// Code is the reason of a failure, set on error frames.
	Code Code `json:"code,omitempty"`
	// Status is always present on subscribed.
	Status SubscriptionStatus `json:"status,omitempty"`
	// Head is the newest retained event id of the subscription's scope at the
	// read, on channels with history that retain one; it is stream information,
	// never a resume position by itself.
	Head MessageID `json:"head,omitzero"`
	// Members lists who is present, set on the subscribed frame of a presence channel.
	Members []MemberFrame `json:"members,omitempty"`
	// Member is the member that changed, set on presence frames.
	Member *MemberFrame `json:"member,omitempty"`
	// Replayed marks an event sent from history in answer to a subscribe; it is absent on live events.
	Replayed bool `json:"replayed,omitempty"`
}

func validRoom(room string) bool {
	if room == "" || len(room) > MaxRoomBytes || !utf8.ValidString(room) {
		return false
	}
	for _, r := range room {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// DecodeRequest enforces the exact versioned envelope in one strict pass:
// duplicate/unknown members, invalid UTF-8 and unpaired surrogates are rejected.
// Callers must bound frame buffering first. A malformed request still reports
// its ID when one was decoded and valid, so errors can correlate.
func DecodeRequest(data []byte, maxBytes int) (Request, error) {
	if maxBytes < 1 || maxBytes > 1<<20 {
		return Request{}, codeFailure(Malformed)
	}
	var request Request
	present, err := decodeObject(data, maxBytes, func(name string) wireMember {
		switch name {
		case "v":
			return into(&request.Version)
		case "action":
			return into(&request.Action)
		case "id":
			return into(&request.ID)
		case "channel":
			return into(&request.Channel)
		case "room":
			return into(&request.Room)
		case "event":
			return into(&request.Event)
		case "payload":
			return into(&request.Payload)
		case "replay":
			return into(&request.Replay)
		case "resume":
			return into(&request.Resume)
		}
		return nil
	})
	identified := Request{}
	if identifier.Semantic(string(request.ID)) {
		identified.ID = request.ID
	}
	if err != nil || !identifier.Semantic(string(request.ID)) || !identifier.Semantic(string(request.Channel)) {
		return identified, codeFailure(Malformed)
	}
	if request.Version != ProtocolVersion {
		return request, codeFailure(UnsupportedVersion)
	}
	if present["replay"] && (request.Action != Subscribe || request.Replay == nil || *request.Replay < 0 || *request.Replay > MaxReplayMessages) {
		return request, codeFailure(Malformed)
	}
	if present["resume"] && (request.Action != Subscribe || request.Resume == nil || request.Resume.IsZero() || present["replay"]) {
		return request, codeFailure(Malformed)
	}
	if present["room"] && (request.Room == nil || !validRoom(*request.Room)) {
		return request, codeFailure(Malformed)
	}
	switch request.Action {
	case Subscribe, Unsubscribe:
		if present["event"] || present["payload"] {
			return request, codeFailure(Malformed)
		}
	case Message:
		if !identifier.Semantic(string(request.Event)) || len(request.Payload) == 0 {
			return request, codeFailure(Malformed)
		}
	default:
		return request, codeFailure(Malformed)
	}
	return request, nil
}
