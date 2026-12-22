package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/outboxstore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/internal/sqlscope"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/value"
)

const jobMessageKind = "job"

// Workflows publish on the job route under a reserved message name.
const (
	workflowMessageName    = "foundry.workflow"
	workflowMessageVersion = 1
)

// Outbox snapshots jobs through business transactions. It never publishes on
// transaction callback return; the shared publisher only sees committed rows.
type Outbox struct {
	destination outbox.Destination
	dispatcher  *Dispatcher
	database    *database.DB
	schema      string
}

// PrepareOutbox validates the destination and prepares a producer borrowing dispatcher without performing I/O.
func PrepareOutbox(destination outbox.Destination, dispatcher *Dispatcher) (*Outbox, error) {
	if err := destination.Validate(); err != nil {
		return nil, err
	}
	if dispatcher == nil || dispatcher.slots == nil {
		return nil, safeerror.NewFault(fault.Invalid, "job outbox requires a dispatcher")
	}
	return &Outbox{destination: destination, dispatcher: dispatcher}, nil
}

// PrepareOutboxIn borrows an exact pool and scopes writes to its migration schema.
// Enqueue still joins the caller's transaction; it never commits independently.
func PrepareOutboxIn(destination outbox.Destination, dispatcher *Dispatcher, db *database.DB, schema string) (*Outbox, error) {
	if db == nil || !sqlname.Valid(schema) {
		return nil, safeerror.NewFault(fault.Invalid, "job outbox requires a database and schema")
	}
	producer, err := PrepareOutbox(destination, dispatcher)
	if err != nil {
		return nil, err
	}
	producer.database = db
	producer.schema = schema
	return producer, nil
}

// Destination returns the producer destination, or an empty destination for a nil outbox.
func (o *Outbox) Destination() outbox.Destination {
	if o == nil {
		return ""
	}
	return o.destination
}

// Enqueue captures the payload and appends its envelope through tx.
// The returned outbox identity does not establish transaction commit or execution.
// With a durable backend, a schedule more than MaxDelay ahead is refused.
func (d Definition[P]) Enqueue(ctx context.Context, tx *database.Tx, producer *Outbox, input P, options Options[P]) (outbox.ID[P], error) {
	pending, err := d.Capture(ctx, input, options)
	if err != nil {
		return outbox.ID[P]{}, err
	}
	return pending.Enqueue(ctx, tx, producer)
}

// Enqueue preserves this Pending's stable execution ID across publication gaps
// and intentional transaction retries. The returned outbox ID is not a receipt
// for commit or execution. Duplicate publication is bounded by queue retention.
// With a durable backend, a schedule more than MaxDelay ahead is refused.
// Options.Unique is checked at publication, not here: a row it refuses is
// retried, never dropped.
func (p Pending[P]) Enqueue(ctx context.Context, tx *database.Tx, producer *Outbox) (outbox.ID[P], error) {
	if producer == nil || tx == nil {
		return outbox.ID[P]{}, safeerror.NewFault(fault.Invalid, "job enqueue requires an outbox and transaction")
	}
	release, err := producer.dispatcher.begin(ctx)
	if err != nil {
		return outbox.ID[P]{}, err
	}
	defer release()
	if err := p.definition.check(producer.dispatcher.registry); err != nil {
		return outbox.ID[P]{}, err
	}
	entry, err := p.outboxEntry(producer)
	if err != nil {
		return outbox.ID[P]{}, err
	}
	var row outboxstore.Message
	err = producer.write(ctx, tx, func(tx *database.Tx) error {
		var err error
		row, err = outboxstore.Append(ctx, tx, entry.Address, entry.Payload, entry.Origin)
		return err
	})
	if err != nil {
		return outbox.ID[P]{}, err
	}
	return outbox.IDFromBytes[P](row.ID.Bytes()), nil
}

