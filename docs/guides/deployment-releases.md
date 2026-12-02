# Release lifecycle, configuration and tool upgrades

How a release activates and rolls back, how configuration and encryption-key changes apply, and how the host tool bundle is upgraded with `tools-plan` and `tools-apply`. Operators read it before a deploy that changes configuration or tools.

<a id="recipe-upgrade-tools"></a>
## Tool protocol and upgrades

[`tools/deploy/protocol.json`](../../tools/deploy/protocol.json) owns the current protocol and tool generation. The stable
launcher dispatches to the active immutable bundle. `hello` reports host metadata
without a mutation. Requests include the client's protocol, framework version,
generation, and bundle digest. `hello` advertises generation 21 with a minimum
host generation of 20 and a minimum client generation of 20. The CLI preserves
structured SSH refusal codes when deciding how to handle a host response. Every manager-protocol action except `hello`,
including reads, negotiates the actual client generation. `ACTION=report` uses the
standalone report command, and `ACTION=logs FOLLOW=yes` runs `journalctl` directly;
neither uses manager-protocol negotiation. The generation recorded at bootstrap
does not block a current client. When a client invokes an action that a host with
older tools does not know, the client reports `host_upgrade_required` and
instructs the operator to run `ACTION=tools-plan` then `ACTION=tools-apply`.
The retired-bundle ledger still prevents selecting an older retired bundle.

Generation 21 uses wire version 2.0 and stores a minimum generation of 20 in new
selections. Generation 21 introduces the `restore` request and the typed
`rollback_payload_absent` response that triggers it.

| Workstation and host | Operator-visible behavior |
| --- | --- |
| 20 on 21 | `hello` advertises generations 20 through 21. Existing eligible requests and continuations work. Feature rollback review for proved absence returns `rollback_payload_absent` and asks for a workstation upgrade. A generation-20 client sending `restore` for a feature instance gets `client_too_old`. Standard instances refuse restore. Rollback review rejects archive fields. The old CLI's preliminary status can still reconcile maintenance. |
| 21 on 20 | Rollback stops after `hello` with `host_upgrade_required` and directs the operator to `ACTION=tools-plan` then `ACTION=tools-apply`. Existing supported reads and the upgrade workflow remain available. Other supported mutations reaching the old manager receive its existing `host_upgrade_required` refusal. An unknown installed command such as `migrate-status` on a bundle predating that action now identifies the 20/21 mismatch and both upgrade commands. |

On a generation-20 manager the ordinary mutation gate covers `bootstrap-plan`,
`bootstrap-apply`, `recover-apply`, `release-plan`, `activate`, `rollback`,
`restart`, `stop`, `down`, `up`, `capacity-apply`, `config-set`, `keys-rotate`,
`backup-keys-rotate`, `backup-recipients-rotate`, `dns-token-rotate`,
`backup-configure`, `backup-run`, `restore-drill` and `reconcile`. Earlier
capability, identity and pending-operation checks still apply. The workstation
uses the dedicated preflight message for rollback. Reads such as `status`,
`sync`, `inspect`, `logs`, `config-keys`, `migrate-status`, `capacity-plan` and
`recover-plan` keep the installed host's capabilities and response shape.

`tools-plan`, `tools-apply`, `upgrade-resume` and bootstrap planning use the
new generation and bundle digest. Review a new token when the bundle changes.
A generation-20 candidate against a generation-21 installation is a
`tools_downgrade`. Resume a pending upgrade with the candidate that owns its
journal. Feature hosts retain their helper-bundle notice. Generation 21 adds
no collector lock or corresponding wait to standalone planners.

Tool upgrades require an installed host generation of at least 20. `tools-plan`
checks the installed host's generation through `hello` before
staging anything. The candidate also enforces this floor before planning or
installation. Older hosts receive `tools_upgrade_floor`: "The host must already
run generation 20 tools before this upgrade." A host below the floor is recreated
and recovered from its backups. Installed runtime bytes must match
the selected bundle exactly. Same-generation bundle updates remain supported.
Every bundle change still re-pins the boot coordinator through the upgrade journal.

Before the next deploy or maintenance action, update a host that runs an older
bundle to the current bundle through `tools-plan` and `tools-apply`:

1. Repin the application to the desired published framework release.
2. Run `ENVIRONMENT=production ACTION=tools-plan make deploy` and review the plan.
3. Apply the reviewed plan with a new UUIDv4:

   ```sh
   ENVIRONMENT=production ACTION=tools-apply PLAN_TOKEN=<reviewed-token> \
     OPERATION=<uuid-v4> CONFIRM=yes make deploy
   ```

4. Run an ordinary `ENVIRONMENT=production make deploy`, then inspect
   `ENVIRONMENT=production ACTION=report make deploy`.

Obtain the owner's approval before applying tools on production hosts. If apply
is interrupted, use `ACTION=upgrade-resume` with the same token and operation UUID.

The installer replaces unit files for every ready instance using the new bundle's
templates, then runs `systemctl daemon-reload`. Upgrade resume reloads even when
the prior process already wrote the files. The `http`, `scheduler` and `worker` templates have no `ExecStartPre`; the custom
service template has one.
Tool upgrades preserve unit enablement and do not restart application roles.

A candidate declaring generation 21 or later must include `release_publication.py`,
`rollback_import.py` and `payload_inventory.py` in its
`lib/` directory.

Tool plans bind the candidate inventory digest to the current host state.
Application uses the reviewed plan token and durable operation UUID. Upgrades
move forward only. Interrupted application resumes the recorded operation rather
than creating a second upgrade or downgrading the host. Bundle staging excludes
Python bytecode and preserves the manifest's ownership of installed files.

`tools-plan` lists the bundle digests to remove in `prune_bundles`. The first
`tools-apply` removes superseded bundles after saving the active
selection and completing its upgrade journal. `tools-apply`, bootstrap and ordinary
deploy report removed digests in `removed_bundles` and removed operation IDs in
`removed_upgrade_journals`. Plans list the latter in `prune_upgrade_journals`.
Unchanged installs and deploys also finish leftover cleanup.

Pruning runs from the selected bundle under the host lock. Any pending upgrade
journal blocks pruning. Only directories with canonical 64-character lowercase
hex digests are eligible; symlinks and unexpected entries require administrator
review. Completed journals for other bundles are removed only after their target
and previous bundle digests have been recorded durably, excluding the active digest.
The single retired-bundle ledger lives outside the operation directories at
`HOST_PATHS["retired_tools"]` in [`contracts.py`](../../tools/deploy/lib/contracts.py).
It is root-owned, mode 0600, schema-validated, sorted and de-duplicated, and written
atomically before any deletion. A missing ledger means empty history; an invalid
ledger fails closed with `invalid_retired_tools`. The ledger and remaining complete
journals both reject retired bundles. Active-bundle journals remain unchanged so
replaying the latest `OPERATION` stays idempotent. A retry finishes interrupted
cleanup without losing retirement history. Once the ledger is durable, each
obsolete journal is atomically renamed into the root-owned mode-0700 deletion area
at `HOST_PATHS["upgrade_deletions"]`, on the same filesystem. Read-only planning
compares the existing deletion area's device, or its parent's device when absent,
with the upgrades directory and rejects incompatible layouts before selection.
Pruning checks again. Both parents are synced
before files are removed. Every prune first finishes queued deletions, validating
paths and links even when `intent.json` has already been removed. The deletion area
is outside normal upgrade-journal iteration, so partial deletions do not block
planning, application or resume.

## Release lifecycle and configuration

Activation validates the release identity and configuration before switching the
`current` pointer. It stops background roles before forward migrations, obtains
an off-host recovery point when migrations are pending, starts HTTP, waits for
readiness, and then starts the declared background roles. Readiness checks every
role and verifies its running executable through `/proc/<pid>/exe` against the
selected release. `ACTION=status` returns live observations per role;
`ACTION=logs ROLE=scheduler` reads that role's journal.
HTTP readiness requires status 200 and exactly `{"ready":true}` at `/health/ready`,
within 4096 bytes. When the live maintenance probe reports down, `/health/live`
must instead return status 200 and exactly `{"status":"ok"}`, within the same bound. Keep both paths
reachable while paused through `http.server.maintenance_read_paths`. Listener PID,
executable identity and stability checks still apply.

