# 18 — Imaging and model extensions

## Native backend runtime loading

Runtime loading exposes native image APIs in ordinary builds, with runtime
errors or startup warnings when libvips is absent. `AutoBackend` is the default:
compatible installed libvips capabilities are discovered and used automatically,
while the portable engine is the fallback when discovery fails and the explicit
mode when discovery is disabled. Explicit portable and required-native modes
remain available, and `NativeError` reports missing or unusable native runtimes.
The cgo bridge uses opaque native objects and checks the ABI before
initialization; no libvips development headers or pkg-config are required to
build. CGO-disabled binaries retain the portable path. Missing-library consumers
use isolated processes so installed native libraries never need to be removed or
renamed. Native execution is verified on macOS arm64; the other platform loader
branches are not executed by this repository's runs.

## Imaging capabilities

Consumers keep Foundry types, immutable plans, configured application ownership
and attachment integration.

Native installation is opt-in. Capabilities describe actual backend support,
including separate read/write, animation and color-management support; selecting
an unsupported capability fails explicitly. Portable deployments build without
native libraries.

1. Everyday editing: proportional/exact downsize and enlargement, positioned
   fill/crop, padding and canvas changes, resampling selection, arbitrary rotation,
   immutable image insertion, opacity, blend modes, masks and additional effects.
   Include blank image creation, pixel assertions, allocation preflight, concurrent
   plan reuse, independent consumers and real editor completion.
2. Text and drawing: bounded font ownership, text layout/wrapping/alignment,
   shapes and paths, usable with the same immutable plans and attachments.
3. Portable formats and animation: AVIF input, lossy WebP output, preserved
   animations where codecs support them, format capabilities and encoding controls.
   Verify actual decode/encode/transform round trips and container limits.
4. Optional native backend: additional formats (including HEIC/HEIF, JPEG 2000,
   JPEG XL and SVG rasterization where installed libvips supports them), color
   management, metadata policy, smart cropping and backend capabilities. Preserve
   bounded work and lifecycle ownership and test portable and native builds.
5. Consumer/attachment integration: reusable variants, failure paths, API
   documentation, compiler/editor contracts and relevant fuzz/race/backend checks.

Ordinary upscaling is resampling. AI super-resolution requires a separately chosen
model/runtime and is not implied by resize or sharpen; evaluate that extension
separately instead of claiming reconstructed detail from interpolation.

Typed WebP mode, quality and method controls apply to stills and every animation
frame; lossless remains the default. Native writers probe actual encoding and ICC
round trips; unsupported metadata preservation rejects explicitly.

The configured consumer exercises enlargement/padding through `application.New`
and `Services.Image()` over authenticated HTTP, configured ownership, smart
cropping, ICC conversion and borrowed upload dimension validation, and
application shutdown closes its engine. Attachment variants share the engine's
detected media and capabilities.

## Purpose and prerequisites

Prerequisites: [06](06-relations-and-advanced-queries.md), [07](07-model-lifecycle-events-and-audit.md), [11](11-storage-reliability.md), [12](12-jobs-and-worker-kernel.md). Provide reusable model capabilities so applications do not rebuild infrastructure tables and file workflows.

Rust references: `src/imaging`, `attachments`, `metadata`, `translations`, `settings`, `countries`; `tests/attachments_acceptance.rs`, `support_stores_acceptance.rs`; `docs/guides/model-extensions.md`, `blueprints/17-framework-models-image-module.md`.

## Contracts and ownership

Keep imaging, attachments, metadata, model translations, settings and country reference data in focused public packages. Share registered typed owner/key descriptors and model lifecycle integration. Framework migrations/models are framework-owned and versioned.

Attachment collections bind their owner model, collection identity, cardinality, accepted media and transformation policy. Typed metadata/settings keys bind value codecs; unrestricted JSON is an explicit dynamic facility rather than the default API.

Typed collection usage, exercised by the independent consumer:

```go
result, err := Avatar.Replace(ctx, manager, ProfileIdentity.ReferenceOf(profile), upload)
```

`UserAvatar` owns the validation/transformation policy. Upload endpoints do not duplicate it. The collection descriptor must reject a different model owner at compile time.

## Implementation slices

1. Image inspection/decoding with byte, dimension, pixel, frame and memory limits; orientation, resize/crop, format conversion and metadata policy. Reproduce supported Rust transforms/formats after dependency reuse review and codec verification.
2. Typed attachment collections, file metadata, upload hooks and replacement operations using the storage API.
3. Staged upload/attachment state, transactional ownership changes, post-commit cleanup and retryable reconciliation jobs.
4. Typed metadata keys, translated model fields, locale validation hooks, eager/batch loading, settings descriptors and country model/seeder.
5. Extension query scopes, soft-delete behavior, owner deletion cleanup and orphan inspection commands.

## Consistency and failure behavior

Persist staged upload intent before claiming an attachment is ready. Finalize ownership only after successful storage, and delete superseded objects after the ownership transaction commits. On failure, preserve the previous attachment and schedule cleanup/reconciliation for orphaned new objects. Object deletion failure must not be hidden or cause deletion of the wrong current object.

Image transforms have bounded concurrency. Reject oversized/decompression-bomb inputs before expensive processing where possible. Treat user-supplied MIME type and extension as hints, not trusted media identity.

Translation locale IDs are typed and validated through an injected locale catalog contract; milestone 20 supplies complete request/catalog integration. Keep this distinct from frontend message translations. Country data is versioned reference data with explicit seeding, never silently installed on every boot.

## Acceptance

Test collection ownership/type mismatch, cardinality, simultaneous replacements, failed storage/commit/delete, orphan reconciliation, cancellation, media limits, malformed images, transform output, typed metadata decoding, translation fallback, eager-load query counts, soft-deleted owners and idempotent reference seeding. Apply the [common gate](README.md#common-completion-gate).

## Delivered behavior

Delivered packages include `imaging`, `attachments`, `extensions`, `metadata`,
`translations`, `settings`, `countries` and the shared `i18n` locale contract.
Framework tables use generated model declarations and explicit
versioned migrations. [Image details](../docs/guides/imaging.md),
[attachment recovery](../docs/guides/attachments.md) and
[model extension ownership](../docs/guides/model-extensions.md) describe the
current boundary. The independent `profiles` consumer demonstrates policy and
transactional lifecycle composition.

Attachment cleanup preserves uncertain writes for explicit settlement, pins
acknowledged objects and separates committed ownership from cleanup failure.
Read-only provider orphan inspection never assumes that age alone authorizes
deletion. `DetachKeepFile` records deliberate retention and transfers cleanup
responsibility explicitly. Country seeding preserves application-managed
activation, conversion rate and default choices.
