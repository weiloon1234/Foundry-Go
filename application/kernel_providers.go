package application

import (
	"context"
	"errors"
	"slices"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/events"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/archive"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// JobDeclarationsProvider names the module that registers the declared jobs on their connections. It exists
// only when there is a job declaration, the framework's extension cleanup job included.
const JobDeclarationsProvider foundation.ProviderID = "foundry.application.jobs"

// EventProvider names the module that registers the event bus under EventKey. It exists only when events
// are enabled; list it in Requires to start after the bus.
const EventProvider foundation.ProviderID = "foundry.application.events"

// EventDeclarationsProvider names the module that registers the Builder.Events declarations on the bus. It
// exists only when events are enabled.
const EventDeclarationsProvider foundation.ProviderID = "foundry.application.listeners"

// WorkerProvider names the module that runs the job worker of worker.connection. It exists only when
// worker.enabled is set.
const WorkerProvider foundation.ProviderID = "foundry.application.worker"

// SchedulerProvider names the module that registers the scheduler under SchedulerKey. It exists only when
// scheduler.enabled is set.
const SchedulerProvider foundation.ProviderID = "foundry.application.scheduler"

// RealtimeProvider names the module that registers the WebSocket hub under RealtimeKey. It exists only when
// realtime.enabled is set.
const RealtimeProvider foundation.ProviderID = "foundry.application.realtime"

// RealtimePublisherProvider names the module that registers the standalone publisher under
// RealtimePublisherKey. It exists only when realtime.publisher is set.
const RealtimePublisherProvider foundation.ProviderID = "foundry.application.realtime.publisher"

// EventKey resolves the event bus registered by EventProvider; it exists only when events are enabled.
var EventKey = foundation.NewKey[*events.Bus](string(EventProvider))

// SchedulerKey resolves the scheduler; it exists only when scheduler.enabled is set. Services.Scheduler
// resolves it.
var SchedulerKey = foundation.NewKey[*schedule.Scheduler](string(SchedulerProvider))

// RealtimeKey resolves this process's WebSocket hub; it exists only when realtime.enabled is set.
// Services.RealtimeHub resolves it.
var RealtimeKey = foundation.NewKey[*websocket.Hub](string(RealtimeProvider))

// RealtimePublisherKey resolves the standalone publisher; it exists only when realtime.publisher is set.
// Services.RealtimePublisher returns it, or the hub.
var RealtimePublisherKey = foundation.NewKey[*websocket.Publisher](string(RealtimePublisherProvider))
var realtimeDeclarationsKey = foundation.NewKey[RealtimeDeclarations](string(RealtimeProvider) + ".declarations")

// registerKernelDeclarations sets queued when a declared event listener runs as a
// job; a subscriber's listeners are known only once the providers are constructed.
func registerKernelDeclarations(builder *foundation.Builder, plan *infrastructure.Plan, s Settings, source clock.Clock, jobDeclarations []JobDeclaration, eventDeclarations []EventDeclaration, schedules []Schedules, realtime Realtime, detectors kernelDetectors, failureText failuretext.Grant, queued *bool) error {
	if len(jobDeclarations) > 4096 || len(eventDeclarations) > 4096 || len(schedules) > 128 {
		return safeerror.NewFault(fault.Invalid, "too many application declarations")
	}
	if len(jobDeclarations) > 0 {
		builder.Register(foundation.Module{Name: JobDeclarationsProvider, Requires: []foundation.ProviderID{Provider}, OnRegister: func(r *foundation.Registrar) error {
			for _, d := range jobDeclarations {
				name := d.connection
				if name == "" {
					name = s.Services.Jobs.Default
				}
				if _, ok := s.Services.Jobs.Connections[name]; !ok {
					return namedservice.Unknown("a declared job", name, "services.jobs.connections")
				}
				if d.install == nil {
					return safeerror.NewFault(fault.Invalid, "invalid job declaration")
				}
				if err := d.install(r, name); err != nil {
					return err
				}
			}
			return nil
		}})
	}
	if len(eventDeclarations) > 0 && !s.Features.Events.Enabled {
		return safeerror.NewFault(fault.Invalid, "event declarations require events to be enabled")
	}
	if s.Features.Events.Enabled {
		*queued = slices.ContainsFunc(eventDeclarations, func(d EventDeclaration) bool { return d.queued })
		module := events.Module(EventProvider, EventKey, s.Features.Events.Config)
		module.Requires = []foundation.ProviderID{Provider}
		builder.Register(module)
		if s.Features.Events.QueuedListeners {
			if err := registerListenerQueue(builder, s); err != nil {
				return err
			}
		}
		builder.Register(foundation.Module{Name: EventDeclarationsProvider, Requires: []foundation.ProviderID{EventProvider}, OnRegister: func(r *foundation.Registrar) error {
			for _, d := range eventDeclarations {
				if d.install == nil {
					return safeerror.NewFault(fault.Invalid, "invalid event declaration")
				}
				if err := d.install(r, func() { *queued = true }); err != nil {
					return err
				}
			}
			return nil
		}})
	}
	if s.Worker.Archive.Enabled {
		if err := registerJobArchive(builder, s, source); err != nil {
			return err
		}
	}
	if s.Worker.Enabled {
		requires := []foundation.ProviderID{Provider}
		if len(jobDeclarations) > 0 {
			requires = append(requires, JobDeclarationsProvider)
		}
		// The graceful drain must finish inside the application's shutdown budget,
		// which the lame-duck StopDelay consumes first.
		if err := s.Worker.Config.ValidateShutdown(s.ShutdownTimeout - s.StopDelay); err != nil {
			return err
		}
		worker, err := plan.Worker(WorkerProvider, s.Worker.Connection, s.Worker.Config, requires)
		if err != nil {
			return err
		}
		builder.Register(worker)
		if detectors.worker != nil {
			contributeToWorker(builder, s, "foundry.application.worker.statements", func(r *foundation.Registrar, worker foundation.Key[*jobs.Dispatcher]) error {
				return jobs.RegisterStatementDetector(r, worker, detectors.worker)
			})
		}
		if failureText.Granted() {
			contributeToWorker(builder, s, "foundry.application.worker.failure-text", func(r *foundation.Registrar, worker foundation.Key[*jobs.Dispatcher]) error {
				return jobs.RegisterFailureText(r, worker, failureText)
			})
		}
	}
	if len(schedules) > 0 && !s.Scheduler.Enabled {
		return safeerror.NewFault(fault.Invalid, "schedule declarations require scheduler to be enabled")
	}
	// Housekeeping settings are validated in every process; only a process
	// with scheduler.enabled registers the leader-only schedules.
	housekeeping, err := maintenanceSchedules(s, source)
	if err != nil {
		return err
	}
	if housekeeping != nil {
		schedules = append(schedules, housekeeping)
	}
	if s.Scheduler.Enabled {
		if !s.Services.Coordination.Enabled {
			return safeerror.NewFault(fault.Missing, "scheduler.enabled requires services.coordination.enabled")
		}
		config := s.Scheduler.runtime(source)
		if detectors.scheduler != nil {
			config.StatementDetector = detectors.scheduler
		}
		config.FailureText = failureText
		if err := config.Validate(); err != nil {
			return err
		}
		if err := config.ValidateShutdown(s.ShutdownTimeout - s.StopDelay); err != nil {
			return err
		}
		module := schedule.Module(SchedulerProvider, SchedulerKey, config, []foundation.ProviderID{Provider, infrastructure.CoordinationProvider}, func(r foundation.Resolver) (*lease.Manager, []schedule.Declaration, error) {
			resources, err := FromResolver(r)
			if err != nil {
				return nil, nil, err
			}
			manager, err := resources.Leases()
			if err != nil {
				return nil, nil, err
			}
			var result []schedule.Declaration
			for _, construct := range schedules {
				items, err := construct(resources)
				if err != nil {
					return nil, nil, err
				}
				result = append(result, items...)
			}
			return manager, result, nil
		})
		module.OnBoot = warnUnremovedRows(s, source)
		builder.Register(module)
	}
	if !s.Realtime.Enabled && !s.Realtime.Publisher && realtime != nil {
		return safeerror.NewFault(fault.Invalid, "realtime declarations require realtime or its publisher to be enabled")
	}
	if s.Realtime.Enabled || s.Realtime.Publisher {
		if realtime == nil {
			return safeerror.NewFault(fault.Missing, "realtime requires typed channel declarations")
		}
		if s.Realtime.Enabled && s.Realtime.Publisher {
			return safeerror.NewFault(fault.Invalid, "a realtime hub already publishes; disable the standalone publisher")
		}
		if s.Realtime.Shared && (!s.Realtime.Enabled || !s.HTTP.Enabled) {
			return safeerror.NewFault(fault.Invalid, "shared realtime requires realtime and HTTP to be enabled")
		}
		name := s.realtimeConnectionName()
		if _, ok := s.RealtimeConnection(); !ok {
			return namedservice.Unknown("realtime.connection", name, "services.realtime.connections")
		}
		if err := s.Realtime.Config.Validate(); err != nil {
			return err
		}
		// Capture domain declarations once before creating the existing module. The
		// registrar factory keeps actual construction pure and inside graph validation.
		builder.Register(foundation.Module{Name: foundation.ProviderID(realtimeDeclarationsKey.Name()), Requires: []foundation.ProviderID{Provider}, OnRegister: func(r *foundation.Registrar) error {
			return foundation.Factory(r, realtimeDeclarationsKey, func(r foundation.Resolver) (RealtimeDeclarations, error) {
				resources, err := FromResolver(r)
				if err != nil {
					return RealtimeDeclarations{}, err
				}
				d, err := realtime(resources)
				d.Channels = slices.Clone(d.Channels)
				d.Middleware = slices.Clone(d.Middleware)
				return d, err
			})
		}})
		requires := []foundation.ProviderID{Provider, infrastructure.RealtimeProvider(name)}
		declared := func(r foundation.Resolver) (RealtimeDeclarations, *websocket.Registry, *websocket.BackendConnection, error) {
			d, err := foundation.Resolve(r, realtimeDeclarationsKey)
			if err != nil {
				return RealtimeDeclarations{}, nil, nil, err
			}
			registry, err := websocket.NewRegistry(d.Channels...)
			if err != nil {
				return RealtimeDeclarations{}, nil, nil, err
			}
			connection, err := foundation.Resolve(r, infrastructure.RealtimeKey(name))
			return d, registry, connection, err
		}
		switch {
		case s.Realtime.Publisher:
			builder.Register(foundation.Module{Name: RealtimePublisherProvider, Requires: requires, OnRegister: func(r *foundation.Registrar) error {
				return foundation.Factory(r, RealtimePublisherKey, func(r foundation.Resolver) (*websocket.Publisher, error) {
					_, registry, connection, err := declared(r)
					if err != nil {
						return nil, err
					}
					resources, err := FromResolver(r)
					if err != nil {
						return nil, err
					}
					// The hub modules log through the application logger; a
					// publisher without one reports nothing.
					return connection.NewPublisher(registry, s.Realtime.Config, websocket.WithLogger(resources.Logger))
				})
			}, OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
				publisher, err := foundation.Resolve(r.Services(), RealtimePublisherKey)
				if err != nil {
					return err
				}
				// Like the hub modules, keep ownership until the publisher's
				// operations actually exit, so the borrowed Redis client (closed
				// by an earlier-registered cleanup) outlives them.
				return r.OnShutdown("publisher", func(ctx context.Context) error {
					err := publisher.Close(ctx)
					<-publisher.Done()
					return safeerror.Join("operation failed", err, publisher.Close(context.Background()))
				})
			}})
		case s.Realtime.Shared:
			// Middleware comes from declarations; the router mounts the upgrade
			// route with it (see realtimeRoutes).
			builder.Register(websocket.SharedModule(RealtimeProvider, RealtimeKey, HTTPKey, requires, func(r foundation.Resolver) (*websocket.Hub, error) {
				d, registry, connection, err := declared(r)
				if err != nil {
					return nil, err
				}
				return connection.NewHub(registry, d.Authentication, s.Realtime.Config, d.hubOptions()...)
			}))
		default:
			// Middleware comes from declarations, so apply it to the hub upgrade handler
			// through the existing module's configurable handler boundary below.
			builder.Register(websocket.DeclaredModule(RealtimeProvider, RealtimeKey, websocket.ServerConfig{HTTP: s.Realtime.HTTP, Path: s.Realtime.Path}, requires, func(r foundation.Resolver) (*websocket.Hub, []foundryhttp.Middleware, error) {
				d, registry, connection, err := declared(r)
				if err != nil {
					return nil, nil, err
				}
				hub, err := connection.NewHub(registry, d.Authentication, s.Realtime.Config, d.hubOptions()...)
				return hub, d.Middleware, err
			}))
		}
	}
	return nil
}

