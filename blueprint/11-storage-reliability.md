# 11 — Storage reliability

## Purpose and prerequisites

Prerequisites: [02](02-foundation-and-application-lifecycle.md), [08](08-http-validation-and-responses.md). Make storage reliability measurable for local files, AWS S3 and Cloudflare R2.

Rust references: `src/storage`, `src/imaging`, `tests/attachments_acceptance.rs`, `http_edge_acceptance.rs`; `docs/guides/storage-and-imaging.md`. Inspect the Rust adapter's buffering defaults and S3 multipart implementation as design inputs, not evidence that Rust itself is unstable.

## Public contracts and package boundaries

`storage` owns disk registration, typed `DiskID`/`ObjectKey`, metadata, transfer options, result and error contracts. `storage/local` and `storage/s3` own provider implementation. R2 uses an explicit S3-compatible provider profile with its own verified capabilities, not an assertion of complete S3 equivalence.

Core streaming shape:

```go
Put(ctx context.Context, key ObjectKey, source io.Reader, options PutOptions) (StoredObject, error)
Open(ctx context.Context, key ObjectKey, options ReadOptions) (io.ReadCloser, ReadInfo, error)
```

These are interface signature fragments. Bytes/file conveniences delegate to the streaming core. Returned readers are caller-owned and must be closed. Framework HTTP download helpers close them automatically. Typed options cover visibility intent, content type, size, checksum and conditional writes; arbitrary provider headers remain an explicit adapter escape hatch.

## Implementation slices

1. Typed keys, error taxonomy, capability descriptions, disk config and a fault-injection adapter contract suite.
2. Local streaming with root confinement, symlink escape prevention, temporary-file cleanup and atomic replacement within the same filesystem.
3. AWS S3 adapter using the official AWS SDK for Go v2 after checking existing dependencies for overlap, credential-provider chain, custom endpoints, multipart upload/abort, paginated listing and signed URLs.
4. R2 profile and real-provider verification for supported operations, signing, URL encoding, endpoints and provider-specific options.
5. HTTP multipart integration, upload policies, bounded buffers/spooling, download streams and lifecycle cleanup.

## Reliability semantics

- Never implement a method named streaming by reading the whole object into memory. Bound memory by configured buffer/part size and concurrency, not object size.
- Retry only operations whose source can be replayed safely. Non-seekable streams require bounded spooling or an explicit non-retryable result; never resend an already-consumed stream as if intact.
- Cancellation closes internal resources and aborts multipart transfers where possible. Report cleanup failures alongside the primary error; expose enough identifiers for later reconciliation.
- Distinguish not found, forbidden, unsupported capability, conflict, retryable transport failure and ambiguous completion. Do not infer nonexistence from permission errors.
- `Disk.MoveTo` copies the object before conditionally deleting the source. `Disk.CopyTo` refuses matching physical object addresses with `Invalid` and `Unchanged` before object I/O.
- Public visibility is access intent, not a requirement to send object ACLs. R2 and modern S3 configurations may rely on bucket policy/CDN access.
- Separate object keys from URLs. Encode URL path segments correctly and reject filesystem traversal; do not normalize hostile keys into a different authorized object.

DB and object storage cannot share a transaction. The attachment milestone adds staged state, compensation and reconciliation. Storage itself must return stable object/version information for those operations.

## Provider acceptance matrix

Run one shared suite for local/S3/R2 capabilities, plus provider-specific tests. Cover small/large/empty objects, unknown-length sources, canceled reads/writes, part failure, abort failure, retry boundaries, credential failure, overwrite preconditions, list cursors, ranges where supported, Unicode/spaces in keys, signing expiry and memory bounds.

Use real AWS/R2 test namespaces for provider certification; an emulator does not certify either provider. Missing credentials mean certification is pending, not passed. Never log credentials or delete objects outside the test-owned prefix.

References: [AWS SDK S3 utilities](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/sdk-utilities-s3.html), [R2 S3 compatibility](https://developers.cloudflare.com/r2/api/s3/api/). Apply the [common gate](README.md#common-completion-gate).

## Current implementation

The [storage guide](../docs/guides/storage.md) owns public contracts,
provider differences, operational limits and test configuration.

- Shared typed keys, disks, options, metadata, errors and mutation outcomes;
  bounded operations/readers, registries, lifecycle, file/byte/copy/move helpers,
  full-read checksums, pinned seekable streams and explicit URL disclosure.
- Managed local store with confined roots, one-file metadata/payload publication,
  atomic replacement, cross-process locks, bounded listing and staging cleanup.
  Local support targets macOS/Linux; managed stores are not plain asset folders.
- Official SDK S3/R2 profiles, scoped keys, ranges, bounded listing, serial multipart
  buffers, upload admission, replayable-part retries, abort confirmation, scoped
  recovery and presigned reads. Root and consumer dependency graphs are aligned.
- Existing HTTP upload/download composition, shared adapter testkit and independent
  consumer lifecycle/upload examples.
- R2 conditional single-request writes have a declared size limit. Helpers infer
  known sizes before capability checks; unsupported multipart/delete/version
  combinations fail explicitly. Physical object identity protects moves through
  different names/namespaces that alias one object.

### R2 provider differences

- R2 returns an upload-generation header on writes without retaining addressable
  historical versions. Follow-up reads use ETags; `ObjectInfo.Version` stays empty
  for R2. AWS retains its version selection behavior.
- R2 [normalizes Unicode names](https://developers.cloudflare.com/r2/reference/unicode-interoperability/).
  The profile declares `RequiresNFCKeys` and rejects other spellings in keys,
  namespaces, prefixes, reads, deletes, signing and maintenance before I/O.
  Local/AWS key identity remains byte-exact; no physical-key encoding or silent
  normalization is introduced. Existing `golang.org/x/text` supplies NFC validation.

### AWS key encoding

AWS listing responses encode spaces as `+` and literal plus signs as `%2B`.
AWS object/upload/version keys and key markers share one form-style decoder;
opaque continuation/upload/version IDs remain unchanged. R2's path-style decoder
remains separate.

## Rust storage parity review

| Rust source/behavior | Go destination and deliberate change |
|---|---|
| `StorageAdapter` bytes/file/stream operations | `storage.Backend` streaming is mandatory; conveniences delegate, never implement streaming with whole-object buffering. |
| `StorageDisk` callback boundaries and metadata | `Disk` adds typed keys/options, callback isolation, bounded ownership, checksums, explicit mutation outcomes and returned-reader cleanup. |
| Manager/disk lookup and visibility | Explicit descriptors, immutable duplicate-checking `Registry`, typed foundation modules and private-by-default public-link policy. |
| Local filesystem writes/reads/copy/move | Managed one-file metadata/payload format with confined root, atomic publication and process locks; `CopyTo`/`MoveTo` preserve exact object identity and partial outcomes. |
| Local configured asset URL | Existing typed HTTP route URLs and signed endpoints compose with `storage/http.Download`; managed storage is never exposed as a plain directory. Rust local temporary URLs were unsupported. |
| S3 multipart and URLs | One official SDK adapter with bounded reusable buffers, safe part retries, explicit abort/reconciliation, public CDN base and read-only SDK presigning. |
| Prefix listing and continuation | Typed bounded pages/cursors with exact prefix/provider scope; no unbounded recursive materialization. |
| Upload/download consumer use | Existing typed multipart capture/validation and file responses remain the transport implementation; `StoreUpload`, `Download`, `Stream` compose them. |
| R2 through S3 compatibility | Explicit R2 region/endpoint/credentials, supported single-request preconditions, and declared multipart/delete/version limits. No blanket compatibility claim. |
