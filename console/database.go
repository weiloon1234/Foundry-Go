package console

import (
	"cmp"
	"context"
	"flag"
	"io"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/database"
	dbcommand "github.com/weiloon1234/Foundry-Go/database/command"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Selected is what a Database command receives: the loaded settings and the one
// primary pool named by --database.
type Selected[S any] struct {
	// Settings are the loaded settings after Headless, not the database-only profile.
	Settings S
	// Connection is the selected connection name.
	Connection database.ConnectionName
	// Database is the selected primary pool.
	Database *database.DB
	// Resolver resolves the services of the database-only runtime.
	Resolver foundation.Resolver
}

// DatabaseOptions adjusts the database-only runtime of a Database command. The
// zero value adds nothing to the runtime that Database describes.
type DatabaseOptions[S any] struct {
	// Identity requires --database to name the enabled token database.
	Identity bool
	// Profile copies further settings from the loaded settings into the
	// database-only profile and returns the providers that must boot with the
	// command. It runs before anything is acquired.
	Profile func(settings S, profile *S) ([]foundation.ProviderID, error)
	// Builder adds declarations to the composed profile.
	Builder func(*application.Builder, S) error
}

type databasePlan[S any] struct {
	files   configArgs
	name    database.ConnectionName
	options DatabaseOptions[S]
	// seeding requires the identity database only when the application has one.
	seeding bool
	// settings is filled by runSelected before the handler is constructed.
	settings S
}

type databaseSelection struct {
	files configArgs
	name  database.ConnectionName
}

func addDatabaseFlags(f *flag.FlagSet, a *databaseSelection) {
	addConfigurationFlags(f, &a.files)
	f.Func("database", "required named database connection", func(name string) error {
		a.name = database.ConnectionName(name)
		return a.name.Validate()
	})
}

// Database declares a command that joins only the selected primary database, not
// its replicas, and runs no HTTP server or worker. Redis, caches, disks and job
// connections that Defaults declares still boot, with their Defaults values
// unless options.Profile changes them. The console adds --database, --config and
// --env-file. construct resolves what the command needs before its handler runs.
//
// Example: console.Database("user:create", "Create an account", userArguments, createUser, console.DatabaseOptions[config.Settings]{Identity: true})
func Database[S, A any](name cli.Name, summary string, arguments Arguments[A], construct func(Selected[S]) (cli.Handler[A], error), options DatabaseOptions[S]) Command[S] {
	return Command[S]{build: func(s *session[S]) entry {
		var selection databaseSelection
		parse := arguments.decoder(func(f *flag.FlagSet) {
			selection = databaseSelection{}
			addDatabaseFlags(f, &selection)
		}, func() error {
			if selection.name == "" {
				return clidiag.Usage("--database is required")
			}
			return nil
		})
		decode := func(args []string, help io.Writer) (A, error) {
			value, err := parse(args, help)
			if err == nil {
				s.plan = &databasePlan[S]{files: selection.files, name: selection.name, options: options}
			}
			return value, err
		}
		var factory func(foundation.Resolver) (cli.Handler[A], error)
		if construct != nil {
			factory = func(r foundation.Resolver) (cli.Handler[A], error) {
				db, err := foundation.Resolve(r, infrastructure.DatabaseKey(s.plan.name))
				if err != nil {
					return nil, err
				}
				return construct(Selected[S]{Settings: s.plan.settings, Connection: s.plan.name, Database: db, Resolver: r})
			}
		}
		e := constructedCommand(name, summary, databaseRuntime, decode, factory)
		if e.err == nil {
			e.err = arguments.check(func(f *flag.FlagSet) { addDatabaseFlags(f, &databaseSelection{}) })
		}
		return e
	}}
}

type databaseArgs struct {
	configArgs
	Database  database.ConnectionName
	Seeders   []string
	Migration string
	operation dbcommand.Command
}

func databaseFlags(family, action string) cli.Decoder[databaseArgs] {
	show := family == "migrate" && action == "show"
	decode := cli.Flags(func(f *flag.FlagSet, a *databaseArgs) {
		addConfigurationFlags(f, &a.configArgs)
		f.Func("database", "required named database connection", func(name string) error {
			a.Database = database.ConnectionName(name)
			return a.Database.Validate()
		})
		if family == "seed" {
			f.Func("id", "seeder ID; repeat to select multiple", func(id string) error { a.Seeders = append(a.Seeders, id); return nil })
		}
		if show {
			f.StringVar(&a.Migration, "migration", "", "migration to show as origin/id (required)")
		}
	}, func(a databaseArgs) error {
		if show && a.Migration == "" {
			return clidiag.Usage("--migration origin/id is required")
		}
		if !show && a.Database == "" {
			return clidiag.Usage("--database is required")
		}
		return nil
	})
	return func(args []string, help io.Writer) (databaseArgs, error) {
		a, err := decode(args, help)
		if err == nil {
			a.operation, err = databaseOperation(family, action, a)
		}
		if err != nil {
			return databaseArgs{}, cli.InvalidArguments(err)
		}
		return a, nil
	}
}

func databaseOperation(family, action string, args databaseArgs) (dbcommand.Command, error) {
	values := []string{family, action, "--format", "json"}
	if args.Database != "" {
		values = append(values, "--database", string(args.Database))
	}
	for _, id := range args.Seeders {
		values = append(values, "--id", id)
	}
	if args.Migration != "" {
		values = append(values, "--migration", args.Migration)
	}
	return dbcommand.Parse(values, io.Discard)
}

func (s *session[S]) databaseCommands() []entry {
	var result []entry
	for _, item := range []struct {
		name            cli.Name
		summary, action string
	}{
		{"migrate:status", "Inspect migration status on one named database", "status"},
		{"migrate", "Apply pending forward migrations on one named database", "up"},
		{"migrate:show", "Show one migration's SQL and metadata without a database connection", "show"},
	} {
		result = append(result, command(item.name, item.summary, settingsOnly, databaseFlags("migrate", item.action), s.migrate))
	}
	if s.console.app.Seeders != nil {
		result = append(result, s.listSeeders(), s.seed())
	}
	return result
}

func (s *session[S]) listSeeders() entry {
	return command("db:seed:list", "List reference seeders without connecting to a database", noServices, emptyFlags(), func(ctx context.Context, _ noArgs, streams cli.Streams) error {
		registry, err := s.console.app.Seeders(ctx, s.console.app.Defaults(), nil)
		if err != nil {
			return err
		}
		operation, err := dbcommand.Parse([]string{"seed", "list", "--format", "json"}, io.Discard)
		if err != nil {
			return err
		}
		return operation.Run(ctx, dbcommand.Resources{Seeders: registry}, streams.Out)
	})
}

func (s *session[S]) seed() entry {
	parse := databaseFlags("seed", "run")
	decode := func(args []string, help io.Writer) (databaseArgs, error) {
		a, err := parse(args, help)
		if err == nil {
			s.plan = &databasePlan[S]{files: a.configArgs, name: a.Database, seeding: true}
		}
		return a, err
	}
	return constructedCommand("db:seed", "Seed reference data and default admin accounts on the identity database", databaseRuntime, decode, func(r foundation.Resolver) (cli.Handler[databaseArgs], error) {
		db, err := foundation.Resolve(r, infrastructure.DatabaseKey(s.plan.name))
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, a databaseArgs, streams cli.Streams) error {
			registry, err := s.console.app.Seeders(ctx, s.plan.settings, db)
			if err != nil {
				return err
			}
			return a.operation.Run(ctx, dbcommand.Resources{Seeders: registry, Database: db, DatabaseName: a.Database}, streams.Out)
		}, nil
	})
}

