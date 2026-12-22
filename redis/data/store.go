package data

import (
	"context"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Config sets the namespace, operation admission, declaration capacity, and collection bounds.
type Config struct {
	// Namespace is the required application and environment written into every data key address.
	Namespace keyspace.Namespace
	// MaxDeclarations is the most name and version pairs that can be bound (default 256). Bind fails beyond it.
	MaxDeclarations int
	// MaxKeyBytes is the longest encoded resource key, up to 4096 bytes (default 1024).
	MaxKeyBytes int
	// MaxConcurrent is the most operations running at once (default 128). A further call queues for at most five
	// seconds, within Timeout, then fails with fault.Overloaded.
	MaxConcurrent int
	// MaxBatchKeys is the most keys one DeleteMany call accepts, counted before duplicates are removed, up to the
	// constant MaxBatchKeys (default 64).
	MaxBatchKeys int
	// Timeout is the deadline of one operation, including its wait for a free slot (default 5s).
	Timeout time.Duration
	// Limits bounds the collections of every handle bound to the store (default DefaultLimits).
	Limits Limits
}

// DefaultConfig returns bounded store defaults for the supplied namespace.
func DefaultConfig(ns keyspace.Namespace) Config {
	return Config{ns, 256, 1024, 128, 64, 5 * time.Second, DefaultLimits()}
}

// Validate checks the namespace, positive store bounds, timeout, and collection limits.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxDeclarations <= 0 || c.MaxKeyBytes <= 0 || c.MaxKeyBytes > keyspace.MaxKeyBytes || c.MaxConcurrent <= 0 || c.MaxBatchKeys <= 0 || c.MaxBatchKeys > MaxBatchKeys || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid Redis data store bounds")
	}
	return c.Limits.Validate()
}

type declarationID struct{ marker byte }
type declarationKey struct {
	name    Name
	version Version
}

// Store borrows its adapter. Key/JSON/adapter callbacks retain an operation slot
// until they actually exit, including after cancellation. No detached retries or
// implicit fallback run. Inputs must stay unchanged until their operation returns.
type Store struct {
	backend      Backend
	config       Config
	slots        *admission.Semaphore
	mu           sync.Mutex
	declarations map[declarationKey]*declarationID
}

// NewStore validates configuration and borrows the adapter without performing I/O.
func NewStore(backend Backend, c Config) (*Store, error) {
	if backend == nil {
		return nil, safeerror.NewFault(fault.Invalid, "Redis data store requires an adapter")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &Store{backend: backend, config: c, slots: admission.New(c.MaxConcurrent), declarations: make(map[declarationKey]*declarationID)}, nil
}
func (s *Store) bind(name Name, version Version, id *declarationID) error {
	if s == nil || s.slots == nil {
		return safeerror.NewFault(fault.Invalid, "Redis data binding requires a store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := declarationKey{name, version}
	old, exists := s.declarations[key]
	if exists && old != id {
		return safeerror.NewFault(fault.Duplicate, "Redis data name/version has another declaration")
	}
	if !exists && len(s.declarations) >= s.config.MaxDeclarations {
		return safeerror.NewFault(fault.Invalid, "Redis data declaration capacity reached")
	}
	s.declarations[key] = id
	return nil
}
func (s *Store) execute(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.slots == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "Redis data operation requires a bound store and context")
	}
	op, cancel := context.WithTimeout(ctx, s.config.Timeout)
	defer cancel()
	if err := op.Err(); err != nil {
		return err
	}
	// A full store queues in FIFO order for at most admission.Wait(Timeout) and
	// the operation deadline, then reports retryable fault.Overloaded.
	if err := s.slots.Acquire(op, admission.Wait(s.config.Timeout), nil); err != nil {
		return err
	}
	defer s.slots.Release()
	err := callback.Isolated("Redis data operation", func() error {
		if err := op.Err(); err != nil {
			return err
		}
		return fn(op)
	})
	if err != nil {
		return err
	}
	return op.Err()
}
