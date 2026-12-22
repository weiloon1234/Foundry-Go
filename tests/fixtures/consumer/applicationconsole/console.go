// Package applicationconsole is executable acceptance of the framework console
// over the bootstrap consumer's settings.
package applicationconsole

import (
	"context"
	"encoding/json"
	"flag"
	"os"

	"foundry.test/consumer/bootstrap"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/config/toml"
	"github.com/weiloon1234/Foundry-Go/console"
)

// doc-example:begin console-loader
func Load(request console.Load[bootstrap.Settings]) (bootstrap.Settings, []config.Entry, error) {
	schema, err := bootstrap.SettingsConfigSchema()
	if err != nil {
		return bootstrap.Settings{}, nil, err
	}
	environment := request.Environment
	if environment == nil {
		environment = os.LookupEnv
	}
	inputs := config.Inputs[bootstrap.Settings]{
		EnvFile:     config.EnvFile{Path: request.EnvFile, Name: ".env"},
		Environment: environment,
		Prefix:      "BOOTSTRAP",
		Overrides:   request.Overrides,
	}
	var settings bootstrap.Settings
	var report config.Report
	if request.TOMLFile == "" {
		settings, report, err = schema.Load(bootstrap.Defaults(), inputs)
	} else {
		settings, report, err = toml.LoadFile(request.TOMLFile, schema, bootstrap.Defaults(), inputs, toml.Options{})
	}
	if err != nil {
		return bootstrap.Settings{}, nil, err
	}
	return settings, report.Entries(), nil
}

// doc-example:end console-loader

// doc-example:begin console-application
func Application() console.Application[bootstrap.Settings] {
	return console.Application[bootstrap.Settings]{
		Name:      "fixture.console",
		Defaults:  bootstrap.Defaults,
		Load:      Load,
		Framework: func(s *bootstrap.Settings) *application.Settings { return &s.App },
		Compose: func(s bootstrap.Settings, options ...application.Option) (*application.Builder, error) {
			return application.New(s.App, options...), nil
		},
		Background: func(publisher bool) []config.Override[bootstrap.Settings] {
			keys := bootstrap.SettingsConfigKeys()
			overrides := []config.Override[bootstrap.Settings]{keys.App.HTTP.Enabled.Set(false)}
			if !publisher {
				overrides = append(overrides, keys.App.Realtime.Publisher.Set(false))
			}
			return overrides
		},
		Setup: console.Setup{
			Directories: []string{"storage", "storage/logs"},
			Files:       []console.SetupFile{{Example: ".env.example", Local: ".env"}},
		},
	}
}

// doc-example:end console-application

// GreetArgs are the typed arguments of greet.
type GreetArgs struct{ Name string }

// PingArgs are the typed arguments of database:ping.
type PingArgs struct{ Times int }

// doc-example:begin console-commands
func Commands() []console.Command[bootstrap.Settings] {
	greet := console.Configured("greet", "Greet with the configured greeting", console.Arguments[GreetArgs]{
		Flags: func(f *flag.FlagSet, a *GreetArgs) { f.StringVar(&a.Name, "name", "", "name to greet") },
		Validate: func(a GreetArgs) error {
			if a.Name == "" {
				return cli.Usage("--name is required")
			}
			return nil
		},
	}, func(_ context.Context, settings bootstrap.Settings, a GreetArgs, streams cli.Streams) error {
		return json.NewEncoder(streams.Out).Encode(struct {
			Message string `json:"message"`
		}{settings.Greeting + ", " + a.Name})
	})
	ping := console.Database("database:ping", "Query the selected database", console.Arguments[PingArgs]{
		Flags: func(f *flag.FlagSet, a *PingArgs) { f.IntVar(&a.Times, "times", 1, "queries to run") },
		Validate: func(a PingArgs) error {
			if a.Times < 1 {
				return cli.Usage("--times must be positive")
			}
			return nil
		},
	}, func(selected console.Selected[bootstrap.Settings]) (cli.Handler[PingArgs], error) {
		return func(ctx context.Context, a PingArgs, streams cli.Streams) error {
			for range a.Times {
				if err := selected.Database.Ping(ctx); err != nil {
					return err
				}
			}
			return json.NewEncoder(streams.Out).Encode(struct {
				OK bool `json:"ok"`
			}{true})
		}, nil
	}, console.DatabaseOptions[bootstrap.Settings]{})
	check := console.Standalone[bootstrap.Settings]("password:check-input", "Check that stdin holds one acceptable password",
		cli.Flags(func(*flag.FlagSet, *struct{}) {}, nil),
		func(ctx context.Context, _ struct{}, streams cli.Streams) error {
			if _, err := console.ReadPassword(ctx, streams.In); err != nil {
				return err
			}
			return json.NewEncoder(streams.Out).Encode(struct {
				OK bool `json:"ok"`
			}{true})
		})
	return []console.Command[bootstrap.Settings]{greet, ping, check}
}

// doc-example:end console-commands
