package jobs

import (
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
)

// Subscription gives a queue a positive share of reservation opportunities.
// Weights provide bounded service for lower-priority queues under steady load;
// they do not preempt running work or promise globally strict priority ordering.
type Subscription struct {
	// Queue is a queue the worker consumes; each can be listed once.
	Queue Queue
	// Weight is how many of each round of reservations try this queue first. It must be positive, and
	// all weights together at most 1024.
	Weight uint16
}

// WorkerConfig bounds one worker kernel. PollInterval is the first idle wait;
// consecutive empty reservations double it up to MaxPollInterval, and a local
// enqueue through the same backend wakes idle loops immediately. Zero
// MaxPollInterval keeps a fixed PollInterval.
//
// DrainTimeout is the graceful-shutdown budget: when Run's context ends or Drain
// is called, reservations stop while admitted handlers keep their heartbeats and
// run for up to DrainTimeout before cancellation. Zero cancels immediately. Keep
// DrainTimeout plus OperationTimeout within the application shutdown timeout.
//
// FailureBackoff caps the jittered exponential wait after backend failures;
// each wait lasts at least PollInterval. Local enqueue can end the remaining
// backoff early without resetting failures. The worker logs failures and keeps
// running. RetryUnregistered treats an unknown job
// name/version as transient (for example during a rolling deploy): it consumes
// attempts under the envelope's own retry policy before failing as unregistered.
type WorkerConfig struct {
	// FailureLog writes failed attempts and backend failures to the worker's logger;
	// DefaultWorkerConfig sets true.
	FailureLog bool
	// RetryUnregistered retries a job that has no handler here, using the job's own attempts and
	// backoff; false fails it at once with reason Unregistered. DefaultWorkerConfig sets true.
	RetryUnregistered bool
	// Namespace must equal the dispatcher's namespace. In application settings zero takes the job
	// connection's.
	Namespace keyspace.Namespace
	// Queues lists the 1 to 64 queues to consume. In application settings an empty list takes the
	// connection's default queue.
	Queues []Subscription `config:",json"`
	// Concurrency is the most jobs handled at once, from 1 to 4096; DefaultWorkerConfig sets 4.
	Concurrency int
	// LeaseDuration is how long a reservation lasts without renewal, from 10ms to 24h;
	// DefaultWorkerConfig sets 30s. A crashed worker's job is redelivered after it ends.
	LeaseDuration time.Duration
	// HeartbeatInterval is how often the lease of a job in progress is renewed: above zero and at most
	// a third of LeaseDuration; DefaultWorkerConfig sets 5s.
	HeartbeatInterval time.Duration
	// OperationTimeout bounds each backend call of the worker and each failure sink call: above zero
	// and at most a third of LeaseDuration; DefaultWorkerConfig sets 5s.
	OperationTimeout time.Duration
	// PollInterval is the wait after the first empty reservation: above zero and at most 1m;
	// DefaultWorkerConfig sets 100ms.
	PollInterval time.Duration
	// MaxPollInterval caps the doubling idle wait: zero keeps PollInterval, otherwise from
	// PollInterval to 1m; DefaultWorkerConfig sets 1s.
	MaxPollInterval time.Duration
	// DrainTimeout is how long admitted handlers may run after a drain begins, from 0 (cancel at once)
	// to 1h; DefaultWorkerConfig sets 5s.
	DrainTimeout time.Duration
	// FailureBackoff caps the growing wait after backend failures, from 0 to 10m; DefaultWorkerConfig
	// sets 30s. Each wait lasts at least PollInterval.
	FailureBackoff time.Duration
}

// DefaultWorkerConfig returns default worker settings with equal reservation weight for each supplied queue.
func DefaultWorkerConfig(namespace keyspace.Namespace, queues ...Queue) WorkerConfig {
	subscriptions := make([]Subscription, len(queues))
	for i, queue := range queues {
		subscriptions[i] = Subscription{Queue: queue, Weight: 1}
	}
	return WorkerConfig{FailureLog: true, RetryUnregistered: true, Namespace: namespace, Queues: subscriptions, Concurrency: 4, LeaseDuration: 30 * time.Second, HeartbeatInterval: 5 * time.Second, OperationTimeout: 5 * time.Second, PollInterval: 100 * time.Millisecond, MaxPollInterval: time.Second, DrainTimeout: 5 * time.Second, FailureBackoff: 30 * time.Second}
}

// Validate checks namespace, queue weights, concurrency, leases, polling, drain, and failure-backoff bounds.
func (c WorkerConfig) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if err := lease.ValidateDuration(c.LeaseDuration); err != nil {
		return err
	}
	if c.Concurrency <= 0 || c.Concurrency > 4096 || len(c.Queues) == 0 || len(c.Queues) > 64 || c.PollInterval <= 0 || c.PollInterval > time.Minute || c.HeartbeatInterval <= 0 || c.HeartbeatInterval > c.LeaseDuration/3 || c.OperationTimeout <= 0 || c.OperationTimeout > c.LeaseDuration/3 {
		return safeerror.NewFault(fault.Invalid, "invalid worker concurrency, queues or timing bounds")
	}
	if c.MaxPollInterval < 0 || c.MaxPollInterval > time.Minute || c.MaxPollInterval != 0 && c.MaxPollInterval < c.PollInterval || c.DrainTimeout < 0 || c.DrainTimeout > time.Hour || c.FailureBackoff < 0 || c.FailureBackoff > 10*time.Minute {
		return safeerror.NewFault(fault.Invalid, "invalid worker idle, drain or failure backoff bounds")
	}
	seen := make(map[Queue]bool)
	total := 0
	for _, queue := range c.Queues {
		if err := queue.Queue.Validate(); err != nil {
			return err
		}
		if queue.Weight == 0 || seen[queue.Queue] {
			return safeerror.NewFault(fault.Invalid, "worker queues require unique names and positive weights")
		}
		seen[queue.Queue] = true
		total += int(queue.Weight)
	}
	if total > 1024 {
		return safeerror.NewFault(fault.Invalid, "worker queue weight capacity exceeded")
	}
	return nil
}

// ValidateShutdown checks that a graceful drain plus its final acknowledgement
// fits within the owning application's shutdown timeout. Assembly calls this
// with the configured application timeout before any worker starts.
func (c WorkerConfig) ValidateShutdown(timeout time.Duration) error {
	if timeout <= 0 || c.DrainTimeout+c.OperationTimeout > timeout {
		return safeerror.NewFault(fault.Invalid, "worker drain timeout plus operation timeout must fit within the application shutdown timeout")
	}
	return nil
}
func (c WorkerConfig) snapshot() WorkerConfig { c.Queues = slices.Clone(c.Queues); return c }
