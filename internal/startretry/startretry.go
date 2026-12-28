// Package startretry waits at start for a server that is away for a moment. The database
// pool and the Redis client share it, so both survive the same restart of a machine.
package startretry

import (
	"context"
	"log/slog"
	rand "math/rand/v2"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	initialDelay = 100 * time.Millisecond
	maximumDelay = 2 * time.Second
)

// State names a step of the check in log records.
type State string

const (
	Started  State = "started"
	Attempt  State = "attempt"
	Ready    State = "ready"
	Retry    State = "retry"
	Failed   State = "failed"
	Canceled State = "canceled"
)

// Record describes one step. Attempt counts from 1 and is 0 before the first one;
// Wait is the pause before the next attempt.
type Record struct {
	State   State
	Level   slog.Level
	Attempt int
	Elapsed time.Duration
	Wait    time.Duration
	Err     error
}

// Check is one connection check at start.
type Check struct {
	// Budget is the time for all attempts together; zero makes one attempt.
	Budget time.Duration
	// Timeout bounds one attempt, together with what remains of Budget.
	Timeout time.Duration
	// Connect makes one attempt. Classify turns its error, and that of a canceled wait,
	// into the error that Run returns and records; it gets the context that they ran under.
	Connect  func(context.Context) error
	Classify func(context.Context, error) error
	// Transient reports whether a classified failure can be over a moment later.
	Transient func(error) bool
	Record    func(Record)
}

// Run repeats the attempt with jittered exponential delays until it succeeds, fails for
// a lasting reason, the budget is used up or ctx ends.
func (c Check) Run(ctx context.Context) error {
	started := time.Now()
	deadline := started.Add(c.Budget)
	record := func(level slog.Level, state State, attempt int, wait time.Duration, err error) {
		c.Record(Record{State: state, Level: level, Attempt: attempt, Elapsed: time.Since(started), Wait: wait, Err: err})
	}
	record(slog.LevelInfo, Started, 0, 0, nil)
	delay := initialDelay
	var reason error
	for attempt := 1; ; attempt++ {
		record(slog.LevelDebug, Attempt, attempt, 0, nil)
		// Without a budget the single attempt keeps its full timeout.
		timeout := c.Timeout
		if c.Budget != 0 {
			timeout = min(timeout, time.Until(deadline))
		}
		connect, cancel := context.WithTimeout(ctx, timeout)
		err := c.Classify(connect, c.Connect(connect))
		// The end of the budget can leave an attempt a moment that is too short to reach any
		// server. Its deadline says nothing, so the failure before it stays the answer.
		if err != nil && reason != nil && timeout < min(c.Timeout, initialDelay) && connect.Err() != nil && ctx.Err() == nil {
			err = reason
		}
		cancel()
		if err == nil {
			record(slog.LevelInfo, Ready, attempt, 0, nil)
			return nil
		}
		wait := delay/2 + rand.N(delay/2+1)
		if ctx.Err() != nil || !c.Transient(err) || time.Now().Add(wait).After(deadline) {
			record(slog.LevelError, Failed, attempt, 0, err)
			return err
		}
		record(slog.LevelWarn, Retry, attempt, wait, err)
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			canceled := c.Classify(ctx, ctx.Err())
			record(slog.LevelError, Canceled, attempt, 0, canceled)
			return safeerror.Join("operation failed", err, canceled)
		}
		// A late timer must not start an attempt whose expired context would
		// replace this failure with its own deadline.
		if !time.Now().Before(deadline) {
			record(slog.LevelError, Failed, attempt, 0, err)
			return err
		}
		reason = err
		delay = min(delay*2, maximumDelay)
	}
}
