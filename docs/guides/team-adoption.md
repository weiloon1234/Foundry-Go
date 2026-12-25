# Using Foundry-Go in a team project

Keep your boilerplate in its own Go module. Import Foundry-Go for infrastructure;
own your application settings, domain models, DTOs, handlers, policies and explicit
registrations. Start with `application.New(settings)` and the existing
[configured consumer](consumer-startup-acceptance.md), then follow
[staged route declarations](flat-routes.md) and the [endpoint recipe](http-endpoints.md#recipe-compose-endpoint) for authenticated database work.

Use these guides to select APIs. Distribution
follows the release checks for the source you intend to publish.

Set `application.Settings.TimeZone` for the team's calendar defaults (UTC when
omitted). Date helpers, schedules, logs and report presentation share it; see
[application timezones](application-timezone.md) for constructor injection and overrides.

## Pin the runtime and development tool together

Use the Go requirement in the selected framework's [go.mod](../../go.mod).
Choose a published release tag that your team can reach through the repository or
its module proxy; see [release checks](../release-checklist.md).

From a new project directory:

```sh
go mod init example.com/team/service
# Set FOUNDRY_VERSION to the team's available, reviewed version first.
go get -tool "github.com/weiloon1234/Foundry-Go/cmd/foundry@${FOUNDRY_VERSION:?select an available framework version}"
go tool foundry doctor --dir .
```

The `tool` directive and ordinary application imports use the same Foundry-Go
requirement in `go.mod`. `go tool foundry` therefore follows the project's module
graph when the framework is upgraded; it needs no separately installed global
CLI. `foundry generate` and `foundry doctor` compare the tool's framework release
with the module's selection and fail on a known mismatch, so an older global
binary cannot silently generate code for a newer runtime. Retain `go.mod` and `go.sum` in the boilerplate. The
[independent consumer](../../tests/fixtures/consumer/go.mod) uses this arrangement,
and its [tool acceptance](../../tests/fixtures/consumer/pinned_tool_test.go)
checks the real CLI and retained generated output.

For private hosting, configure Go's private-module access for the actual module
path and provision repository credentials outside source control. A local
`replace` is useful during framework development; remove it before testing the
team's dependency distribution. Verify the selected version with:

```sh
go list -m github.com/weiloon1234/Foundry-Go
go mod verify
```

<a id="recipe-upgrade-framework"></a>
## Upgrade the framework

Commit your work, then run one command in the application module:

```sh
GOWORK=off go tool foundry upgrade v1.7.0
```

