package schedule

import (
	"log/slog"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/lease"
)

// Group isolates independent scheduler elections in one namespace. All replicas
// of a group must deploy the same registry, timing and environment policy.
type Group string

// Config supplies scheduler identity, timing, capacity, history, and shutdown policy.
type Config struct {
	// Group names the leader election: replicas of one lease namespace and Group elect one leader. It is part of
	// occurrence IDs and cursor keys, and must be a semantic name.
	Group Group
	// Clock decides which occurrences are due and stamps records. It is required; DefaultConfig uses
	// clock.System. Leases, timeouts and draining use real time.
	Clock clock.Clock
	// Concurrency is how many scheduled runs can execute at once in this process, 1 to 4096; RunNow is not
	// counted. DefaultConfig uses 16.
	Concurrency int
	// MaxHistory is how many records Snapshot.History keeps, dropping the oldest; 1 to 65536.
	// DefaultConfig uses 1024.
	MaxHistory int
	// MaxPerTick is the most runs started or skipped in one tick, apart from backlog summaries; the rest wait
	// for the next tick. 1 to 4096; DefaultConfig uses 256.
	MaxPerTick int
	// PollInterval is how often the leader looks for due occurrences (unless Wake is set) and the pause before
	// contending for leadership again. Above zero, at most 1 minute; DefaultConfig uses 100 milliseconds.
	PollInterval time.Duration
	// LeadershipTTL is the duration of the leadership lease, renewed while held; 10 milliseconds to 24 hours.
	// DefaultConfig uses 30 seconds.
	LeadershipTTL time.Duration
	// Grace bounds lateness for schedules without catch-up. Older occurrences are
	// skipped. Process startup itself skips all missed occurrences by default.
	Grace time.Duration
	// CapacityWait lets a due occurrence wait for a free execution slot when
	// Concurrency is exhausted, before it is skipped as CapacityReached.
	CapacityWait time.Duration
	// DrainTimeout is the graceful-shutdown budget. When Run's context ends or
	// Drain is called, admission stops while running tasks keep leadership and
	// overlap leases for up to DrainTimeout; they are then cancelled. Zero
	// cancels immediately. Keep it within the application shutdown timeout. A
	// catch-up run still waiting for its overlap lease is cancelled when the
	// drain starts.
	DrainTimeout time.Duration
	// Logger receives skipped occurrences, failed and cancelled invocations,
	// trouble with the leadership lease and a clock that moved back, with redacted
	// diagnostics. Module uses the application logger when it is nil.
	Logger *slog.Logger
	// Wake optionally replaces the polling ticker for controlled application time.
	// The caller owns the channel; closing it stops Run with an error. Leadership
	// and overlap heartbeats still use real safety time independent of this clock.
	Wake <-chan struct{}
	// StatementDetector optionally opens one repeated-statement scope per run,
	// including RunNow, and reports violations to the scheduler's logger. Without
	// a logger nothing is reported. Install the same detector on the pools.
	StatementDetector *database.StatementDetector
	// FailureText adds application error text, bounded to 4 KiB, to the log record
	// of a failed run. The text never reaches observations, telemetry or error
	// reporters. The grant's type is internal: configured application assembly
	// supplies it for http.failure_text.enabled. The zero value adds no text.
	FailureText failuretext.Grant
}

// DefaultConfig returns the default scheduler settings for group using the system clock.
func DefaultConfig(group Group) Config {
	return Config{Group: group, Clock: clock.System{}, Concurrency: 16, MaxHistory: 1024, MaxPerTick: 256, PollInterval: 100 * time.Millisecond, LeadershipTTL: 30 * time.Second, Grace: time.Second, CapacityWait: 5 * time.Second, DrainTimeout: 5 * time.Second}
}

// Validate checks scheduler identity, clock, capacity and timing bounds, including the leadership duration.
func (c Config) Validate() error {
	if !identifier.Semantic(string(c.Group)) || nilvalue.Is(c.Clock) || c.Concurrency < 1 || c.Concurrency > 4096 || c.MaxHistory < 1 || c.MaxHistory > 65536 || c.MaxPerTick < 1 || c.MaxPerTick > 4096 || c.PollInterval <= 0 || c.PollInterval > time.Minute || c.Grace < 0 || c.Grace > 24*time.Hour || c.CapacityWait < 0 || c.CapacityWait > time.Hour || c.DrainTimeout < 0 || c.DrainTimeout > time.Hour {
		return safeerror.NewFault(fault.Invalid, "invalid scheduler configuration")
	}
	return lease.ValidateDuration(c.LeadershipTTL)
}

// ValidateShutdown checks that the graceful drain fits within the owning
// application's shutdown timeout, leaving time to release leadership.
func (c Config) ValidateShutdown(timeout time.Duration) error {
	if timeout <= 0 || c.DrainTimeout >= timeout {
		return safeerror.NewFault(fault.Invalid, "scheduler drain timeout must be shorter than the application shutdown timeout")
	}
	return nil
}
