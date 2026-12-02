# Host capabilities: troubleshooting a feature instance

Recovering a closed health failure, diagnosing a runtime helper refusal, and the bounds on start receipts. Operators read it when a feature deploy, rollback or restart refuses.

## Recover a closed health failure

An activation failure during `health` can leave every role stopped and the
operation's cleanup record `closed`. The admission owner blocks that record, so
same-host deploy, rollback, and restart refuse until cleanup is reconciled.
`ACTION=reconcile` handles this specific state. The last attempt
must have `outcome: needs_reconciliation`, `error: operation_cleanup_pending`,
and `phase: health`. The deploy, rollback, or restart must cover the whole instance.
The selected release, runtime resolution, transition, and `cleanup-closure.json`
must agree. The closure receipt must prove backend exit and old-reference
isolation. Reconciliation checks every affected unit and the operation unit for
main processes, control processes, queued jobs, and cgroup members. It then
rechecks network closure through the network owner.

Other unresolved cleanup owners, incomplete or mismatched evidence, partial
transitions, and uncertain DNS writes or public admission refuse reconciliation.
Migration, seed, configuration, and replacement-host recovery interruptions are
outside this path. A refusal reports its specific code and retains the blocker.

To recover an affected production instance, use the application's deploy
configuration:

1. Pin the application to a Foundry-Go release at the current tools generation, so its client
   and the host tools both carry `ACTION=reconcile`, and review the host tool upgrade:

   ```sh
   ENVIRONMENT=production ACTION=tools-plan make deploy
   ```

2. Apply that plan with its token and a fresh operation UUID:

   ```sh
   ENVIRONMENT=production ACTION=tools-apply PLAN_TOKEN='<reviewed-token>' \
     OPERATION='<new-uuid-v4>' CONFIRM=yes make deploy
   ```

3. Inspect the failed attempt and retained cleanup evidence:

   ```sh
   ENVIRONMENT=production ACTION=status make deploy
   ENVIRONMENT=production ACTION=report make deploy
   ```

4. Reconcile the closed cleanup:

   ```sh
   ENVIRONMENT=production ACTION=reconcile CONFIRM=yes make deploy
   ```

   The response reports `cleanup_reconciled: true` and `status: stopped`. The
   cleanup owner becomes `complete`, and the attempt becomes `failed` with
   `error: operation_cleanup_reconciled`. Admission remains pending. Reconciliation
   starts no roles and does not claim that the failed release passed health.
   Repeating this command is safe, including after an interrupted reconciliation.

5. Review and roll back to an exact published release:

   ```sh
   ENVIRONMENT=production ACTION=rollback TARGET='<previous-release>' \
     EXPECTED_CURRENT='<failed-release>' OPERATION='<new-uuid-v4>' make deploy
   ENVIRONMENT=production ACTION=status make deploy
   ```

   Alternatively, build the corrected release with `ENVIRONMENT=production make
   release`, then run `ENVIRONMENT=production ACTION=deploy make deploy`. Both
   paths use the recorded intended running set, the systemd enablement, and
   maintenance holds. They do not leave all roles stopped merely because cleanup
   stopped them. Use a new operation UUID rather than replaying the failed deploy.

A tool upgrade installs the library without changing `runtime_v1.py` or
requiring an exact-bytes bridge. Existing invocations keep their pinned
bundle. The next reviewed deployment installs units pinned to the installed library.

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

An executable mismatch normally polls for up to ten seconds. An executor identity
failure after a match, a confinement refusal, or an authorization refusal can exit
immediately.

## Start receipts and their cleanup

Every start of a feature unit writes one admission receipt under
`/run/foundry/admission/<instance>/admitted/<unit>/`, one runtime pin under
`/run/foundry/runtime-pins/<instance>/<unit>/`, and, for an executable role, one
prepared view under `/run/foundry/services/<instance>/<resolution>/<unit>/invocations/`.
The admission of the next start of the same unit removes the receipt, pin and view of
every earlier start whose executor is proven gone, so a healthy host keeps at most two
receipts per unit however many times the unit restarts. A view stays only while the
`current` link of the resolution the start runs under selects it, so a unit holds at most
two receipts, pins and views, however many deploys change its resolution. The same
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
- At 256 physical launches a new launch refuses with `network_inventory`. Existing launches still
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
For an interrupted archive rollback, repeat `ACTION=rollback OPERATION=<uuid>`.
If payloads are still missing, the workstation starts a fresh restore using the
archive and sidecar for the recorded version. A repack with the same manifest and
members qualifies. A completed restore leaves its release available for review.
A completed rollback replays from its saved review, request and result. Check status after any workstation refresh
failure. If cleanup leaves an interrupted upload, reconcile the exact reserved path
in the warning as the login account’s sole writer, since a concurrent replacement
can race the final removal. [Rollback recovery and refusals](deployment-releases.md#reviewing-and-retrying-a-rollback).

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

Feature status and the root report also count physical version directories
(`admission_use.releases`) and published tuple leaves (`admission_use.artifact_trees`), including
before the first selection. A leaf shared by several releases counts once.
`observed` and `used` are the enumerated counts. `metadata_eligible` counts objects
passing cheap metadata filters. `unknown` includes unwitnessed orphans.
`inventory_incomplete` marks lower bounds, including a partial count of zero.
`oversized_count` and `oversized_declared_bytes` describe objects known to exceed
4,096 entries or 256 MiB from their declarations. `size_incomplete` marks missing
size evidence. Both families have `reclaimable: 0`, `detached: 0` and `bound: null`.
The separate `admission_use.server_releases` value is the configured retention window. These
counts have no numeric high-water alert. The unprivileged report omits this
inventory. Counts use bounded namespace listings and protected metadata reads.

Rollback requests a coherent `sync` observation of `is_feature`, `current` and
`previous`. Ordinary `ACTION=sync` compares registered profile and topology even
when a release is missing. `down`, `up`, `restart`, `stop` and `reconcile` can
display the inventory in their preliminary status.

Generation 21 retires zero published releases or artifact leaves. A fresh restore reuses verified sealed peers. Ordinary review compaction
removes eligible restore trails and their staging. Release and artifact retirement,
detached namespaces, evidence written before the first leaf for future deletion,
cutover markers, restrictions on continuation input locations, probe lifetime
pins, process and mount scans for collection, and collector planning locks belong
to later work. Secret snapshots, tool bundles, upgrade journals, copied source
maps, the selected-release ledger, attempt history and permanent operation records
remain with their existing owners.

Apply the tools with `ACTION=tools-plan` and `ACTION=tools-apply` before the first
deploy with a pin that carries them: a host whose tools do not carry this cleanup never removes receipts. A host
that already refuses at the bound recovers without a reboot:

1. `ACTION=tools-apply` of the bundle that carries this cleanup. It starts and stops
   nothing, and renders every feature unit with that bundle's helper.
2. `ACTION=reconcile` when the last attempt is `needs_reconciliation` (see the closed
   health failure above); skip it when the last attempt is already `failed` or `reconciled`.
3. A whole-instance deploy or rollback. A named restart is refused while the selection is
   pending. The first start of each unit removes its exited receipts, views and pins,
   then admits.
