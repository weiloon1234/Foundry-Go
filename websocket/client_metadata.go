package websocket

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
)

// ProtocolActions lists client action names in the wire protocol.
type ProtocolActions struct {
	// Subscribe is the action name that joins a channel or one of its rooms.
	Subscribe Action `json:"subscribe"`
	// Unsubscribe is the action name that ends a held subscription.
	Unsubscribe Action `json:"unsubscribe"`
	// Message is the action name that sends a client-to-server event on a held subscription.
	Message Action `json:"message"`
}

// ProtocolResponses lists server response names in the wire protocol.
type ProtocolResponses struct {
	// Subscribed is the type of the reply that accepts a subscribe. It carries the continuity status
	// and, on a presence channel, the members.
	Subscribed ResponseType `json:"subscribed"`
	// Unsubscribed is the type of the reply that confirms an unsubscribe.
	Unsubscribed ResponseType `json:"unsubscribed"`
	// Acknowledged is the type of the reply sent when a message handler returned without error. It
	// does not say that anyone received what the handler published.
	Acknowledged ResponseType `json:"acknowledged"`
	// Accepted is the type of the reply sent before the handler runs, for an event declared with
	// AcknowledgeAccepted. An acknowledged or error reply follows.
	Accepted ResponseType `json:"accepted"`
	// Error is the type of the frame that reports a failed request; its code says why.
	Error ResponseType `json:"error"`
	// Event is the type of a frame that delivers a server-to-client event, live or replayed.
	Event ResponseType `json:"event"`
	// PresenceJoined is the type of the frame sent when a subject's first connection enters a presence
	// scope.
	PresenceJoined ResponseType `json:"presence_joined"`
	// PresenceLeft is the type of the frame sent when a subject's last connection leaves a presence
	// scope.
	PresenceLeft ResponseType `json:"presence_left"`
	// PresenceUpdated is the type of the frame sent when a present subject's connection count or
	// member data changes.
	PresenceUpdated ResponseType `json:"presence_updated"`
	// Resync is the type of the frame that tells a client its position can no
	// longer be continued from history and it must read the current state again.
	Resync ResponseType `json:"resync"`
}

// ProtocolInfo is the versioned transport vocabulary used by runtime and client
// exporters. It contains no live connection state or credentials.
type ProtocolInfo struct {
	// Version is the wire protocol version that every frame carries.
	Version int `json:"version"`
	// Subprotocol is the WebSocket subprotocol a client must offer in the handshake.
	Subprotocol string `json:"subprotocol"`
	// TicketPrefix starts the extra subprotocol entry that carries a single-use handshake ticket.
	TicketPrefix string `json:"ticket_subprotocol_prefix"`
	// MaxRoomBytes is the longest room key a frame may name, in UTF-8 bytes.
	MaxRoomBytes int `json:"max_room_bytes"`
	// MaxReplayMessages is the protocol ceiling of a replay count; each channel sets its own count at
	// or below it.
	MaxReplayMessages int `json:"max_replay_messages"`
	// Actions holds the action names a client sends.
	Actions ProtocolActions `json:"actions"`
	// Responses holds the frame type names the server sends.
	Responses ProtocolResponses `json:"responses"`
	// Codes lists every code an error frame may carry.
	Codes []Code `json:"codes"`
	// SubscriptionStatuses lists the continuity answers of a subscribed response.
	SubscriptionStatuses []SubscriptionStatus `json:"subscription_statuses"`
}

// ProtocolDescription returns protocol constants, action names, response names and
// error codes for client generation.
func ProtocolDescription() ProtocolInfo {
	return ProtocolInfo{
		Version: ProtocolVersion, Subprotocol: Subprotocol, TicketPrefix: TicketSubprotocolPrefix, MaxRoomBytes: MaxRoomBytes, MaxReplayMessages: MaxReplayMessages,
		Actions:              ProtocolActions{Subscribe, Unsubscribe, Message},
		Responses:            ProtocolResponses{Subscribed, Unsubscribed, Acknowledged, Accepted, ErrorResponse, EventResponse, PresenceJoined, PresenceLeft, PresenceUpdated, ResyncResponse},
		Codes:                []Code{Malformed, UnsupportedVersion, UnknownChannel, UnknownEvent, WrongDirection, Unauthenticated, Forbidden, NotSubscribed, AlreadySubscribed, InvalidPayload, CapacityExceeded, OperationFailed, OperationTimedOut, Stopping, RateLimited, Unavailable},
		SubscriptionStatuses: []SubscriptionStatus{SubscriptionFresh, SubscriptionResumed, SubscriptionResync},
	}
}

