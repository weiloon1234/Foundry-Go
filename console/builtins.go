package console

import (
	"context"
	"encoding/json"
	"runtime/debug"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func (s *session[S]) builtins() []entry {
	app := s.console.app
	entries := []entry{
		jobCommand(),
		command("help", "List available commands", noServices, emptyFlags(), func(_ context.Context, _ noArgs, streams cli.Streams) error { return s.catalog.help(streams.Out) }),
		command("about", "Show binary and framework module metadata", noServices, emptyFlags(), about),
		command("command:list", "Inspect the typed command catalog", noServices, emptyFlags(), func(_ context.Context, _ noArgs, streams cli.Streams) error {
			return json.NewEncoder(streams.Out).Encode(s.catalog.descriptions())
		}),
		command("route:list", "Inspect configured HTTP routes without starting services", settingsOnly, configurationFlags(), s.routes),
		command("redis:keys", "Inspect configured Redis key and channel prefixes without starting services", settingsOnly, configurationFlags(), s.redisKeys),
		command("config:check", "Validate configuration and the application graph", settingsOnly, configurationFlags(), s.checkConfig),
		command("config:inspect", "Inspect configuration sources without values", settingsOnly, configurationFlags(), s.inspectConfig),
		command("deploy:storage-probe", "Check storage write, read and delete access", settingsOnly, configurationFlags(), s.probeStorage),
		command("serve", "Run the HTTP application", httpRuntime, configurationFlags(), s.serve),
		command("queue:work", "Run the configured worker on one explicit job connection", workerRuntime, workerFlags(), s.workQueue),
		command("schedule:list", "Inspect registered schedules without starting services", settingsOnly, configurationFlags(), s.schedule(false)),
		command("schedule:work", "Run the configured scheduler", schedulerRuntime, configurationFlags(), s.schedule(true)),
	}
	if app.Contracts != nil {
		entries = append(entries,
			command(contractsExport, "Export the registered manifest, OpenAPI and TypeScript without starting services", settingsOnly, contractFlags(contractsExport), s.contracts(contractsExport)),
			command(contractsCheck, "Check registered client contracts without writing or starting services", settingsOnly, contractFlags(contractsCheck), s.contracts(contractsCheck)))
	}
	if len(app.Setup.Directories) != 0 || len(app.Setup.Files) != 0 {
		entries = append(entries, command("setup", "Create missing local configuration and runtime directories", filesOnly, emptyFlags(), s.setup))
	}
	if app.Development != nil {
		entries = append(entries, command("dev", "Run the portal dev servers and the HTTP application, restarting it when Go or configuration changes", developmentTools, devFlags(), s.dev))
	}
	entries = append(entries, s.toolCommands()...)
	entries = append(entries, maintenanceCommands()...)
	return append(entries, s.databaseCommands()...)
}

func (s *session[S]) checkGraph(ctx context.Context, settings S) error {
	app, err := s.console.build(ctx, settings)
	if err != nil {
		return err
	}
	return app.Shutdown(ctx)
}

func (s *session[S]) checkConfig(ctx context.Context, a configArgs, streams cli.Streams) error {
	settings, _, err := s.load(a)
	if err != nil {
		return err
	}
	if err := s.checkGraph(ctx, settings); err != nil {
		return err
	}
	return json.NewEncoder(streams.Out).Encode(struct {
		Valid bool `json:"valid"`
	}{true})
}

func (s *session[S]) inspectConfig(_ context.Context, a configArgs, streams cli.Streams) error {
	_, entries, err := s.load(a)
	if err != nil {
		return err
	}
	return json.NewEncoder(streams.Out).Encode(entries)
}

func (s *session[S]) serve(ctx context.Context, a configArgs, _ cli.Streams) error {
	settings, _, err := s.load(a)
	if err != nil {
		return err
	}
	if !s.console.app.Framework(&settings).HTTP.Enabled {
		return safeerror.NewFault(fault.Missing, "serve requires http.enabled=true in the framework settings")
	}
	settings, err = s.console.kernelSettings(settings, foundation.HTTP)
	if err != nil {
		return err
	}
	app, err := s.console.build(ctx, settings)
	if err != nil {
		return err
	}
	return app.Run(ctx, foundation.HTTP)
}

func (s *session[S]) routes(ctx context.Context, a configArgs, streams cli.Streams) (err error) {
	settings, _, err := s.load(a)
	if err != nil {
		return err
	}
	if !s.console.app.Framework(&settings).HTTP.Enabled {
		return safeerror.NewFault(fault.Missing, "route:list requires http.enabled=true in the framework settings")
	}
	app, err := s.console.build(ctx, settings)
	if err != nil {
		return err
	}
	defer func() { err = safeerror.Join("application shutdown failed", err, app.Shutdown(ctx)) }()
	router, err := foundation.Resolve(app.Services(), application.RouterKey)
	if err != nil {
		return err
	}
	return json.NewEncoder(streams.Out).Encode(router.Routes())
}

// why: the Redis key inventory composes the graph without building it, so no pool
// or credential is used.
func (s *session[S]) redisKeys(_ context.Context, a configArgs, streams cli.Streams) error {
	settings, _, err := s.load(a)
	if err != nil {
		return err
	}
	builder, err := s.console.app.Compose(s.console.headless(settings))
	if err != nil {
		return err
	}
	inventory, err := builder.RedisKeys()
	if err != nil {
		return err
	}
	return json.NewEncoder(streams.Out).Encode(inventory)
}

func (s *session[S]) probeStorage(ctx context.Context, a configArgs, streams cli.Streams) error {
	settings, _, err := s.load(a)
	if err != nil {
		return err
	}
	builder, err := s.console.app.Compose(s.console.headless(settings))
	if err != nil {
		return err
	}
	return application.ProbeStorage(ctx, builder, streams.Out)
}

func about(_ context.Context, _ noArgs, streams cli.Streams) error {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return safeerror.NewFault(fault.Missing, "binary build metadata is unavailable")
	}
	var framework *debug.Module
	for _, dependency := range info.Deps {
		if dependency.Path == frameworkinfo.ModulePath {
			framework = dependency
			break
		}
	}
	return json.NewEncoder(streams.Out).Encode(struct {
		Go        string        `json:"go"`
		Module    debug.Module  `json:"module"`
		Framework *debug.Module `json:"framework"`
	}{info.GoVersion, info.Main, framework})
}