// contributeToWorker registers an option of each job attempt of the worker's connection.
func contributeToWorker(builder *foundation.Builder, s Settings, name foundation.ProviderID, contribute func(*foundation.Registrar, foundation.Key[*jobs.Dispatcher]) error) {
	connection := s.Worker.Connection
	if connection == "" {
		connection = s.Services.Jobs.Default
	}
	builder.Register(foundation.Module{Name: name, Requires: []foundation.ProviderID{infrastructure.JobProvider(connection)}, OnRegister: func(r *foundation.Registrar) error {
		return contribute(r, infrastructure.JobDispatcherKey(connection))
	}})
}

// Events resolves the application's event bus.
func (s Services) Events() (*events.Bus, error) { return Resolve(s, EventKey) }

// Scheduler resolves the application's scheduler.
func (s Services) Scheduler() (*schedule.Scheduler, error) { return Resolve(s, SchedulerKey) }

// RealtimeHub resolves the application's realtime hub.
func (s Services) RealtimeHub() (*websocket.Hub, error) { return Resolve(s, RealtimeKey) }

// RealtimePublisher returns the hub when this process serves realtime, or the
// managed cross-process publisher when Realtime.Publisher is enabled. Both accept
// Publish, Broadcast and disconnect operations for HTTP handlers and jobs.
func (s Services) RealtimePublisher() (websocket.PublisherSource, error) {
	if hub, err := Resolve(s, RealtimeKey); err == nil {
		return hub, nil
	}
	publisher, err := Resolve(s, RealtimePublisherKey)
	if err != nil {
		return nil, safeerror.NewFault(fault.Missing, "realtime publication is not configured")
	}
	return publisher, nil
}

