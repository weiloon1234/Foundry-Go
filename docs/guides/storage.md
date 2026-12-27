# Typed storage

<a id="agent-entry"></a>
## Agent entry

- [Store and open bytes](#recipe-store-files)
- [Configure a local disk](#recipe-local-disk)
- [Persist uploads and serve files](#recipe-storage-http)

## Overview

`storage.Disk` owns operation limits, cancellation and returned readers.
`storage/local` supplies a managed filesystem store. `storage/s3` uses the official
AWS SDK with separate AWS and R2 profiles and a generic S3-compatible profile with
explicitly declared capabilities. Applications declare their disks once,
select their adapters and write domain policies; they do not implement transfers,
multipart cleanup or HTTP file transport.

<a id="recipe-store-files"></a>
## Ordinary application operations

Framework imports from `github.com/weiloon1234/Foundry-Go`: `foundation`, `storage/local`, `storage/s3`, `storage`, `value`; the framework's `http` package is imported as `foundryhttp` and `storage/http` as `storagehttp`.

<!-- compiled-source: tests/fixtures/consumer/storing/guide.go#store-and-open -->
```go
func StoreAndCopy(ctx context.Context, disk *storage.Disk, input io.Reader, destination io.Writer) error {
	key, err := storage.ParseKey("reports/annual.pdf")
	if err != nil {
		return err
	}
	if _, err := disk.Put(ctx, key, input, storage.PutOptions{ContentType: "application/pdf", Condition: storage.IfAbsent()}); err != nil {
		return err
	}
	body, _, err := disk.Open(ctx, key, storage.ReadOptions{})
	if err != nil {
		return err
	}
	defer body.Close()
	_, err = io.Copy(destination, body)
	return err
}
```

An `ObjectKey` preserves exact UTF-8, case and literal percent characters. It is
not a filesystem path or URL. Empty, absolute, traversal, backslash and control
character names are rejected, as are empty segments (`a//b`, `a/`) and names over
`MaxKeyBytes` (1024 bytes; on S3 the namespace counts toward it). Input is never
cleaned into a different object.
`Prefix` is an exact lexical prefix, with an optional final slash. A zero prefix
selects all objects in the configured disk namespace.

R2 normalizes Unicode names to NFC at the service boundary. Its profile exposes
`Capabilities.RequiresNFCKeys` and rejects non-NFC object keys, namespaces and
listing prefixes before provider I/O. It never silently normalizes one spelling
into another object's identity. Reads, deletes, signing and upload maintenance
follow the same rule. Local storage and AWS preserve distinct Unicode byte
spellings. This is a documented [R2 provider difference](https://developers.cloudflare.com/r2/reference/unicode-interoperability/),
not a normalization performed by `ObjectKey`. Keep display filenames separate
from application-selected object keys.

Use `PutBytes` for bytes already in memory. `PutFile` opens an application-selected
regular file, delegates to `Put`, and closes it; it never removes or modifies that
file. A directory, FIFO or other special file fails with `Invalid`. Never pass a
client filename as its filesystem path. `ReadBytes` requires an explicit maximum
and returns no partial data. Use `Open` for large bodies and always close its
reader. Full-object SHA-256 verification, when metadata provides it, completes with the
last bytes, which a damaged object does not return. A partial read or range is not a full
checksum verification.

`Size` and `Checksum` are typed optional declarations. Missing size means unknown
input length; `value.Set[int64](0)` means exactly empty. Streaming size/checksum
failures occur before publication. An ETag is an opaque quoted validator, never
an assumed MD5. Providers may reuse a validator for identical content.

`PutOptions.Metadata` carries optional per-object provider metadata:
`CacheControl`, `ContentDisposition`, `ContentEncoding`, `StorageClass`,
`EncryptionKey` (an SSE-KMS key identifier, never key material) and `Custom`
metadata. Header values are printable ASCII (use RFC 8187 encoding for non-ASCII
filenames); custom names are lowercase letters, digits and `-`, bounded to
`MaxCustomMetadataBytes`, and the `foundry-` prefix is reserved. It requires
`Capabilities.ObjectMetadata` (S3 profiles); the local store rejects it as
`Unsupported`, and R2 rejects `EncryptionKey`. Metadata is written with the
object; listings and `Stat` do not echo it back.

## Save an object into a local file

`disk.SaveFile(ctx, key, path, storage.ReadOptions{})` is the reverse of `PutFile`. Use
it when a program such as ffmpeg needs a file, or to fill a local cache:

<!-- compiled-source: tests/fixtures/consumer/storing/guide.go#save-local-file -->
```go
// LocalVideo saves an object for a program that reads files, such as ffmpeg.
func LocalVideo(ctx context.Context, disk *storage.Disk, key storage.ObjectKey, folder string) (string, error) {
	path := filepath.Join(folder, "intro.mp4")
	_, err := disk.SaveFile(ctx, key, path, storage.ReadOptions{})
	return path, err
}
```

The object is written to a hidden file in the same folder and renamed to `path` only
after its length and stored checksum were checked and the file was synced. Other
readers of `path` therefore see the complete old file or the complete new one, and a
failed or canceled call leaves the old file as it was. The folder must exist. `path`
must name a new or an existing regular file; a directory or a symbolic link fails with
`fault.Invalid`. The new file has mode `0600`. Never build `path` from a client filename.
A process that is killed during the copy can leave a `.foundry-save-*` file in the folder.
A range, and an object whose metadata has no checksum, are checked for their length only.
Attachments know their SHA-256, so [`Collection.SaveFile`](attachments.md#recipe-read-files) checks
it on every disk.

## Conditions, listing and copies

`storage.IfAbsent()` creates only when absent. `storage.IfMatch(etag)` returns a
validated replacement condition. Reads and deletes take their own typed option
structs. Inspect `disk.Capabilities()`; unsupported options fail before consuming
a source or changing the target. Individual flags describe single options and
combination flags make provider limits explicit: `ConditionalVersionDelete`
permits `IfMatch` together with `Version` on `Delete`. AWS leaves it false (a
delete condition is evaluated against the current object), so an immutable
version is deleted by `Version` alone. Deleting by the version ID recorded at
write time removes that version without a delete marker. In AWS, cleanup can
leave a marker for objects stored before versioning was enabled or for objects
without a recorded version ID in a bucket with suspended versioning.
`Capabilities.ValidatePut`, `ValidateRead`, `ValidateDelete` and
`ValidateList` are the shared checks used by `Disk` and the adapters.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Inputs: `ctx context.Context`, `disk *storage.Disk`.

<!-- compiled-source: tests/fixtures/consumer/storing/guide_listing.go#storage-1 -->
```go
prefix, err := storage.ParsePrefix("reports/")
if err != nil {
	return storage.Page{}, err
}
page, err := disk.List(ctx, storage.ListOptions{Prefix: prefix, Limit: 100})
if err != nil {
	return storage.Page{}, err
}
// Use page.Next unchanged with the same disk and prefix for the next page.
```

Listings are bounded pages, not transactionally consistent snapshots. A cursor
belongs to its adapter/bucket namespace and prefix and grants no authorization.
Listed objects carry key, size, modification time and ETag from the provider
listing. The built-in adapters leave `Version` empty in listings; `Stat` returns
it where the disk has versions. S3 builds entries from one `ListObjectsV2` page
without per-object requests, so `ContentType` and `Checksum` are zero there; use
`Stat` for complete metadata. Entries that cannot be framework objects (foreign
or unparsable keys, objects above the size limit, entries without validators,
corrupt local records) are counted in `Page.Skipped` and never fail the page.
The local store cannot read the key of a record with an invalid header, so it
counts such a record only in a listing with a zero prefix. It scans every record
for each page, so it counts the same corrupt record again on later pages.
Lowering a local store's `MaxObjectBytes` leaves larger records in place: reads
and copies refuse them, listings count them in `Page.Skipped`, and `Delete`
still removes them.
Authorization scopes belong in application-selected prefixes
and object policies; a client-supplied prefix must not choose another tenant.

`ListOptions{Delimited: true}` (with `Capabilities.DelimitedList`) lists one
level below the prefix: objects without a further `/` and each distinct child
prefix once in `Page.Directories`. `Limit` bounds objects and directories
together, and the cursor is bound to the delimited mode. `DeleteMany` deletes up
to `MaxBatchDelete` distinct keys unconditionally under one operation slot (one
`DeleteObjects` request on AWS) and reports each key in `Deleted` or `Failed`
with its own classified outcome; a partial failure also returns an error. That
error's outcome covers the whole batch: `Unchanged` when it is certain that no
key was deleted, `Applied` when it is certain that every key was, and `Unknown`
otherwise. On a versioned bucket it adds delete markers and keeps the earlier
versions.
To delete a prefix page, validate a nonempty application-authorized prefix, call
`List` with a limit at most `MaxBatchDelete`, collect the returned `ObjectKey`
values, and call `DeleteMany` only when that slice is nonempty. Retain `Page.Next`
for continuation and carry `Page.Skipped` through the result, including when no
objects are returned. Skipped entries include oversized or foreign objects that
listing omitted and deletion never attempted. A final page can have a zero
`Next`, no returned objects, and a positive `Skipped` count. That does not mean
the prefix is empty. Accumulate skipped counts across pages and inspect errors
and per-key failures. Listing and deletion are not a snapshot, so concurrently
written objects can also remain.

<!-- compiled-source: tests/fixtures/consumer/storing/guide_listing.go#delete-prefix-page -->
```go
type prefixPageResult struct {
	storage.DeleteManyResult
	Skipped int
	Next    storage.Cursor
}

func deletePage(ctx context.Context, disk *storage.Disk, prefix storage.Prefix, cursor storage.Cursor) (prefixPageResult, error) {
	if prefix.String() == "" {
		return prefixPageResult{}, fmt.Errorf("a nonempty prefix is required")
	}
	page, err := disk.List(ctx, storage.ListOptions{Prefix: prefix, Cursor: cursor, Limit: storage.MaxBatchDelete})
	if err != nil {
		return prefixPageResult{}, err
	}
	result := prefixPageResult{Skipped: page.Skipped, Next: page.Next}
	keys := make([]storage.ObjectKey, len(page.Objects))
	for i, object := range page.Objects {
		keys[i] = object.Key
	}
	if len(keys) == 0 {
		return result, nil
	}
	result.DeleteManyResult, err = disk.DeleteMany(ctx, keys)
	return result, err
}
```

`source.CopyTo(ctx, sourceKey, destination, targetKey, options)` copies a complete
source to another key or disk. It fails with `Invalid` and `Unchanged` before
provider I/O if the disk and key are the same or both adapters report the same
object address, such as one managed local directory opened through a symlink.
When two S3 adapters report different store identities for the same bucket and
full key, `MoveTo` also checks the destination metadata. When both disks share one adapter implementing
`storage.ServerCopier`, the copy runs inside the provider (S3 `CopyObject`
pinned to the source ETag/version, up to 5 GiB; the local store copies
file-to-file) and holds one operation slot on each disk. The S3 adapter declines
before any mutation when the request needs the streamed path (for example a
destination condition, or a compatible profile without declared `ServerCopy`);
the copy then streams with a read stream on the source and an operation slot on
the destination. A source within its own disk's `MaxObjectBytes` but above the
destination's fails with `LimitExceeded` and an `Unchanged` outcome before
anything is published. One above its own disk's limit fails too: a server copy by
`CopyTo` reports `LimitExceeded`, while `MoveTo` and a streamed copy read the
source first and report `IntegrityFailed`. Either way an oversized move publishes
and deletes nothing. A server copy writes the same
metadata as a streamed copy: the destination content type (the source's by
default), the source's recorded checksum and `Destination.Metadata`; S3 uses
`MetadataDirective: REPLACE`, so source cache, disposition and custom headers are
never inherited. Local copies verify the staged bytes against the source's size
and checksum before replacing the destination.

`MoveTo` copies the object and then conditionally deletes the original. It
requires conditional reads and deletes on the source. The source validator
protects concurrent replacements whose validators change. `MoveResult` records
the two outcomes separately. A failed deletion can leave two complete objects.

Both adapters must expose `ObjectLocator` so `MoveTo` can refuse matching object
addresses across namespaces or disk names. Local stores use the managed root's
identity and the full key. For S3 addresses with different store identities,
`MoveTo` checks destination metadata only when the bucket name and full key
match. Matching ETags, sizes, and modification times at those reads cause the
same refusal. A missing destination or differing metadata lets the move proceed.
The preflight requires destination metadata read access. Moves between distinct
buckets or keys skip the preflight, including retries after a failed delete.

S3-compatible store identity uses the bucket, normalized host, and any port
other than the scheme's default. HTTP and HTTPS endpoints on the same host and
their default ports share an identity even if they serve distinct stores, because
refusing a move preserves both objects. When provider routing hides a shared
store, a concurrent rewrite can make the two metadata reads differ. A proxy
can also route the metadata read and the write to different stores. Configure
one disk per physical store.

## Errors and ownership

Use `errors.Is` for ordinary categories, including `NotFound`, `Forbidden`,
`PreconditionFailed`, `LimitExceeded`, `IntegrityFailed` and `Unsupported`.
`Exists` suppresses only a genuine not-found classification. Permission failures
remain errors. Disk outcome inspection is bounded to 256 nodes and 64 unwrap
levels. If no storage classification is reached, a cyclic/deep/wide adapter error
keeps mutation outcomes unknown; failed reads still release their bodies normally.
Reached outcomes and cleanup references survive cancellation. These bounds cover
framework traversal, not work inside custom error methods, which must return.
Local/S3 adapter classification and HTTP download cancellation checks also bound
error traversal. An unclassifiable source error still runs staging cleanup and
retains the adapter's established publication state. S3 classification also isolates
panic and Goexit so they cannot skip multipart abort cleanup.
Use `errors.As` to inspect `*storage.Error` and its mutation outcome:

- `Unchanged`: the requested publication/deletion did not take effect.
- `Applied`: it took effect, but a later metadata, durability or cleanup step failed.
- `Unknown`: the provider outcome cannot be established; reconcile before retrying.
- `NotApplicable`: this operation does not mutate an object.

An error is not an automatic retry instruction. Normal formatting/logging redacts
provider messages, signed URLs and cleanup references. `Unwrap` is for controlled
diagnostics. `Cleanup().Get()` and the reference's explicit `Value()` identify
orphan work; do not place them in ordinary public responses or logs.

`Put` borrows and never closes its input. An uncooperative blocked source can delay
cancellation; its operation slot stays occupied until it actually returns.

`Config.MaxActive` and `Timeout` bound metadata and write operations (`Put`,
`Stat`, `Delete`, `List`, signing). `Timeout` also bounds opening a read stream,
which takes a slot from the separate `MaxStreams` pool (default 256) instead of a
`MaxActive` slot. An open reader is not bounded by `Timeout`: it
stays open while it makes progress and is cancelled only after
`StreamIdleTimeout` (default 2 minutes) without read progress, so a slow client
download is neither cut off mid-body nor able to exhaust write capacity. Both
pools queue in FIFO order for at most `min(Timeout, 5s)` and then fail as a
retryable `Unavailable` error matching `fault.Overloaded`; nothing was started.
`Stats` reports `Active` work and the `Streams` subset. `Open`
returns an owned reader that holds a stream slot until close, cancellation,
idle timeout or shutdown.
`Disk.Close(ctx)` cancels work and interrupts owned readers. Closing an individual
reader also cancels its backend context before closing the body, so an active read
retains its cancellation cause. A timed-out disk close does not release capacity
early: wait for `Disk.Done()` before closing its backend.

For application assembly use adapter modules (`local.Module`/`s3.Module`) and
`storage.Module` with an explicit dependency on the adapter's provider ID. Factories
perform no I/O; adapters start at boot and close after disks drain. Module cleanup
waits for actual callback exit rather than closing infrastructure beneath it.

<a id="recipe-local-disk"></a>
## Local managed store

`local.Config.Staging` bounds large-write slots and payload reservations for the
**managed root across processes**, including HTTP and worker roles. All processes
sharing a root must use the same staging limits. Known sizes at most
`SmallObjectBytes` bypass the large-write budget. Unknown lengths reserve
`MaxObjectBytes`. Both puts and server-side copies publish the reserved byte count in their staging
entry name and hold the existing writer lock before reading input. Entries live
in the private `.foundry-staging` directory inside the managed root. A short
cross-process `flock` on its admission lock file serializes scanning reservations,
checking the combined budget and creating the new entry. Exhaustion returns the
typed capacity error immediately, without waiting for another upload to finish.
The admission lock is released before input is read. No in-memory counter grants
extra capacity to another process.

Publication renames the entry into its final object; successful cleanup removes
it. A crash releases the writer lock and leaves the entry behind. The store removes
such entries by itself: every start does it, and so does a write that would
otherwise be refused for lack of staging capacity. An entry that a writer still
holds, in any process, is never touched. An entry that cannot be removed stays
charged, and the refusal then carries the reason. Admission scans only the staging
directory in fixed-size batches; published-object listing, walking and `MaxScan`
exclude that directory. Startup and `Prune` scan only this dedicated
staging directory, independently of the published-object listing ceiling. With
staging limits disabled, writes still use this directory but omit the reservation
suffix from their filenames. If limits are later enabled, live unreserved writers
charge at least the full `MaxBytes` budget.
Keep each disk's `MaxActive` greater than the root's staging slot cap.
Zero staging limits disable the shared staging budget. Named disks expose the same
policy as `infrastructure.LocalDiskSettings.Staging`.

Staging and atomic publication stay on the same managed filesystem. Provision
record/filesystem overhead and persistent object capacity beyond payload
reservations. To survive a completely full large volume, small publications need
a separate managed disk on independently reserved storage.

The application declares its disk and the typed service keys once:

<!-- compiled-source: tests/fixtures/consumer/storing/files.go#disk-keys -->
```go
var Files = storage.DefineDisk("documents")
var FileDisk = foundation.NewKey[*storage.Disk]("domain.documents")
var localBackend = foundation.NewKey[*local.Backend]("infrastructure.local-files")
```

Then it provides the adapter and the disk:

<!-- compiled-source: tests/fixtures/consumer/storing/files.go#local-disk -->
```go
func LocalProviders(root string) []foundation.Provider {
	adapter := local.Module("infrastructure.local-files", localBackend, local.DefaultConfig(root))
	disk := storage.Module("domain.documents", FileDisk, Files, storage.DefaultConfig(), []foundation.ProviderID{adapter.Name}, func(r foundation.Resolver) (storage.Backend, error) { return foundation.Resolve(r, localBackend) })
	return []foundation.Provider{disk, adapter}
}
```

Provision an existing, empty, operator-controlled directory, then use
`local.DefaultConfig(absoluteRoot)`. The adapter rejects unrelated populated roots.
It writes a format marker and private files with 0600/0700 permissions. It never
imports, wipes, or overwrites arbitrary existing directories.

Keys map to SHA-256 filenames. Each published file contains one bounded binary
header, metadata and payload, atomically renamed from a staging file in the same
filesystem. This preserves case/Unicode key identity even on case-insensitive
macOS volumes and avoids a separate metadata/payload commit. `os.Root` confines
filesystem access; advisory locks coordinate publications across processes.
Publications and deletes lock only their key's hash shard (while holding the
store lock shared, so an exclusive holder still excludes every writer); keys in
different shards proceed in parallel. A contended lock wait polls with a
jittered backoff (up to 25 ms) and honors cancellation, so a canceled waiter
holds no thread or file. An unconditional publication or delete holds
its shard lock only across the rename or removal; a conditional one (`IfAbsent`,
`IfMatch`, conditional delete) holds it until the directory sync made the change
durable, so no other conditional writer acts on a change that a crash could
still undo.
`Sync` defaults on and syncs files/directories for crash durability: the staging
file before publication and both the staging and shard directories after the
rename, before success is reported; parent directories are synced when their
managed subdirectories are created. This is an
operator-controlled object store, **not a directory of plain uploaded files**.
Back it up as a complete store. Use the HTTP storage bridge to serve content.

Local support targets macOS and Linux. Other platforms return
`Unsupported`; no Windows/network-filesystem durability certification is claimed.
Historical versions are not retained. A file opened before replacement can finish
reading that inode; subsequent pinned opens fail when the validator changes.

`Prune(ctx, olderThan, limit)` removes only recognized abandoned staging files,
skips locked active uploads and never removes published objects. The store already
removes them at its start and before it refuses a write. Only a process that runs
for months without staging limits needs `Prune` as well, through application
maintenance or an explicitly registered [scheduler](scheduler.md) task.
Listing scans bounded directory batches with a bounded selection heap. It is
O(number of managed files) per page. `MaxScan` limits work and fails explicitly
rather than returning an incomplete successful page; size it for the deployment.
The local store supports delimited listings and same-store server copies; it
does not accept per-object provider metadata.

## AWS S3 and Cloudflare R2

Both profiles use one official AWS SDK dependency family, with no alternate S3
client library. Configure an existing general-purpose bucket and optional trailing
slash `Namespace`; the namespace is prepended once by the adapter. There are no
bucket creation/deletion or policy/ACL mutation methods. Directory buckets,
access point ARNs and automatic bucket discovery are outside this adapter.

`DefaultConfig(bucket, region)` uses AWS's credential provider chain. Explicit
credentials or a named profile can be supplied. Typed `Config.Endpoint` owns the S3 endpoint;
AWS endpoint environment overrides do not change this scope. `R2Config(bucket, accountEndpoint,
credentials)` requires explicit credentials, HTTPS and the account's R2 endpoint,
uses region `auto` and does not fall back to AWS host credentials. Keep secrets in
an untracked environment/provider configuration, never application source.

A declared `Size` below `PartBytes` retains only that many bytes; larger or
unknown-length inputs use pooled `PartBytes` buffers plus fixed transfer buffers
and a bounded parts manifest. `PartConcurrency` (default 1) bounds concurrent
part uploads per object: 1 uploads parts serially with one buffer, N keeps up to
N parts in flight while one more buffer fills, so an upload retains at most
N+1 buffers. `MaxUploads` bounds uploads across all disks sharing a backend and
queues briefly before failing as retryable overload (`fault.Overloaded`).
Inputs are consumed once. Small/empty inputs use PutObject only
after EOF/length/checksum checks. Larger inputs stage multipart parts and publish
only after complete input validation. Transport Content-MD5 checks each part;
a known full SHA-256 is recorded as metadata. For any multipart upload without
an expected checksum, the returned publication has the computed SHA-256, but a
later `Stat` or `Open` has no full checksum to return.

The PutObject/CompleteMultipartUpload acknowledgement establishes publication
and supplies the returned ETag and version. With `VerifyPublication` (default
on) one HEAD pinned to that validator/version reads the provider's
Last-Modified; when it is disabled or refused (for example write-only
credentials) the publication is still returned as applied, with the response
`Date` as its modification time, instead of becoming uncertain.

Only reads and replayable part uploads/abort cleanup have bounded SDK retries,
using retryers built once per backend. PutObject, CreateMultipartUpload,
CompleteMultipartUpload and CopyObject never automatically retry ambiguous
effects. The no-retry policy applies to S3 API operations only; credential
clients created by configuration loading (IMDS, STS, SSO) keep their own
retries. Failed multipart work attempts abort with a separate,
bounded cleanup context even when the input context is canceled. Lost creation
responses may not disclose an upload ID; cleanup references still identify the
key scope. Configure provider lifecycle expiration for abandoned multipart work;
`ListUploads` inspects bounded, scoped staging pages. `UploadFromCleanup` recovers
a known upload reference; a lost upload ID requires inspection. `AbortUpload` only
affects that staging upload, verifies remaining parts and performs bounded cleanup
rounds. It rejects keys that the same adapter is writing. Other-process
owners must be stopped or reconciled first; age alone is not proof of abandonment.
No maintenance call deletes a published object. A cleanup reference is diagnostic
metadata, not authorization, and must remain inside trusted operational tooling.

AWS advertises conditional writes/deletes and immutable version selection. The
R2 profile advertises ranges, conditional reads, and conditional create and
replace through multipart completion up to `MaxObjectBytes`.
Conditional deletion and historical versions remain unsupported. AWS
conditional deletion cannot be combined with historical-version selection; the
provider evaluates its condition against the current object. S3's mutable `null`
version is not an immutable VersionID and is rejected as an explicit selector.

Attachments support R2 through their own write-once key lifecycle. Originals
use a unique file ID; each variant generation uses a new variant ID. Every
object is created with `IfAbsent`, and cleanup commits a terminal row state
before deleting. A key can never name a later live generation, so unconditional
cleanup cannot delete data that attachments must keep. Stale writers are fenced
after put; scheduled reconciliation sweeps old objects only within
registered attachment scope prefixes and only with a durable `cleaned` tombstone
in the current database. Unknown keys are reported with per-page counts and
key samples by `InspectStorage`, never deleted, even when disks or databases
share a namespace. Retired objects and stale-writer tombstones also wait the
configured attachment `CleanupGrace` before physical deletion.
The [attachment recovery contract](attachments.md#publication-and-recovery) describes grace periods and retained files.
Validation accepts only the variant key derived from the variant ID. This does not
add conditional delete to R2 or change the requirements of `MoveTo`.

R2's upload-generation response header is also not a retained-version selector:
its `ObjectInfo.Version` stays empty and follow-up reads pin the ETag. An
unsupported provider option fails; it is never silently ignored.

`CompatibleConfig(bucket, region, endpoint, capabilities)` selects a generic
S3-compatible service (MinIO, DigitalOcean Spaces, Backblaze B2 and similar)
with path-style addressing. It needs explicit credentials (`Config.Credentials`
or `WithCredentials`) and never uses a profile or the AWS credential chain.
Nothing is inferred from the endpoint:
`CompatibleCapabilities` declares conditional create/replace/delete, retained
versions, single-request-only conditions, NFC key normalization, server-side
copy, path-style listing decoding and browser form uploads. Ranges, conditional
reads, delimited listing and object metadata are always advertised, so the
service must support them. Declare only what the service enforces; an option
that needs an undeclared guarantee fails as `Unsupported` before provider I/O
(without `ServerCopy`, a copy streams instead). Compatible store
identity follows the [move alias rules](#conditions-listing-and-copies).
`AllowHTTP` opts this
profile into a plain-HTTP endpoint for local development only; AWS and R2 always
require HTTPS. The `s3_compatible` disk driver exposes the same settings under
`cloud.compatible` and `cloud.allow_http`.

Credentials from a Foundry provider that reports no expiry are cached for at
most five minutes, so rotating providers are consulted again; that refresh
deadline is not treated as a credential expiry and does not shorten signed URLs.

<a id="recipe-storage-http"></a>
## HTTP and links

`PersistUpload` stores an already validated upload under a key:

<!-- compiled-source: tests/fixtures/consumer/storing/files.go#persist-upload -->
```go
func PersistUpload(ctx context.Context, disk *storage.Disk, key storage.ObjectKey, file foundryhttp.UploadedFile) (storage.StoredObject, error) {
	return storagehttp.StoreUpload(ctx, disk, key, file, storage.PutOptions{})
}
```

`DownloadDocument` returns the object as a download named `document.bin`:

<!-- compiled-source: tests/fixtures/consumer/storing/files.go#download-document -->
```go
func DownloadDocument(disk *storage.Disk, key storage.ObjectKey) foundryhttp.Download {
	return storagehttp.Download(disk, key, storage.ReadOptions{}).WithName("document.bin")
}
```

`storage/http.StoreUpload` persists an already validated `http.UploadedFile`, uses
a server-selected key, closes its temporary reader and returns a stable
`StoredObject`. Existing HTTP multipart limits, spooling, validation and request
cleanup remain the single implementation. Persist uploads before the request
ends; the original upload handle cannot be retained for a later job.

`storage/http.Download(disk, key, options)` returns the existing typed
`http.Download`. It defers opening until the handler/authorization succeeds,
retains HEAD/range/validator handling and closes readers automatically. Seeking
reopens provider ranges pinned to a version or ETag; it does not buffer the whole
object. `Stream` uses the existing finite streaming response without HTTP range
negotiation. Presentation names and declared response media types remain explicit.
Capacity exhaustion (`fault.Overloaded`, `LimitExceeded`), shutdown of a disk
or attachment manager, and server-side deadlines map to a retryable 503
`unavailable` response.

When an application service reads storage or attachments itself, use
`storage/http.ResponseError(err)` inside the deferred `http.StreamFrom` or
`http.DownloadFrom` source after a failed read. Handle domain and authorization
errors with the application's own mapper first. Call `ResponseError` only for a
non-nil read error. It preserves the original cause and the same mapping used by
`Download` and `Stream`: typed storage not-found becomes 404, forbidden 403,
precondition failure 412, and an unsatisfiable range 416. Capacity, shutdown and
cancellation failures use 503. Every other failure uses 500.

<!-- compiled-source: tests/fixtures/consumer/storing/guide.go#deferred-storage-errors -->
```go
func AuthorizedStream(disk *storage.Disk, key storage.ObjectKey, authorize func(context.Context) error) foundryhttp.Stream {
	return foundryhttp.StreamFrom(func(ctx context.Context) (foundryhttp.StreamContent, error) {
		if err := authorize(ctx); err != nil {
			return foundryhttp.StreamContent{}, err
		}
		body, info, err := disk.Open(ctx, key, storage.ReadOptions{})
		if err != nil {
			return foundryhttp.StreamContent{}, storagehttp.ResponseError(err)
		}
		return foundryhttp.StreamContent{Body: body, MediaType: foundryhttp.MediaType(info.Object.ContentType), Length: value.Set(info.Length)}, nil
	}).WithDisposition(foundryhttp.DispositionAttachment)
}
```

For a missing attachment object's test setup, see
[testing missing backing objects](attachments.md#test-missing-backing-objects).

Private disks are the default. `disk.PublicURL` requires `Visibility: storage.Public`
and an explicitly configured public base; neither setting changes provider access
policy. The local store has no public URL (`Unsupported`). An S3 public base is
the bucket/CDN root; Namespace is appended from the
same adapter configuration. Keys are escaped literally, including `%`, `?`, `#`,
spaces and Unicode; a literal `+` is encoded as `%2B` because some CDNs and
S3-compatible servers decode a path `+` as a space. AWS listing responses decode form-style spaces (`+`)
and escaped literal plus signs (`%2B`) exactly once, including multipart key
markers; R2 retains its path-style listing decoder. An authenticated S3 API endpoint is never guessed to be a
public URL.

`disk.TemporaryURL(ctx, key, storage.LinkOptions{ExpiresIn: 5*time.Minute})`
creates a signed **read** URL on the S3 adapter profiles. `ExpiresIn` is from
one second to `MaxLinkLifetime` (seven days), and known temporary-credential
expiry can shorten it. Formatting redacts the bearer URL and implicit
JSON serialization fails; explicitly put `link.URL()` in an authorized response
DTO. Revocation can invalidate a link earlier. `LinkOptions.ResponseContentType`
and `ResponseContentDisposition` are signed provider response overrides (for
example a download filename); they never change stored metadata. Local content uses the existing
[typed signed HTTP endpoint](http-signed-urls.md) around the download bridge;
there is no separate local signing algorithm or filesystem server.

`disk.TemporaryUploadURL(ctx, key, storage.UploadLinkOptions{...})` signs a
direct client upload (a single S3 `PutObject`, at most 5 GiB and the disk's
`MaxObjectBytes`) for an application-selected key. `Size` must be at least one
byte: SigV4 does not sign a zero `Content-Length`, so an empty link would accept
any size; store empty objects with `Put`. The exact `Size`, `ContentType`, optional `Checksum`
metadata and optional `IfAbsent` condition are signed; the client must send the
returned `UploadLink.Headers()` unchanged with `Method()` to `URL()`. The link is
a bearer write credential: authorize the caller first, return it only through an
explicit response DTO (formatting redacts it and implicit JSON fails), and
confirm the object with `Stat` before relying on it. Replacement conditions are
not offered.

`disk.TemporaryUploadForm(ctx, key, storage.UploadFormOptions{...})` signs an HTML
form (S3 POST-policy) upload for browsers that post a file directly. The policy
pins the exact bucket and key (never a `starts-with` prefix), the exact
`ContentType`, a `content-length-range` of `[MinSize, MaxSize]` (at most 5 GiB and
the disk's object limit) and optional checksum metadata, and expires with the
link lifetime rules above. Render `UploadForm.Fields()` as hidden inputs in
order, then the file input named `FileField()` last, posting to `URL()`. The
form is a bearer write credential with the same disclosure rules as an upload
link. R2 does not implement POST-object uploads (`Unsupported`); a compatible
profile must declare `FormUploads` (`cloud.compatible.form_uploads`).

## Verification

`testkit/storage.Run` provides the shared adapter contract. The source suite covers
key identity, empty values, interrupted reads, conditional operations, ranges,
listing and cancellation. Local cases add confinement, publication, cleanup,
copy/move, seek and lifecycle behavior. SDK wire cases inject part/completion/abort
failures and check signing/expiry. Wire peers are not provider certification.
The live R2 cases cover uploads, conditional writes, ranges,
listing, signed/public URL payload integrity, interrupted multipart aborts and
scoped cleanup; its conditional-delete case skips because that capability is
explicitly unsupported. The live AWS cases cover immutable version reads, conditional deletion,
encoded-key object/multipart pagination, signed payload integrity and cleanup of
historical versions/delete markers. Public-URL reads are an optional test on both
providers.

Real-provider tests are opt-in and require explicitly configured test-only buckets
and prefix roots. The framework never creates buckets or changes their policies.
For AWS use `FOUNDRY_TEST_S3_BUCKET`, `FOUNDRY_TEST_S3_REGION`,
`FOUNDRY_TEST_S3_PREFIX` (ending in `/`) and optionally `FOUNDRY_TEST_S3_PROFILE`,
alongside the ordinary private AWS credential chain. R2 uses the equivalent
`FOUNDRY_TEST_R2_BUCKET`, `FOUNDRY_TEST_R2_PREFIX`, `FOUNDRY_TEST_R2_ENDPOINT`,
`FOUNDRY_TEST_R2_ACCESS_KEY_ID`, `FOUNDRY_TEST_R2_SECRET_ACCESS_KEY` and optional
`FOUNDRY_TEST_R2_SESSION_TOKEN`. An explicitly configured `FOUNDRY_TEST_S3_PUBLIC_BASE`
or `FOUNDRY_TEST_R2_PUBLIC_BASE` enables a scoped public-URL read test; it never
changes bucket access policies. Set the corresponding `*_REQUIRED=1` to fail
rather than skip when no test bucket is configured. Keep all secrets outside
tracked files/logs.

Each test creates a cryptographically random child namespace. It checks the
listing permissions that cleanup needs before writing. Cleanup checks every full
key and removes only test-owned unfinished uploads, objects and (on AWS) historical versions/delete
markers. AWS certification requires version-list/delete permissions so test data
is not orphaned in versioned buckets. `FOUNDRY_TEST_S3_VERSIONED_REQUIRED=1` also
requires the selected test bucket to be already versioned for immutable-version
certification; the tests never enable versioning. Missing credentials or skipped
version coverage remain pending certification, never a passing result.

Run configured cloud cases with `go test -v ./storage/s3 -run '^TestReal'`.
Local resource measurements use `go test ./storage/local -run '^$' -bench
BenchmarkLocalStream -benchmem`; these report throughput/allocations, not a claim
that cumulative allocation equals peak retained memory. Hard input/part/page and
active-operation bounds have separate behavioral cases.

## Attachment backups

Set `features.attachments.config.cleanup_grace = "72h"` or longer when object
backups run daily. In Go, set `CleanupGrace` on `attachments.Config`. The default
is `0` for development. The grace must exceed the object-copy interval plus margin so a database snapshot can still find objects retired during
the copy. It covers replacement, variant cleanup, reconciliation and stale-writer
cleanup. Files waiting for the grace do not delay the cleanup of others. Turn on the
[attachments task](production-operations.md#housekeeping-schedule) to finish deletion after the grace.

Use `rclone copy`, never a deleting mirror, for the backup object copy. Treat a backup bundle as complete only when both
its database recovery point and the last successful object copy are newer than the
grace window; report stale or missing copies explicitly. The grace does not prove
that a copy succeeded. See [attachment recovery](attachments.md#publication-and-recovery)
for journal ownership and inspection behavior.


### Large conditional publication certification

R2 conditional create and replace support multipart objects above `PartBytes`,
up to `MaxObjectBytes`. The tests use the
production backend directly. Generic compatible providers retain their declared
`SingleRequestConditions` and its `PartBytes` cap; those conditional writes
require a declared size and reject unknown-length or larger input before reading it.

`TestR2ConditionalPublicationWireMatrix` covers the PutObject boundary
and multipart completion: absent/existing creates; matching, stale and missing
replacements; competing creates/replacements; destination changes after parts
upload; cancellation, failed parts/abort, lost upload IDs and lost publication
acknowledgements. Readback verifies the winning bytes. A separate 65 MiB test
checks default 8 MiB serial parts, metadata/digest, cleanup and bounded allocations.

Run the same matrix as `TestRealR2ConditionalMultipart`
using the `FOUNDRY_TEST_R2_*` test bucket, explicit prefix, endpoint and
owner credentials listed under [Verification](#verification).
It creates a random namespace under that test-only prefix and never provisions a
bucket or changes access policy. Passing cases clean their namespace; failed cases
retain evidence. Without a configured test bucket, the live test skips unless
required mode is enabled. A configured bucket with a missing prefix or
credentials fails the test.
