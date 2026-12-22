package cache

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Config bounds one application's typed cache access. Namespace is mandatory.
// MaxValueBytes bounds encoded data; custom codecs may allocate before that check.
type Config struct {
	// Namespace is the application and environment that prefix every key of the store; NewStore requires a
	// valid one. Configured assembly derives a zero value from the application namespace, with a dot and
	// the store name appended to Application.
	Namespace keyspace.Namespace
	// MaxKeyBytes is the most bytes a key codec may return for one key, counted before hashing; a longer
	// key is refused with fault.Invalid. It must be 1 to cache.MaxKeyBytes (4096); DefaultConfig uses
	// 1024.
	MaxKeyBytes int
	// MaxValueBytes is the largest encoded value in bytes: a larger write is refused with fault.Invalid
	// and a larger stored value reads as a miss. It must be positive, at least 20 to bind a counter;
	// DefaultConfig uses 1 MiB. Configured file and PostgreSQL stores also use it as the adapter bound,
	// which must be 20 bytes to 64 MiB.
	MaxValueBytes int
	// MaxDeclarations is the most value, counter and tag families that can be bound to one store; binding
	// one more is refused with fault.Invalid. It must be positive; DefaultConfig uses 256.
	MaxDeclarations int
	// MaxBatchEntries is the most entries or keys one PutMany, GetMany or ForgetMany call may pass,
	// repeats included; more are refused with fault.Invalid. It must be 1 to cache.MaxBatchEntries (256);
	// DefaultConfig uses 64.
	MaxBatchEntries int
	// MaxTags is the most tags one WithTags view or InvalidateTags call may name; more are refused with
	// fault.Invalid. It must be 1 to cache.MaxTags (64); DefaultConfig uses 16.
	MaxTags int
	// MaxFills bounds concurrent coalesced fills (Remember and Flexible) across this
	// store. It is not a loader limit: further misses load without coalescing.
	MaxFills int
	// MaxFillWaiters bounds followers of each coalesced fill (excluding its owner).
	MaxFillWaiters int
	// Timeout bounds each backend step (read, write, metadata) and every other
	// operation. It does not cap Remember or Flexible loaders; LoadTimeout does.
	Timeout time.Duration
	// LoadTimeout bounds one Remember or Flexible loader run; a coalesced run is detached from the
	// requesting caller's cancellation. A call can replace it with WithLoadTimeout.
	LoadTimeout time.Duration
}

// MaxLoadTimeout bounds how long a detached Remember loader can own its fill.
const MaxLoadTimeout = 24 * time.Hour

// DefaultConfig returns bounded cache defaults for the supplied namespace.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace, MaxKeyBytes: 1024, MaxValueBytes: 1 << 20, MaxDeclarations: 256, MaxTags: 16, MaxBatchEntries: 64, MaxFills: 128, MaxFillWaiters: 256, Timeout: 5 * time.Second, LoadTimeout: 30 * time.Second}
}

// Validate checks the namespace and operation limits, returning fault.Invalid for invalid configuration.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxKeyBytes <= 0 || c.MaxKeyBytes > MaxKeyBytes || c.MaxValueBytes <= 0 || c.MaxDeclarations <= 0 || c.MaxBatchEntries <= 0 || c.MaxBatchEntries > MaxBatchEntries || c.MaxTags <= 0 || c.MaxTags > MaxTags || c.MaxFills <= 0 || c.MaxFillWaiters <= 0 || c.Timeout <= 0 || c.LoadTimeout <= 0 || c.LoadTimeout > MaxLoadTimeout {
		return safeerror.NewFault(fault.Invalid, "invalid cache limits")
	}
	return nil
}
