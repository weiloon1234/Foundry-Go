package jobs

import (
	"context"
	"reflect"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/tracing"
	"github.com/weiloon1234/Foundry-Go/value"
)

// DispatchConfig bounds simultaneous payload capture/adapter operations. A
// burst beyond MaxInFlight queues briefly (bounded by the caller's context and
// the shared admission wait) and then fails with fault.Overloaded, which HTTP
// maps to a retryable 503.
type DispatchConfig struct {
	// Namespace scopes queue addresses to one application and environment, and workers must use the
	// same one. It is required; in application settings zero takes the application namespace with a
	// ".jobs.<connection>" suffix.
	Namespace keyspace.Namespace
	// MaxInFlight is the most dispatcher operations that run at once, from 1 to 65536;
	// DefaultDispatchConfig sets 256. Further callers wait up to 5 seconds, or until their context
	// ends, and then get fault.Overloaded.
	MaxInFlight int
}

// DefaultDispatchConfig returns default dispatch concurrency for namespace.
func DefaultDispatchConfig(namespace keyspace.Namespace) DispatchConfig {
	return DispatchConfig{Namespace: namespace, MaxInFlight: 256}
}

// Validate checks the namespace and dispatch concurrency bounds.
func (c DispatchConfig) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxInFlight <= 0 || c.MaxInFlight > 65536 {
		return safeerror.NewFault(fault.Invalid, "invalid job dispatch concurrency")
	}
	return nil
}

// Dispatcher borrows a backend and immutable registry. It starts no goroutines
// and performs no I/O during construction. Each call owns and waits for its
// capture/adapter operation; the application must drain callers before closing
// the borrowed backend. It must not be copied.
type Dispatcher struct {
	managed  bool
	backend  Backend
	registry *Registry
	config   DispatchConfig
	slots    *admission.Semaphore
	// The inline worker is built on first use by an inline (sync) backend.
	inlineOnce        sync.Once
	inlineWorkerValue *Worker
	inlineErr         error
}

// NewDispatcher validates configuration and constructs a dispatcher borrowing backend and registry without performing I/O.
func NewDispatcher(backend Backend, registry *Registry, config DispatchConfig) (*Dispatcher, error) {
	if backend == nil || isNil(backend) || registry == nil || registry.entries == nil {
		return nil, safeerror.NewFault(fault.Invalid, "job dispatcher requires a backend and registry")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Dispatcher{backend: backend, registry: registry, config: config, slots: admission.New(config.MaxInFlight)}, nil
}
func isNil(v any) bool {
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return r.IsNil()
	}
	return false
}
func (d *Dispatcher) begin(ctx context.Context) (func(), error) {
	if d == nil || d.slots == nil || ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "job dispatch requires an initialized dispatcher and context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := d.slots.Acquire(ctx, admission.DefaultWait, nil); err != nil {
		return nil, err
	}
	return d.slots.Release, nil
}

// Options are owned by the concrete job payload. Zero ID generates a new one;
// nonzero ID permits an intentional retry. Zero At means immediately eligible.
// Queue optionally overrides the definition's default routing destination.
type Options[P any] struct {
	// ID is the dispatch identity. Zero generates a new one with NewID; a nonzero value is used as given, so a retry of an ambiguous dispatch can supply the same ID again.
	ID ID[P]
	// At is the earliest time the job becomes eligible to run. Zero means immediately eligible; a nonzero time must fall between years 1970 and 9999 (UTC) or the dispatch is refused as an invalid scheduled time. The built-in queues, and an Outbox whose dispatcher has a durable backend, also refuse a time more than MaxDelay ahead.
	At time.Time
	// Queue sends this job to a different queue than its declared policy names; empty keeps the declared queue.
	Queue Queue
	// Unique suppresses dispatches with the same key within its window; the zero value disables uniqueness.
	Unique Unique[P]
	// PropagateTrace captures the current immutable trace when present.
	// Trace is optional within the current envelope format.
	PropagateTrace bool
	// RetryUntil overrides the policy's absolute retry deadline for this job.
	// Zero keeps the declared policy.
	RetryUntil time.Time
}