// realtimeRoutes mounts the shared-listener upgrade route with its declared
// middleware on the application router.
func realtimeRoutes(s Settings) Routes {
	if !s.Realtime.Enabled || !s.Realtime.Shared {
		return nil
	}
	return func(services Services) ([]foundryhttp.RouteRegistration, error) {
		hub, err := Resolve(services, RealtimeKey)
		if err != nil {
			return nil, err
		}
		d, err := Resolve(services, realtimeDeclarationsKey)
		if err != nil {
			return nil, err
		}
		return []foundryhttp.RouteRegistration{websocket.Route(hub, s.Realtime.Path, d.Middleware...)}, nil
	}
}

// RealtimeReady waits for the realtime hub's ready address, or returns an error if realtime is
// unavailable.
func (a *App) RealtimeReady(ctx context.Context) (string, error) {
	if a == nil {
		return "", safeerror.NewFault(fault.Missing, "realtime is not configured")
	}
	hub, err := a.Resources().RealtimeHub()
	if err != nil {
		return "", err
	}
	return hub.Ready(ctx)
}

// EventListenerQueueProvider names the module that registers the job delivering queued event listeners and
// binds its dispatcher at boot. It exists only when events and queued_listeners are enabled.
const EventListenerQueueProvider foundation.ProviderID = "foundry.application.events.listener-queue"

