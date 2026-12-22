# Foundry-Go blueprints

This suite specifies the **Foundry-Go framework**. It does not specify or create a starter application. Consumer fixtures are framework tests, not application templates. Foundry-Go source and tests are the authority for new work.

Start with [00 — Master architecture and parity](00-master-architecture-and-parity.md). It owns milestone status, dependency order, and scope decisions. Each numbered document owns the design and acceptance criteria for its subsystem; link to those contracts instead of copying them.

The Go-way data-layer program delivered native typed queries and retired the former
query/draft generator. Current [model directives](../docs/guides/model-declarations.md) generate typed ORM
tables and identities; projections, queries and business behavior stay handwritten.

## How to implement a milestone

1. Read the master document and the milestone's prerequisites.
2. Inspect the existing Foundry-Go implementation, public consumer fixtures and tests. Reuse their contracts and patterns. Historical cross-repository references do not define new work.
3. Write independent consumer fixtures for the proposed APIs alongside implementation. Compile and exercise them in the milestone verification phase.
4. Implement the smallest complete behavior slices in the documented order, including failure paths.
5. Finish the current milestone implementation, tests and documentation, then run its verification/fix cycle. Do not run full suites or every compiler/editor probe after each slice. Record milestone status in the master status table; evidence of a run belongs to the changelog entry and the CI run, not to the blueprint tree.
6. Review the delivered consumer experience before starting the next milestone. Do not implement the whole roadmap in one pass.

## Reading the examples

Milestones 01-24 are delivered. Their examples record the design at the time and may differ from current signatures; the consumer guides and compiled fixtures own current API usage. Only [25 (deferred extensions)](25-deferred-extensions.md) describes unavailable API.

Available APIs are documented in the consumer guides; the master roadmap records verified implementation status. No database, HTTP server, ORM, authentication, storage, or WebSocket runtime is implied by the existence of a blueprint.

## Common completion gate

- Public APIs compile in an independent consumer module using only public imports.
- Behavioral tests cover the documented guarantees and failures.
- Type errors promised by the API have compile-fail coverage.
- Generation is deterministic and current.
- Existing fixtures stay green; guides, package documentation, and changelog match delivered behavior.
- Resource ownership, cancellation, concurrency, and shutdown are explicit for every long-running subsystem.
- Test data is isolated without wiping databases or resetting existing state.

Older numbered documents retain historical external source mappings. New implementation and verification must work from Foundry-Go alone.

## Implementation and verification cadence

Complete each milestone's code, tests and documentation
first, then enter its verification/fix cycle. Avoid repeating full regression,
all compiler-negative cases, all generation checks and all editor probes for each
small change or subsystem slice. During coding, use source review and keep writing tests as features are implemented.
Compilation also belongs in the milestone verification
phase: do not compile/test after minor changes. Collect findings and batch fixes
before each verification round, repeating the test/fix loop until fully done.

At the milestone gate, run the complete required acceptance suite. Diagnose and
fix failures using targeted checks, then verify the final source state before
marking the milestone complete and beginning the next. Unexecuted or deferred
checks must be recorded honestly. This changes timing, not the completion criteria
or the final framework-wide audit.