func (p Pending[P]) outboxEntry(producer *Outbox) (outboxstore.Entry, error) {
	if err := producer.dispatcher.checkSchedule(p.envelope); err != nil {
		return outboxstore.Entry{}, err
	}
	data, err := p.envelope.MarshalJSON()
	if err != nil {
		return outboxstore.Entry{}, err
	}
	return outboxstore.Entry{Address: outboxstore.Address{Kind: jobMessageKind, Destination: producer.destination, Name: string(p.envelope.Name()), Version: uint32(p.envelope.Version())}, Payload: string(data), Origin: p.envelope.Origin()}, nil
}

// checkSchedule refuses a schedule the queue cannot accept, so the business
// transaction fails instead of committing a job that publication cannot deliver.
// A process-local backend never publishes an outbox and can run on a test clock,
// so only a durable one is checked.
func (d *Dispatcher) checkSchedule(envelope Envelope) error {
	if d.RequireDurable() == nil && envelope.AvailableAt().After(time.Now().Add(MaxDelay)) {
		return safeerror.NewFault(fault.Invalid, "job schedule exceeds maximum delay")
	}
	return nil
}

// write runs fn where the producer's messages are stored, inside tx.
func (o *Outbox) write(ctx context.Context, tx *database.Tx, fn func(*database.Tx) error) error {
	if o.database == nil {
		return fn(tx)
	}
	return sqlscope.InSchema(ctx, tx, o.database, o.schema, fn)
}

// EnqueueMany records captured jobs of one type through tx with one insert per
// 1000 jobs, instead of one per job. Either every job is recorded or an error is
// returned and none is; nothing commits, and an empty slice does nothing. Each
// Pending keeps the execution ID and options of its own Capture. With a durable
// backend, one job scheduled more than MaxDelay ahead refuses them all.
// Example: err := jobs.EnqueueMany(ctx, tx, producer, pending).
func EnqueueMany[P any](ctx context.Context, tx *database.Tx, producer *Outbox, pending []Pending[P]) error {
	if producer == nil || tx == nil {
		return safeerror.NewFault(fault.Invalid, "job enqueue requires an outbox and transaction")
	}
	if len(pending) == 0 {
		return nil
	}
	release, err := producer.dispatcher.begin(ctx)
	if err != nil {
		return err
	}
	defer release()
	entries := make([]outboxstore.Entry, len(pending))
	for i, p := range pending {
		if err := p.definition.check(producer.dispatcher.registry); err != nil {
			return err
		}
		if entries[i], err = p.outboxEntry(producer); err != nil {
			return err
		}
	}
	appendRows := func(tx *database.Tx) error { return outboxstore.AppendMany(ctx, tx, entries) }
	if producer.database == nil {
		// A failed later batch must not leave earlier ones behind; the other path
		// already writes inside a savepoint.
		return tx.Savepoint(ctx, appendRows)
	}
	return producer.write(ctx, tx, appendRows)
}

// Enqueue snapshots the whole workflow into the business transaction. After
// commit the shared publisher submits it as one atomic group through the job
// route; rollback suppresses it. Every member must be registered with the
// producer's dispatcher and the serialized workflow must fit the outbox payload
// limit. With a durable backend, a member scheduled more than MaxDelay ahead is
// refused. The stable workflow and member IDs deduplicate repeated publication,
// bounded by queue retention.
func (w Workflow) Enqueue(ctx context.Context, tx *database.Tx, producer *Outbox) (outbox.ID[WorkflowExecution], error) {
	if producer == nil || tx == nil {
		return outbox.ID[WorkflowExecution]{}, safeerror.NewFault(fault.Invalid, "workflow enqueue requires an outbox and transaction")
	}
	release, err := producer.dispatcher.begin(ctx)
	if err != nil {
		return outbox.ID[WorkflowExecution]{}, err
	}
	defer release()
	if err := w.check(producer.dispatcher.registry); err != nil {
		return outbox.ID[WorkflowExecution]{}, err
	}
	for _, member := range w.envelope.Members() {
		if err := producer.dispatcher.checkSchedule(member); err != nil {
			return outbox.ID[WorkflowExecution]{}, err
		}
	}
	data, err := w.envelope.MarshalJSON()
	if err != nil {
		return outbox.ID[WorkflowExecution]{}, err
	}
	if len(data) > value.JSONMaxBytes {
		return outbox.ID[WorkflowExecution]{}, safeerror.NewFault(fault.Invalid, fmt.Sprintf("workflow exceeds the outbox payload limit of %d bytes", value.JSONMaxBytes))
	}
	var row outboxstore.Message
	appendRow := func(tx *database.Tx) error {
		var err error
		row, err = outboxstore.Append(ctx, tx, outboxstore.Address{Kind: jobMessageKind, Destination: producer.destination, Name: workflowMessageName, Version: workflowMessageVersion}, string(data), w.envelope.steps[0].Origin())
		return err
	}
	err = producer.write(ctx, tx, appendRow)
	if err != nil {
		return outbox.ID[WorkflowExecution]{}, err
	}
	return outbox.IDFromBytes[WorkflowExecution](row.ID.Bytes()), nil
}