var eventListenerQueueKey = foundation.NewKey[*events.ListenerQueue](string(EventListenerQueueProvider))

// resolveListenerDestination owns the runtime defaults and validation shared by
// listener registration and the unconsumed queue warning.
func resolveListenerDestination(settings EventsSettings, connections infrastructure.JobsSettings) (jobs.ConnectionName, jobs.Policy, error) {
	connection := settings.ListenerConnection
	if connection == "" {
		connection = connections.Default
	}
	if _, ok := connections.Connections[connection]; !ok {
		return "", jobs.Policy{}, namedservice.Unknown("features.events.listener_connection", connection, "services.jobs.connections")
	}
	queue := settings.ListenerQueue
	if queue == "" {
		queue = "default"
	}
	policy := jobs.DefaultPolicy(queue)
	if err := policy.Validate(); err != nil {
		return "", jobs.Policy{}, err
	}
	return connection, policy, nil
}

// checkListenerQueue refuses queued listeners that no queue delivers: every
// dispatch of their topics would fail. It runs once the providers are
// constructed, because one of them can attach its own queue to the bus.
func checkListenerQueue(services *foundation.Services) error {
	bus, err := foundation.Resolve(services, EventKey)
	if err != nil {
		return err
	}
	// A bus accepts one queue. When it accepts this one, it had none, and the
	// application is refused with it.
	if _, err := events.NewListenerQueue(bus, jobs.DefaultPolicy("default")); errors.Is(err, fault.Duplicate) {
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "queued event listeners require features.events.queued_listeners")
}

