package plain

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Limits bounds a plain endpoint. Byte budgets include reserved terminal
// output and frames held by active codecs and writers.
type Limits struct {
	// MaxMessageBytes caps one encoded message in bytes (default 64 KiB, zero invalid).
	// Oversized input triggers close 1009. Oversized output fails encoding.
	MaxMessageBytes int
	// MaxTerminalBytes caps the last message of a connection in bytes: the final message of CloseWith and
	// ExpireAfter, and the answer to a rejected message (at most MaxMessageBytes, zero for MaxMessageBytes).
	// Each connection reserves this many bytes of MaxQueuedBytes and MaxTotalQueuedBytes for as long as it is open,
	// so a small value lets one server hold more idle connections. A larger final message fails encoding.
	MaxTerminalBytes int
	// InboundQueue caps inbound messages from assembly through decoding (default 2, zero invalid).
	// A new text message arriving while all slots are occupied triggers close 1013, or waits with Backpressure.
	InboundQueue int
	// OutboundQueue caps ordinary messages from encoding through writing (default 16, zero invalid).
	// Send returns fault.Overloaded when all slots are occupied, or waits with SendBackpressure.
	OutboundQueue int
	// MaxQueuedBytes caps reserved and retained bytes per connection (default 1 MiB, zero invalid).
	// Insufficient credit for inbound data triggers close 1013, or waits with Backpressure. Send returns fault.Overloaded if it cannot reserve credit, or waits with SendBackpressure.
	MaxQueuedBytes int
	// MaxTotalQueuedBytes caps reserved and retained bytes across the endpoint (default 32 MiB, zero invalid).
	// Insufficient credit causes HTTP 503 at reservation, close 1013 during assembly, or fault.Overloaded from Send.
	MaxTotalQueuedBytes int
	// MaxConnections caps simultaneous connections reserved by the endpoint (default 128, zero invalid).
	// An otherwise admissible upgrade receives HTTP 503 while all slots are occupied. The server logs a warning when it
	// starts and the terminal reservations of so many connections do not fit the byte budgets.
	MaxConnections int
	// MaxConnectionsPerIP caps simultaneous connections per client address on this endpoint (default 64, zero invalid).
	// IPv6 addresses count per /64 network, because one subscriber usually controls all of it.
	// An otherwise admissible upgrade from that client receives HTTP 503 while its slots are occupied.
	MaxConnectionsPerIP int
	// MessagesPerSecond sets the inbound rate per connection in messages per second (default 32, zero invalid, at most 10,000).
	// The bucket holds one second of burst capacity. A message arriving without a token triggers close 1008, or waits with Backpressure.
	MessagesPerSecond int
	// Backpressure stops reading the connection instead of closing it while the next message exceeds
	// MessagesPerSecond, InboundQueue or MaxQueuedBytes, so the transport slows the peer down (default false).
	// Use it for a trusted peer that streams in bulk. MaxQueuedBytes must be at least InboundQueue+2 messages of
	// MaxMessageBytes, so waiting input always leaves room for one outgoing message. MaxTotalQueuedBytes is shared with other connections and still closes 1013.
	// Paused or arriving input counts as a live peer and is not pinged, so a peer that dies while reading is paused is
	// found only after the handler reads again.
	Backpressure bool
	// SendBackpressure lets Send wait instead of returning fault.Overloaded while another Send encodes or while
	// OutboundQueue or MaxQueuedBytes is full (default false). Waiting calls are served in the order they came, until
	// their context or the connection ends. MaxQueuedBytes must be at least InboundQueue+2 messages of
	// MaxMessageBytes, so a handler that sends never waits for input that only it can read. Send leaves room for
	// InboundQueue messages of MaxMessageBytes, so waiting output neither closes the connection at the next input
	// nor, with Backpressure, holds that input back. When MaxTotalQueuedBytes, which all connections of the endpoint
	// share, is used up, Send still returns fault.Overloaded.
	SendBackpressure bool
	// AssemblyTimeout bounds the duration from the initial frame header, or from admission with Backpressure, through message assembly.
	// The default is 10 seconds. Zero is invalid. Expiry triggers close 1008.
	AssemblyTimeout time.Duration
	// PingInterval sets the interval between server ping ticks (default 25 seconds, zero invalid).
	// Each tick starts a ping whose response is due within PongTimeout.
	PingInterval time.Duration
	// PongTimeout bounds the duration of a server ping and its pong reply (default 10 seconds, zero invalid).
	// A timeout requests closure with PongTimeoutCode.
	PongTimeout time.Duration
	// PongTimeoutCode selects the WebSocket status on ping timeout (default 1006, zero invalid).
	// Status 1006 closes the transport without a close frame. Codes 4000–4999 request a close frame.
	PongTimeoutCode CloseCode
	// WriteTimeout bounds the duration of each ordinary outbound message write (default 5 seconds, zero invalid).
	// A timed-out write closes the transport without sending a close frame.
	WriteTimeout time.Duration
	// CloseTimeout bounds the duration allowed to finish closing (default 1 second, zero invalid).
	// At the cutoff the server closes the physical connection, interrupting any remaining I/O.
	CloseTimeout time.Duration
}

