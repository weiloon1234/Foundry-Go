# Independent consumer and plugin fixtures

These instructions add to the [repository rules](../../AGENTS.md). Fixtures prove
what an application can use; they are not starter products or internal unit tests.
See the [consumer guide](consumer/README.md) for existing scenario families.

## Preserve independence

- Use only public Foundry-Go imports. Consumer-owned `internal` helpers are fine;
  importing the framework's private implementation or unsafe access defeats the proof.
- Keep model/key/actor/DTO types concrete in usage examples. Do not add casts,
  reflection or untyped adapters just to hide a framework capability gap.
- Share fixture setup/definitions at their existing owner; keep each scenario's
  business behavior clear. Base/dependent plugins and consumers must use matching
  framework/Go requirements. Use [the root Makefile](../../Makefile) for module order.
- For model and DTO/contract generation, change handwritten declarations and regenerate
  owned output/manifests together. ORM declarations follow [database rules](../../database/AGENTS.md).
  Public documentation examples should agree with these executable consumers.
- Declare each concrete constant-table model in a non-test Go file with
  `//foundry:model`; regenerate tables and identity blocks rather than writing
  them. A fixture needing another table shape declares its own model.
  Low-level declarations remain allowed in `_test.go`, the ORM owner tree, generic
  model builders and runtime-table-name builders. Test-only declarations must not
  become application teaching. The generator refuses test-file directives.
- Keep guide regions current in fixture source. Regenerate compiled fences with
  `go run ./internal/cmd/renderdocs` from the repository root. Never hand-edit a
  fence to disagree with its source. `foundry models check` has no exemptions.

## Prove the advertised behavior

- Test the actual API, transport and persisted effect. Use production middleware,
  authentication and codecs; a fake that bypasses these cannot prove integration.
- Add compile-fail cases for promised owner/value/scope restrictions using the
  [existing catalog and harness](consumer/compiler_batch_test.go). Verify the intended
  type failure, not any unrelated compiler error or an invented success stub.
- Edit only owned compile-fail cases; explain merges or obsolescence with replacement evidence.
  Never replace a compile-time rejection with a runtime check or a missing generated symbol.
- The captures under `tests/oracle/testdata` and `goway/testdata/oracles` are the golden
  corpus for the current data layer's SQL, bindings and persisted formats. They were
  captured from the predecessor layer and cannot be recaptured from it; a change to them
  needs the owner's word.
- Preserve [frozen legacy evidence](goway/testdata/oracles/README.md): stable assertion
  IDs, transcripts, source provenance and publication receipts. Ordinary tests must
  not rewrite expectations or substitute ORM output for a legacy observation.
  Freeze/refreeze publication belongs to the lead's explicit recorder run with
  required PostgreSQL coverage; an offline check is not publication.
- Review changed test sources before updating owned `comparisons.json` census entries;
  preserve paired assertions. Keep ordinary behavior tests separate from legacy
  recording files. Retain frozen legacy packages until their removal is authorized;
  generator retirement alone does not authorize deleting evidence or skipping tests.
- Keep existing [footprint ceilings](goway/footprint_test.go) unchanged. New probes
  use `ceil(measured * 1.15)` and retain source/toolchain evidence. Historical oracle
  counts do not replace current measurements.
- Extend [real editor probes](../../internal/agent) for changed public completion
  contracts. Client changes use the actual strict TypeScript/runtime transport gate.
- Use existing isolated PostgreSQL schema/application helpers and scoped Redis data.
  A test may remove only what it created. Use `testkit/postgres` to remove its own
  generated schema after it passes. Retain it on failure or panic, or with
  `FOUNDRY_TEST_KEEP_SCHEMAS=1`. Clean up any exact test-created object outside that
  schema in the test itself, using the same retention rule. Register `testkit/redis`
  cleanup before application/client startup for exact test-owned key prefixes;
  failure, panic or `FOUNDRY_TEST_KEEP_REDIS_KEYS=1` retains the keys. Never reset/drop
  databases, remove unrelated schemas or data, flush shared stores or start
  duplicate services to get a clean test.
- Register cleanup before fallible startup; close clients before their providers.
  After cancellation/failure, verify cleanup and reusable capacity where ownership
  changed, not only the returned error.
- Required integration/tool checks must fail when unavailable, not silently skip.
  Reuse `testkit.TrackExternalInputs` for external compiler/editor/client inputs so
  cached parent tests cannot hide changed child inputs.

Run compiler/editor/generation checks in the root batch cadence. Private packaged
consumers are separate evidence from local `replace` fixtures; use the existing
release tools when the requested acceptance includes package consumption.
