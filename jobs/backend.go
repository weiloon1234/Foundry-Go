package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/value"
)

// State describes an authority's retained execution record.
type State string

const (
	// Waiting is an execution queued for a worker; a Result with this state releases the job or schedules its retry.
	Waiting State = "waiting"
	// Blocked is a workflow member that waits for other members to finish before it can be queued.
	Blocked State = "blocked"
	// Reserved is leased to a worker that has not started an attempt. Payload decoding and the
	// pre-attempt checks run in this state.
	Reserved State = "reserved"
	// Running is leased to a worker with a started and counted attempt.
	Running State = "running"
	// Succeeded is terminal: the handler returned nil, or Skip or SkipOnOverlap completed the job
	// without running it.
	Succeeded State = "succeeded"
	// Failed is terminal and is not retried automatically. An independent failed job can be retried
	// manually.
	Failed State = "failed"
	// Cancelled is terminal: cancellation was requested, an earlier workflow member did not succeed,
	// or a workflow callback was not triggered.
	Cancelled State = "cancelled"
)

// Terminal reports whether the state is Succeeded, Failed, or Cancelled.
func (s State) Terminal() bool { return s == Succeeded || s == Failed || s == Cancelled }

// Reason is a bounded operational classification, never arbitrary handler error
// text or a serialized panic. Inspect handler failures through explicit callbacks.
type Reason string

const (
	// NoReason marks an ordinary step, such as enqueue, reservation, start or success.
	NoReason Reason = ""
	// HandlerFailed reports an attempt error with no more specific reason, from the handler, its
	// middleware, Admission, Skip, Throttle or Overlap. An error marked with Permanent reports it too.
	HandlerFailed Reason = "handler_failed"
	// HandlerPanicked reports an attempt whose handler or another execution callback panicked or
	// exited its goroutine.
	HandlerPanicked Reason = "handler_panicked"
	// PayloadInvalid fails a job without retry: its payload does not decode into the registered type,
	// or its captured attribution or trace is invalid.
	PayloadInvalid Reason = "payload_invalid"
	// Unregistered reports a name and version the worker has no handler for.
	// WorkerConfig.RetryUnregistered decides whether the job is retried.
	Unregistered Reason = "unregistered"
	// AttemptLimit fails a job whose attempts are used up with no other cause recorded, such as a
	// lease that expired during the last attempt. A handler error on the last attempt keeps its own
	// reason.
	AttemptLimit Reason = "attempt_limit"
	// LeaseExpired records that a lease ran out, for example because its worker stopped, and the job
	// returned to Waiting.
	LeaseExpired Reason = "lease_expired"
	// TimedOut reports an attempt that returned an error after its Policy.Timeout deadline passed.
	TimedOut Reason = "timed_out"
	// CancelRequested reports that cancellation was requested for the job or its workflow.
	CancelRequested Reason = "cancel_requested"
	// WorkerStopped releases a job because its worker was stopping or could not confirm that the
	// attempt started. The attempt is not consumed.
	WorkerStopped Reason = "worker_stopped"
	// RateLimited releases a job because Admission, Throttle or Overlap asked for a delay. No attempt
	// is consumed.
	RateLimited Reason = "rate_limited"
	// DependencyFailed cancels a chain step or a batch completion because an earlier member did not
	// succeed.
	DependencyFailed Reason = "dependency_failed"
	// ManuallyRetried records that a manual retry returned a failed job to Waiting.
	ManuallyRetried Reason = "manually_retried"
	// DeliveryLimit fails a job whose reservations repeatedly expired before an
	// attempt started, such as a payload that crashes its process while decoding.
	DeliveryLimit Reason = "delivery_limit"
	// ExceptionLimit fails a job that reached Policy.MaxExceptions.
	ExceptionLimit Reason = "exception_limit"
	// RetryExpired fails a job whose Policy.RetryUntil deadline passed.
	RetryExpired Reason = "retry_expired"
	// NotTriggered cancels a workflow catch job when no member failed.
	NotTriggered Reason = "not_triggered"
)

