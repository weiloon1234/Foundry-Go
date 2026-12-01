# Configured consumer profile

<a id="agent-entry"></a>
## Agent entry

- [Run a configured consumer](#recipe-run-consumer)
- [Register native tables](model-declarations.md#recipe-register-tables)
- [Run test-owned kernels](isolated-http-tests.md#recipe-run-kernels)

<a id="recipe-run-consumer"></a>
## Runnable compact consumer

The [profile executable](../../tests/fixtures/consumer/configuredprofile/cmd/profile/main.go)
uses the same public API as the larger PostgreSQL/auth/upload fixture. From the
independent consumer module:

```sh
go run ./configuredprofile/cmd/profile
```

By default it boots two memory caches, serves a real loopback HTTP request and
shuts down. `-serve` keeps the HTTP kernel running until interrupted; `-config`
selects an optional TOML deployment file. `PROFILE__HTTP__SERVER__ADDRESS` can
select a fixed listener. These are framework acceptance examples, not a starter
application product or a production authentication template.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `foundation`.
`configuredprofile` is the example module's own package: `configuredprofile.Load`
reads its settings from the optional TOML file and `configuredprofile.Build` returns
the application.

Inputs: `ctx context.Context`, `path *string`, `serve *bool`.

The entry point is ordinary Go:

<!-- compiled-source: tests/fixtures/consumer/configuredprofile/cmd/profile/main.go#run-configured-http -->
```go
settings, err := configuredprofile.Load(*path)
if err != nil {
	return err
}
app, err := configuredprofile.Build(ctx, settings)
if err != nil {
	return err
}
if *serve {
	// A signal is a graceful stop: Run drains within the shutdown budget
	// and returns nil, or the task/cleanup failures it observed.
	return app.Run(ctx, foundation.HTTP)
}
```

`Build` registers typed domain routes through `application.New(settings).HTTP(...)`.
The [route constructor](../../tests/fixtures/consumer/configuredprofile/routes.go)
resolves its default once and retains `cache.Cache[string, string]`. Runtime
requests decode no configuration and perform no service lookup. The default
aliases `Primary`; `NamedCache` explicitly selects the independent `Reports`
store. Both selectors have the same `cache.StoreName` type.

Use Go structs for type declarations and defaults. Generated config schemas/keys
supply checked overrides; TOML and environment supply deployment values. There
is no runtime Go config execution or model-directory scan. Store configuration
and shared services in constructor fields; use `context.Context` for cancellation
and attribution and concrete actor arguments for authenticated handlers.

## What the profile's tests exercise

The tests under
[configuredprofile](../../tests/fixtures/consumer/configuredprofile) state what the
configured profile keeps:

- `TestConfiguredProfileHTTP` and `TestConfiguredProfileNamesAndDefaults`
  ([profile_test.go](../../tests/fixtures/consumer/configuredprofile/profile_test.go)):
  the profile builds and serves a loopback request; the default cache is the
  same instance as `Primary`, the named `Reports` cache is independent with no
  value leaking between them, and an unknown name does not fall back.
- `TestCacheDriverSwitchKeepsTypedConsumer` and
  `TestStorageDriverSwitchKeepsNamedConsumerAndCredentialRouting`
  ([backend_switch_test.go](../../tests/fixtures/consumer/configuredprofile/backend_switch_test.go)):
  switching the cache backend leaves the typed consumer code unchanged, and
  local/S3/R2 storage selection keeps the named consumer and its credential routing.
- `TestAuditScopeSurvivesConstructorAndKeepsBusinessTransaction`
  ([audit_scope_test.go](../../tests/fixtures/consumer/configuredprofile/audit_scope_test.go)):
  the audit dependency keeps its scope across the constructor and the business
  transaction.
- `TestConfiguredApplicationTimeZones` and
  `TestInvalidApplicationTimeZoneFailsBeforeResourceAcquisition`
  ([timezone_test.go](../../tests/fixtures/consumer/configuredprofile/timezone_test.go)):
  the application time zone is configurable, and an invalid one (`Local`,
  `Invalid/Zone`, `+24:00`) fails before any resource is acquired.
- `TestConfiguredLocaleAutomaticallyPresentsValidation`
  ([localization_test.go](../../tests/fixtures/consumer/configuredprofile/localization_test.go)):
  with locales enabled, a validation failure is presented in the configured locale.
- `TestConfiguredLogRotation` and `TestGeneratedLogRotationOverrides`
  ([logging_test.go](../../tests/fixtures/consumer/configuredprofile/logging_test.go)):
  typed rotation settings load from TOML and the generated config overrides, the
  configured retention is enforced, and rotated output keeps its bounds and
  redaction without splitting a structured record.
- `TestConfiguredMaintenanceScheduleRunsDeclaredPruning`
  ([maintenance_test.go](../../tests/fixtures/consumer/configuredprofile/maintenance_test.go)):
  the configured maintenance schedule runs declared pruning.
- `TestSmokePreservesFailureJoinedToCancellation` (profile_test.go): a cleanup
  failure joined to cancellation is preserved by the smoke run.

## Measurement interpretation

The configured profile intentionally imports application assembly and its built-in
adapters. Disabled resources stay unopened, while Go still compiles imported
packages. The ordinary model-only profile remains the narrow comparison; it is
not an equivalent web application. The full fixture measures the broader feature
catalog. Report these costs separately.

`BenchmarkSelection` measures retained handles versus typed default/named lookup.
Ordinary request code retains its handle; lookups belong in constructors.
`BenchmarkHTTPHandler` serves the same route/cache/security middleware through
an explicitly built router and the configured router. It includes the response
recorder harness. `BenchmarkHTTPRoundTrip` includes the real kernel, HTTP client,
loopback transport and response draining. Neither isolated microbenchmark is a
production throughput or tail-latency guarantee.

Follow the [native measurement method](developer-resource-measurements.md).
Cold means an empty dedicated Go/gopls cache after dependency setup, not a flushed
OS cache. Retain native RSS samples, repeated editor/runtime results, source hashes
and known background-work limitations alongside any figure.