// registerListenerQueue delivers queued event listeners as jobs on the
// configured connection and binds its dispatcher at boot.
func registerListenerQueue(builder *foundation.Builder, s Settings) error {
	connection, policy, err := resolveListenerDestination(s.Features.Events, s.Services.Jobs)
	if err != nil {
		return err
	}
	builder.Register(foundation.Module{Name: EventListenerQueueProvider, Requires: []foundation.ProviderID{EventProvider, infrastructure.JobProvider(connection)}, OnRegister: func(r *foundation.Registrar) error {
		if err := foundation.Factory(r, eventListenerQueueKey, func(resolver foundation.Resolver) (*events.ListenerQueue, error) {
			bus, err := foundation.Resolve(resolver, EventKey)
			if err != nil {
				return nil, err
			}
			return events.NewListenerQueue(bus, policy)
		}); err != nil {
			return err
		}
		return jobs.RegisterJob(r, infrastructure.JobDispatcherKey(connection), events.ListenerDefinition(policy), func(resolver foundation.Resolver) (jobs.Declaration, error) {
			queue, err := foundation.Resolve(resolver, eventListenerQueueKey)
			if err != nil {
				return jobs.Declaration{}, err
			}
			return queue.Declaration()
		})
	}, OnBoot: func(_ context.Context, r *foundation.Runtime) error {
		queue, err := foundation.Resolve(r.Services(), eventListenerQueueKey)
		if err != nil {
			return err
		}
		dispatcher, err := foundation.Resolve(r.Services(), infrastructure.JobDispatcherKey(connection))
		if err != nil {
			return err
		}
		return queue.Bind(dispatcher)
	}})
	return nil
}

// JobArchiveProvider names the module that registers the failed-job archive under JobArchiveKey. It exists
// only when worker.archive is enabled.
const JobArchiveProvider foundation.ProviderID = "foundry.application.jobs.archive"

// JobArchiveKey resolves the failed-job archive; it exists only when worker.archive is enabled.
// Services.JobArchive resolves it.
var JobArchiveKey = foundation.NewKey[*archive.Store](string(JobArchiveProvider))

// JobArchive returns the durable failed-job archive when it is enabled.
func (s Services) JobArchive() (*archive.Store, error) { return Resolve(s, JobArchiveKey) }

// registerJobArchive builds the archive store and attaches it as a failure
// sink to the worker's connection.
func registerJobArchive(builder *foundation.Builder, s Settings, source clock.Clock) error {
	// prepareJobArchive already selected and checked the database and schema.
	name, schema := s.Worker.Archive.Database, s.Worker.Archive.Schema
	connection := s.Worker.Connection
	if connection == "" {
		connection = s.Services.Jobs.Default
	}
	if _, ok := s.Services.Jobs.Connections[connection]; !ok {
		return namedservice.Unknown("worker.connection", connection, "services.jobs.connections")
	}
	builder.Register(foundation.Module{Name: JobArchiveProvider, Requires: []foundation.ProviderID{infrastructure.DatabaseProvider(name), infrastructure.JobProvider(connection)}, OnRegister: func(r *foundation.Registrar) error {
		if err := foundation.Factory(r, JobArchiveKey, func(resolver foundation.Resolver) (*archive.Store, error) {
			db, err := foundation.Resolve(resolver, infrastructure.DatabaseKey(name))
			if err != nil {
				return nil, err
			}
			return archive.New(db, schema, source)
		}); err != nil {
			return err
		}
		return jobs.RegisterFailureSink(r, infrastructure.JobDispatcherKey(connection), "archive", func(resolver foundation.Resolver) (jobs.FailureSink, error) {
			return foundation.Resolve(resolver, JobArchiveKey)
		})
	}})
	return nil
}
