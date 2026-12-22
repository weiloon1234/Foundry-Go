package ratelimit

import (
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Config bounds declaration count, logical key bytes and entire active operations,
// including key resolvers/codecs. Timeout uses real context deadlines. A burst
// beyond MaxConcurrent waits in FIFO order for at most admission.Wait(Timeout),
// within that same deadline, and then fails with fault.Overloaded.
type Config struct {
	// Namespace is the application and environment in every bucket key; stores that share a backend and namespace
	// share the quota of equally named declarations. NewStore requires it, while infrastructure.RedisRateLimitStore
	// replaces a zero one with the application namespace.
	Namespace keyspace.Namespace
	// MaxKeyBytes is the longest encoded resource key in bytes; a longer key fails with fault.Invalid and consumes
	// nothing. It ranges from 1 through keyspace.MaxKeyBytes; DefaultConfig uses 1024.
	MaxKeyBytes int
	// MaxDeclarations is the most declaration names the store binds; binding a further name fails with
	// fault.Invalid. It must be positive; DefaultConfig uses 256.
	MaxDeclarations int
	// MaxConcurrent is the number of takes, peeks and clears that run at once, counting their key resolver and
	// codec. It must be positive; DefaultConfig uses 128.
	MaxConcurrent int
	// Timeout is the deadline of one whole operation, from queueing for a slot to the backend reply; an earlier
	// caller deadline still applies. It must be positive; DefaultConfig uses 5s.
	Timeout time.Duration
}

// DefaultConfig returns default key, declaration, concurrency and timeout bounds for
// namespace.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace, MaxKeyBytes: 1024, MaxDeclarations: 256, MaxConcurrent: 128, Timeout: 5 * time.Second}
}

// Validate checks the namespace and positive resource bounds.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxKeyBytes <= 0 || c.MaxKeyBytes > keyspace.MaxKeyBytes || c.MaxDeclarations <= 0 || c.MaxConcurrent <= 0 || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid rate limit store bounds")
	}
	return nil
}

// Store borrows its Backend. Construction performs no I/O or background work.
// Calls own callbacks until they actually exit, including after cancellation;
// an uncooperative callback retains its slot instead of creating detached work.
type Store struct {
	backend      Backend
	config       Config
	slots        *admission.Semaphore
	mu           sync.Mutex
	declarations map[Name]*declarationID
}

// NewStore validates the backend and config and creates a bounded declaration registry.
// The caller retains backend lifecycle ownership.
func NewStore(backend Backend, config Config) (*Store, error) {
	if backend == nil {
		return nil, safeerror.NewFault(fault.Invalid, "rate limit store requires a backend")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Store{backend: backend, config: config, slots: admission.New(config.MaxConcurrent), declarations: make(map[Name]*declarationID)}, nil
}

// Namespace returns the store's configured application namespace.
func (s *Store) Namespace() keyspace.Namespace { return s.config.Namespace }
