package application_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/events"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
)

type queuedSubscriber struct{ topic events.Topic[assemblyPayload] }

func (s queuedSubscriber) Declarations() ([]events.Declaration, error) {
	declaration, err := s.topic.Declare(events.Listen("subscriber.mail", func(context.Context, assemblyPayload) error { return nil }).Queued())
	return []events.Declaration{declaration}, err
}

func TestBuildRefusesQueuedListenersWithoutTheQueuedListenersFeature(t *testing.T) {
	topic := events.Define[assemblyPayload]("signed.up", 1)
	s := settings()
	s.HTTP.Enabled = false
	s.Features.Events.Enabled = true
	for name, declaration := range map[string]application.EventDeclaration{
		"listener": application.ListenQueued(topic, "welcome", func(application.Services) (events.Handler[assemblyPayload], error) {
			return func(context.Context, assemblyPayload) error { return nil }, nil
		}),
		"subscriber": application.Subscribe("signup", func(application.Services) (events.Subscriber, error) {
			return queuedSubscriber{topic: topic}, nil
		}),
	} {
		t.Run(name, func(t *testing.T) {
			app, err := application.New(s, quiet()).Events(declaration).Build(t.Context())
			if err == nil {
				stop(t, app)
			}
			if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "features.events.queued_listeners") {
				t.Fatal("a queued listener without a listener queue was accepted", err)
			}
		})
	}
	// A subscriber with only inline listeners needs no queue.
	app, err := application.New(s, quiet()).Events(application.Subscribe("signup", func(application.Services) (events.Subscriber, error) {
		return signupSubscriber{topic: topic, record: func(string) {}}, nil
	})).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stop(t, app)
}

func TestQueuedListenersRunThroughAnOwnListenerQueueWithoutTheFeature(t *testing.T) {
	s := settings()
	s.HTTP.Enabled = false
	s.Features.Events.Enabled = true
	c := infrastructure.DefaultJobConnectionSettings()
	c.Driver = infrastructure.SyncJobs
	s.Services.Jobs.Connections = infrastructure.JobConnections{"default": c}
	key, policy := foundation.NewKey[*events.ListenerQueue]("fixture.listener_queue"), jobs.DefaultPolicy("default")
	own := foundation.Module{Name: "fixture.listeners", Requires: []foundation.ProviderID{application.EventProvider, infrastructure.JobProvider("default")}, OnRegister: func(r *foundation.Registrar) error {
		if err := foundation.Factory(r, key, func(services foundation.Resolver) (*events.ListenerQueue, error) {
			bus, err := foundation.Resolve(services, application.EventKey)
			if err != nil {
				return nil, err
			}
			return events.NewListenerQueue(bus, policy)
		}); err != nil {
			return err
		}
		return jobs.RegisterJob(r, infrastructure.JobDispatcherKey("default"), events.ListenerDefinition(policy), func(services foundation.Resolver) (jobs.Declaration, error) {
			queue, err := foundation.Resolve(services, key)
			if err != nil {
				return jobs.Declaration{}, err
			}
			return queue.Declaration()
		})
	}, OnBoot: func(_ context.Context, r *foundation.Runtime) error {
		queue, err := foundation.Resolve(r.Services(), key)
		if err != nil {
			return err
		}
		dispatcher, err := foundation.Resolve(r.Services(), infrastructure.JobDispatcherKey("default"))
		if err != nil {
			return err
		}
		return queue.Bind(dispatcher)
	}}
	topic := events.Define[assemblyPayload]("signed.up", 1)
	delivered := make(chan string, 1)
	app, err := application.New(s, quiet()).Register(own).Events(
		application.Subscribe("signup", func(application.Services) (events.Subscriber, error) {
			return queuedSubscriber{topic: topic}, nil
		}),
		application.ListenQueued(topic, "welcome", func(application.Services) (events.Handler[assemblyPayload], error) {
			return func(_ context.Context, p assemblyPayload) error { delivered <- p.Value; return nil }, nil
		}),
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, app) })
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	bus, err := app.Resources().Events()
	if err != nil {
		t.Fatal(err)
	}
	if err := topic.Dispatch(t.Context(), bus, assemblyPayload{"ada"}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-delivered:
		if got != "ada" {
			t.Fatal("queued listener received", got)
		}
	default:
		t.Fatal("queued listener did not run")
	}
}

type signupSubscriber struct {
	topic  events.Topic[assemblyPayload]
	record func(string)
}

func (s signupSubscriber) Declarations() ([]events.Declaration, error) {
	declaration, err := s.topic.Declare(events.Listen("subscriber.audit", func(_ context.Context, p assemblyPayload) error { s.record("audit:" + p.Value); return nil }))
	return []events.Declaration{declaration}, err
}

func TestConfiguredQueuedListenersAndSubscribersRunThroughJobs(t *testing.T) {
	s := settings()
	s.HTTP.Enabled = false
	s.Features.Events.Enabled = true
	s.Features.Events.QueuedListeners = true
	c := infrastructure.DefaultJobConnectionSettings()
	c.Driver = infrastructure.SyncJobs
	s.Services.Jobs.Connections = infrastructure.JobConnections{"default": c}
	topic := events.Define[assemblyPayload]("signed.up", 1)
	var mu sync.Mutex
	var order []string
	record := func(entry string) { mu.Lock(); defer mu.Unlock(); order = append(order, entry) }
	app, err := application.New(s, quiet()).Events(
		application.Subscribe("signup", func(application.Services) (events.Subscriber, error) {
			return signupSubscriber{topic: topic, record: record}, nil
		}),
		application.ListenQueued(topic, "welcome", func(application.Services) (events.Handler[assemblyPayload], error) {
			return func(_ context.Context, p assemblyPayload) error { record("welcome:" + p.Value); return nil }, nil
		}),
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, app) })
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	bus, err := app.Resources().Events()
	if err != nil {
		t.Fatal(err)
	}
	if err := topic.Dispatch(t.Context(), bus, assemblyPayload{"ada"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 {
		t.Fatal("subscriber or queued listener did not run", order)
	}
	seen := map[string]bool{order[0]: true, order[1]: true}
	if !seen["audit:ada"] || !seen["welcome:ada"] {
		t.Fatal("listener deliveries", order)
	}
}