// DurableBackend declares durable acceptance under the backend's configured
// persistence/failover policy. A process-local queue cannot publish an outbox.
type DurableBackend interface {
	Backend
	// DurableAcceptance reports durable acceptance under the backend's configured persistence policy.
	DurableAcceptance() bool
}

// RequireDurable rejects an uninitialized dispatcher or a backend that does not declare durable acceptance.
func (d *Dispatcher) RequireDurable() error {
	if d == nil || d.slots == nil {
		return safeerror.NewFault(fault.Invalid, "job dispatcher is not initialized")
	}
	authority, ok := d.backend.(DurableBackend)
	if !ok || !authority.DurableAcceptance() {
		return safeerror.NewFault(fault.Invalid, "outbox publication requires a durable job backend")
	}
	return nil
}

// PublicationRoute creates the durable job publisher route for this destination.
// It validates committed envelopes and submits their stable identities to the queue.
func (o *Outbox) PublicationRoute() (publisher.Route, error) {
	if o == nil {
		return publisher.Route{}, safeerror.NewFault(fault.Invalid, "job outbox is not initialized")
	}
	if err := o.dispatcher.RequireDurable(); err != nil {
		return publisher.Route{}, err
	}
	return publisher.Route{Kind: jobMessageKind, Destination: o.destination, Publish: func(ctx context.Context, message publisher.Message) error {
		release, err := o.dispatcher.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		data, err := message.PayloadJSON()
		if err != nil {
			return err
		}
		if message.Name() == workflowMessageName && message.Version() == workflowMessageVersion && message.Destination() == o.destination {
			return o.publishWorkflow(ctx, data)
		}
		envelope, err := DecodeEnvelope([]byte(data))
		if err != nil {
			return err
		}
		if string(envelope.Name()) != message.Name() || uint32(envelope.Version()) != message.Version() || message.Destination() != o.destination {
			return safeerror.NewFault(fault.Invalid, "outbox job address differs from its payload")
		}
		if _, err := o.dispatcher.registry.lookup(jobKey{envelope.Name(), envelope.Version()}); err != nil {
			return err
		}
		key, err := NewKey(o.dispatcher.config.Namespace, envelope.Queue())
		if err != nil {
			return err
		}
		_, err = o.dispatcher.backend.JobEnqueue(ctx, key, envelope)
		return err
	}}, nil
}

// publishWorkflow submits a committed workflow row. A member name/version this
// process does not register is fault.Missing, which the publisher retries.
func (o *Outbox) publishWorkflow(ctx context.Context, data string) error {
	workflow, err := DecodeWorkflow([]byte(data))
	if err != nil {
		return err
	}
	for _, member := range workflow.Members() {
		if _, err := o.dispatcher.registry.lookup(jobKey{member.Name(), member.Version()}); err != nil {
			return err
		}
	}
	key, err := NewKey(o.dispatcher.config.Namespace, workflow.Queue())
	if err != nil {
		return err
	}
	_, err = o.dispatcher.backend.JobWorkflow(ctx, key, workflow)
	return err
}
