# Release storage probe and R2 attachment disks

Registering `deploy:storage-probe` and declaring private R2 disks for an instance with cloud storage. Application agents and operators read it when an instance uses cloud disks.

<a id="recipe-storage-probe"></a>
## Storage probe

For an instance with cloud disks, deployment runs the release's
`artisan deploy:storage-probe` after `config:check` and before switching releases.
Storage or credential configuration edits run it against the candidate settings
before publication. Unchanged settings and unrelated edits do not run it.
Rollback, restart, recovery (rehearsal and takeover), and capacity changes do not
run the probe. A feature instance also skips it when the activation names the
release that is already current or restores a release from its selection history.

The command writes, reads, compares, and deletes a random 32-byte object on every
configured disk, one disk at a time. Each bucket briefly contains an object named
`foundry-deploy-probe/<32 random hex characters>` within the disk's namespace.
When the upload returns a version ID, the probe deletes that exact version.
Write, read, and delete share a 20-second budget per disk. A failed read, a
payload mismatch, or an unconfirmed write on a disk without version support
gets a separate 10-second cleanup attempt. An ambiguous write on a
version-capable disk leaves version inspection and removal to the operator.
The probe boots only storage infrastructure, without opening database or Redis
connections.

A failed probe refuses the deployment or configuration edit. Its safe report names
the disk, stage, and storage error code. Check that disk's bucket and credentials.
If deletion fails or a write may have applied without acknowledgement,
`leftover_key` identifies the probe object to inspect. No list permission is
needed for the successful probe path. A release without this command is refused
with `storage_probe_unavailable` when the instance has cloud disks. The
[application console](application-console.md#recipe-console-application)
registers the command itself, and refuses a second command of that name. An
application with its own command catalog registers it there.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`.

Inputs: `ctx context.Context`, `builder *application.Builder`, `output io.Writer`.

With its own catalog, the application owns the command and its settings loader.
Compose the builder with web serving disabled, then call the public helper:

<!-- compiled-source: tests/fixtures/consumer/tooling/readiness.go#storage-probe -->
```go
return application.ProbeStorage(ctx, builder, output)
```

After startup, the helper writes one JSON object with all disk outcomes and
returns a non-usage error if any disk fails. Keep stdout for this report. Exit
status 2 tells the deploy tool that the command is unavailable.

## R2 attachments

Applications declare private disks in their configuration. Bootstrap's
`app_storage` envelope supplies the full named `credentials` and `disks` tables
as server-side settings. Each disk uses `driver: "r2"`,
`config: {"visibility": 0}`, and a `cloud` object containing `bucket`, `region`,
`endpoint`, `namespace`, and the named `credentials` reference. The credential
source has `mode: "static"`, `access_key`, and `secret_key`. R2 uses region `auto`
and its explicit HTTPS account endpoint. The buckets must already exist.

The registry records each runtime disk's bucket and namespace prefix.
Overlapping prefixes across instances are refused, even when endpoint spellings
differ. Within an instance, overlapping aliases must have identical bindings.
That check covers one host's registry, so give instances on different hosts
separate buckets yourself. Use a distinct bucket for the backup repository, and
one backup bucket per host: the repository path is fixed, so two hosts cannot
share one.

Credentials limited to object access on their bucket are enough; the tooling
never lists or creates buckets.

Bootstrap intake repairs two slips before saving: a missing scheme becomes
`https://`, and a path equal to the bucket name is removed (R2's dashboard shows
the S3 URL that way). An explicit `http://` stays, and any other path is refused,
naming the disk or backup repository but never the value. Storage input is
validated before it is saved, so a refused value can be corrected and retried.

Storage namespaces must be empty or end in `/`. Storage collections must use
complete JSON values or their `_FILE` aliases.
Consolidate nested environment overrides into those collections before changing
storage. Bootstrap and configuration changes persist candidate binding reservations
before publishing `app.env`. After proving the selected configuration, they record
its bindings and clear the reservation. Reconciliation selects the proven old or
new revision; an unresolved change retains both old bindings and candidate
reservations. App credentials must be scoped to the app bucket;
provider policy and denial probes establish that isolation. The framework does
not create buckets or edit provider policies. Local upload staging beneath
`/var/lib/foundry/apps/<name>/uploads` is not the durable attachment store.
R2 itself does not require dedicated upload filesystems. If you enable the
`uploads` profile ([large-upload ingress](deployment-uploads.md#large-upload-ingress)), the deploy tool requires all five pools even when the
publication disk is R2. The current ingress contract does not omit unused pools
based on the selected storage adapter.

R2 attachment cleanup relies on write-once original and variant-generation keys,
conditional creation, writer fencing, and durable retirement before unconditional
delete. R2 is not advertised as supporting conditional delete. Existing variant
keys remain readable. See [attachments](attachments.md) for the storage lifecycle.
An S3 stand-in object probe proves transport behavior. Real attachment round
trips and R2 credential isolation still require application acceptance.