// exception reports reasons counted against Policy.MaxExceptions.
func (r Reason) exception() bool {
	return r == HandlerFailed || r == HandlerPanicked || r == TimedOut || r == ExceptionLimit
}

// CountsException reports whether a finished attempt with this reason is a
// handler exception for Policy.MaxExceptions. Backends increment their per-record
// exception counter when they apply such a result.
func (r Reason) CountsException() bool { return r.exception() }

// Validate checks that the reason is a recognized operational classification.
func (r Reason) Validate() error {
	switch r {
	case NoReason, HandlerFailed, HandlerPanicked, PayloadInvalid, Unregistered, AttemptLimit, LeaseExpired, TimedOut, CancelRequested, WorkerStopped, RateLimited, DependencyFailed, ManuallyRetried, DeliveryLimit, ExceptionLimit, RetryExpired, NotTriggered:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "invalid job failure classification")
}

// Target is the complete adapter address for a retained dispatch. Cancellation
// compares all fields atomically, including after a deduplication record expires.
type Target struct {
	// ID is the dispatch identity of the job, as returned in its Receipt.
	ID ExecutionID
	// Name must equal the retained job's name, or a cancel, forget or retry changes nothing.
	Name Name
	// Version must equal the retained job's payload version, or a cancel, forget or retry changes
	// nothing.
	Version Version
}

// Validate checks the nonzero identity, semantic name, and positive payload version.
func (t Target) Validate() error {
	if t.ID.IsZero() || !identifier.Semantic(string(t.Name)) || t.Version == 0 {
		return safeerror.NewFault(fault.Invalid, "invalid job target")
	}
	return nil
}

// Ownership identifies one reservation, not just its stable dispatch identity.
// Backends must atomically compare its owner AND live expiry on every mutation.
// These adapter values must never be carried in a job payload or logged.
type Ownership struct {
	id    ExecutionID
	owner lease.Owner
}

// NewOwnership validates a dispatch identity and reservation owner token.
func NewOwnership(id ExecutionID, owner lease.Owner) (Ownership, error) {
	result := Ownership{id: id, owner: owner}
	return result, result.Validate()
}

// ID returns the stable dispatch identity associated with this reservation.
func (p Ownership) ID() ExecutionID { return p.id }

// Owner returns the opaque reservation token for adapter ownership checks.
func (p Ownership) Owner() lease.Owner { return p.owner }

// Validate checks the dispatch identity and nonzero owner token.
func (p Ownership) Validate() error {
	if p.id.IsZero() {
		return safeerror.NewFault(fault.Invalid, "job ownership requires a dispatch identity")
	}
	return p.owner.Validate()
}

// Format writes a fixed description without exposing the reservation owner token.
func (Ownership) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("job ownership")) }

// Reservation is returned only after an atomic ready-to-leased transition.
// Attempts excludes the reserved attempt until JobStart confirms it.
// Reservation.Exceptions counts attempts that ended as handler exceptions
// (Reason.CountsException) for Policy.MaxExceptions.
type Reservation struct {
	// Retries is the number of manual retries applied to the job.
	Retries uint32
	// Envelope is the accepted job to execute, payload included.
	Envelope Envelope
	// Ownership is the proof of this reservation that JobStart, JobRenew and JobFinish require.
	Ownership Ownership
	// Attempts is the number of attempts started before this reservation. The worker expects JobStart
	// to return one more.
	Attempts uint32
	// Exceptions is the number of earlier attempts that counted against Policy.MaxExceptions.
	Exceptions uint32
	// ExpiresAt is when the lease ends unless it is renewed, by the queue's clock.
	ExpiresAt time.Time
}

// LeaseStatus distinguishes loss from a cancellation request. A canceled job
// remains leased while its handler exits; cancellation is not immediate release.
type LeaseStatus struct {
	// Owned is false when the reservation expired or was superseded. The worker then cancels the
	// handler with ErrOwnershipLost.
	Owned bool
	// CancellationRequested makes the worker cancel the handler context with cause ErrCancelled. The
	// lease stays until the handler returns.
	CancellationRequested bool
}

