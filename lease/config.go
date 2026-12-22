package lease

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Config bounds all acquisitions, waiters, live guards and owned callbacks in one
// manager; a semaphore call sleeping between polls holds no slot. A scoped callback
// retains its slot until it actually exits, even after ownership loss.
// OperationTimeout also bounds each independent cleanup attempt.
type Config struct {
	// Namespace is the application and environment in every lease key; managers that share a backend and namespace
	// contend for the same leases. It is required, and infrastructure assembly derives a zero one from the
	// application namespace.
	Namespace keyspace.Namespace
	// MaxActive is the number of slots shared by acquisitions in progress, live guards, With callbacks and forced
	// releases. A further operation queues briefly, then fails with fault.Overloaded. It must be positive;
	// DefaultConfig uses 128.
	MaxActive int
	// MaxDeclarations is the most family names the manager binds; binding a further name fails with fault.Invalid.
	// It must be positive; DefaultConfig uses 256.
	MaxDeclarations int
	// MaxKeyBytes is the longest encoded resource key in bytes, including a semaphore's slot suffix; a longer key
	// fails with fault.Invalid. It ranges from 1 through keyspace.MaxKeyBytes; DefaultConfig uses 1024.
	MaxKeyBytes int
	// OperationTimeout is the deadline of each backend command and of a zero-wait acquisition. The wait for a
	// MaxActive slot lasts at most this long, capped at five seconds. It must be positive; DefaultConfig uses 5s.
	OperationTimeout time.Duration
	// MaxWait is the longest wait an acquisition may ask for; a longer or negative wait is refused with
	// fault.Invalid. It must be positive; DefaultConfig uses 5 minutes.
	MaxWait time.Duration
	// PollInterval spaces the attempts of an acquisition that waits on a held lease: each delay is random, from
	// half of it up to all of it. It must be positive and no greater than MaxWait; DefaultConfig uses 50ms.
	PollInterval time.Duration
}

// DefaultConfig returns the default manager bounds for namespace.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace, MaxActive: 128, MaxDeclarations: 256, MaxKeyBytes: 1024, OperationTimeout: 5 * time.Second, MaxWait: 5 * time.Minute, PollInterval: 50 * time.Millisecond}
}

// Validate checks the namespace and positive operation, capacity, key, and polling bounds.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxActive <= 0 || c.MaxDeclarations <= 0 || c.MaxKeyBytes <= 0 || c.MaxKeyBytes > keyspace.MaxKeyBytes || c.OperationTimeout <= 0 || c.MaxWait <= 0 || c.PollInterval <= 0 || c.PollInterval > c.MaxWait {
		return safeerror.NewFault(fault.Invalid, "invalid lease limits")
	}
	return nil
}

// validity is ttl minus a drift/expiry margin. Callers count it from before the
// command, so the elapsed command time is deducted as well.
func validity(ttl time.Duration) time.Duration { return ttl - ttl/100 - 2*time.Millisecond }
