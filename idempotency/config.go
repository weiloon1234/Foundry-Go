package idempotency

import (
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"time"
)

// Config bounds one store. MaxRetainedPerCaller counts a caller's unexpired
// outcomes across its operations; expired outcomes no longer consume quota.
// The check is a bounded indexed read after the claim and does not serialize a
// caller's operations, so concurrently executing new operations of one caller
// can each pass it: retention may exceed the quota by at most that concurrency.
// Replays do not consume quota. MaxActive bounds this process's in-flight work.
//
// PruneInterval schedules the store-owned pruner that Start (and Module) run;
// each sweep removes up to PruneBatch expired outcomes per statement. Zero
// disables automatic pruning; explicit Prune remains available.
type Config struct {
	// Schema is the PostgreSQL schema that holds the migrated foundry_idempotency table. It must be a plain SQL
	// identifier; DefaultConfig uses public and an empty value is refused.
	Schema string
	// MaxActive is how many Run and Prune calls this store instance admits at once, 1 to 1024 (default 32). A call
	// beyond it queues for at most five seconds; Run then returns a retryable Unavailable.
	MaxActive int
	// MaxRetainedPerCaller is one scope's quota of unexpired outcomes, 1 to 100000 (default 1000). At the quota a
	// key without a stored outcome returns Capacity and its handler does not run.
	MaxRetainedPerCaller int
	// MaxKeyBytes is the longest key this store accepts, from MinKeyBytes to the constant MaxKeyBytes (its default).
	// A longer key returns BadKey. The keys http.VerifyWebhook sets are 64 bytes.
	MaxKeyBytes int
	// MaxInputBytes bounds the encoded input of one submission, 1 byte to 1 MiB (default 256 KiB); larger input fails
	// before anything is claimed. An HTTP endpoint also lowers its body limit to it.
	MaxInputBytes int
	// MaxResultBytes bounds the encoded result, 1 byte to 1 MiB (default 256 KiB); over HTTP it covers the stored
	// envelope with a base64 body. A larger result rolls the operation back.
	MaxResultBytes int
	// Timeout is the deadline of one admitted operation and its PostgreSQL statement timeout, 1ms to 5 minutes
	// (default 15s).
	Timeout time.Duration
	// DuplicateWait is how long a submission waits for an uncommitted one with the same key before InProgress, 1ms to
	// Timeout (default 1s). HTTP endpoints also send it as Retry-After.
	DuplicateWait time.Duration
	// Retention is how long after completion an outcome expires, 1 hour to 365 days (default 7 days). An expired
	// outcome still replays until it is pruned.
	Retention time.Duration
	// PruneInterval is the time between automatic pruning sweeps, 1s to 24 hours (default 10 minutes); zero disables
	// automatic pruning.
	PruneInterval time.Duration
	// PruneBatch is how many expired outcomes one sweep statement deletes, 1 to MaxPrune (default 500). Zero is
	// accepted only when PruneInterval is zero.
	PruneBatch int
}

// DefaultConfig returns default PostgreSQL schema, resource, retention and pruning
// settings.
func DefaultConfig() Config {
	return Config{Schema: "public", MaxActive: 32, MaxRetainedPerCaller: 1000, MaxKeyBytes: MaxKeyBytes, MaxInputBytes: 1 << 18, MaxResultBytes: 1 << 18, Timeout: 15 * time.Second, DuplicateWait: time.Second, Retention: 7 * 24 * time.Hour, PruneInterval: 10 * time.Minute, PruneBatch: 500}
}

// Validate checks resource, timeout, retention and pruning bounds.
func (c Config) Validate() error {
	if !sqlname.Valid(c.Schema) || c.MaxActive < 1 || c.MaxActive > 1024 || c.MaxRetainedPerCaller < 1 || c.MaxRetainedPerCaller > 100000 || c.MaxKeyBytes < MinKeyBytes || c.MaxKeyBytes > MaxKeyBytes || c.MaxInputBytes < 1 || c.MaxInputBytes > jsonwire.MaxBytes || c.MaxResultBytes < 1 || c.MaxResultBytes > jsonwire.MaxBytes || c.Timeout < time.Millisecond || c.Timeout > 5*time.Minute || c.DuplicateWait < time.Millisecond || c.DuplicateWait > c.Timeout || c.Retention < time.Hour || c.Retention > 365*24*time.Hour {
		return invalid("invalid idempotency resource bounds")
	}
	if c.PruneInterval != 0 && (c.PruneInterval < time.Second || c.PruneInterval > 24*time.Hour || c.PruneBatch < 1 || c.PruneBatch > MaxPrune) || c.PruneInterval == 0 && (c.PruneBatch < 0 || c.PruneBatch > MaxPrune) {
		return invalid("invalid idempotency pruning bounds")
	}
	return nil
}