The nonroot report can read systemd state and HTTP readiness, but Linux may deny
access to another account's executable link. In that case it reports
`running_release_unverified` and an unknown overall instance status. A privileged
report must prove the executable identity; a matching unit configuration alone
does not establish which release is running.

### Reviewing and retrying a rollback

Use `ACTION=rollback TARGET=V EXPECTED_CURRENT=C make deploy`. Rollback rejects
`RELEASE`. For a fresh rollback, including a retained target, the workstation negotiates with `hello`
and requests a strict `sync` observation of the host’s feature classification
and its current and previous releases. With interactive input the CLI shows the server's previous version, asks for the exact target and
defaults the expected version to the observed current selection. The host identifies
feature-managed instances even when their current release has a schema-1 manifest.

Feature review first asks the host about `V` without a pathname. Only
`rollback_payload_absent` triggers an upload. The CLI reads exactly
`dist/releases/<project-id>/<instance-id>/<V>/app.tar.gz` and its adjacent
`manifest.json`. Restore both from independent custody if missing. A repack with
an identical embedded manifest and matching members is accepted on a fresh review.
The workstation sends a separate `restore` request with a fresh UUID. Restore
checks the expected current release, original publication evidence, saved profile,
artifact pins and all peers before publishing missing payloads. It leaves the
original declaration and archive digest in place. Each new leaf is already sealed
and synced when its public name appears.

Before uploading, the workstation records that restoration started in the local rollback intent.
On retry with the same operation UUID, it asks the host to finish restoration first.
The host verifies the published payloads and syncs their parent directories. It requests
the archive only if a payload is still missing. If the workstation intent is lost,
a retry from another workstation does not finish that interrupted sync.
The workstation then requests the ordinary rollback review with its original
operation UUID, target and expected current. Only that rollback can select the
release. If another deploy wins first, the restored bytes stay published and the
stale rollback refuses. Restore alone creates no plan token, candidate launch,
listener reservation or deploy attempt. Its trail and staging follow ordinary
review compaction.
A reviewed-only release qualifies if it was published. An identity index alone
cannot authorize restoration.

A fully present target uses ordinary retained rollback, including the application's
`config:check` as the instance account before withdrawal. When a declared leaf is
missing and the release manifest is present, review checks the exact inventory,
ownership and published modes of the surviving release and peers before inviting an
upload. When the whole release is absent, restore checks every declared peer after
upload and before its first publication. Restore also checks staged members and the
managed destination directories. These checks do not evaluate ACLs or other access
controls set by an administrator. Pending maintenance reconciliation can refuse an
archive review before upload. Standard instances use direct confirmation.

#### Rollback refusals

| Host response | Operator action |
| --- | --- |
| `rollback_payload_absent` | Supply the indicated version's archive and manifest at the exact workstation path. The CLI handles the upload. |
| `rollback_declaration_missing` | Deploy a current release with a recorded declaration. |
| `rollback_artifacts_required` | Have the administrator check access and restore the verified surviving peer. |
| `rollback_publication_unproved` | Verify the original publication evidence. The index alone cannot authorize an upload. |
| `rollback_release_directory` | Inspect the missing managed releases directory on the host. |
| `release_conflict` | Inspect release ownership, modes, and agreement between the manifest, declaration and publication record. |
| `stale_current` | Review the live selection and confirm a fresh rollback against it. |
| `maintenance_changed` | Run `ACTION=status`, inspect the result, then request a fresh review. |

Confirm the reviewed rollback once. The CLI prints its operation UUID and saves
the intent in `.deploy/operations/`. After a lost response, retry with
`ACTION=rollback OPERATION=<same-uuid>`. The original target and expected
current remain bound. The workstation verifies the host and instance identity and asks the host
to classify the instance. The saved review and matching receipt replay even when the
selected release directory, local archive or temporary upload is unavailable.
After success, including a replay, the workstation refreshes its saved profile
and release cache from the current host selection. A refresh failure identifies
the rollback as successful.
An unexecuted review can expire. If refusal preceded a durable attempt and every
operation record has retired, using that UUID starts a new review with fresh
checks and confirmation. A durable attempt permanently consumes its UUID. After
its replay pair retires, inspect status and attempt history for its outcome.
`ACTION=reconcile` inspects interrupted operations and requires process identity
evidence before adopting a live release. An unproven outcome stays blocked.
Rolling back code leaves applied database migrations in place.