It selects the release in `go.mod` and continues in the tool of that release:
`go mod tidy`, `foundry generate --recursive`, `foundry models check` and
`foundry routes check`, the export of the client contracts
(`scripts/client-contracts.sh contracts:export`) and the build of `client/` when the
application has them, the [guide links](developer-tooling-and-testing.md#recipe-read-pinned-guides)
in `AGENTS.md` and `.claude/skills`, and `foundry docs render` and `foundry docs check`.
`latest` names the newest release, and a commit works too.

- It refuses to start, and changes nothing, for an older version or a `replace` of the
  framework in `go.mod`.
- Before it moves the requirement in `go.mod`, it refuses uncommitted changes in a file
  that it writes. When `go.mod` selects the release already, as after `go get` by hand
  or in a second run, it does not check this, so commit your work first.
- It stops at the first step that fails, with the steps that are done and open. Correct
  the cause and run the same command again; every step can run twice. When you go on to a
  newer release instead, name the one that you started from, for example
  `go tool foundry upgrade v1.7.1 --from v1.6.0`; otherwise the list of the release in
  between is not shown.
- It never commits, deploys or runs your own checks.

At the end it prints what only a person can decide: for every release in between, the
changelog's list of what needs a look, and whether the deploy tools changed, so that
the servers need `ACTION=tools-plan`. Work through that list, review `git diff` and run
your whole check.

A release without this command cannot start it. Select the new one by hand once, with
`go get github.com/weiloon1234/Foundry-Go/cmd/foundry@v1.7.0`, and then run it. It
reads the version that you used before from the committed `go.mod`; name it with
`--from v1.6.0` when the new one is committed already.

## Build your boilerplate from the public contracts

| Application concern | Starting point |
| --- | --- |
| Settings, environment/TOML and startup | [Application bootstrap](application-bootstrap.md), [generated configuration](generated-configuration.md), and the executable [configured profile](../../tests/fixtures/consumer/configuredprofile/cmd/profile/main.go) |
| Domain models and schema evolution | [Model declarations](model-declarations.md), [migrations and seeding](migrations-and-seeding.md) |
| Typed routes, validation and responses | [Endpoints](http-endpoints.md), [DTOs](http-dtos.md), [forms and request lifecycle](forms-request-lifecycle.md) |
| Authentication and tenant/resource access | [Authentication](authentication.md), [scoped model binding](scoped-model-binding.md), [browser sessions](browser-sessions.md) |
| Background work and committed effects | [Jobs](jobs.md), [scheduler](scheduler.md), [transactional outbox](outbox.md) |
| Integration tests | [Testing tools](developer-tooling-and-testing.md), [isolated HTTP database tests](isolated-http-tests.md) |
| Generated clients | [Client contracts](client-contracts.md) |
| Deployment and upgrades | [Operations](production-operations.md), [logging](logging.md), [compatibility](../compatibility.md) |

Resolve configured services in constructors and retain concrete dependencies in
domain handlers. Use the existing named-service settings rather than rebuilding
pool, cache, disk, mail or client factories. Keep transport DTOs separate from
persistence models. The fixtures demonstrate public APIs; their test credentials,
fake guards, loopback providers and domain names are not production defaults.

Scaffolding targets an existing Go package and preserves its declared package
name. Initialize each new package once in your chosen application layout. For
this new-project example:

```sh
mkdir -p models transport
printf '%s\n' '// Package models owns persisted domain declarations.' 'package models' > models/doc.go
printf '%s\n' '// Package transport owns public request and response contracts.' 'package transport' > transport/doc.go
# Add the model struct and //foundry:model directive as shown in the declaration guide.
go tool foundry make dto WidgetResponse --dir ./transport
# Add domain fields and handler behavior to the handwritten files.
go tool foundry generate --recursive --dir .
go mod tidy
go test ./...
```

Declare the model with the [model directive](model-declarations.md), generate its
table, and include that table in the application's `models.Tables()` list. Run
generation after field, tag or directive changes. The generator does not create
that registry. See [starting a model](model-scaffolding.md) for lifecycle roles
and slots. DTO and other contract declarations use the same generation command.

ORM declarations and generated contract codecs do not create database tables.
Declare reviewed forward migrations for your models and include the enabled
framework features from `app.Migrations()` in your explicit migration workflow.
Ordinary application boot never applies schema changes. Configure PostgreSQL for
persistence and Redis where distributed jobs, scheduling or shared coordination
are required. Select persistent session/token services for production authentication.

Keep generated output and `.foundry-gen.json` ownership manifests alongside their
declarations. Regenerate after declaration or framework changes. A failed
generation check names the stale files (the first 50, then a count of the rest) and
why: content, comments or formatting differs, the file is missing or obsolete, or
the ownership manifest differs. Handwritten model comments remain author-owned.
Add these checks to the boilerplate's own CI, together with its configured
integration/client tests:

```sh
go tool foundry generate --recursive --check --dir .
go vet ./...
go test ./...
go test -race ./...
```

The framework repository's `make verify` also exercises its independent fixtures,
compiler rejection and generation checks. It is a framework maintainer command;
your application CI owns your domain tests. Select an existing `gopls` with
`go tool foundry doctor --gopls /path/to/gopls --require-gopls` when validating editor
setup. [Agent tooling](agent-language-tooling.md) queries the actual consumer graph.

## Adoption boundaries

PostgreSQL is the supported database. Redis connections target explicit standalone
servers; Cluster and Sentinel routing are not implemented. MySQL/SQLite, Dart client generation,
durable WebSocket recovery (resumable subscriptions replay bounded history; there is no durable event log) and Pusher/Echo compatibility are not provided.
Type checking protects declared Go contracts; validation, authorization and
database constraints still enforce runtime input and business rules.
The local-storage and file-cache adapters require macOS or Linux.
Native acceptance was performed on macOS; run the application's integration and
load tests on its actual deployment platform before a production rollout.

Start the team's boilerplate with one real vertical slice: configuration, a
persistent authenticated actor, an authorized typed endpoint, a forward migration
and an isolated HTTP/database test. Use the existing bounded defaults and measure
the team's own workload before selecting production capacity. Local
[measurements](developer-resource-measurements.md) describe their tested profiles,
not an application throughput guarantee.
