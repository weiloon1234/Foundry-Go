package console

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"strings"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func maintenanceCommands() []entry {
	declarations, err := application.MaintenanceCommands()
	if err == nil && len(declarations) != 3 {
		err = safeerror.NewFault(fault.Invalid, "maintenance commands must declare down, up and maintenance:status")
	}
	if err != nil {
		return []entry{{name: "down", requires: maintenanceRuntime, err: err}}
	}
	return []entry{
		{name: "down", requires: maintenanceRuntime, declaration: declarations[0]},
		{name: "up", requires: maintenanceRuntime, declaration: declarations[1]},
		{name: "maintenance:status", requires: maintenanceRuntime, declaration: declarations[2]},
	}
}

func maintenanceConfiguration(args []string) ([]string, configArgs, error) {
	var settings configArgs
	end := 1
configuration:
	for end < len(args) {
		name, _, equals := strings.Cut(args[end], "=")
		switch name {
		case "--config", "-config", "--env-file", "-env-file":
		default:
			break configuration
		}
		end++
		if !equals && end < len(args) {
			end++
		}
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	addConfigurationFlags(flags, &settings)
	if err := cli.ParseFlags(flags, args[1:end]); err != nil {
		return nil, settings, err
	}
	return append([]string{args[0]}, args[end:]...), settings, nil
}

func (s *session[S]) runMaintenance(ctx context.Context, args configArgs, invocation cli.Invocation, streams cli.Streams) error {
	settings, _, err := s.load(args)
	if err != nil {
		return err
	}
	builder, err := s.console.app.Compose(s.console.headless(settings), application.WithLogger(slog.New(slog.NewJSONHandler(streams.Err, nil))))
	if err != nil {
		return err
	}
	return s.runCLI(ctx, builder, invocation, streams, application.MaintenanceProvider)
}