Ordinary feature deploy review records publication after verifying the release
and syncing its parent. Replacement `recover-apply` does the same with the
replacement's identity and saved effective placement. If the host cannot read, write
or sync the evidence after verifying publication, the command succeeds and the host
emits a redacted warning. A generation-20 workstation filters out that warning.
Conflicting or unsafely owned evidence refuses review. A verified review can backfill
the record. Before issuing evidence for a reused release, the publisher checks the
exact live inventory and its Unix permissions. A failed check or a failed sync of
the reused release's parent produces the same warning. A newly renamed release
still requires a successful parent sync.
Ordinary deploy can still succeed without certifying that tree for archive fallback. Forward deploy still runs its usual migrations and seeds, and
reactivation of a previously selected release keeps its existing behavior.
Recovery still needs its matching release archive and the same backup contents.

Configuration edits accept 1 through 16 string-valued settings in one revision.
The current application's `config:inspect` and `config:check` commands own key
validation, including supported `_FILE` aliases. Supply configuration files, service-secret aliases
and release archives from outside cleanup-managed history, using normalized paths with a
single root. Keep the upload at its reviewed path until activation completes. The executor
reopens the archive and verifies its digest. A missing upload or replacement with different
contents fails the request. Supplying an application `_FILE` value creates a fresh private
snapshot and configuration revision even when its contents match the current file.
With no configuration hold, resubmitting unchanged inline settings returns `unchanged`
and leaves no staged revision or intent.
The server validates
candidate Redis key and channel inventories, widens grants before the switch,
and narrows them after every required role is ready. Failed narrowing remains a
durable cleanup obligation retried by reconciliation and later transitions.

A failed restart after configuration publication is `failed_applied`: the new
revision is on disk, and the operator can submit a corrective revision. The
operation's known outcome does not leave an unresolved lock. Public state records
configuration key names and redaction markers; private recovery metadata holds
secret-derived hashes. Generic editing cannot change allocated service identity
or encryption keys independently.

`ACTION="keys rotate"` replaces the active encryption ID and key atomically and
retains the prior active key and all older keys. A ring holds at most 32 keys.
Existing IDs cannot acquire different material. Rotation does not rewrite stored
application data or retire keys needed by old records or retained backups.
The CLI records and prints an operation UUID before sending the request. Retry
with `OPERATION=<uuid>` to reuse the server's privately persisted candidate and
original result, including after a lost response. An interrupted attempt must be
reconciled before replay; a failed attempt keeps its original failure result.
Keys and candidate hashes stay in root-only receipts, outside public status.

Every keyring change journals a key-archive prerequisite for its configuration
revision before selecting `app.env`. Reconcile, restart and corrective revisions
must complete `backup.archive_keys` before starting roles with those keys. Archive
failure leaves `key_archive.pending` visible in status. A completed archive records
its revision and completion time.

Success records the final Redis ACL target and pending narrowing together;
reconcile and the next lifecycle mutation finish outstanding narrowing. Terminal
configuration attempts also remove a leftover `app.env.next` only when its hash
matches their private intent. Before deployment stops background roles, it records
which were active. A proven failure before migration or seeding restores those
roles; failed restoration remains a visible `role_recovery_pending` obligation.
Uncertain migration or seeding outcomes still require explicit reconciliation.

Production builds require a clean committed tree and use `git archive` of HEAD.
Other environments may use a dirty snapshot, recorded in release provenance. Build ownership
records prevent a second build from overwriting an orphaned container's output.
No automatic cleanup removes an unproven active Docker writer.

Both source snapshots preserve relative symlinks whose targets and link chains
stay inside the snapshot root, including `system/.agents/skills -> ../.claude/skills`.
Copying preserves each link without copying its target. Absolute or escaping
symlinks, cycles, entries beneath symlinked directories, hardlinks, and special
files are refused.
