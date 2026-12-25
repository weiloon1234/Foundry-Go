package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/queuefault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// FailedJob is one terminal failure as the worker finalized it: the complete
// envelope (payload included, so an operator can re-dispatch it), its queue
// and classification. Exceptions includes the final attempt when it was one.
type FailedJob struct {
	// Queue is the queue the job was consumed from.
	Queue Queue
	// Envelope is the failed job with its payload; Dispatcher.Redispatch accepts it.
	Envelope Envelope
	// Reason is the classification the queue applied to the failure.
	Reason Reason
	// Attempts is the number of attempts started when the job failed.
	Attempts uint32
	// Exceptions is the number of attempts that count against Policy.MaxExceptions, with the final
	// one when it counts.
	Exceptions uint32
	// Retries is the number of manual retries applied before this failure.
	Retries uint32
	// FailedAt is when the worker recorded the failure, in UTC by the worker's clock.
	FailedAt time.Time
}

// Format writes a fixed description without exposing the failed payload or attribution.
func (FailedJob) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("failed job")) }

// FailureSink receives terminal failures after the queue confirmed them, for
// example a durable archive (jobs/archive). It runs as an owned callback bounded
// by the worker's OperationTimeout; its error is logged and never changes the
// job's outcome. Recording is at most once per confirmed failure: a crash
// between finalization and recording can miss an entry. A failure is confirmed
// by a worker's finish, including a finish that arrives after the job's lease
// expired at an attempt or delivery limit. It is not recorded when no worker
// returns for the job (for example the process died during the final attempt);
// the queue's failed record remains until retention removes it. For a failure
// reported after the lease expired, Reason is the queue's (AttemptLimit or
// DeliveryLimit) whatever the attempt itself concluded, the handler may have run
// to completion, and Exceptions includes the returning attempt's own error
// although the queue's record does not count it. To mark the application's own
// row when a job failed for good, use Workflow.WithCatch instead, which does not
// depend on a returning worker.
type FailureSink interface {
	// RecordFailure records a confirmed terminal failure without changing its queue outcome.
	RecordFailure(context.Context, FailedJob) error
}

// WithFailureSink attaches a sink to a standalone worker.
func WithFailureSink(sink FailureSink) WorkerOption {
	return func(worker *Worker) error {
		if nilvalue.Is(sink) {
			return safeerror.NewFault(fault.Invalid, "job failure sink is required")
		}
		worker.sinks = append(worker.sinks, sink)
		return nil
	}
}

type failureSinkContribution struct{ sink FailureSink }

func failureSinks(key foundation.Key[*Dispatcher]) foundation.Collection[failureSinkContribution] {
	return foundation.NewCollection[failureSinkContribution](fmt.Sprintf("jobs.failure-sinks.%q", key.Name()))
}

// RegisterFailureSink contributes a sink to every worker kernel consuming the
// dispatcher named by key. id names the sink uniquely for that dispatcher.
func RegisterFailureSink(r *foundation.Registrar, key foundation.Key[*Dispatcher], id string, construct func(foundation.Resolver) (FailureSink, error)) error {
	if construct == nil || r == nil || key.Name() == "" {
		return safeerror.NewFault(fault.Invalid, "job failure sink requires a dispatcher and constructor")
	}
	return foundation.Contribute(r, failureSinks(key), id, func(resolver foundation.Resolver) (failureSinkContribution, error) {
		sink, err := construct(resolver)
		if err != nil {
			return failureSinkContribution{}, err
		}
		if nilvalue.Is(sink) {
			return failureSinkContribution{}, safeerror.NewFault(fault.Invalid, "job failure sink constructor returned nil")
		}
		return failureSinkContribution{sink}, nil
	})
}

// recordFailure hands one confirmed terminal failure to every sink.
func (w *Worker) recordFailure(ctx context.Context, key Key, failed FailedJob) {
	for _, sink := range w.sinks {
		operation, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.config.OperationTimeout)
		err := callback.Isolated("record job failure", func() error { return sink.RecordFailure(operation, failed) })
		cancel()
		if err != nil {
			w.logBackendFailure(ctx, "archive", key, err)
		}
	}
}

// Redispatch submits a copy of envelope as a new job: a fresh execution ID,
// immediate availability, no uniqueness window and no retry deadline, keeping
// its payload, remaining policy and attribution. It is the explicit operator path for archived failures; the
// name/version must be registered with this dispatcher.
// The returned ID is zero when the copy is refused before submission or by the
// queue, for example with ErrQueueFull. After any other error the queue may
// have accepted the job, and its ID is returned beside the error: inspect that
// ID before submitting another copy.
func (d *Dispatcher) Redispatch(ctx context.Context, envelope Envelope) (ExecutionID, error) {
	id, err := model.NewIDAt[Execution](time.Now())
	if err != nil {
		return ExecutionID{}, err
	}
	copied := envelope
	copied.wire.ID = id
	copied.wire.AvailableAt = time.Time{}
	copied.wire.Unique = Uniqueness{}
	copied.wire.Policy = envelope.wire.Policy.snapshot()
	// An operator re-dispatch starts a fresh retry budget and deadline.
	copied.wire.Policy.RetryUntil = time.Time{}
	var submitted ExecutionID
	key, inserted, err := func() (Key, bool, error) {
		release, err := d.begin(ctx)
		if err != nil {
			return Key{}, false, err
		}
		defer release()
		if err := copied.Validate(); err != nil {
			return Key{}, false, err
		}
		if _, err := d.registry.lookup(jobKey{copied.Name(), copied.Version()}); err != nil {
			return Key{}, false, err
		}
		key, err := NewKey(d.config.Namespace, copied.Queue())
		if err != nil {
			return Key{}, false, err
		}
		inserted, err := d.backend.JobEnqueue(ctx, key, copied)
		if !refusedByQueue(err) {
			submitted = id
		}
		return key, inserted, err
	}()
	if err != nil {
		return submitted, err
	}
	if inserted {
		d.runInline(ctx, key)
	}
	return id, nil
}

// refusedByQueue reports an enqueue error that proves the queue took no job.
func refusedByQueue(err error) bool {
	return callback.ErrorIs(err, ErrQueueFull) || callback.ErrorIs(err, ErrQueuePolicy) || callback.ErrorIs(err, queuefault.ErrRefused)
}
