# Host capabilities: troubleshooting a feature instance

Recovering from a failed or interrupted operation, diagnosing a runtime helper refusal, and the bounds on start receipts. Operators read it when a feature deploy, rollback or restart refuses.

## Diagnose boot admission

As root, read `boot_admission` in the host report or `ACTION=status` for the selected instance.
`boot` is the coordinator and `open` is the opener. A failed `active_state` is current.
The manager supplies `result`, `invocation_id` and `exec_main_start_timestamp_monotonic`
(microseconds since boot, zero for no recorded start). A dependency-blocked opener can
still show an earlier successful start. These fields alone cannot tie it to this boot transaction.
The unit reports the failure before attempting its best-effort write, which can delay
exit until the unit's start timeout if the filesystem stalls.
A successful retry preserves the record. Power loss can discard a recent write.
Compare `boot_id` and `failed_at` with the incident. A null `last_failure` means no
readable runtime refusal is available. If the instance name is reused, the old UUID's
private file (a few hundred bytes) may remain. The replacement reads only its own UUID's file.

A live invocation can refuse with `network_backend_alive` while an earlier closure
is still current. The coordinator checks for live workloads before withdrawing ingress.
`boot_nginx_unavailable` means it could not establish that nginx was loaded and active.
`boot_observation_unavailable` means a required coordinator observation could not be made.
`network_old_workers` means that the coordinator was started again in the same boot while an
[open connection](host-capabilities-public-listeners.md#open-connections), also one to another
site, kept an old nginx worker that can still reach the recorded addresses. A plain
`ACTION=restart` uses new private ports and does not wait for it.
`service_executable` means that a program is not the one on record, for example after an
upgrade of its package. [A plain restart](host-capabilities-operations.md) starts the installed
version of a package; a program of the release must be restored or replaced by a deploy.
On a quiescent boot the old closure is invalidated before withdrawal. The new closure
becomes visible after path preparation and the final job check.

Closure `current` means the recorded evidence covers the selected copies on this boot.
`stale` means a scope or boot check failed, `missing` means the record is absent,
`invalid` means the evidence is malformed or unsafe, and `unknown` means the check
could not finish. A stopped instance can have a `stale` closure: it leaves out each address that an old
connection can still reach, and a service with such an address cannot start by it. That is a problem
only while a role is enabled. Check workload readiness and ingress separately. After correcting
the reported cause, try a confirmed whole-instance `ACTION=restart` with no role or
copy, or a reviewed deploy. A deploy can commit with `ok=true` and still report
`degraded` for a currently failed coordinator or opener. The caller checks the units after completion.
An unavailable observation or a replay returns the original success receipt.

<a id="recover-a-closed-health-failure"></a>
## Recover from a failed or interrupted operation

When a deploy, rollback, restart, stop, configuration change, `down` or `up` of a
feature instance fails after it began to stop units, its cleanup stops the units of
that operation and closes them to the network. The command names the phase that failed.
Every change to the instance then refuses with `operation_cleanup_pending` until this
command releases it:

```sh
ENVIRONMENT=production ACTION=reconcile CONFIRM=yes make deploy
```

A crash, a power loss or a reboot in the middle of an operation blocks the instance in
the same way, even when nothing had stopped yet. A boot then starts nothing.

[The commands](#the-commands) lists every step from the failure to the next release.
`ACTION=status`, `report`, `logs` and `migrate-status` keep working, and the host tools
can be updated. After a failure, `ACTION=status` shows a `last_attempt` with
`outcome: needs_reconciliation` and `error: operation_cleanup_pending`. After a crash
it can still show that attempt as `running`, or only the attempt before it.

A failure that the command reports before anything stopped, for example in the
configuration check or in the recovery point before a migration, changes nothing and needs
no reconciliation. These release the
instance by themselves when their closure is proven:

- a configuration change that failed after it stored the setting (`failed_applied`):
  correct the setting;
- `down` or `up` (`failed`): repeat the command;
- the first release of an instance, when it failed before its validation was complete:
  correct it and deploy. Until then `restart`, `stop`, `down`, `up` and `config` refuse
  with `no_release`;
- a deploy whose DNS change the provider
  [rejected](host-capabilities-public-listeners.md#managed-cloudflare-dns): deploy or
  roll back after you corrected the cause.

`ACTION=reconcile` goes forward and works after a failure in any phase. It proves
that the operation ended and that its units are stopped and closed to the network. A
`cleanup-closure.json` receipt of the cleanup is checked again, and a cleanup that
could not prove closure (`pending`) is completed. Then it selects the release and the
settings of that operation: live release link, unit files, Redis grants and registry.
It starts nothing and runs no migration, seeder or other application command. It
leaves the database and the application data as they are: it restores no backup and
reverses no migration.

| `ACTION=reconcile` returns | What had happened | What can follow |
| --- | --- | --- |
| The status from before, for example `healthy` | The operation had stopped nothing | Any operation |
| `stopped` | It had stopped the whole instance, or the host was restarted | `ACTION=restart` with no role or copy, a deploy or a rollback |
| `degraded` | It had stopped some of the units: a named restart or stop, `down` or `up`, or a release that only changes copies | The same as above |
| `degraded` | A role ended by itself during the operation, which had stopped nothing | First `ACTION=restart` with no role or copy. A deploy or a rollback leaves this role stopped. |
| `release_unfinished: true`, with either status | A deploy ended before its migrations and seeding were complete | The same release again, a corrected release, or a rollback |

Go by `release_unfinished`, not by the phase. It marks a release that never completed
its migrations and seeding on this instance, and `ACTION=status` shows it too.
`restart`, `stop`, `down` and `up` refuse such a release with that code, because its
database can lack what the release needs. What follows starts every role that should
run, also the ones that the cleanup stopped. Only a role that ended by itself needs the
restart first. What follows honours the systemd enablement and maintenance holds.

### After a failed migration

The error of the deploy names the migration, the statement and PostgreSQL's code, such as
`Migration app/000012_orders failed at statement 2: SQLSTATE 42P07 duplicate_table`.
[What the codes mean](migrations-and-seeding.md#read-a-failed-migration) tells what to
look for. The message of PostgreSQL can contain stored values, so only the log on the
server has it:

```sh
sudo sh -c 'tail -n 40 /var/log/postgresql/postgresql-*-foundry.log'
```

Each ordinary migration runs in its own transaction. One that fails leaves nothing
behind, and the ones before it stay applied. After `ACTION=reconcile`,
`ACTION=migrate-status` shows how many migrations of the failed release are applied
and pending.

- **Corrected release.** Keep every applied migration exactly as it was, correct the
  one that failed, then build and deploy. The deploy applies only what is pending.
- **Rollback.** It works when the failed release applied no migration, because a
  rollback runs no migration and never reverses one. The target must contain exactly
  the migrations that the database has.

The review refuses with `migration_reconciliation` before anything changes, and names
the migrations, when the release lacks or changes an applied one.

A nontransactional migration is the exception. When it stops in the middle, every
release refuses until its checkpoint is reconciled. No deploy action does that: it
needs [the Go call](migrations-and-seeding.md#concurrent-indexes-and-nontransactional-statements),
run against that database. Do not edit the migration: keep it as it is, and put the
corrected SQL in a new one.

A feature instance serves nothing between the failure and the next successful deploy
or rollback. Test the migrations of a release against a copy of the production data
before you deploy it.

### After a failure caused by a setting

`ACTION=config` corrects it once the instance is reconciled. When the release had
completed its migrations and seeding, the command starts every role that should run.
For an unfinished release it stores the setting, starts nothing and ends with the
error `release_unfinished`; the next deploy or rollback runs with the stored setting.
It refuses while other roles of an unfinished release still run (`degraded`).

### When reconcile refuses

A refusal keeps the instance blocked. Remove the cause and run the same command again;
repeating it is safe.

| Code | Cause |
| --- | --- |
| `feature_stop_unverified` | A unit, or the operation itself, still has a process, a queued job or a cgroup member. |
| `dns_reconciliation` | A managed DNS write is still `pending` or `conflict` after it was read back. |
| `operation_cleanup_evidence` | The records on the host do not describe one closed operation. Keep them and inspect `ACTION=status` and `ACTION=report`. |
| `operation_cleanup_pending` | More than one operation is unresolved. |
| `stale_plan` | `app.env` on the server was edited after the operation was reviewed. Put its earlier content back. |
| `storage_binding_conflict` | A setting of the operation names a storage location that another instance uses. Change that instance first. |
| `operation_reconcile_unavailable` | No operation waits for it, or the operation is a [replacement-host recovery](host-capabilities-recovery.md), which it does not release. |

An unfinished
[DNS public admission](host-capabilities-public-listeners.md#managed-cloudflare-dns)
whose writes are resolved is closed as `failed`, so `restart`, `down`, `up` and
configuration changes refuse with `dns_review_required` until a reviewed release or
rollback succeeds.

A named restart, or a release that only changes copies, affects some of the
units. When one does not become ready, cleanup stops the affected units and leaves
the others alone, so reconciliation returns `degraded` instead of `stopped`. A kept
unit that restarts or stops meanwhile does not block it.
Then run a plain `ACTION=restart`, a deploy or a rollback soon. Until one
succeeds, named restarts, `down` and `up` refuse, and a kept unit that stops or a
reboot is not followed by a start.

### The commands

Use the application's deploy configuration:

1. Update the host tools when they are older than the pinned Foundry-Go release.
   Older tools refuse to reconcile an operation that failed before its start. Updating
   them starts and stops nothing. Review the plan:

   ```sh
   ENVIRONMENT=production ACTION=tools-plan make deploy
   ```

   Apply it with its token and a fresh operation UUID:

   ```sh
   ENVIRONMENT=production ACTION=tools-apply PLAN_TOKEN='<reviewed-token>' \
     OPERATION='<new-uuid-v4>' CONFIRM=yes make deploy
   ```

2. Inspect the failed attempt and the retained evidence:

   ```sh
   ENVIRONMENT=production ACTION=status make deploy
   ENVIRONMENT=production ACTION=report make deploy
   ```

3. Release the instance:

   ```sh
   ENVIRONMENT=production ACTION=reconcile CONFIRM=yes make deploy
   ```

   The response reports `cleanup_reconciled: true`, the `status`, the selected
   `version` and `release_unfinished`. The cleanup owner becomes `complete`. The attempt
   becomes `failed` with `error: operation_cleanup_reconciled`, or
   `feature_validation_failed` when it had stopped nothing. After a stop, admission
   remains pending until the next operation succeeds: reconciliation does not claim that
   the release passed health.

4. Build the corrected release with `ENVIRONMENT=production make release`, then run
   `ENVIRONMENT=production ACTION=deploy make deploy`. Or roll back to an exact
   retained release:

   ```sh
   ENVIRONMENT=production ACTION=rollback TARGET='<previous-release>' \
     EXPECTED_CURRENT='<failed-release>' OPERATION='<new-uuid-v4>' make deploy
   ENVIRONMENT=production ACTION=status make deploy
   ```

   Use a new operation UUID rather than replaying the failed deploy.

A tool upgrade never rewrites an installed `runtime_v1.py`; a bundle whose copy
differs from the installed one refuses with `runtime_mismatch`. Existing invocations
keep their pinned bundle. The next reviewed deployment installs units pinned to
the installed library.

## Diagnose a stale release review

Feature release reviews report changed observation keys in `stale_plan`. For a
standard instance, confirm `ACTION=rollback` directly with `EXPECTED_CURRENT`.

`host_configuration_sha256` binds a host registry snapshot, including shared
services, instance selections, and backup policy, destination, and restore drill
evidence. It ignores the journal revision, host and instance update timestamps,
and the per-instance backup receipts for attempts, key archives, completed
database backups, and initial backup tracking, including every field inside
those receipts. Keep any future release input outside those receipt fields.

Each owner rechecks its own live inputs at confirm. A change that touches only
private files, or one that is reverted before confirm, leaves this digest
unchanged. Reports and the bootstrap unused-repository check still read the
backup receipts.

Two ordinary events still change the digest: another instance's deploy on the
same host, and the first scheduled backup after a restore drill, which writes
the drill's evidence into the registry. Review again and confirm.

## Diagnose a runtime helper refusal

Typed helper refusals include the action and a fixed error identifier:

```text
feature_runtime_refused: running: operation_cleanup_pending
```

The helper omits `DeployError.detail`, paths, and payloads. Errors outside the
typed library boundary retain the fixed helper's generic refusal.

The following host observations distinguish the refusal paths. Preserve
the relevant identifiers and comparisons without collecting secret environments.

| Refusal path | Distinguishing evidence |
| --- | --- |
| `selected()` | `feature_runtime_selection`; pinned spec and resolution hashes versus the selected profile and retained origin |
| Loopback confinement | `network_confinement`; loaded IP allow/deny policy, matching cgroup, and attached ingress/egress BPF programs |
| Workload observation | `service_inspection` or `feature_runtime_identity`; systemd MainPID, InvocationID, cgroup, executable identity, and process start ticks at the failed hook |
| `_authorize()` | `operation_cleanup_pending` or `admission_permit_invalid`; selection disposition, active permit's operation/boot/resolution, cleanup state at refusal, and whether its executor identity still matches |
| Permit claim | `admission_allowance_used`; the unit's claim invocation versus the current systemd invocation. A retry deliberately cannot reuse an earlier invocation's allowance |
| Receipt handoff | `admission_invocation`; the pinned helper identity versus the admitted receipt and observed MainPID identity |

The `running` hook polls for up to ten seconds for the workload's executable and
its systemd invocation identity to match, and refuses with
`feature_runtime_identity` if they never do. A confinement refusal or an
authorization refusal exits at once.

## Start receipts and their cleanup

Every start of a feature unit writes one admission receipt under
`/run/foundry/admission/<instance>/admitted/<unit>/`, one runtime pin under
`/run/foundry/runtime-pins/<instance>/<unit>/`, and, for an executable role, one
prepared view under `/run/foundry/services/<instance>/<resolution>/<unit>/invocations/`.
At the next start of that unit, admission reaps earlier receipts, pins and views
whose executors are proven gone, except the view selected by the starting
resolution's `current` link and its associated records. When cleanup succeeds
under normal systemd ordering, a start keeps at most two sets of records. The same
admission removes the `/run/foundry/services/<instance>/<resolution>/<unit>/` base of every older
resolution that is not the start's own, not the selected one, not an origin of the unit in
the retained records of the selected or previous resolution, and that no kept receipt, pin or
view names; at most 64 bases per start, and only for the unit that starts: bases of units that do not
start stay until a boot. A host boot empties `/run` and starts every count at zero.

The bounds are 64 receipts per unit, 32 views per unit and resolution, and 128
validation permits per instance. Validation permits of finished operations, and permits
whose operation journal is gone, are removed when the next permit is issued. At most 1024
operation journals and 1024 cleanup owners are admitted per instance. Preparation reserves a
cleanup owner under the admission lock. At 1024 owners, a new reservation refuses with
`operation_cleanup`; existing owners can still update their status. An operation that reaches its
durable attempt also gets a journal. A request
refused during release review uses neither.

New reviews and operation requests run history cleanup under the host lock. A cached release review
returns its existing plan before running its own pass. The pass keeps the newest 50 finished operations, the
selected operation, the last attempt, the requested and recovered-from operations, unfinished
operations, unresolved cleanup owners and unreadable records. It also keeps the newest 50
attributable review-only trails and any pinned review. An implicit maintenance operation also
pins the outer request’s UUID.

Cleanup moves a retiring trail out of the shared namespace into the instance's removal directory
before recursively removing anything. Later passes find interrupted work there. A foreign trail
and its operation pins stay with their instance. A shared operation pin without ownership evidence
stays until reboot. The cleanup owner and journal are removed after the operation's trees.

- Both intent directories retain references from every surviving attributable trail. Request file
  inputs must be outside cleanup-managed history, including runtime environments, staging, intent
  directories, revision files and operation trails. Configuration staging and publication of the request and cleanup
  reservation hold the same host lock. Cleanup removes a private revision before its intent JSON
  and sweeps unreferenced revision files left by interrupted staging. Each intent directory has a
  physical bound of 128, with refusal codes `service_secret_intents` and `configuration_reconciliation`.
  The pass never removes secret snapshot files, including any left by an interruption during request cleanup.
- The selected and previous resolutions, their unit origins, retained unit pins, surviving trails
  and the recovery operation retain their resolutions. Workload, boot and opener commands on disk
  and commands still loaded by systemd retain their exact generations and launches. These commands
  can differ after a failed daemon reload. Cleanup also keeps an exact renderer of the on-disk
  site, preferring a kept launch, then the newest match with ID as tiebreaker.
- At 256 physical launches a new launch refuses with `network_inventory`. A plain restart makes a new
  launch too, and is refused before it stops anything. A plain stop makes none. Existing launches still
  reserve listeners during withdrawal, closure and reconciliation. Cleanup removes an obsolete
  resolution's generations, retained record and private environment before retiring its launch tree.

Each request can attempt up to 32 retirements against each physical directory for journals,
cleanup owners, service-secret intents, configuration intents and launches, plus up to 32 review
trails. An operation with both a journal and an owner charges both limits. The pass handles local
operations and retired trails first, then live review trails. Within local operations and within
private history, the fuller directories have priority. Launches and configuration intents that
free slots precede debris that uses the same budget. All families share a 15-second deadline.
If the shared trail scan is incomplete, local journals, owners and already-retired trees can
still be removed, a discovered review can retire with proof of 50 newer reviews of this
instance, and cleanup of live private history waits for a complete scan.
The shared trail and per-instance generation scans have a safety ceiling of 262,144 entries.
An inspection failure preserves the affected private family for a later pass. A failed pass
reports its most serious reason on manager stderr. Before removing an
operation journal the pass records its release evidence in selection history.

At 1024 operation journals or cleanup owners, a new record in the full directory refuses with
`admission_journal` or `operation_cleanup`. Bound refusals give the count, what request-side cleanup keeps, and the last
reason when the process issuing the refusal recorded one.

Treat each operation ID as single-use. An operation that fails before its durable attempt has no permanent
record, so after cleanup retires its trail the same ID can be reviewed and submitted again.
If the ID is reused for an identical request, a delayed caller can receive the later execution's receipt.
When the live receipt is no longer available, use `ACTION=status` to see the current state and recent attempts.
An unexecuted review can age out. A new review using its UUID gets a fresh candidate and confirmation token.

A start that exceeds its receipt or view bound refuses with `admission_retained` or
`service_preparation_retained` and identifies the unit and bound. A receipt or pin that matches its file name but cannot be read, or that names
another unit, is never removed; it refuses the start with `admission_journal` and stays
until a host boot clears it. Reboot the host to clear a bound held by entries that cannot
be proven gone. A start refused at its own admission shows only its code in the unit's
log (`feature_runtime_refused: admit: <code>`); a refused operation carries the full message.

Read the use of each bound with `ACTION=status`, which returns `admission_use` for a
feature instance: per unit the receipts and views, and per instance the permits,
operations, cleanup owners, `service_secret_intents`, `configuration_intents` and
`runtime_resolutions`, each as `used`, `reclaimable` and `bound`. For each block, `used`
counts entries that cleanup keeps and `reclaimable` counts entries eligible for removal.
When systemd's unit references cannot be read, `runtime_resolutions.inventory_incomplete`
is true and every physical launch counts as retained. Intent counts and cleanup still use
the surviving operation trails.
A request can leave eligible items for later requests when it reaches a removal cap or the deadline.
A `used` count near the bound means the retained entries account for most of the capacity. A report run as root adds
the same block and the problem `admission_use_high` when a `used` count reaches three
quarters of its bound. An unprivileged report cannot read the private admission files
and shows neither.

For feature instances, the root report counts physical release version directories
(`admission_use.releases`) and distinct published artifact/version/platform/digest
directories (`admission_use.artifact_trees`), including before the first selection.
Several releases can share one artifact leaf. `admission_use.server_releases` is
the configured number of newest release versions to retain.

For each family, `observed` and `used` count the names seen. `inventory_incomplete`
marks a partial or obstructed inventory, including a lower bound of zero.
`releases.unknown` counts invalid release identities and outside-window releases
whose declarations could not be proved. `releases.metadata_eligible` counts valid
owned manifests with matching declarations outside a proved retention window.
The report does not inspect reader roots or mounts. `releases.reclaimable` is
always `null`, and `releases.detached` counts matching directory names without
opening their trees. Artifact trees report `metadata_eligible: 0`,
`reclaimable: 0` and `detached: 0`. Both families report `bound: null`.

`oversized_count` counts objects whose declarations exceed 4,096 entries or
256 MiB. `oversized_declared_bytes` sums their known declared file sizes.
`size_incomplete` flags missing size evidence. These observations read bounded
directory listings and metadata. The report collects payload counts last, after
its rows, problems and boot diagnostics are final. If the remaining time expires
or observing or formatting a row fails, that row and later rows retain their
incomplete zero lower bounds. Feature status skips the scan.

## Release retention

A fresh successful feature deploy reports `release_retention.removed` when tree
deletion and its final parent sync complete. `remaining_removable` counts eligible
canonical directories left by the pass and is `null` when the pass cannot prove the
count. `detached` counts real directories named `<version>.<32 lowercase hex>` in
`releases-removing/`. A partial listing gives a lower bound. The name and type count
does not prove who placed an entry there.

`maps_removed` counts copied source-map keys the service helper removed. It is
zero if the map step runs without invoking the helper, and `null` if the command
fails or times out and the count is unknown. A release gate that skips the pass
leaves `maps_removed` absent. Backlog after eight map removals is normal. The root
report has no copied-map counts.

`inventory_incomplete` and the `retention_incomplete` warning mean a gate, observation
or removal could not finish. The deploy outcome and its durable receipt remain the
same. A known backlog after four attempts is normal. An interruption or filesystem
error can leave an intact or partial detached tree. Later passes only count earlier
entries, so an administrator must confirm that a leftover is safe to remove and
check it for mounts before removing it by hand.

An incomplete `release_retention` block gives one `reason`. A release refusal
takes precedence over a map refusal.

- `lock_busy` means another operation holds a required lock.
- `lock_unavailable` means the host or instance lock could not be acquired for another reason.
- `owner_changed` means the registered identity or operation ownership could not be verified.
- `tools_changed` means the active tools bundle or its upgrade state could not be verified.
- `operation_pending` means an operation or cleanup record is unreadable or still unresolved.
- `completion_unproved` means the activation receipt and durable completion evidence do not agree or could not be read.
- `recovery_pending` means the replacement recovery journal is unreadable or still unresolved.
- `release_inventory` means canonical release directories could not be listed or inspected.
- `selection_unreadable` means the selected resolution, current link, or deploy state could not be reconciled.
- `launch_unreadable` means a referenced launch could not be read or its scope verified.
- `coordinator_unsettled` means boot or open was busy or its state could not be established.
- `unit_rows_unreadable` means the instance-wide systemd query failed or returned incomplete or malformed rows.
- `unit_unsettled` means a workload state or queued job prevented removal.
- `stop_unproved` means a non-running unit still had processes or its cgroup evidence could not prove exit.
- `unit_origin_unproved` means runtime pins, receipts, views, or invocation origin evidence were missing, unreadable, or conflicting.
- `generation_unreadable` means an installed or loaded unit generation could not be verified.
- `retained_unreadable` means a retained or held copy's origin evidence could not be verified.
- `boot_unreadable` means the boot identity or closure evidence could not be verified.
- `review_unresolved` means the scope of a prepared review or operation trail could not be verified.
- `permit_unproved` means a start permit or its closure evidence could not be verified.
- `mount_table` means the mount snapshot was unreadable or malformed.
- `manifest_unproved` means a release manifest or its identity could not be verified.
- `maps_inventory` means the copied-map root was unsafe, unreadable or mounted, or its bounded key listing was incomplete.
- `declaration_unproved` means an old candidate's persisted declaration could not be verified.
- `detach_parent` means the detach directory was obstructed or could not be verified.
- `detached_inventory` means the baseline count of detached directories was incomplete.
- `budget_expired` means the collector's observation, rename or copied-map removal deadline elapsed.
- `inventory_limit` means the scan reached its name or metadata limit.
- `detach_failed` means a candidate could not be renamed and its parents synced with the required identity checks.
- `removal_failed` means a detached tree deletion or final sync failed, or the copied-map helper did not return a successful count.
- `collector_error` means an unexpected exception interrupted collection or its startup.

If the host tools lack receipt cleanup, apply the bundle that provides it with
`ACTION=tools-plan` and `ACTION=tools-apply` before deploying with the updated pin.
To recover a host that reached the bound under those tools, follow these steps.

1. `ACTION=tools-apply` of the bundle that carries this cleanup. It starts and stops
   nothing, and renders every feature unit with that bundle's helper.
2. `ACTION=reconcile` when the last attempt is `needs_reconciliation` (see
   [above](#recover-from-a-failed-or-interrupted-operation)); skip it when the last attempt is
   already `failed` or `reconciled`.
3. A whole-instance deploy or rollback. A named restart is refused while the selection is
   pending. The first start of each unit removes its exited receipts, views and pins,
   then admits.