const abnormalClosure CloseCode = 1006

// DefaultLimits returns a complete declaration.
func DefaultLimits() Limits {
	return Limits{
		MaxMessageBytes: 64 << 10, InboundQueue: 2, OutboundQueue: 16,
		MaxQueuedBytes: 1 << 20, MaxTotalQueuedBytes: 32 << 20,
		MaxConnections: 128, MaxConnectionsPerIP: 64,
		MessagesPerSecond: 32, AssemblyTimeout: 10 * time.Second,
		PingInterval: 25 * time.Second, PongTimeout: 10 * time.Second, PongTimeoutCode: abnormalClosure,
		WriteTimeout: 5 * time.Second, CloseTimeout: time.Second,
	}
}

// Validate checks all endpoint budgets before runtime resources are acquired.
func (l Limits) Validate() error {
	if l.MaxMessageBytes < 1 || l.MaxMessageBytes > 1<<20 ||
		l.MaxTerminalBytes < 0 || l.MaxTerminalBytes > l.MaxMessageBytes ||
		l.InboundQueue < 1 || l.InboundQueue > 64 || l.OutboundQueue < 1 || l.OutboundQueue > 256 ||
		l.MaxQueuedBytes < 2*l.MaxMessageBytes || l.MaxQueuedBytes > 64<<20 ||
		l.MaxTotalQueuedBytes < l.MaxQueuedBytes || l.MaxTotalQueuedBytes > 256<<20 {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket queue or message limits")
	}
	// The terminal reservation, every inbound slot and one outgoing message must fit
	// together: queued input is released only by a handler that may be waiting to send.
	if (l.Backpressure || l.SendBackpressure) && l.MaxQueuedBytes < (l.InboundQueue+2)*l.MaxMessageBytes {
		return safeerror.NewFault(fault.Invalid, "plain WebSocket backpressure needs MaxQueuedBytes of at least InboundQueue+2 messages")
	}
	if l.MaxConnections < 1 || l.MaxConnections > 65536 ||
		l.MaxConnectionsPerIP < 1 || l.MaxConnectionsPerIP > l.MaxConnections ||
		l.MessagesPerSecond < 1 || l.MessagesPerSecond > 10_000 {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket admission limits")
	}
	for _, d := range [...]time.Duration{l.AssemblyTimeout, l.PongTimeout, l.WriteTimeout} {
		if d < 10*time.Millisecond || d > time.Minute {
			return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket timeout")
		}
	}
	if l.PongTimeoutCode != abnormalClosure && !l.PongTimeoutCode.private() {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket pong timeout code")
	}
	if l.PingInterval < 10*time.Millisecond || l.PingInterval > 5*time.Minute ||
		l.CloseTimeout < time.Millisecond || l.CloseTimeout > time.Minute {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket heartbeat or close interval")
	}
	return nil
}
