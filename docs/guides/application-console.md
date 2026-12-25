# Application console

<a id="agent-entry"></a>
## Agent entry

- [Declare the console](#recipe-console-application)
- [Add an application command](#recipe-console-commands)
- [Replace a copied console](#recipe-console-migration)

<a id="recipe-console-application"></a>
## Declare the console

The `console` package owns the application console: serving, workers, schedules,
migrations, seeding, maintenance, client contracts, local setup and the pinned
development tool. The application declares its settings type and hooks once.
Arguments are parsed before configuration is loaded or a resource is acquired.

`Name`, `Defaults`, `Load`, `Framework` and `Compose` are required. The loader is
the application's own; `Load` has the fields of a typical application loader's
options, so an application whose `config.LoadOptions` matches them converts
directly: `config.Load(config.LoadOptions(request))`.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `cli`, `config`, `config/toml`, `console`.

<!-- compiled-source: tests/fixtures/consumer/applicationconsole/console.go#console-loader -->
```go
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
```

<!-- compiled-source: tests/fixtures/consumer/applicationconsole/console.go#console-application -->
```go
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
```

`cmd/artisan/main.go` is one call. `Main` handles interrupt and SIGTERM, closes
standard input on cancellation, reports the error and returns the exit code. A command
that the signal ends without another error writes nothing and exits with 130, not 0. A
service command whose stop cut work short [exits with 124](production-operations.md).

<!-- compiled-source: tests/fixtures/consumer/applicationconsole/cmd/artisan/main.go#console-main -->
```go
func main() {
	os.Exit(int(console.Main(applicationconsole.Application(), applicationconsole.Commands()...)))
}
```

### Hooks

| Field | Effect | When absent |
| --- | --- | --- |
| `Headless` | Drops web-only settings for background processes and for database, maintenance, contract, Redis key and storage probe commands. `serve`, `route:list`, `config:check`, `config:inspect` and `console.Configured` commands do not apply it | Nothing is changed |
| `Background` | Extra overrides for worker, scheduler, schedule listing and job processes | Nothing is added. With or without the hook, HTTP, the realtime hub and (for `schedule:list`) the publisher are disabled after loading, then `Headless` applies |
| `Kernel` | Per-process settings, such as log files, for `serve`, `queue:work`, `schedule:work` | Nothing is changed |
| `Contracts` | Adds `contracts:export` and `contracts:check` | Not registered |
| `Seeders` | Adds `db:seed` and `db:seed:list` | Not registered |
| `Development` | Adds `dev` | Not registered |
| `Setup` | Adds `setup` when it lists a directory or file | Not registered |

With token authentication enabled, `db:seed` requires `--database` to name the token
database; without it, any configured database.

`Development` is called twice: first with `Defaults()`, to read `Toolchain`,
`Environment` and `PortVariable`, which prepare the configuration load, and then
with the loaded settings for the helpers, watched files and change check.
`Commands` keeps commands of this console, such as a worker, running beside the
server. They use the server's rebuilt binary, variables, `--config` and
`--env-file`, and restart with it after each change.

`command:list` prints every command as JSON with the runtime it needs in
`requires`: `none`, `files`, `configuration`, `selected-database`, `jobs`, `http`,
`worker`, `scheduler`, `maintenance` or `development-tools`.

`serve`, `queue:work` and `schedule:work` have `check_start: true` there: with the
leading flag `--check-start` they answer whether they can start and start nothing. A
deploy [asks them](deployment-releases.md#start-check) before it stops the running release.

<a id="recipe-console-commands"></a>
## Add an application command

Three declarations cover application commands. A duplicate name, including a
built-in name, is refused by `New` and `Main`. A command declared for another
settings type, or a handler for other arguments, does not compile.

- `console.Standalone` needs no configuration.
- `console.Configured` receives the loaded settings; the console adds `--config`
  and `--env-file`.
- `console.Database` joins only the selected primary database; the console adds
  `--database`, `--config` and `--env-file`. Replicas are not joined and no HTTP
  server or worker runs. The runtime starts from `Defaults()`, so a Redis
  connection, cache store, disk or job connection declared there still boots,
  with its `Defaults()` values unless `Profile` copies the loaded ones.

<!-- compiled-source: tests/fixtures/consumer/applicationconsole/console.go#console-commands -->
```go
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
```

`DatabaseOptions` widens the database-only runtime when a command needs more:

- `Identity` requires the selected database to be the enabled token database.
- `Profile` copies settings into the database-only profile (audit, events, mail,
  password hashing) and returns the providers that must boot, such as
  `application.AuditProvider` or an application provider. Refuse a missing
  prerequisite here, before anything is acquired.
- `Builder` adds declarations, such as event topics, to the composed profile.

`Selected.Resolver` gives `application.FromResolver` and `foundation.Resolve` in
that runtime. Read passwords with `console.ReadPassword`, never from an argument.

### Scaffolding

`make:<kind>` covers every kind of `foundry make`, with the same kind-specific
flags; `make:request` and `make:response` create and generate HTTP DTOs, and
`make:relation Model.Field` adds a relation. They run the project's pinned
`go tool foundry`.

<a id="recipe-console-migration"></a>
## Replace a copied console

Command names, flags, usage errors, JSON output, the stdout/stderr split and
exit codes match the console the template application carried, so deployment
tooling calls it unchanged. From `internal/console` and `cmd/artisan`:

| Delete | Replace with |
| --- | --- |
| `cmd/artisan/main.go` body | `os.Exit(int(console.Main(app, commands...)))` |
| `console.go`, `catalog.go`, `process*.go`, `storage_probe.go`, `redis.go`, `jobs.go`, `maintenance.go` | built in |
| `console.go` `withoutWeb` | `Headless` |
| `delivery.go` `loadDelivery` overrides | `Background` |
| `console.go`, `delivery.go` calls to the runtime logging function | `Kernel` |
| `contracts.go` | `Contracts`, returning the manifest, surfaces and default title |
| `database.go` seeding | `Seeders` |
| `database.go` profile and migration commands | built in; per-command needs move to `DatabaseOptions` |
| `setup.go` | `Setup` |
| `dev.go` | `Development` |
| `development.go` | built in |
| `password_input.go` | `console.ReadPassword` |
| `user.go`, `admin.go`, `admin_repair.go` | `console.Database` declarations that keep their argument types |

Differences to review when moving:

- The `--title` help text of the contract commands and the `--port-base` help text
  of `dev` no longer name the application's own keys.
- `--database` is added by the console, so a command's own validation runs before
  the `--database is required` check.
- `make:dto` also accepts `--http` and `--role`; new `make:<kind>` commands exist.