// Result is applied once by the current owner. Waiting schedules retry/release;
// Succeeded and Failed finish execution. Cancellation requests take precedence.
// Retrying does not replace the stable ID or reset the attempt counter.
//
// Refund returns a started attempt to the budget because the worker interrupted
// it (shutdown or drain deadline) rather than the job failing. It is valid only
// with State Waiting. Built-in backends decrement a running record's attempts;
// a custom backend that ignores it consumes the attempt.
type Result struct {
	// State is Waiting to release or retry the job, or Succeeded or Failed to finish it.
	State State
	// Delay is how long a Waiting job stays unavailable, from 0 to MaxDelay. It must be zero with
	// other states.
	Delay time.Duration
	// Reason classifies the outcome. It must be NoReason with Succeeded.
	Reason Reason
	// Refund gives back the attempt that JobStart counted. It changes nothing for a reservation that
	// never started.
	Refund bool
}

// Validate checks completion state, retry delay, refund semantics, and failure classification.
func (r Result) Validate() error {
	if r.State != Waiting && r.State != Succeeded && r.State != Failed {
		return safeerror.NewFault(fault.Invalid, "invalid job completion state")
	}
	if r.Refund && r.State != Waiting {
		return safeerror.NewFault(fault.Invalid, "only a released job can refund its attempt")
	}
	if r.Delay < 0 || r.Delay > MaxDelay || (r.State != Waiting && r.Delay != 0) {
		return safeerror.NewFault(fault.Invalid, "invalid job completion delay")
	}
	if r.State == Succeeded && r.Reason != NoReason {
		return safeerror.NewFault(fault.Invalid, "successful job cannot have a failure reason")
	}
	return r.Reason.Validate()
}

// Transition is bounded operational history. It never embeds payloads/errors.
type Transition struct {
	// State is the state the job entered.
	State State
	// At is when the job entered it, by the queue's clock.
	At time.Time
	// Attempt is the number of attempts started in the retry cycle at that point.
	Attempt uint32
	// Reason says why the state changed; it is NoReason for an ordinary step.
	Reason Reason
	// Retry is the manual retry cycle of this entry; zero before any manual retry.
	Retry uint32
}

// Record is an owned inspection snapshot. Envelope access remains explicit.
type Record struct {
	// Retries is the number of manual retries applied, at most MaxManualRetries.
	Retries uint32
	// LastRetry is the token of the latest applied manual retry; empty when there was none.
	LastRetry RetryToken
	// Workflow identifies the owning workflow; zero for an independent job.
	Workflow WorkflowID
	// Position is the member's index in WorkflowEnvelope.Members; zero for an independent job.
	Position uint32
	// Envelope is the accepted job, including its private payload.
	Envelope Envelope
	// State is the job's state when the record was read.
	State State
	// Attempts is the number of attempts started in the retry cycle. A manual retry resets it to zero.
	Attempts uint32
	// Exceptions is the number of attempts in the retry cycle that counted against
	// Policy.MaxExceptions.
	Exceptions uint32
	// AvailableAt is the earliest time a worker can reserve the job while it is Waiting.
	AvailableAt time.Time
	// LeaseExpiresAt is when the lease ends unless renewed; zero unless the job is Reserved or
	// Running.
	LeaseExpiresAt time.Time
	// CancellationRequested is true once cancellation was asked for. A Running job stays leased until
	// its handler returns.
	CancellationRequested bool
	// CreatedAt is when the queue accepted the job.
	CreatedAt time.Time
	// FinishedAt is when the job entered a terminal state; zero while it is unfinished.
	FinishedAt time.Time
	// History lists state changes oldest first, keeping the last QueueConfig.MaxHistory of them.
	History []Transition
}

