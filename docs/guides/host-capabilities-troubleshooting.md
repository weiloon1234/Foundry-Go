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

5. Review and roll back to an exact retained release:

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
operation journals and 1024 cleanup owners exist at one time: every operation that
starts on the host uses one of each, whether it succeeds or is refused after it starts.
A request refused at review, before the operation starts, uses none.

The history of an instance is cleaned by the request that follows it. A review, a
deploy, a rollback, a restart, a stop, a maintenance change or a configuration change
first removes every operation older than the newest 50 finished ones of the instance, the
same window as the 50 attempts of `ACTION=status`. An operation is kept whatever its age
when it is the selected operation, the last attempt, the operation being requested, the
operation a recovery came from, or when its journal is not finished, its cleanup owner is
not `complete`, or either file cannot be read. For each operation removed the pass takes
its operation pin under `/run/foundry/runtime-pins/operations/`, its trail under
`/var/lib/foundry/feature-operations/`, its staging under `/opt/foundry/<instance>/operations/`,
then its cleanup owner and its journal; the record that names the operation goes last,
so an interrupted pass is finished by the next one. Trails that belong to no journal (a
review that never executed) keep the newest 50 as well. The trail directory is shared by
every instance on the host; the pass removes a trail only when its own records prove it
belongs to this instance through `owner.json`, `request.json`, `release-plan.json` or a
staging directory here. If a shared trail or its prepared release manifest names another instance,
its pin and trail stay with that instance. A pin without a trail stays until reboot. For a review
without a journal or owner, cleanup removes the staged release first and its trail last.

The same pass then cleans private intents and runtime resolutions:

- A service-secret or configuration intent stays while a pinned operation or retained review trail
  references it. A configuration request holds the host lock from staging until its request and cleanup
  reservation are durable. Cleanup removes a configuration intent's private revision file before its JSON.
  Each directory has a physical bound of 128. Staging at that bound refuses with
  `service_secret_intents` or `configuration_reconciliation`.
- The selected and previous resolutions stay, along with unit origins from both selections,
  resolutions named by live or otherwise retained unit pins, pinned operations, kept reviews and the
  recovery operation. An exact renderer of the installed HTTP site also stays. If none of those
  launches renders the site, cleanup keeps the newest matching launch, breaking timestamp ties by ID.
  Each launch still on disk reserves its listeners. More than 256 launches in an instance refuses
  network inventory with `network_inventory`.
- Cleanup removes a retired resolution's generation records, retained-unit record and private environment,
  then moves its launch directory out of the listener inventory before removing the tree. Later requests
  finish interrupted removals and clean abandoned launch directories and orphan environments.

All families share a 15-second deadline for starting removals. Across all families, a request removes
at most 32 items and attempts at most 64, oldest candidates first within each family. An obstructed
item stays available for retry and other candidates can still be removed. An ordinary capped pass is quiet. A failed pass
reports its most serious reason on manager stderr. If all 64 examined items repeatedly fail, later items
must wait until an obstruction is resolved. Before removing journals the pass records
their release evidence in selection history. A failed evidence write stops the pass before removal.

More than 1024 operation journals or cleanup owners refuses with `admission_journal` or
`operation_cleanup`. Bound refusals give the count, what request-side cleanup keeps, and the last
reason when the process issuing the refusal recorded one.

An operation UUID resumed after its records were cleaned is refused with
`operation_identity` and the message to use a new operation UUID: the permanent outcome
record of the operation in the private instance directory exists while its trail is
gone, so the request is not a new one and cannot be answered from the trail.

A deploy, rollback, restart, stop, configuration change or recovery activation checks
these bounds before it stops anything; a stop starts nothing, so no unit bound can
refuse it. When a unit holds its bound in receipts or views of executors
that cannot be proven gone, the operation is refused with `admission_retained` or
`service_preparation_retained`, names the unit and the bound, and leaves the site
running. A receipt or pin that matches its file name but cannot be read, or that names
another unit, is never removed; it refuses the start with `admission_journal` and stays
until a host boot clears it. Reboot the host to clear a bound held by entries that cannot
be proven gone. A start refused at its own admission shows only its code in the unit's
log (`feature_runtime_refused: admit: <code>`); a refused operation carries the full message.

Read the use of each bound with `ACTION=status`, which returns `admission_use` for a
feature instance: per unit the receipts and views, and per instance the permits,
operations, cleanup owners, `service_secret_intents`, `configuration_intents` and
`runtime_resolutions`, each as `used`, `reclaimable` and `bound`. For each block, `used`
counts entries that cleanup keeps and `reclaimable` counts entries eligible for removal.
A request can leave eligible items for later requests when it reaches its shared budget.
A `used` count near the bound means the retained entries account for most of the capacity. A report run as root adds
the same block and the problem `admission_use_high` when a `used` count reaches three
quarters of its bound. An unprivileged report cannot read the private admission files
and shows neither.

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
