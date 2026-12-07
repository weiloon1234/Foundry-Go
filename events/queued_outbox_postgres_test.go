package events

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/outboxstore"
	"github.com/weiloon1234/Foundry-Go/internal/outboxtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

type eventQueuePeer struct{ *memory.Backend }

func (eventQueuePeer) DurableAcceptance() bool { return true }

type queuedNotice struct {
	Text string `json:"text"`
}

func TestOutboxPublicationQueuesTypedEventAndPreservesDeliveryIdentity(t *testing.T) {
	writer := outboxtest.Open(t)
	topic := Define[queuedNotice]("queued.notice", 1)
	var calls atomic.Int32
	var expected outbox.ID[queuedNotice]
	declaration, err := topic.Declare(Listen("notice", func(ctx context.Context, input queuedNotice) error {
		id, ok := topic.OutboxID(ctx)
		if !ok || id != expected || input.Text != "original" {
			return errors.New("event identity or payload lost")
		}
		if calls.Add(1) == 1 {
			return errors.New("transient listener failure")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	bus, err := Prepare(DefaultConfig(), declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer bus.Close(context.Background())
	producer, err := PrepareOutbox("events", bus)
	if err != nil {
		t.Fatal(err)
	}
	policy := jobs.DefaultPolicy("events")
	policy.Backoff = []time.Duration{0}
	policy.Jitter = 0
	delivery, err := NewQueuedOutbox(policy, producer)
	if err != nil {
		t.Fatal(err)
	}
	jobDeclaration, err := delivery.Declaration()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(jobDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	peer := eventQueuePeer{backend}
	namespace := keyspace.Namespace{Application: "events", Environment: "test"}
	dispatcher, err := jobs.NewDispatcher(peer, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	route, err := delivery.PublicationRoute(producer.Destination(), dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	config := publisher.DefaultConfig()
	config.Clock = testkit.NewClock(time.Now().Add(time.Second))
	p, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		var err error
		expected, err = topic.Enqueue(t.Context(), tx, producer, queuedNotice{Text: "original"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := p.PublishOne(t.Context())
	if err != nil || result.State != outbox.Published || !result.Committed || calls.Load() != 0 {
		t.Fatal("publication executed listener or lost acceptance", err)
	}
	workerConfig := jobs.DefaultWorkerConfig(namespace, "events")
	workerConfig.PollInterval = time.Millisecond
	worker, err := jobs.NewWorker(peer, registry, workerConfig)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Run(t.Context()) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := worker.Stop(ctx); err != nil {
			t.Error(err)
			return
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		page, err := dispatcher.List(t.Context(), "events", jobs.ListOptions{State: jobs.Succeeded, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Records) == 1 {
			if calls.Load() != 2 || page.Records[0].Attempts != 2 {
				t.Fatal("event retries changed execution")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("queued event never completed")
}

// A write-only producer admits the same boundary as a producer used for
// publication. Both paths must leave enough room for a queued listener.
func TestOutboxPublicationDeliversLargestCommittedEventPayload(t *testing.T) {
	writer := outboxtest.Open(t)
	ctx := largestEventJobOrigin(t.Context())
	destination := outbox.Destination(strings.Repeat("d", identifier.MaxSemanticBytes))
	topic := Define[json.RawMessage](Name(strings.Repeat("e", identifier.MaxSemanticBytes)), math.MaxUint32)
	listener := ListenerID(strings.Repeat("l", identifier.MaxSemanticBytes))
	policy := largestEventJobPolicy()
	listenerDefinition := ListenerDefinition(policy)
	fixtures := outboxBoundaries(outboxBudget().limits)
	delivered := make(chan string, 1)
	declaration, err := topic.Declare(Listen(listener, func(ctx context.Context, input json.RawMessage) error {
		if _, ok := listenerDefinition.CurrentID(ctx); !ok {
			return errors.New("listener did not run as its own job")
		}
		select {
		case delivered <- string(input):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}).Queued())
	if err != nil {
		t.Fatal(err)
	}
	bus, err := Prepare(DefaultConfig(), declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer bus.Close(context.Background())
	producer, err := PrepareOutbox(destination, bus)
	if err != nil {
		t.Fatal(err)
	}
	writerOnly, err := PrepareOutbox(destination, bus)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := NewQueuedOutbox(policy, producer)
	if err != nil {
		t.Fatal(err)
	}
	deliveryJob, err := delivery.Declaration()
	if err != nil {
		t.Fatal(err)
	}
	listeners, err := NewListenerQueue(bus, policy)
	if err != nil {
		t.Fatal(err)
	}
	listenerJob, err := listeners.Declaration()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(deliveryJob, listenerJob)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	peer := eventQueuePeer{backend}
	namespace := keyspace.Namespace{Application: "events", Environment: "test"}
	dispatcher, err := jobs.NewDispatcher(peer, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	if err := listeners.Bind(dispatcher); err != nil {
		t.Fatal(err)
	}
	if _, err := delivery.PublicationRoute(destination, dispatcher); err != nil {
		t.Fatal(err)
	}
	replacement, err := NewQueuedOutbox(policy, producer)
	if err != nil {
		t.Fatal(err)
	}
	route, err := replacement.PublicationRoute(destination, dispatcher)
	if err != nil {
		t.Fatal("cannot rebuild an outbox route for the same producer", err)
	}
	config := publisher.DefaultConfig()
	clock := testkit.NewClock(time.Now())
	config.Clock = clock
	p, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}

	reject := func(t *testing.T, producer *Outbox, oversized json.RawMessage) {
		t.Helper()
		ctx := t.Context()
		err := writer.Transaction(ctx, func(tx *database.Tx) error {
			id, enqueueErr := topic.Enqueue(ctx, tx, producer, oversized)
			if !errors.Is(enqueueErr, fault.Invalid) || !id.IsZero() {
				t.Fatalf("enqueue accepted an oversized event: %v", enqueueErr)
			}
			count, err := orm.Count(ctx, tx, outboxstore.Messages.Query())
			if err != nil || count != 0 {
				t.Fatalf("oversized enqueue changed outbox rows: count=%d err=%v", count, err)
			}
			return enqueueErr
		})
		if !errors.Is(err, fault.Invalid) {
			t.Fatal("transaction did not return the enqueue fault", err)
		}
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name+"/reject", func(t *testing.T) {
			reject(t, producer, fixture.beyond)
			reject(t, writerOnly, fixture.beyond)
		})
	}
	t.Run("review-sequences", func(t *testing.T) {
		reject(t, writerOnly, zeroArray(9999))
		reject(t, writerOnly, zeroArray(9500))
	})

	worker, err := jobs.NewWorker(peer, registry, jobs.DefaultWorkerConfig(namespace, policy.Queue))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := worker.Stop(stopCtx); err != nil {
			t.Error(err)
			return
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	publish := func() (publisher.Result, error) {
		clock.Set(time.Now().Add(time.Second))
		return p.PublishOne(ctx)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name+"/deliver", func(t *testing.T) {
			if err := writer.Transaction(ctx, func(tx *database.Tx) error {
				_, err := topic.Enqueue(ctx, tx, writerOnly, fixture.within)
				return err
			}); err != nil {
				t.Fatal("enqueue rejected the boundary event", err)
			}
			result, err := publish()
			if err != nil || !result.Found || result.State != outbox.Published || !result.Committed {
				t.Fatalf("a committed event became undeliverable: state=%s failure=%v err=%v", result.State, result.Failure, err)
			}
			select {
			case payload := <-delivered:
				if payload != string(fixture.within) {
					t.Fatal("queued listener received a different payload")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("maximum-length queued listener did not receive the boundary event")
			}
		})
	}

	// Persist an event as an older writer could, bypassing today's admission.
	address := outboxstore.Address{Kind: eventMessageKind, Destination: destination, Name: string(topic.name), Version: uint32(topic.version)}
	if err := writer.Transaction(ctx, func(tx *database.Tx) error {
		_, err := outboxstore.Append(ctx, tx, address, string(fixtures[0].beyond), attribution.Origin{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := publish()
	if err != nil || !result.Committed || result.State != outbox.PublicationFailed || !errors.Is(result.Failure, fault.Invalid) {
		t.Fatalf("older oversized event did not fail permanently: state=%s failure=%v err=%v", result.State, result.Failure, err)
	}
	failed, err := p.Failed(ctx, publisher.Selection{ID: result.ID, Limit: 1})
	if err != nil || len(failed) != 1 || failed[0].ID != result.ID || failed[0].Reason != "permanent" {
		t.Fatal("permanent publication failure was not recorded", failed, err)
	}
}
