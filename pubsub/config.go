package pubsub

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Config bounds publication/setup callbacks and separately bounds subscriptions,
// each of which permits one active receive/decode operation at a time.
type Config struct {
	// Namespace is the application and environment written into every channel address. NewBroker requires a
	// valid one; infrastructure settings replace an empty one with the application namespace, adding
	// ".pubsub.<connection>" to its application.
	Namespace keyspace.Namespace
	// MaxDeclarations is the most topic name and version pairs that can be bound (default 256). Bind fails
	// beyond it.
	MaxDeclarations int
	// MaxKeyBytes is the longest encoded resource key, up to 4096 bytes (default 1024).
	MaxKeyBytes int
	// MaxConcurrent is the most publications and subscription setups running at once (default 128). A further
	// call queues for at most Timeout, capped at five seconds, then fails with fault.Overloaded.
	MaxConcurrent int
	// MaxSubscriptions is the most live or closing subscriptions (default 64). Subscribe fails at once with
	// fault.Overloaded beyond it.
	MaxSubscriptions int
	// Timeout is the deadline of one publication or subscription setup after it is admitted (default 5s). It
	// does not limit Receive.
	Timeout time.Duration
	// Buffer bounds what each subscription holds; its PayloadBytes also limits Publish.
	Buffer Limits
}

// DefaultConfig returns the default broker and buffer bounds for namespace.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace, MaxDeclarations: 256, MaxKeyBytes: 1024, MaxConcurrent: 128, MaxSubscriptions: 64, Timeout: 5 * time.Second, Buffer: DefaultLimits()}
}

// Validate checks the namespace, positive broker bounds, and subscription buffer limits.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxDeclarations <= 0 || c.MaxKeyBytes <= 0 || c.MaxKeyBytes > keyspace.MaxKeyBytes || c.MaxConcurrent <= 0 || c.MaxSubscriptions <= 0 || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid pub/sub broker bounds")
	}
	return c.Buffer.Validate()
}
