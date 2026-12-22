package console

import (
	"context"
	"encoding/json"
	"flag"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

type contractArgs struct {
	configArgs
	Dir, Title, Version string
}

const (
	contractsExport = "contracts:export"
	contractsCheck  = "contracts:check"
)

func contractFlags(command string) cli.Decoder[contractArgs] {
	return cli.Flags(func(f *flag.FlagSet, a *contractArgs) {
		addConfigurationFlags(f, &a.configArgs)
		f.StringVar(&a.Dir, "dir", "", "existing dedicated generated-client directory (required)")
		f.StringVar(&a.Title, "title", "", "public API title (defaults to the application's title)")
		f.StringVar(&a.Version, "api-version", "", "public API version (required)")
	}, func(a contractArgs) error {
		if a.Dir == "" || a.Version == "" {
			return clidiag.Usage(command + " requires --dir and --api-version")
		}
		return nil
	})
}

func (s *session[S]) contracts(command string) cli.Handler[contractArgs] {
	return func(ctx context.Context, a contractArgs, streams cli.Streams) (err error) {
		settings, _, err := s.load(a.configArgs)
		if err != nil {
			return err
		}
		if !s.console.app.Framework(&settings).HTTP.Enabled {
			return safeerror.NewFault(fault.Missing, command+" requires http.enabled=true in the framework settings")
		}
		settings = s.console.headless(settings)
		app, err := s.console.build(ctx, settings)
		if err != nil {
			return err
		}
		defer func() { err = safeerror.Join("application shutdown failed", err, app.Shutdown(ctx)) }()
		contracts, err := s.console.app.Contracts(ctx, app, settings)
		if err != nil {
			return err
		}
		if a.Title == "" {
			a.Title = contracts.Title
		}
		report, err := typescript.Generate(ctx, contracts.Manifest, typescript.Options{Dir: s.console.inputPath(a.Dir), Check: command == contractsCheck, OpenAPI: openapi.Options{Title: a.Title, APIVersion: a.Version}, Surfaces: contracts.Surfaces})
		if err != nil {
			return err
		}
		return json.NewEncoder(streams.Out).Encode(report)
	}
}
