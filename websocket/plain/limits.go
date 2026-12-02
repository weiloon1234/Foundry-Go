package plain

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Limits bounds a plain endpoint. Byte budgets include reserved terminal
// output and frames held by active codecs and writers.
type Limits struct {
	MaxMessageBytes     int
	InboundQueue        int
	OutboundQueue       int
	MaxQueuedBytes      int
	MaxTotalQueuedBytes int
	MaxConnections      int
	MaxUnauthenticated  int
	MaxConnectionsPerIP int
	MessagesPerSecond   int
	AssemblyTimeout     time.Duration
	ProofTimeout        time.Duration
	PingInterval        time.Duration
	PongTimeout         time.Duration
	WriteTimeout        time.Duration
	CloseTimeout        time.Duration
}

// DefaultLimits returns a complete declaration.
func DefaultLimits() Limits {
	return Limits{
		MaxMessageBytes: 64 << 10, InboundQueue: 2, OutboundQueue: 16,
		MaxQueuedBytes: 1 << 20, MaxTotalQueuedBytes: 32 << 20,
		MaxConnections: 128, MaxUnauthenticated: 16, MaxConnectionsPerIP: 64,
		MessagesPerSecond: 32, AssemblyTimeout: 10 * time.Second, ProofTimeout: 10 * time.Second,
		PingInterval: 25 * time.Second, PongTimeout: 10 * time.Second,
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
		l.MaxUnauthenticated < 1 || l.MaxUnauthenticated > min(4096, l.MaxConnections) ||
		l.MaxConnectionsPerIP < 1 || l.MaxConnectionsPerIP > l.MaxConnections ||
		l.MessagesPerSecond < 1 || l.MessagesPerSecond > 256 {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket admission limits")
	}
	for _, d := range [...]time.Duration{l.AssemblyTimeout, l.ProofTimeout, l.PongTimeout, l.WriteTimeout} {
		if d < 10*time.Millisecond || d > time.Minute {
			return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket timeout")
		}
	}
	if l.PingInterval < 10*time.Millisecond || l.PingInterval > 5*time.Minute ||
		l.CloseTimeout < time.Millisecond || l.CloseTimeout > time.Minute {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket heartbeat or close interval")
	}
	return nil
}
