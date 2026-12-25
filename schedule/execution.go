package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/observability"
)

func (s *Scheduler) execute(leader, admit context.Context, index int, id ExecutionID, invocation Invocation, started time.Time) {
	d := s.registry.entries[index]
	base := observability.WithContext(context.Background(), observability.FromContext(leader))
	if attributed, err := attribution.WithContext(base, invocation.Origin); err == nil {
		base = attributed
	}
	observed, span, _ := observability.FromContext(leader).Start(base, observability.Operation{Kind: observability.Schedule, Name: observability.Name(d.id)})
	if observed != nil {
		base = observed
	}
	state, reason := Succeeded, NoReason
	var failure error
	defer func() {
		diagnostic := errordiag.Describe(failure)
		span.EndWithDiagnostic(observability.Result{Outcome: scheduleOutcome(state, reason)}, diagnostic)
		s.reportFinished(base, d, invocation, state, reason, diagnostic, failure)
		// A completed or deliberately skipped occurrence is handled; a cancelled
		// one (stopping, leadership lost) may be replayed by catch-up.
		if state == Succeeded || state == Failed || state == Skipped {
			s.advanceCursor(index, invocation.IntendedAt)
		}
	}()
	invoke := func(owned context.Context) error {
		operation, unlink := contextlink.Link(base, leader, owned)
		defer unlink()
		// Error inspection can execute user-defined Is/Unwrap methods too. Keep
		// outcome classification inside owned callback isolation, and never feed a
		// domain error into the lease layer's coordination-error classification.
		err := callback.Isolated("schedule invocation outcome", func() error {
			state, reason, failure = s.invoke(operation, d, invocation)
			return nil
		})
		if err != nil {
			state, reason, failure = Failed, Panicked, err
		}
		return nil
	}
	if d.options.WithoutOverlap {
		// Timeout/leadership cancellation belongs to the callback context, not this
		// lease's parent. Renew until actual callback exit; do not deliberately
		// admit overlapping work while a known live callback ignores cancellation.
		ran, err := s.overlaps.With(context.Background(), overlapKey{s.config.Group, d.id}, d.options.OverlapTTL, 0, invoke)
		interrupted := false
		if !ran && d.options.CatchUp.Window != 0 {
			ran, interrupted, err = s.awaitOverlap(leader, admit, d, invoke)
		}
		switch {
		case interrupted:
			// Only a stop or a drain ends admission; otherwise leadership ended.
			state, reason = Cancelled, LeadershipLost
			if admit.Err() != nil {
				reason = Stopped
			}
		case !ran:
			state, reason = Skipped, OverlapBusy
			if err != nil {
				state, reason, failure = Failed, CoordinationFailed, err
			}
		case err != nil:
			failure = safeerror.Join("operation failed", failure, err)
			state, reason = coordinationOutcome(state, reason, err)
		}
	} else {
		_ = invoke(leader)
	}
	finished, clockErr := s.readClock()
	if clockErr != nil {
		state, reason = Failed, ClockFailed
	}
	if clockErr != nil || finished.Before(started) {
		finished = started
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	s.status[index].Active--
	for i := len(s.history) - 1; i >= 0; i-- {
		if s.history[i].Execution == id {
			s.history[i].State = state
			s.history[i].Reason = reason
			s.history[i].FinishedAt = finished
			return
		}
	}
	// Admission history may have been evicted while this long-running callback
	// retained its slot. Still retain its terminal result within the same bound.
	s.record(Record{Execution: id, Invocation: invocation, State: state, Reason: reason, StartedAt: started, FinishedAt: finished})
}

// awaitOverlap retries a catch-up occurrence that did not get its overlap lease.
// The holder may be a cancelled or dead run of that occurrence, whose lease expires
// within OverlapTTL, or the lease backend may be away for a moment, so ending it at
// once would record it as handled. The wait ends after Timeout at the latest. When the
// backend gives no answer at all, the first and the last attempt come on top, each up
// to twice the lease operation timeout. interrupted reports that leadership or
// admission ended first.
func (s *Scheduler) awaitOverlap(leader, admit context.Context, d Declaration, invoke func(context.Context) error) (ran, interrupted bool, err error) {
	deadline := time.Now().Add(min(d.options.OverlapTTL+s.leasePoll, d.options.Timeout))
	for {
		pause := time.NewTimer(min(s.leasePoll, time.Until(deadline)))
		select {
		case <-leader.Done():
		case <-admit.Done():
		case <-pause.C:
		}
		pause.Stop()
		if leader.Err() != nil || admit.Err() != nil {
			return false, true, nil
		}
		ran, err = s.overlaps.WithLifetime(leader, context.Background(), overlapKey{s.config.Group, d.id}, d.options.OverlapTTL, 0, invoke)
		if !ran && leader.Err() != nil {
			return false, true, nil
		}
		if ran || !time.Now().Before(deadline) {
			return ran, false, err
		}
	}
}

// coordinationOutcome classifies an invocation whose overlap lease scope ended
// with err.
func coordinationOutcome(state State, reason Reason, err error) (State, Reason) {
	lost := false
	inspection := callback.Isolated("classify schedule coordination", func() error {
		lost = errorgraph.Is(err, lease.ErrLost)
		return nil
	})
	switch {
	case inspection != nil:
		return Failed, CoordinationFailed
	case lost:
		return Failed, OverlapLost
	case state == Succeeded:
		return Failed, CoordinationFailed
	}
	return state, reason
}

func (s *Scheduler) invoke(parent context.Context, d Declaration, invocation Invocation) (State, Reason, error) {
	ctx, err := attribution.WithContext(parent, invocation.Origin)
	if err != nil {
		return Failed, HandlerFailed, err
	}
	ctx, cancel := context.WithTimeout(ctx, d.options.Timeout)
	defer cancel()
	frame := &invocationFrame{scheduler: s, invocation: invocation}
	frame.active.Store(true)
	defer frame.active.Store(false)
	ctx = context.WithValue(ctx, invocationKey{}, frame)
	if detector := s.config.StatementDetector; detector != nil {
		var scope *database.StatementScope
		ctx, scope = detector.Begin(ctx)
		defer s.reportStatements(parent, scope, invocation)
	}
	reason := NoReason
	call := func(label string, handler Handler) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if handler == nil {
			return nil
		}
		return callback.Isolated(label, func() error { return handler(ctx, invocation) })
	}
	if d.options.When != nil && ctx.Err() == nil {
		run := false
		err = callback.Isolated("schedule filter", func() error {
			var err error
			run, err = d.options.When(ctx, invocation)
			return err
		})
		if err == nil && !run && ctx.Err() == nil {
			return Skipped, Filtered, nil
		}
		if err != nil {
			reason = HookFailed
		}
	}
	if err == nil {
		if err = call("before schedule", d.options.Before); err != nil {
			reason = HookFailed
		}
	}
	if err == nil {
		err = call("schedule handler", d.handler)
		if err != nil {
			reason = HandlerFailed
		}
	}
	if err == nil {
		err = call("after schedule", d.options.After)
		if err != nil {
			reason = HookFailed
		}
	}
	err = safeerror.Join("operation failed", err, ctx.Err())
	if err != nil && d.options.Failed != nil {
		failure := err
		hookErr := callback.Isolated("failed schedule", func() error { return d.options.Failed(ctx, invocation, failure) })
		if hookErr != nil && reason == NoReason {
			reason = HookFailed
		}
		err = safeerror.Join("operation failed", err, hookErr)
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return Failed, TimedOut, err
	case parent.Err() != nil:
		if s.Snapshot().Stopping {
			return Cancelled, Stopped, err
		}
		return Cancelled, LeadershipLost, err
	case errorgraph.Is(err, fault.Panicked):
		return Failed, Panicked, err
	case err != nil:
		return Failed, reason, err
	default:
		return Succeeded, NoReason, nil
	}
}
