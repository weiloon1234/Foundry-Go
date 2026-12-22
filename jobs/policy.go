package jobs

import (
	rand "math/rand/v2"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// MaxAttempts is the largest Policy.Attempts, and the most entries Policy.Backoff can hold.
const MaxAttempts = 1000

// MaxDelay is the longest retry or release delay, schedule lead time, uniqueness window and queue
// retention.
const MaxDelay = 365 * 24 * time.Hour

// MaxTimeout is the longest Policy.Timeout.
const MaxTimeout = 24 * time.Hour

// MaxEnvelopeBytes is the largest encoded envelope, payload and metadata together, 1 MiB; a larger one
// is refused.
const MaxEnvelopeBytes = value.JSONMaxBytes

// MaxPayloadBytes is the largest payload JSON, 960 KiB, counted after encryption for an Encrypted
// definition; a larger one is refused.
const MaxPayloadBytes = MaxEnvelopeBytes - (64 << 10)

// Policy owns delivery defaults for one declared job. Backoff contains retry
// delays after failures; attempts beyond the slice use its final delay. Jitter
// is the minimum retry spread: a retry adds a uniformly selected duration in
// [0, max(Jitter, delay/5)], bounded by MaxDelay, so long delays spread out
// proportionally. Zero Jitter disables jitter entirely.
// Each snapshot owns its Backoff slice. Attempts count started executions,
// including those whose worker subsequently disappears.
//
// MaxExceptions fails the job once that many attempts ended with a handler
// error, panic or timeout, even while Attempts remain; zero disables it. The
// built-in backends count exceptions per record; a custom backend that does not
// report Reservation.Exceptions makes only MaxExceptions 1 effective.
// RetryUntil is an absolute deadline for invoking the handler. An attempt
// admitted before the deadline may still be counted. Declared policies
// normally leave it zero and dispatches set it with Options.RetryUntil.
type Policy struct {
	// Queue is the default queue of the job; it must be a semantic name, and Options.Queue overrides it per dispatch.
	// It applies to Definition.Dispatch and Capture. A dispatch through Definition.On ignores it and uses the
	// connection's default queue unless Options.Queue is set.
	Queue Queue `json:"queue"`
	// Attempts is the most executions a job may start, from 1 to MaxAttempts.
	Attempts uint32 `json:"attempts"`
	// Timeout bounds one attempt's handler context; it must be positive and at most MaxTimeout.
	Timeout time.Duration `json:"timeout"`
	// Backoff lists the retry delay after each failed attempt, the last entry repeating for later attempts. It needs 1 to MaxAttempts entries, each at most MaxDelay minus Jitter.
	Backoff []time.Duration `json:"backoff"`
	// Jitter is the lower bound of the retry spread: each retry adds a random duration between 0 and max(Jitter, delay/5), capped at MaxDelay. It is from 0 to MaxDelay; zero disables jitter.
	Jitter time.Duration `json:"jitter"`
	// MaxExceptions fails the job with ExceptionLimit once this many attempts ended with a handler
	// error, panic or timeout. Zero disables it; it may not exceed Attempts.
	MaxExceptions uint32 `json:"max_exceptions,omitzero"`
	// RetryUntil is the deadline for invoking the handler; after it the job fails with RetryExpired.
	// Zero sets none; a set value needs a year from 1970 to 9999.
	RetryUntil time.Time `json:"retry_until,omitzero"`
}

// DefaultPolicy returns the default policy for queue: 5 attempts, a 5 minute
// timeout, retry delays of 5s, 30s, 1m and 5m (the last delay repeats for any
// further attempt) and a 1s jitter floor (the random spread is at least 1s and at
// least a fifth of the delay). MaxExceptions and RetryUntil are left zero.
func DefaultPolicy(queue Queue) Policy {
	return Policy{Queue: queue, Attempts: 5, Timeout: 5 * time.Minute,
		Backoff: []time.Duration{5 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}, Jitter: time.Second}
}

// Validate checks queue, attempt, timeout, backoff, exception-limit, and retry-deadline bounds.
func (p Policy) Validate() error {
	if err := p.Queue.Validate(); err != nil {
		return err
	}
	if p.Attempts == 0 || p.Attempts > MaxAttempts || p.Timeout <= 0 || p.Timeout > MaxTimeout || len(p.Backoff) == 0 || len(p.Backoff) > MaxAttempts || p.Jitter < 0 || p.Jitter > MaxDelay {
		return safeerror.NewFault(fault.Invalid, "invalid job attempt, timeout or retry bounds")
	}
	for _, delay := range p.Backoff {
		if delay < 0 || delay > MaxDelay-p.Jitter {
			return safeerror.NewFault(fault.Invalid, "invalid job retry delay")
		}
	}
	if p.MaxExceptions > p.Attempts || !p.RetryUntil.IsZero() && (p.RetryUntil.Year() < 1970 || p.RetryUntil.Year() > 9999) {
		return safeerror.NewFault(fault.Invalid, "invalid job exception limit or retry deadline")
	}
	return nil
}

func (p Policy) snapshot() Policy { p.Backoff = slices.Clone(p.Backoff); return p }
func (p Policy) same(other Policy) bool {
	return p.Queue == other.Queue && p.Attempts == other.Attempts && p.Timeout == other.Timeout && p.Jitter == other.Jitter && slices.Equal(p.Backoff, other.Backoff) &&
		p.MaxExceptions == other.MaxExceptions && p.RetryUntil.Equal(other.RetryUntil)
}

// RetryDelay excludes jitter so tests and operators can inspect the schedule.
func (p Policy) RetryDelay(attempt uint32) (time.Duration, error) {
	if err := p.Validate(); err != nil {
		return 0, err
	}
	if attempt == 0 {
		return 0, safeerror.NewFault(fault.Invalid, "retry requires a started attempt")
	}
	return p.Backoff[min(int(attempt)-1, len(p.Backoff)-1)], nil
}

// jittered spreads a retry delay proportionally so a burst of failures does not
// retry in lockstep. Jitter is the minimum spread; zero disables jitter.
func (p Policy) jittered(delay time.Duration) time.Duration {
	if p.Jitter <= 0 {
		return delay
	}
	spread := max(p.Jitter, delay/5)
	return min(MaxDelay, delay+rand.N(spread+1))
}
