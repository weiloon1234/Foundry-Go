package application

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/deployment"
	"github.com/weiloon1234/Foundry-Go/diagnostics"
	"github.com/weiloon1234/Foundry-Go/extensions/slots"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/logging"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/telemetry"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// Routes constructs only domain handlers from typed resources; the framework
// owns router/server creation. It runs once at Build and must perform no I/O.
type Routes func(Services) ([]http.RouteRegistration, error)

// FallbackRoutes constructs unmatched-request declarations from typed resources.
// Like Routes, it runs once during Build and must perform no I/O.
type FallbackRoutes func(Services) ([]http.Fallback, error)

// Builder collects configuration and declarations for a single application build.
type Builder struct{ state *builderState }
type builderState struct {
	mu                 sync.Mutex
	settings           Settings
	options            options
	routes             []Routes
	fallbacks          []FallbackRoutes
	spas               []spaDeclaration
	captures           []http.CaptureDeclaration
	fullOutbound       []httpclient.Name
	middleware         []http.Middleware
	observers          []http.RequestObserver
	providers          []foundation.Provider
	plugins            []foundation.Plugin
	jobs               []JobDeclaration
	events             []EventDeclaration
	schedules          []Schedules
	realtime           Realtime
	features           []Features
	models             []slots.Declaration
	migrations         []infrastructure.MigrationTarget
	telemetryReadiness foundation.Key[*diagnostics.Runtime]
	err                error
	built              bool
}

// New snapshots configuration. Build returns any invalid settings/option error.
func New(settings Settings, opts ...Option) *Builder {
	b := &Builder{state: &builderState{options: options{clock: clock.System{}}}}
	schema, err := SettingsConfigSchema()
	if err == nil {
		b.state.settings, _, err = schema.Load(settings, config.Inputs[Settings]{Validate: func(s Settings) error {
			if err := s.HTTP.Uploads.Validate(); err != nil {
				return err
			}
			return s.HTTP.CSPAllowlist.Validate()
		}})
	}
	b.state.err = err
	for _, option := range opts {
		if b.state.err != nil {
			break
		}
		if option == nil {
			b.state.err = safeerror.NewFault(fault.Invalid, "nil application option")
			break
		}
		b.state.err = option(&b.state.options)
	}
	if b.state.err == nil {
		grant, _, err := deployment.LoadRehearsal()
		b.state.err = err
		if err == nil {
			b.state.options.infrastructure = append(b.state.options.infrastructure, infrastructure.WithRehearsal(grant))
		}
	}
	return b
}
func (b *Builder) mutate(fn func()) {
	if b == nil || b.state == nil {
		return
	}
	b.state.mu.Lock()
	defer b.state.mu.Unlock()
	if b.state.built {
		b.state.err = safeerror.NewFault(fault.Closed, "application builder is already built")
		return
	}
	if b.state.err == nil {
		fn()
	}
}

// HTTP adds route constructors, recording an invalid fault for nil constructors or more than 128
// total constructors.
func (b *Builder) HTTP(routes ...Routes) *Builder {
	b.mutate(func() {
		for _, r := range routes {
			if r == nil {
				b.state.err = safeerror.NewFault(fault.Invalid, "nil application routes")
				return
			}
		}
		if len(routes) > 128-len(b.state.routes) {
			b.state.err = safeerror.NewFault(fault.Invalid, "too many route constructors")
			return
		}
		b.state.routes = append(b.state.routes, routes...)
	})
	return b
}

// Fallback adds constructors for unmatched-request fallbacks. Build validates
// their ownership together with ordinary routes and SPAs before resources boot.
func (b *Builder) Fallback(constructors ...FallbackRoutes) *Builder {
	b.mutate(func() {
		if len(constructors) > 64-len(b.state.fallbacks) {
			b.state.err = safeerror.NewFault(fault.Invalid, "too many fallback constructors")
			return
		}
		for _, construct := range constructors {
			if construct == nil {
				b.state.err = safeerror.NewFault(fault.Invalid, "nil fallback constructor")
				return
			}
		}
		b.state.fallbacks = append(b.state.fallbacks, constructors...)
	})
	return b
}

// spaDeclaration is one Builder.SPA call, snapshotted when declared.
type spaDeclaration struct {
	id     http.RouteID
	assets foundation.Key[*http.Assets]
	config http.SPAConfig
}

