package app

import (
	"context"
	"flag"
	"fmt"

	fixtureconfig "foundry.test/deployacceptance/internal/config"
	"foundry.test/deployacceptance/internal/work"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/jobs"
)

type noFlags struct{}
type workerFlags struct{ Connection string }

// The deploy tool runs these commands with cli.CheckStart before it stops the
// running release.
var (
	serveCommand = cli.Define("serve", "Run the HTTP application", cli.Flags[noFlags](func(*flag.FlagSet, *noFlags) {}, nil)).AllowCheckStart()
	queueCommand = cli.Define("queue:work", "Run the worker", cli.Flags(func(flags *flag.FlagSet, args *workerFlags) {
		flags.StringVar(&args.Connection, "connection", "", "configured job connection")
	}, nil)).AllowCheckStart()
	scheduleCommand = cli.Define("schedule:work", "Run the scheduler", cli.Flags[noFlags](func(*flag.FlagSet, *noFlags) {}, nil)).AllowCheckStart()
)

func runtimeCommands(settings fixtureconfig.Settings, builder *application.Builder, receipts *work.Receipts) (*cli.Registry, error) {
	if settings.Fixture.Readiness == "refuse" {
		// Only the runtime commands have this provider, so config:check accepts a release that cannot start.
		builder.Register(foundation.Module{Name: "fixture.refusal", OnRegister: func(*foundation.Registrar) error {
			return fmt.Errorf("fixture provider refuses to start")
		}})
	}
	serve, err := declare(serveCommand, func(ctx context.Context, _ noFlags, _ cli.Streams) error {
		if !settings.App.HTTP.Enabled {
			return fmt.Errorf("serve requires enabled HTTP")
		}
		if settings.App.HTTP.Uploads.Enabled {
			return serveUploads(ctx, settings, builder, receipts)
		}
		if settings.Fixture.Readiness == "hold" {
			builder.Register(foundation.Module{Name: "fixture.readiness", OnBoot: func(context.Context, *foundation.Runtime) error {
				return receipts.Mark("readiness.started")
			}})
		}
		return run(ctx, builder, foundation.HTTP)
	})
	if err != nil {
		return nil, err
	}
	queue, err := declare(queueCommand, func(ctx context.Context, args workerFlags, _ cli.Streams) error {
		if !settings.App.Worker.Enabled || args.Connection == "" || jobs.ConnectionName(args.Connection) != settings.App.Worker.Connection {
			return fmt.Errorf("queue:work requires an enabled worker selecting its configured --connection")
		}
		return run(ctx, builder, foundation.Worker)
	})
	if err != nil {
		return nil, err
	}
	scheduler, err := declare(scheduleCommand, func(ctx context.Context, _ noFlags, _ cli.Streams) error {
		if !settings.App.Scheduler.Enabled {
			return fmt.Errorf("schedule:work requires an enabled scheduler")
		}
		return run(ctx, builder, foundation.Scheduler)
	})
	if err != nil {
		return nil, err
	}
	return cli.New(serve, queue, scheduler)
}

func declare[A any](command cli.Command[A], handler cli.Handler[A]) (cli.Declaration, error) {
	return command.Declare(func(foundation.Resolver) (cli.Handler[A], error) { return handler, nil })
}

func run(ctx context.Context, builder *application.Builder, kind foundation.KernelKind) error {
	built, err := builder.Build(ctx)
	if err != nil {
		return err
	}
	return built.Run(ctx, kind)
}
