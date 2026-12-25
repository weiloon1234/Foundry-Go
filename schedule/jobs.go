package schedule

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
)

// JobTarget preserves definition routing. Each occurrence becomes a stable
// queue execution ID; retention must cover the recovery/catch-up window.
//
// The schedule's run ends when the queue has accepted the job, so
// Options.WithoutOverlap and Options.Timeout cover only the dispatch. Use
// jobs.WithoutOverlapping to keep two runs of the job itself apart.
func JobTarget[P any](dispatcher *jobs.Dispatcher, definition jobs.Definition[P], build func(context.Context, Invocation) (P, error)) (Handler, error) {
	if dispatcher == nil {
		return nil, safeerror.NewFault(fault.Invalid, "schedule job target requires dispatcher")
	}
	if err := definition.Validate(); err != nil {
		return nil, err
	}
	return jobTarget(build, func(ctx context.Context, payload P, options jobs.Options[P]) error {
		_, err := definition.Dispatch(ctx, dispatcher, payload, options)
		return err
	})
}

// ConnectionJobTarget routes each dispatch through connection: an empty queue
// selects its configured default queue and a nonempty one selects that queue.
// The bound job and explicit options retain the concrete payload type throughout.
// As with JobTarget, WithoutOverlap and Timeout cover only the dispatch.
func ConnectionJobTarget[P any](connection *jobs.Connection, definition jobs.Definition[P], queue jobs.Queue, build func(context.Context, Invocation) (P, error)) (Handler, error) {
	bound, err := definition.On(connection)
	if err != nil {
		return nil, err
	}
	if queue != "" {
		if err := queue.Validate(); err != nil {
			return nil, err
		}
	}
	return jobTarget(build, func(ctx context.Context, payload P, options jobs.Options[P]) error {
		options.Queue = queue
		_, err := bound.Dispatch(ctx, payload, options)
		return err
	})
}
func jobTarget[P any](build func(context.Context, Invocation) (P, error), dispatch func(context.Context, P, jobs.Options[P]) error) (Handler, error) {
	if build == nil {
		return nil, safeerror.NewFault(fault.Invalid, "schedule job target requires payload builder")
	}
	return func(ctx context.Context, invocation Invocation) error {
		if invocation.Occurrence.IsZero() {
			return safeerror.NewFault(fault.Invalid, "scheduled job requires an occurrence identity")
		}
		payload, err := build(ctx, invocation)
		if err != nil {
			return err
		}
		id := model.IDFromBytes[jobs.ExecutionOf[P]](invocation.Occurrence.Bytes())
		return dispatch(ctx, payload, jobs.Options[P]{ID: id})
	}, nil
}