// SPA declares a single-page application fallback on the application router,
// served from the assets registered under assets (usually by http.AssetsModule).
// Existing files under config.Prefix are served, and an HTML navigation to a
// missing extensionless path receives config.Index with config.CacheControl;
// declared routes and more specific asset mounts keep precedence, and an asset
// mount with a less specific or equal prefix, such as a root public mount,
// defers to it (see http.Router.WithSPA). Build checks the declaration before
// any resource opens: an unknown assets key, invalid configuration or a
// duplicate route ID or prefix fails Build.
func (b *Builder) SPA(id http.RouteID, assets foundation.Key[*http.Assets], config http.SPAConfig) *Builder {
	config.Exclude = slices.Clone(config.Exclude)
	b.mutate(func() {
		if len(b.state.spas) >= 64 {
			b.state.err = safeerror.NewFault(fault.Invalid, "too many SPA declarations")
			return
		}
		b.state.spas = append(b.state.spas, spaDeclaration{id: id, assets: assets, config: config})
	})
	return b
}

// Use applies global middleware in declaration order, including router misses.
func (b *Builder) Use(middleware ...http.Middleware) *Builder {
	b.mutate(func() { b.state.middleware = append(b.state.middleware, middleware...) })
	return b
}

// ObserveHTTP adds HTTP request observers to the builder.
func (b *Builder) ObserveHTTP(observers ...http.RequestObserver) *Builder {
	b.mutate(func() { b.state.observers = append(b.state.observers, observers...) })
	return b
}

// Register adds foundation providers to the builder.
func (b *Builder) Register(providers ...foundation.Provider) *Builder {
	b.mutate(func() { b.state.providers = append(b.state.providers, providers...) })
	return b
}

// RegisterPlugin adds plugins to the builder.
func (b *Builder) RegisterPlugin(plugins ...foundation.Plugin) *Builder {
	b.mutate(func() { b.state.plugins = append(b.state.plugins, plugins...) })
	return b
}

