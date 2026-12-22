# Host capabilities: rehearsing locally

Running an application's feature release on a disposable container host. Application agents and operators read it before a first production deploy.

## Rehearse locally

Use an explicit application profile such as `acceptance-local`. Set
`runtime_environment` to `testing`, use an `acceptance*` environment name and a
`.acceptance.invalid` domain, and assign a non-null `host.host_id` UUID. Preserve
that UUID when building the archive. Set `edge_origin_lockdown` to `false` for the
isolated network. The container adopts this host identity. Rehearsal never contacts
the profile's SSH address or changes the profile or `.deploy/settings.json`.

Run from the application repository with Docker available:

```sh
ENVIRONMENT=acceptance-local go tool foundry deploy rehearse \
  --archive /absolute/path/to/app.tar.gz --ubuntu 24.04
```

Omit `--archive` to use the normal application builder for the selected profile.
The archive must match the project's identity, topology, environment and target
architecture. Feature archives must embed the exact selected profile. A production
archive is refused; rebuild it for the acceptance profile instead of rewriting it.
Use a native amd64 or arm64 Docker engine matching that profile. Ubuntu 24.04 and
26.04 are supported; emulated runs are refused.

For public TCP, give every listener an external DNS-only hostname beneath
`.acceptance.invalid`. Use one host address per family across the profile, within
`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, or `2001:db8::/32`.
The container receives those addresses on a private dual-stack network. Each IPv4
subnet is `/24`; each IPv6 subnet is `/64`. For example, a host at `203.0.113.10`
and a source CIDR of `203.0.113.20/32` lets rehearsal probe both allowed and denied
sources. A source CIDR covering the entire subnet has no denied peer; evidence
marks that check unavailable. It does not count an unavailable check as passed.

Rehearsal creates a local DNS server, synthetic CA and S3 stand-in with fresh
credentials. It runs production `bootstrap-plan`, `bootstrap-apply` and `activate`,
then production readiness and report collection. Separate containers check TCP
closure before activation, permitted TCP/TLS access after activation, source
denials, closure after stop, and access after restart. A final stop precedes
cleanup. TLS probes verify the synthetic CA and listener hostname. UDP sockets
are inventoried without claiming public UDP acceptance.

Feature releases follow the real client's `release-plan` then `activate` flow:
rehearsal reviews when the profile uses schema 3 or host status reports a
`deployment_selection`. The review and activation share a fresh operation UUID
and the returned plan token. Evidence records `activation_operation_id` and the
public plan in the activation phase, including when activation subsequently fails.

Supply required service secrets in the bindings file's existing `configuration`
object, using the exact keys in the plan's `required_service_secrets`. A secret
with `scope: "copy"` requires a separate key for every placed copy; a shared key
does not satisfy those requirements. Rehearsal checks bootstrap requirements too.
Missing or empty values fail with `rehearsal_service_secrets_missing` and the
missing key names. Only requested service keys are sent on a release-plan retry;
application settings stay in bootstrap configuration. Secret values never enter
public plan evidence or terminal output.

When the profile declares `uploads`, rehearsal prepares a dedicated loop-mounted
sparse ext4 filesystem for each upload pool after host preparation and before
`bootstrap-plan`. Each image is sized to that pool's declared hard quota. Images
live in a root-owned `0700` directory outside the application and upload paths;
new mount parents are root-owned `0755` directories. The production mount,
ownership and capacity checks run unchanged. No extra binding or flag is needed.
`evidence.json.storage_fidelity.upload_volumes` records this as reduced fidelity:
it does not certify real block devices or production quota enforcement. Sparse
images also depend on free space in the Docker VM's backing storage.

Package preparation and bootstrap use a separate provisioning network. Before
activation, rehearsal disconnects that network and switches DNS to the local
server, which has no upstream resolver. Runtime has no route to production
endpoints. No Docker host ports are published. The privileged systemd host runs
trusted application code; it is not an untrusted-code sandbox.

For an application with external storage, explicitly bind every cloud disk to
the stand-in. Supply a private file, mode `0600`, with this shape:

```json
{
  "environment": "acceptance-local",
  "configuration": {},
  "storage_disks": ["uploads"]
}
```

`storage_disks` names the application's declared R2 or S3-compatible disks.
Rehearsal supplies isolated test buckets and credentials and preserves the disk's
other settings. R2 maps to conditional create and replace, NFC keys, and no
single-request cap, matching the certified R2 driver. S3-compatible disks retain
their declared `cloud.compatible` block without gaining capabilities. The
stand-in has no binding for the `s3` driver, so rehearsal refuses an application
that declares such a disk.

Multipart conditions require a passing certification record for the exact pinned
stand-in image. The pinned VersityGW v1.10.0 is uncertified: its
`ListMultipartUploads` response omits the requested `EncodingType=url` and fails
S3 listing conformance. Every R2 disk therefore needs the explicit
`allow_single_request_conditions` opt-in below, whatever its policy sizes, and
the run reports reduced fidelity. Production R2 behavior is unaffected.

Without the opt-in, rehearsal refuses any bound disk that declares multipart
conditions before creating containers. The error names the disk, the listing
conformance gap, and the exact opt-in to add. The opt-in can be removed only when the
stand-in image passes the certification.

To accept reduced fidelity for specific disks, add this optional field to the
private rehearsal binding file:

```json
{
  "environment": "acceptance-local",
  "configuration": {},
  "storage_disks": ["uploads"],
  "allow_single_request_conditions": ["uploads"]
}
```

List only unique names already present in `storage_disks`. This permission applies
only when the pinned stand-in lacks multipart certification. Rehearsal then sets
`single_request_conditions: true` and records those disks and their exact caps in
the deploy-owned runtime descriptor's typed `rehearsal` block.
Attachment policies above `PartBytes` pass startup capability validation.
Application policy maxima and `MaxObjectBytes` remain unchanged. Actual
conditional creates and replacements require a declared size at or below
`PartBytes`; larger or unknown-size writes fail before storage I/O with
`storage.RehearsalLimitExceeded` (`storage_rehearsal_limit_exceeded`). Attachments
retain that typed error and its message naming reduced-fidelity rehearsal.
Unconditional writes retain their normal limits.

The application reads this block through `deployment.LoadRehearsal` from
`FOUNDRY_DEPLOY_RUNTIME_FILE` only when the process carries a nonempty
`FOUNDRY_REHEARSAL_RUN_ID`. Without that identity, assembly never reads the
descriptor, even if its path is empty, missing, unreadable, or malformed. A descriptor containing the block must be a regular,
root-owned file with no group/world write permission; invalid ownership or shape
returns `fault.Invalid`. Its run identity must exactly match the process's
`FOUNDRY_REHEARSAL_RUN_ID`. An absent descriptor, absent block, or mismatched
identity retains normal production capabilities and strict startup limits.
With an identity but no matching grant, one redacted JSON notice per load reports
`foundry_rehearsal_storage_no_grant`; it includes no path, run ID, or file contents.
An unset/empty descriptor path or nonexistent descriptor counts as missing;
other read failures and malformed data refuse while the identity is present.
Without an identity, grant loading imposes no descriptor or schema requirement.
With an identity, valid schema-1 rollback descriptors and schema-2 descriptors
without the block preserve strict capabilities; malformed descriptor shapes refuse.
A present block must belong to a valid schema-2 descriptor; malformed blocks,
including explicit `null`, refuse startup with `fault.Invalid`. Feature consumers
that explicitly call `deployment.LoadBindings` retain its strict binding contract.
The validated descriptor supplies an immutable, per-disk grant to storage and
attachment assembly; a run-ID environment variable alone grants nothing.
Grants apply only to disks configured by the current runtime. Reduced database,
jobs, or maintenance runtimes ignore grants for disks they do not configure.
A configured granted disk must still use `s3_compatible`, with a cap equal to
`PartBytes`, single-request conditions, and conditional create or replace support.
The deploy tool validates granted disk names against the application's declared
disks before rehearsal.

No application configuration key enables this mode. The retired
`cloud.conditional_write_mode` key is rejected, even with a run identity.
The deploy tool generates the block only from its private disposable-host context
after verifying the matching acceptance profile. Production profiles, archives,
and generic configuration changes cannot issue it. Rehearsal application units
and console commands receive the matching identity and descriptor.

The application emits one redacted JSON startup notice per affected disk per
process. It lists the runtime cap, `MaxObjectBytes`, and declared attachment
`MaxStoredBytes` values above the cap. Refusals emit disk-only JSON counters;
`Disk.RehearsalRefusals()` and the optional
`foundry_storage_rehearsal_refusals_total` metric expose the process count.
No object keys, upload names, contents, or credentials appear in these records.
Rehearsal collects the public fields into
`evidence.json.storage_fidelity.reduced_disks` and each observation's report.
`runtime_refusals_observed` counts refusal events in the bounded journal window
(last 4096 records per unit); `policy_observation: "pending"` means the startup
notice has not been observed. Process counters reset on restart.

This opt-in does not certify large conditional writes. Once the image is
certified, the same binding preserves multipart conditions without a cap.
Production R2 capabilities and strict S3 listing checks are unchanged.

`configuration` supplies literal application configuration values
through the production bootstrap interface. Use rehearsal-only values; host file
references are refused. Missing cloud-disk bindings stop before container creation.
Other external dependencies have no automatic stand-in: applications requiring
them fail configuration or readiness on the isolated network.

```sh
chmod 600 /absolute/private/rehearsal-bindings.json
ENVIRONMENT=acceptance-local go tool foundry deploy rehearse \
  --archive /absolute/path/to/app.tar.gz --ubuntu 26.04 \
  --bindings /absolute/private/rehearsal-bindings.json \
  --output /absolute/path/to/new-evidence-directory --cpus 4 --memory-gib 8