// Receipt identifies the captured dispatch even if backend acceptance is unknown.
// Inserted=false with nil error means the identity already existed unchanged.
type Receipt[P any] struct {
	ID       ID[P]
	Inserted bool
}

// Pending owns an immutable payload, identity and attribution snapshot. Reusing
// it after an ambiguous enqueue retries the same message without rerunning codecs
// or retaining the original request context. It is also the composition boundary
// for durable publication; it contains no executable callback.
type Pending[P any] struct {
	definition Definition[P]
	envelope   Envelope
}

// ID returns the captured dispatch identity owned by the payload type.
func (p Pending[P]) ID() ID[P] { return model.IDFromBytes[ExecutionOf[P]](p.envelope.ID().Bytes()) }

// Envelope returns the immutable captured adapter snapshot.
func (p Pending[P]) Envelope() Envelope { return p.envelope }

// Capture prepares a stable snapshot without backend I/O. Custom payload codecs
// must be deterministic and cooperate; this call waits for actual codec exit.
func (d Definition[P]) Capture(ctx context.Context, input P, options Options[P]) (Pending[P], error) {
	if ctx == nil {
		return Pending[P]{}, safeerror.NewFault(fault.Invalid, "job capture requires a context")
	}
	if err := ctx.Err(); err != nil {
		return Pending[P]{}, err
	}
	if err := d.Validate(); err != nil {
		return Pending[P]{}, err
	}
	unique, err := options.Unique.capture(d.name, d.version)
	if err != nil {
		return Pending[P]{}, err
	}
	origin := attribution.FromContext(ctx)
	if err := origin.Validate(); err != nil {
		return Pending[P]{}, err
	}
	id := options.ID
	if id.IsZero() {
		var err error
		id, err = NewID[P]()
		if err != nil {
			return Pending[P]{}, err
		}
	}
	policy := d.policy.snapshot()
	if options.Queue != "" {
		policy.Queue = options.Queue
	}
	if !options.RetryUntil.IsZero() {
		policy.RetryUntil = options.RetryUntil.UTC()
	}
	var payload string
	err = callback.Isolated("capture job payload", func() error {
		snapshot, err := value.NewJSON(input)
		if err != nil {
			return err
		}
		payload, err = snapshot.Text()
		return err
	})
	if err != nil {
		return Pending[P]{}, err
	}
	if err := ctx.Err(); err != nil {
		return Pending[P]{}, err
	}
	encrypted := d.keyring != nil
	if encrypted {
		if payload, err = d.seal(ctx, payload); err != nil {
			return Pending[P]{}, err
		}
	}
	envelope := Envelope{wire: envelopeWire{EnvelopeVersion: CurrentEnvelopeVersion, ID: model.IDFromBytes[Execution](id.Bytes()), Name: d.name, Version: d.version, Policy: policy, AvailableAt: options.At.UTC(), Origin: origin, Unique: unique, Encrypted: encrypted}, payload: payload}
	if trace := tracing.FromContext(ctx); options.PropagateTrace && !trace.IsZero() {
		envelope.wire.Trace = value.Set(trace)
	}
	if _, err := envelope.MarshalJSON(); err != nil {
		return Pending[P]{}, err
	}
	return Pending[P]{definition: d, envelope: envelope}, nil
}
func (d Definition[P]) check(registry *Registry) error {
	entry, err := registry.lookup(jobKey{d.name, d.version})
	if err != nil {
		return err
	}
	if entry.typ != reflect.TypeFor[P]() || !entry.policy.same(d.policy) {
		return safeerror.NewFault(fault.Invalid, "job definition differs from its registered payload or policy")
	}
	return nil
}