// Build consumes the builder and constructs the application. Once construction begins, the
// builder cannot be reused, even if construction fails.
func (b *Builder) Build(ctx context.Context) (*App, error) {
	if b == nil || b.state == nil || ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "application build needs a builder and context")
	}
	b.state.mu.Lock()
	if b.state.built {
		b.state.mu.Unlock()
		return nil, safeerror.NewFault(fault.Closed, "application builder is already built")
	}
	b.state.built = true
	settings, configured, routes, spas, middleware, observers, providers, plugins, buildErr := b.state.settings, b.state.options, slices.Clone(b.state.routes), slices.Clone(b.state.spas), slices.Clone(b.state.middleware), slices.Clone(b.state.observers), slices.Clone(b.state.providers), slices.Clone(b.state.plugins), b.state.err
	jobDeclarations, eventDeclarations, schedules, realtime, features, models := slices.Clone(b.state.jobs), slices.Clone(b.state.events), slices.Clone(b.state.schedules), b.state.realtime, slices.Clone(b.state.features), slices.Clone(b.state.models)
	fallbacks, captures, fullOutbound := slices.Clone(b.state.fallbacks), slices.Clone(b.state.captures), slices.Clone(b.state.fullOutbound)
	domainMigrations := cloneMigrations(b.state.migrations)
	readiness := b.state.telemetryReadiness
	b.state.mu.Unlock()
	if buildErr != nil {
		return nil, buildErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateModelExtensions(settings.Features, models); err != nil {
		return nil, err
	}
	eventOutboxes, err := prepareEventOutboxes(settings, eventDeclarations)
	if err != nil {
		return nil, err
	}
	s := settings
	if s.TimeZone == "" {
		s.TimeZone = temporal.UTC
	}
	dates, err := temporal.NewService(configured.clock, s.TimeZone)
	if err != nil {
		return nil, err
	}
	calendar, err := schedule.NewCalendar(s.TimeZone)
	if err != nil {
		return nil, err
	}
	if err := validateShutdownBudget(s); err != nil {
		return nil, err
	}
	if !s.HTTP.Enabled && (len(routes) > 0 || len(fallbacks) > 0 || len(spas) > 0 || len(middleware) > 0 || len(observers) > 0 || len(captures) > 0) {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP declarations require HTTP to be enabled")
	}
	if len(captures) > 0 {
		if err := http.ValidateCaptureDeclarations(captures...); err != nil {
			return nil, err
		}
	}
	s.Features.WebhookCapture.declared = len(captures) > 0
	channels, err := logging.PrepareChannels(s.Log.Default, s.Log.inTimeZone(s.TimeZone), configured.logger)
	if err != nil {
		return nil, err
	}
	logger, err := channels.Channels().Default()
	if err != nil {
		return nil, err
	}
	if err := prepareUploadSettings(&s); err != nil {
		return nil, err
	}
	s.Features, err = prepareFeatureSettings(s, configured.clock)
	if err != nil {
		return nil, err
	}
	if name := s.Features.ExtensionCleanup.Jobs; name != "" {
		jobDeclarations = append(jobDeclarations, extensionCleanupDeclaration(name))
	}
	if s.Worker.Archive, err = prepareJobArchive(s); err != nil {
		return nil, err
	}
	// Services, database pools and maintenance cookies share one key ring.
	keys, err := s.Encryption.keyring()
	if err != nil {
		return nil, err
	}
	infrastructureOptions := append(slices.Clone(configured.infrastructure), infrastructure.WithClock(configured.clock), infrastructure.WithLogger(logger))
	var logChannelsOpen atomic.Bool
	appLogger := logger
	if configured.logger == nil {
		appLogger = lifecycleLogger(logger, dates.Location(), &logChannelsOpen)
	}
	// A migrate or seed command opens no log channels, so without a supplied
	// logger the statement log writes to standard error while they are closed.
	queryObserver, err := prepareStatementLog(s, appLogger, configured.queryObserver)
	if err != nil {
		return nil, err
	}
	if queryObserver != nil {
		infrastructureOptions = append(infrastructureOptions, infrastructure.WithQueryObserver(queryObserver))
	}
	if keys != nil {
		infrastructureOptions = append(infrastructureOptions, infrastructure.WithDatabaseEncryption(keys))
	}
	detectorOptions, detectorMiddleware, detectors, err := prepareStatementDetector(s, logger)
	if err != nil {
		return nil, err
	}
	infrastructureOptions = append(infrastructureOptions, detectorOptions...)
	middleware = append(detectorMiddleware, middleware...)
	failureText, err := prepareFailureText(s)
	if err != nil {
		return nil, err
	}
	plan, err := infrastructure.Configure(s.Services, infrastructureOptions...)
	if err != nil {
		return nil, err
	}
	options := []foundation.Option{foundation.WithClock(configured.clock), foundation.WithLogger(appLogger), foundation.WithShutdownTimeout(s.ShutdownTimeout), foundation.WithStopDelay(s.StopDelay), foundation.WithStartupTimeout(s.StartupTimeout)}
	gate, err := prepareMaintenance(s, configured, keys)
	if err != nil {
		return nil, err
	}
	options = append(options, foundation.WithMaintenance(gate))
	var collector *telemetry.Collector
	if s.Features.Telemetry.Enabled {
		if configured.recorder != nil {
			return nil, safeerror.NewFault(fault.Invalid, "telemetry reports through the application's own observability; it cannot use a supplied recorder")
		}
		collector, err = telemetry.NewCollector(s.Features.Telemetry.Collector, configured.clock)
		if err != nil {
			return nil, err
		}
		configured.reporters = append(slices.Clone(configured.reporters), collector.Report)
		if s.HTTP.Enabled {
			observers = append(observers, collector)
		}
	}
	captureRecorder, captureOption, err := prepareWebhookCapture(s.Features.WebhookCapture, captures)
	if err != nil {
		return nil, err
	}
	outboundRecorder, err := prepareOutboundCapture(s.Features.OutboundCapture, fullOutbound)
	if err != nil {
		return nil, err
	}
	recorder, err := prepareObservation(s.Features.Observability, configured, logger, gate)
	if err != nil {
		return nil, err
	}
	if recorder != nil {
		options = append(options, foundation.WithObservability(recorder))
	}
	migrations, err := featureMigrations(plan, s, domainMigrations)
	if err != nil {
		return nil, err
	}
	builder := foundation.NewBuilder(options...)
	builder.Register(foundation.Module{Name: "foundry.application.logging", OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
		noticeDrain, cancel := context.WithCancel(context.Background())
		if err := r.OnShutdown("channels", func(ctx context.Context) error {
			defer cancel()
			if ctx.Err() != nil {
				cancel()
			}
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			logChannelsOpen.Store(false)
			return channels.Close()
		}); err != nil {
			cancel()
			return safeerror.Join("operation failed", err, channels.Close())
		}
		if err := channels.Start(lifecycle.WithNoticeDrain(ctx, noticeDrain)); err != nil {
			return err
		}
		logChannelsOpen.Store(true)
		return nil
	}})
	registerOutboundCapture(builder, s.Features.OutboundCapture, outboundRecorder, configured.clock, logger)
	plan.Register(builder)
	registerResources(builder, s.Image, logger, channels, s.Features, configured.clock, recorder, dates, calendar)
	builder.Register(providers...).RegisterPlugin(plugins...)
	if err := registerFeatures(ctx, builder, s, configured.clock, features, models, keys); err != nil {
		return nil, err
	}
	queuedListeners := false
	if err := registerKernelDeclarations(builder, plan, s, configured.clock, jobDeclarations, eventDeclarations, schedules, realtime, detectors, failureText, &queuedListeners); err != nil {
		return nil, err
	}
	registerEventOutboxes(builder, eventOutboxes)
	registerMaintenance(builder, s.Maintenance, s.Services.Cache.Stores[s.Maintenance.Store].Driver == infrastructure.MemoryCache, gate, logger)
	if probes, err := registerProbes(builder, s); err != nil {
		return nil, err
	} else if probes != nil {
		routes = append(routes, probes)
	}
	if mount := realtimeRoutes(s); mount != nil {
		routes = append(routes, mount)
	}
	var failureTextOption http.ServerOption
	if failureText.Granted() {
		failureTextOption = http.WithFailureText(failureText)
	}
	registerHTTP(builder, s.HTTP, s.Features.Locales.Enabled, stickyReadsConfigured(s.Services.Database), routes, spas, fallbacks, middleware, observers, collector, captureOption, failureTextOption)
	registerWebhookCapture(builder, s.Features.WebhookCapture, captureRecorder)
	registerRehearsalStorage(builder, s)
	registerMetricsCollectors(builder, recorder, channels, s.Realtime.Enabled)
	if err := registerTelemetry(ctx, builder, s.Features.Telemetry, collector, readiness); err != nil {
		return nil, err
	}
	app, err := builder.Build(ctx)
	if err != nil {
		return nil, err
	}
	if queuedListeners && !s.Features.Events.QueuedListeners {
		if err := checkListenerQueue(app.Services()); err != nil {
			return nil, err
		}
	}
	if err := checkOutboundCapture(ctx, outboundRecorder, fullOutbound, s.Features.OutboundCapture.Config.Exclude, app.Logger()); err != nil {
		return nil, err
	}
	warnUnconsumedJobQueues(ctx, s, jobDeclarations, app.Logger())
	resources, err := FromResolver(app.Services())
	if err != nil {
		return nil, err
	}
	result := &App{App: app, resources: resources, migrations: migrations, databases: s.Services.Database, encryption: keys, queryObserver: queryObserver, models: models}
	if s.HTTP.Enabled {
		result.server, err = foundation.Resolve(app.Services(), HTTPKey)
	}
	return result, err
}

