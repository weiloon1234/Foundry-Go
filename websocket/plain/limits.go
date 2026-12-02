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
	// InboundQueue caps inbound messages from assembly through decoding (default 2, zero invalid).
	// A new text message arriving while all slots are occupied triggers close 1013.
	InboundQueue int
	// OutboundQueue caps ordinary messages from encoding through writing (default 16, zero invalid).
	// Send returns fault.Overloaded when all slots are occupied.
	OutboundQueue int
	// MaxQueuedBytes caps reserved and retained bytes per connection (default 1 MiB, zero invalid).
	// Insufficient credit for inbound data triggers close 1013. Send returns fault.Overloaded if it cannot reserve credit.
	MaxQueuedBytes int
	// MaxTotalQueuedBytes caps reserved and retained bytes across the endpoint (default 32 MiB, zero invalid).
	// Insufficient credit causes HTTP 503 at reservation, close 1013 during assembly, or fault.Overloaded from Send.
	MaxTotalQueuedBytes int
	// MaxConnections caps simultaneous connections reserved by the endpoint (default 128, zero invalid).
	// An otherwise admissible upgrade receives HTTP 503 while all slots are occupied.
	MaxConnections int
	// MaxConnectionsPerIP caps simultaneous connections per client IP on this endpoint (default 64, zero invalid).
	// An otherwise admissible upgrade from that IP receives HTTP 503 while its slots are occupied.
	MaxConnectionsPerIP int
	// MessagesPerSecond sets the inbound rate per connection in messages per second (default 32, zero invalid).
	// The bucket holds one second of burst capacity. A message arriving without a token triggers close 1008.
	MessagesPerSecond int
	// AssemblyTimeout bounds the duration from the initial frame header through message assembly.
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
		l.InboundQueue < 1 || l.InboundQueue > 64 || l.OutboundQueue < 1 || l.OutboundQueue > 256 ||
		l.MaxQueuedBytes < 2*l.MaxMessageBytes || l.MaxQueuedBytes > 64<<20 ||
		l.MaxTotalQueuedBytes < l.MaxQueuedBytes || l.MaxTotalQueuedBytes > 256<<20 {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket queue or message limits")
	}
	if l.MaxConnections < 1 || l.MaxConnections > 65536 ||
		l.MaxConnectionsPerIP < 1 || l.MaxConnectionsPerIP > l.MaxConnections ||
		l.MessagesPerSecond < 1 || l.MessagesPerSecond > 256 {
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
