package schedule

import (
	"context"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// RunNow invokes one registered schedule immediately, outside leadership and
// its timing, for operators and tests (the `schedule test` command). The When
// predicate, hooks, timeout and WithoutOverlap protection apply as for a
// scheduled occurrence; calendar filters, catch-up cursors, history and the
// running scheduler's Concurrency do not. A held overlap lease skips the run at
// once, even with CatchUp. The occurrence is the current
// millisecond. The returned record classifies the outcome: a cancelled run is
// Stopped and a lost overlap lease is OverlapLost. The error reports invalid use
// or caller cancellation before overlap acquisition hands off.
func (s *Scheduler) RunNow(ctx context.Context, id ID) (Record, error) {
	if s == nil || s.registry == nil || ctx == nil {
		return Record{}, safeerror.NewFault(fault.Invalid, "schedule run requires an initialized scheduler and context")
	}
	index := slices.IndexFunc(s.registry.entries, func(d Declaration) bool { return d.id == id })
	if index < 0 {
		return Record{}, safeerror.NewFault(fault.Missing, "schedule is not registered")
	}
	if !s.status[index].Enabled {
		return Record{}, safeerror.NewFault(fault.Invalid, "schedule is disabled in this environment")
	}
	started, err := s.readClock()
	if err != nil {
		return Record{}, err
	}
	execution, err := model.NewIDAt[Execution](time.Now())
	if err != nil {
		return Record{}, err
	}
	d := s.registry.entries[index]
	invocation := occurrence(s.namespace, s.config.Group, d.id, started.Truncate(time.Millisecond))
	state, reason := Succeeded, NoReason
	var invoked bool
	run := func(owned context.Context) error {
		operation, unlink := contextlink.Link(ctx, owned)
		defer unlink()
		if err := callback.Isolated("schedule invocation outcome", func() error {
			if d.options.WithoutOverlap && ctx.Err() != nil {
				return nil
			}
			invoked = true
			state, reason, _ = s.invoke(operation, d, invocation)
			return nil
		}); err != nil {
			state, reason = Failed, Panicked
		}
		return nil
	}
	if d.options.WithoutOverlap {
		ran, err := s.overlaps.WithLifetime(ctx, context.WithoutCancel(ctx), overlapKey{s.config.Group, d.id}, d.options.OverlapTTL, 0, run)
		if !invoked && ctx.Err() != nil {
			return Record{}, ctx.Err()
		}
		switch {
		case !ran && err != nil:
			state, reason = Failed, CoordinationFailed
		case !ran:
			state, reason = Skipped, OverlapBusy
		case err != nil:
			state, reason = coordinationOutcome(state, reason, err)
		}
	} else {
		_ = run(ctx)
	}
	// A manual run holds no leadership: its caller or the closing lease manager
	// cancelled it.
	if state == Cancelled && reason == LeadershipLost {
		reason = Stopped
	}
	finished, err := s.readClock()
	if err != nil || finished.Before(started) {
		finished = started
	}
	return Record{Execution: execution, Invocation: invocation, State: state, Reason: reason, StartedAt: started, FinishedAt: finished}, nil
}