// Format writes a fixed label without exposing builder configuration.
func (Builder) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("application builder")) }

// LogValue returns a fixed log label without exposing builder configuration.
func (Builder) LogValue() slog.Value { return slog.StringValue("application builder") }

// validateShutdownBudget keeps each enabled listener's drain inside the single
// application budget so cleanup always receives part of it.
func validateShutdownBudget(s Settings) error {
	if s.ShutdownTimeout <= 0 || s.StopDelay < 0 || s.StartupTimeout < 0 {
		return safeerror.NewFault(fault.Invalid, "application shutdown/startup timeouts must be positive and the stop delay non-negative")
	}
	if s.HTTP.Enabled && s.StopDelay+s.HTTP.Server.ShutdownTimeout >= s.ShutdownTimeout {
		return safeerror.NewFault(fault.Invalid, "HTTP shutdown grace plus stop delay must be shorter than the application shutdown timeout")
	}
	if s.Realtime.Enabled && !s.Realtime.Shared && s.StopDelay+s.Realtime.HTTP.ShutdownTimeout+s.Realtime.Config.DrainTimeout >= s.ShutdownTimeout {
		return safeerror.NewFault(fault.Invalid, "realtime shutdown grace plus stop delay must be shorter than the application shutdown timeout")
	}
	if s.StopDelay >= s.ShutdownTimeout {
		return safeerror.NewFault(fault.Invalid, "stop delay must be shorter than the application shutdown timeout")
	}
	return nil
}