// Dispatch captures and submits a concrete payload. For deliberate retries after
// network ambiguity, prefer Capture once followed by Pending.Dispatch.
func (d Definition[P]) Dispatch(ctx context.Context, dispatcher *Dispatcher, input P, options Options[P]) (Receipt[P], error) {
	receipt, key, err := func() (Receipt[P], Key, error) {
		release, err := dispatcher.begin(ctx)
		if err != nil {
			return Receipt[P]{}, Key{}, err
		}
		defer release()
		if err := d.check(dispatcher.registry); err != nil {
			return Receipt[P]{}, Key{}, err
		}
		pending, err := d.Capture(ctx, input, options)
		if err != nil {
			return Receipt[P]{}, Key{}, err
		}
		return pending.submit(ctx, dispatcher)
	}()
	if err == nil && receipt.Inserted {
		dispatcher.runInline(ctx, key)
	}
	return receipt, err
}

// Dispatch submits this captured envelope without rerunning payload codecs.
// Reuse the same Pending to reconcile an ambiguous acceptance result.
func (p Pending[P]) Dispatch(ctx context.Context, dispatcher *Dispatcher) (Receipt[P], error) {
	receipt, key, err := func() (Receipt[P], Key, error) {
		release, err := dispatcher.begin(ctx)
		if err != nil {
			return Receipt[P]{}, Key{}, err
		}
		defer release()
		if err := p.definition.check(dispatcher.registry); err != nil {
			return Receipt[P]{}, Key{}, err
		}
		return p.submit(ctx, dispatcher)
	}()
	if err == nil && receipt.Inserted {
		dispatcher.runInline(ctx, key)
	}
	return receipt, err
}
func (p Pending[P]) submit(ctx context.Context, dispatcher *Dispatcher) (Receipt[P], Key, error) {
	receipt := Receipt[P]{ID: p.ID()}
	if err := p.envelope.Validate(); err != nil {
		return receipt, Key{}, err
	}
	key, err := NewKey(dispatcher.config.Namespace, p.envelope.Queue())
	if err != nil {
		return receipt, Key{}, err
	}
	receipt.Inserted, err = dispatcher.backend.JobEnqueue(ctx, key, p.envelope)
	return receipt, key, err
}

// Inspect and Cancel preserve the payload owner on ordinary application IDs.
func (d Definition[P]) Inspect(ctx context.Context, dispatcher *Dispatcher, id ID[P], queue Queue) (value.Optional[Record], error) {
	release, err := dispatcher.begin(ctx)
	if err != nil {
		return value.Optional[Record]{}, err
	}
	defer release()
	if err := d.check(dispatcher.registry); err != nil {
		return value.Optional[Record]{}, err
	}
	if queue == "" {
		queue = d.policy.Queue
	}
	key, err := NewKey(dispatcher.config.Namespace, queue)
	if err != nil {
		return value.Optional[Record]{}, err
	}
	record, err := dispatcher.backend.JobInspect(ctx, key, model.IDFromBytes[Execution](id.Bytes()))
	if err != nil {
		return value.Optional[Record]{}, err
	}
	if found, ok := record.Get(); ok && (found.Envelope.Name() != d.name || found.Envelope.Version() != d.version) {
		return value.Optional[Record]{}, nil
	}
	return record, nil
}

// Cancel requests cancellation of the typed job; an empty queue uses the definition's policy queue.
func (d Definition[P]) Cancel(ctx context.Context, dispatcher *Dispatcher, id ID[P], queue Queue) (bool, error) {
	release, err := dispatcher.begin(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	if err := d.check(dispatcher.registry); err != nil {
		return false, err
	}
	if queue == "" {
		queue = d.policy.Queue
	}
	key, err := NewKey(dispatcher.config.Namespace, queue)
	if err != nil {
		return false, err
	}
	return dispatcher.backend.JobCancel(ctx, key, Target{ID: model.IDFromBytes[Execution](id.Bytes()), Name: d.name, Version: d.version})
}
