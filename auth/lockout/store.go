package lockout

import (
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Config bounds all key encoding, backend calls and credential callbacks held by
// a borrowing store. Timeout must fit the intended verification work. A callback
// retaining control after cancellation also retains its concurrency slot.
type Config struct {
	// Namespace separates this application's and environment's lockout keys in a shared backend. NewStore
	// requires it.
	Namespace keyspace.Namespace
	// MaxKeyBytes bounds one encoded login key, from 1 to keyspace.MaxKeyBytes (DefaultConfig: 1024); a
	// longer key is refused with fault.Invalid.
	MaxKeyBytes int
	// MaxDeclarations is how many family names Bind can register on the store, from 1 to 65536
	// (DefaultConfig: 256).
	MaxDeclarations int
	// MaxConcurrent is how many throttle operations run at once, from 1 to 65536 (DefaultConfig: 128). Run
	// holds its slot through the verify callback. Excess calls queue for at most min(Timeout, 5s), then
	// fail with fault.Overloaded.
	MaxConcurrent int
	// Timeout bounds one admitted operation, including the verify callback (DefaultConfig: 10s), so it must
	// fit password hashing. Zero or negative is refused.
	Timeout time.Duration
}

// DefaultConfig returns default key, declaration, concurrency and timeout bounds for
// namespace.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace, MaxKeyBytes: 1024, MaxDeclarations: 256, MaxConcurrent: 128, Timeout: 10 * time.Second}
}

// Validate checks the namespace and key, declaration, concurrency and timeout bounds.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxKeyBytes < 1 || c.MaxKeyBytes > keyspace.MaxKeyBytes || c.MaxDeclarations < 1 || c.MaxDeclarations > 65536 || c.MaxConcurrent < 1 || c.MaxConcurrent > 65536 || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid lockout store bounds")
	}
	return nil
}

// Store borrows a backend without I/O or background work. One store may bind
// distinct password, MFA and recovery declarations; names isolate their policy.
type Store struct {
	backend      Backend
	config       Config
	gate         *credential.Gate
	mu           sync.Mutex
	declarations map[Name]*declarationID
}

// NewStore validates and borrows backend and creates bounded operation admission and a
// declaration registry.
func NewStore(backend Backend, config Config) (*Store, error) {
	if nilvalue.Is(backend) {
		return nil, safeerror.NewFault(fault.Invalid, "lockout requires a backend")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Store{backend: backend, config: config, gate: credential.NewGate(config.MaxConcurrent, config.Timeout), declarations: make(map[Name]*declarationID)}, nil
}

// Namespace returns the configured namespace, or its zero value for a nil store.
func (s *Store) Namespace() keyspace.Namespace {
	if s == nil {
		return keyspace.Namespace{}
	}
	return s.config.Namespace
}
