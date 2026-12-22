# 00 — Master architecture and parity

## Purpose and scope

Build Foundry's capabilities in idiomatic Go: **Fat Framework, Slim Project**. Foundry owns runtime orchestration, infrastructure, typed persistence, and transport contracts. Applications own domain models, business behavior, DTOs, and registration.

Only `Foundry-Go` is being built. Its source, public contracts and tests are the authority for new work; sibling repositories are not required references. Business applications and starter products remain separate projects.

This document is the single source of truth for milestone status. Subsystem blueprints own their detailed contracts. The current status table, public implementation and consumer guides describe delivered APIs.

## Current model declaration contract

A concrete model with a constant table name is declared once with `//foundry:model`
and `foundry` tags. Generation emits its typed ORM table, binding and identity.
Queries, projections, business methods and extension policies remain ordinary Go.
See [model declarations](../docs/guides/model-declarations.md) and
[model declaration compatibility](../docs/compatibility.md#generated-model-declarations).

## Agreed architecture decisions

- The root `go.mod` owns the Go toolchain requirement. Scripts and CI read that requirement.
- One Go framework module with public feature packages, private implementation under `internal`, and development commands under `cmd`. Nested modules are permitted for independent consumer/plugin tests.
- Handwritten models generate typed ORM tables that use one shared query AST. PostgreSQL is the database adapter in scope.
- Typed model APIs are the normal application boundary: CRUD, filters, relations, joins and advanced queries must not require raw SQL when Foundry can express the operation. Missing typed coverage is framework work. Parameterized SQL remains an explicit escape hatch for unsupported database capabilities; it does not carry the model API's compile-time guarantees.
- Model-first authentication. Authentication strategies and providers are separate; one model can use multiple guards.
- Local, AWS S3, and Cloudflare R2 are required storage targets.
- WebSocket feature parity includes bounded replay and resumable subscriptions bounded by retention (protocol 2), not an event log that survives arbitrary downtime or Pusher/Echo protocol compatibility.
- Go DTOs and transport registrations own generated TypeScript and OpenAPI contracts. Browser models are not inferred from persistence models.
- Rust source/wire compatibility is not a release promise for the new Go framework. Preserve useful behaviors; document redesigned semantics and version Go transport contracts.
- Explicit registration and constructor injection; no process-global application singleton, magic runtime discovery, or exported map-based service locator.
- Needed dependencies are preauthorized by the user. Reuse existing libraries and do not add a different repository for an already-covered function; keep fixture module requirements aligned.

## Go-way data layer

The Go-way data-layer program is complete and shipped: models are declared once with `//foundry:model`, the typed ORM and shared SQL core own queries and writes, and the former generated query/draft system is removed. DTO, enum and transport generation remain. The [model declaration guide](../docs/guides/model-declarations.md) and the [ORM README](../database/orm/README.md) own the current contracts, including the compile-footprint rules.

## Milestones and dependencies

Numbering is the default implementation order. A prerequisite is a gate, not permission to silently implement a later milestone. Later integrations are stated explicitly to avoid circular dependencies.

| ID | Blueprint | Prerequisites | Implementation status |
| --- | --- | --- | --- |
| 00 | Master architecture and parity | None | Blueprint authored |
| 01 | [Repository and toolchain](01-repository-and-toolchain.md) | 00 | Complete |
| 02 | [Foundation and application lifecycle](02-foundation-and-application-lifecycle.md) | 01 | Complete |
| 03 | [Generation and language tooling](03-generation-and-language-tooling.md) | 02 | Complete |
| 04 | [Database runtime and migrations](04-database-runtime-and-migrations.md) | 02, 03 | Complete |
| 05 | [Typed models and queries](05-typed-model-and-query-core.md) | 04 | Complete |
| 06 | [Relations and advanced queries](06-relations-and-advanced-queries.md) | 05 | Complete — lifecycle and bulk-mutation integration is in 07; database tooling and operational parity are in 23 and 24 |
| 07 | [Model lifecycle, events, and audit](07-model-lifecycle-events-and-audit.md) | 05, 06 | Complete |
| 08 | [HTTP, validation, and responses](08-http-validation-and-responses.md) | 02, 03, 05, 07 | Complete — cross-feature integration contracts are documented in their owning milestones |
| 09 | [Redis, cache, and coordination](09-redis-cache-and-coordination.md) | 02 | Complete |
| 10 | [Model-first authentication](10-model-first-authentication-and-authorization.md) | 07, 08, 09 | Complete — integration contracts are documented in their owning milestones |
| 11 | [Storage reliability](11-storage-reliability.md) | 02, 08 | Complete |
| 12 | [Jobs and worker](12-jobs-and-worker-kernel.md) | 07, 09 | Complete |
| 13 | [Scheduler](13-scheduler-kernel.md) | 09, 12 | Complete |
| 14 | [WebSocket channels and protocol](14-websocket-channels-and-protocol.md) | 03, 08, 10 | Complete |
| 15 | [Distributed WebSocket behavior](15-websocket-distributed-behavior.md) | 09, 12, 14 | Complete |
| 16 | [Email](16-email.md) | 11, 12 | Complete — real-account smoke gap recorded |
| 17 | [Notifications](17-notifications.md) | 07, 10, 12, 15, 16 | Complete |
| 18 | [Imaging and model extensions](18-imaging-and-model-extensions.md) | 06, 07, 11, 12 | Complete |
| 19 | [Datatables and reporting](19-datatables-and-reporting.md) | 06, 08, 10, 11 | Complete |
| 20 | [Localization and supporting APIs](20-localization-and-supporting-apis.md) | 02, 03, 08, 09 | Complete |
| 21 | [Contracts and TypeScript](21-contracts-and-typescript-sdk.md) | 03, 08, 10, 15, 17, 19, 20 | Complete |
| 22 | [Plugin ecosystem](22-plugin-ecosystem.md) | 02 and the feature registrations above | Complete |
| 23 | [Developer tooling and testing](23-developer-tooling-and-testing.md) | 03 and delivered feature APIs | Complete |
| 24 | [Production hardening and release](24-production-hardening-and-release.md) | 01–23 | Complete |
| 25 | [Deferred extensions](25-deferred-extensions.md) | Separate future work | Deferred |

Foundation introduces the extension lifecycle and core test harness. Every feature contributes a registration interface, tests, and contract metadata as it is built. Milestones 21–24 assemble those capabilities; they do not postpone typing, testing, plugin compatibility, or observability until the end.

## Cross-cutting acceptance

Use the [common completion gate](README.md#common-completion-gate). Include negative compilation tests for wrong owners, values, IDs, relations, and payloads; isolated PostgreSQL/Redis/provider integration; race tests; protocol fuzzing; cancellation and resource-limit tests. Never claim exactly-once delivery or atomic DB/object-store commits.

Milestone status must separate implementation from verification. Record unavailable infrastructure as an outstanding check, not a passing result. Review each milestone's concrete consumer experience before the next begins.