// ClientLimits exports the actual configured public budgets. Time is expressed
// in milliseconds rounded up; server policy/credential material remains private.
type ClientLimits struct {
	// Subscriptions is how many subscriptions one connection may hold, from Config.MaxSubscriptions.
	Subscriptions int `json:"subscriptions"`
	// FrameBytes is the largest frame in either direction, from Config.MaxFrameBytes.
	FrameBytes int `json:"frame_bytes"`
	// PresenceMembers is the most members one presence scope lists, from Config.MaxPresenceMembers.
	PresenceMembers int `json:"presence_members"`
	// MemberBytes is the largest encoded data of one presence member, from Config.MaxMemberBytes.
	MemberBytes int `json:"member_bytes"`
	// DeduplicationEntries is how many message IDs to remember for dropping duplicates, from
	// Config.DeduplicationEntries. The generated client keeps that many per subscription.
	DeduplicationEntries int `json:"deduplication_entries"`
	// OperationMilliseconds is Config.OperationTimeout, rounded up. The generated client closes when a
	// reply takes longer.
	OperationMilliseconds int64 `json:"operation_ms"`
	// InboundQueue bounds a client's operations in flight, from Config.InboundQueue.
	// Generated clients stay within it.
	InboundQueue int `json:"inbound_queue"`
	// MessageRate is the inbound frame budget of one connection, from Config.MessageRate. Generated
	// clients refuse an operation locally instead of exceeding it.
	MessageRate ClientRate `json:"message_rate"`
	// Payload holds the JSON limits of one event payload, from Config.Payload.
	Payload contract.JSONLimits `json:"payload"`
}

// ClientRate is a frame budget of Requests per WindowMilliseconds.
type ClientRate struct {
	// Requests is how many frames the connection may send per window, and also the largest burst.
	Requests uint32 `json:"requests"`
	// WindowMilliseconds is the time over which Requests refill, rounded up.
	WindowMilliseconds int64 `json:"window_ms"`
}

// ClientDescription describes the protocol, client limits and registered channels.
type ClientDescription struct {
	// Protocol holds the wire version and the action, frame type and code names.
	Protocol ProtocolInfo `json:"protocol"`
	// Limits holds the configured budgets a client must stay within.
	Limits ClientLimits `json:"limits"`
	// Channels describes the registered channels and their event contracts, sorted by ID.
	Channels []ChannelInfo `json:"channels"`
}

// Validate reuses runtime configuration validation with the smallest private
// capacity scope. Public metadata cannot infer a server's private connection
// counts, origins or credential refresh policy.
func (limits ClientLimits) Validate() error {
	if limits.OperationMilliseconds < 1 || limits.OperationMilliseconds > int64(time.Minute/time.Millisecond) {
		return safeerror.NewFault(fault.Invalid, "invalid client operation bound")
	}
	config := DefaultConfig()
	config.MaxConnections, config.MaxPresenceScopes = 1, 1
	config.MaxSubscriptions, config.MaxFrameBytes = limits.Subscriptions, limits.FrameBytes
	config.MaxPresenceMembers, config.MaxMemberBytes = limits.PresenceMembers, limits.MemberBytes
	config.DeduplicationEntries = limits.DeduplicationEntries
	config.OperationTimeout = time.Duration(limits.OperationMilliseconds) * time.Millisecond
	config.InboundQueue = limits.InboundQueue
	config.MessageRate = ratelimit.Limit{Requests: limits.MessageRate.Requests, Window: time.Duration(limits.MessageRate.WindowMilliseconds) * time.Millisecond}
	config.Payload = limits.Payload
	config.MaxQueuedBytes = max(config.MaxQueuedBytes, config.MaxFrameBytes)
	return config.Validate()
}

// DescribeClient uses the same registry/config supplied to New or
// NewDistributed. It starts no hub, opens no sockets and invokes no handlers.
func DescribeClient(registry *Registry, config Config) (ClientDescription, error) {
	if registry == nil {
		return ClientDescription{}, safeerror.NewFault(fault.Invalid, "client contract requires a WebSocket registry")
	}
	if err := config.Validate(); err != nil {
		return ClientDescription{}, err
	}
	return ClientDescription{
		Protocol: ProtocolDescription(), Channels: registry.Channels(),
		Limits: ClientLimits{
			Subscriptions: config.MaxSubscriptions, FrameBytes: config.MaxFrameBytes,
			PresenceMembers: config.MaxPresenceMembers, MemberBytes: config.MaxMemberBytes,
			DeduplicationEntries:  config.DeduplicationEntries,
			OperationMilliseconds: int64((config.OperationTimeout + time.Millisecond - 1) / time.Millisecond), Payload: config.Payload,
			InboundQueue: config.InboundQueue,
			MessageRate:  ClientRate{Requests: config.MessageRate.Requests, WindowMilliseconds: int64((config.MessageRate.Window + time.Millisecond - 1) / time.Millisecond)},
		},
	}, nil
}