// Backend is one atomic queue authority. It owns its clock, bounded retention
// and history. Mutations must not be implicitly retried. An enqueue error may
// mean acceptance was unconfirmed: retry the same captured Pending and identity.
// Duplicate identities with identical envelopes are no-ops during retention;
// differing envelopes fail with fault.Conflict. Terminal identity retention is
// finite and must exceed the application's publication/redelivery recovery window.
//
// Reserve reclaims expired leases without resetting attempts. Start is idempotent
// for its live owner. Finish, Renew and Start reject expired or superseded owners.
// Adapters must isolate queues/namespaces, honor context, bound data/metadata and
// return owned snapshots. Backend lifecycle is owned outside this interface.
type Backend interface {
	// JobList returns an owned page of records matching the bounded scan options.
	JobList(context.Context, Key, ListOptions) (Page, error)
	// JobWorkflow atomically accepts all workflow members and reports whether the group was inserted.
	JobWorkflow(context.Context, Key, WorkflowEnvelope) (bool, error)
	// JobCancelWorkflow requests cancellation of unfinished workflow members.
	JobCancelWorkflow(context.Context, Key, WorkflowID) (bool, error)
	// JobEnqueue accepts an envelope and reports whether its identity was newly inserted.
	JobEnqueue(context.Context, Key, Envelope) (bool, error)
	// JobReserve atomically leases one ready job to owner for ttl, or returns an absent reservation.
	JobReserve(context.Context, Key, lease.Owner, time.Duration) (value.Optional[Reservation], error)
	// JobStart confirms a live reservation's attempt and returns its attempt number.
	JobStart(context.Context, Key, Ownership) (uint32, error)
	// JobRenew extends a live reservation and reports ownership and cancellation status.
	JobRenew(context.Context, Key, Ownership, time.Duration) (LeaseStatus, error)
	// JobFinish applies result only for the current live reservation and returns the state
	// and reason actually applied. With a nil error, an empty state and NoReason report loss of ownership.
	// One finish without ownership returns Failed with the recorded reason instead: the
	// job is terminally Failed because this same reservation's lease expired at a limit
	// (AttemptLimit or DeliveryLimit), and it is reported to that reservation once, so a
	// later finish with it gets the empty state. A backend that keeps returning the empty
	// state there is still correct; the worker then does not record that failure.
	JobFinish(context.Context, Key, Ownership, Result) (State, Reason, error)
	// JobCancel requests cancellation only for the matching target.
	JobCancel(context.Context, Key, Target) (bool, error)
	// JobInspect returns an owned record snapshot when the identity is retained in key.
	JobInspect(context.Context, Key, ExecutionID) (value.Optional[Record], error)
}

// WakeBackend is optional. An in-process authority closes the channel returned
// for key after its next accepted enqueue, retry or workflow in that queue, so
// idle local workers subscribed to it poll immediately instead of waiting for
// their adaptive idle interval. Other queues' work never wakes them.
type WakeBackend interface {
	// JobWakeup returns a channel closed after the queue's next accepted enqueue, retry, or workflow.
	JobWakeup(Key) <-chan struct{}
}

// ErrQueuePolicy reports that a queue was created with a different QueueConfig
// than this process uses, typically during a configuration rollout. Nothing was
// changed. It is an operator problem, not a permanent property of the job:
// outbox publication keeps such rows pending and retries them.
var ErrQueuePolicy = safeerror.Sentinel(fault.Internal, "job queue policy differs from this process; use the same QueueConfig on every process sharing the queue")

// ErrOwnershipLost means the reservation can no longer authorize a mutation.
var ErrOwnershipLost = safeerror.Sentinel(fault.Conflict, "job reservation ownership lost")

// ErrCancelled is returned by JobStart when cancellation was requested for the reserved job. It is
// also the context.Cause of a running handler whose job was cancelled.
var ErrCancelled = safeerror.Sentinel(fault.Closed, "job cancellation requested")

// ValidateOperation is shared by adapters at every operation boundary.
func ValidateOperation(ctx context.Context, key Key) error {
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "job operation requires a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return key.Validate()
}

// ValidateEnqueue checks cancellation, queue address, envelope validity, and matching queue routing.
func ValidateEnqueue(ctx context.Context, key Key, envelope Envelope) error {
	if err := ValidateOperation(ctx, key); err != nil {
		return err
	}
	if err := envelope.Validate(); err != nil {
		return err
	}
	if key.Queue() != envelope.Queue() {
		return safeerror.NewFault(fault.Invalid, "job envelope does not belong to this queue")
	}
	return nil
}