```

The output directory must be new. Defaults are two CPUs and 4 GiB of memory;
supported limits are 1–32 CPUs and 2–64 GiB. `evidence.json` records archive, tool,
image, topology and profile digests, the package plan, resource limits, allocated
ports and unit observations in reports, probe results, and phase outcomes.
`resources.json` records the exact Docker names and run ID. Only resources bearing
that run's ownership label are removed. Successful cleanup removes private files
and keeps evidence. Cleanup failures preserve private files and fail the run.
`--keep-failed` retains a failed run explicitly and prints its identity and evidence
directory for inspection; it does not retain successful runs.

Upload stand-in mounts are unmounted and their images removed before container
cleanup, including failed or interrupted runs. A partial provisioning failure
rolls back its attempted mounts. `--keep-failed` keeps completed mounts and images
with the failed host for debugging and reports that retention. If unmounting
fails, rehearsal fails and retains the containers and private files so cleanup
can be retried. For a retained host, release upload volumes before removing it:

```sh
docker exec -e FOUNDRY_DISPOSABLE_HOST=1 -e FOUNDRY_ACCEPTANCE_SYNTHETIC_CERT=1 \
  -e FOUNDRY_REHEARSAL_RUN_ID="$RUN_ID" "$HOST_CONTAINER" \
  python3 -B /verification/deploy/local/rehearsal_host.py release-upload-volumes
```

Use the run ID and host container name from `resources.json`. This cleanup stops
the application's services and nginx before unmounting, and can be retried.

Synthetic tests do not establish real DNS-01, provider policy, global DNS cutover,
cloud firewall behavior, sustained capacity or business recovery. Production
refusals remain refusals. Release-carried bundles use the same verified service
views as HTTPS artifacts.
The framework acceptance runner uses the same shipped host images, CA setup and
systemd container helpers; its fixture-specific scenarios and private module proxy
remain separate from application rehearsal.

The [deploy acceptance fixture](../../tests/fixtures/deploy-acceptance/README.md)
has an `acceptance-run` overlay that covers upload mounts, release planning
and two custom-role copies in one run. Its builder prepares an isolated source
copy and generates private per-copy bindings; the ordinary acceptance topology
and phases remain unchanged. Follow its build and rehearsal commands to exercise
the current checkout on a native arm64 Docker engine.