// why: migration history is <schema>.schema_migrations; logs go to stderr so stdout stays JSON.
func (s *session[S]) migrate(ctx context.Context, a databaseArgs, streams cli.Streams) (err error) {
	settings, _, err := s.load(a.configArgs)
	if err != nil {
		return err
	}
	settings = s.console.headless(settings)
	if a.Database != "" {
		if _, exists := s.console.app.Framework(&settings).Services.Database.Connections[a.Database]; !exists {
			return safeerror.NewFault(fault.Missing, "selected database connection is not configured")
		}
	}
	app, err := s.console.build(ctx, settings, application.WithLogger(slog.New(slog.NewJSONHandler(streams.Err, nil))))
	if err != nil {
		return err
	}
	defer func() { err = safeerror.Join("application shutdown failed", err, app.Shutdown(ctx)) }()
	return app.RunDatabaseCommand(ctx, a.operation, application.DatabaseCommandResources{}, streams.Out)
}

// runSelected runs the command in a runtime built from Defaults, with the
// selected primary pool in place of its databases, plus what the command's
// options add.
func (s *session[S]) runSelected(ctx context.Context, invocation cli.Invocation, streams cli.Streams) error {
	app, plan := s.console.app, s.plan
	settings, _, err := s.load(plan.files)
	if err != nil {
		return err
	}
	settings = s.console.headless(settings)
	framework := app.Framework(&settings)
	connection, exists := framework.Services.Database.Connections[plan.name]
	if !exists {
		return safeerror.NewFault(fault.Missing, "selected database connection is not configured")
	}
	tokens := framework.Features.Auth.Tokens
	if plan.options.Identity || plan.seeding && tokens.Enabled {
		// Build gives an unset token database the default connection.
		if !tokens.Enabled || cmp.Or(tokens.Database, framework.Services.Database.Default) != plan.name {
			return safeerror.NewFault(fault.Invalid, "this command requires the configured identity token database")
		}
	}
	plan.settings = settings
	profile := app.Defaults()
	target := app.Framework(&profile)
	target.HTTP.Enabled = false
	target.Log = framework.Log
	target.ShutdownTimeout = framework.ShutdownTimeout
	target.TimeZone = framework.TimeZone
	target.Encryption = framework.Encryption
	target.Features.Locales = framework.Features.Locales
	target.Services.Namespace = framework.Services.Namespace
	target.Services.Database.Default = plan.name
	connection.ReadEnabled = false
	target.Services.Database.Connections = infrastructure.DatabaseConnections{plan.name: connection}
	target.Services.Database.MaxConnections = framework.Services.Database.MaxConnections
	providers := []foundation.ProviderID{infrastructure.DatabaseProvider(plan.name)}
	if plan.options.Profile != nil {
		extra, err := plan.options.Profile(settings, &profile)
		if err != nil {
			return err
		}
		providers = append(providers, extra...)
	}
	builder, err := app.Compose(profile, application.WithLogger(slog.New(slog.NewJSONHandler(streams.Err, nil))))
	if err != nil {
		return err
	}
	if plan.options.Builder != nil {
		if err := plan.options.Builder(builder, settings); err != nil {
			return err
		}
	}
	return s.runCLI(ctx, builder, invocation, streams, providers...)
}
