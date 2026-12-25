# Release lifecycle, configuration and tool upgrades

How a release activates and rolls back, how configuration and encryption-key changes apply, and how the host tool bundle is upgraded with `tools-plan` and `tools-apply`. Operators read it before a deploy that changes configuration or tools.

<a id="recipe-upgrade-tools"></a>
## Tool protocol and upgrades

[`tools/deploy/protocol.json`](../../tools/deploy/protocol.json) owns the current protocol and tool generation. The stable
launcher dispatches to the active immutable bundle. `hello` reports host metadata
without a mutation. Requests include the client's protocol, framework version,
generation, and bundle digest. The current tool generation is 20. Hosts and clients
must run generation 20 or later. Every manager-protocol action except `hello`,
including reads, negotiates the actual client generation. `ACTION=report` uses the
standalone report command, and `ACTION=logs FOLLOW=yes` runs `journalctl` directly;
neither uses manager-protocol negotiation. The generation recorded at bootstrap
does not block a current client. When a client invokes an action that a host with
older tools does not know, the client reports `host_upgrade_required` and
instructs the operator to run `ACTION=tools-plan` then `ACTION=tools-apply`.
The retired-bundle ledger still prevents selecting an older retired bundle.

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

For existing hosts with a ready Foundry PostgreSQL cluster that predate the APT
restore hook, `tools-plan` lists a `postgres_dpkg_hook` entry in `migration_steps`
covering `/usr/local/sbin/foundry-postgresql-dpkg-hook` and
`/etc/apt/apt.conf.d/99foundry-postgresql`, with no service restart effect.
Applying the plan with `ACTION=tools-apply` installs both files without restarting
PostgreSQL and without requiring an application deploy (refusing any foreign file
at either path). If PostgreSQL is already stopped on a host that also has backups
configured, start `postgresql@<major>-foundry.service` first so backup rebind can
verify WAL archiving during `tools-apply`.

A `port_reservation` entry in `migration_steps` installs `foundry-ports.service`, which
[reserves the ports](deployment-host-services.md#postgresql-redis-and-foreign-services) of PostgreSQL and
Redis in the kernel. It restarts neither service.

Tool plans bind the candidate inventory digest to the current host state.
Application uses the reviewed plan token and durable operation UUID. Upgrades
move forward only. Interrupted application resumes the recorded operation rather
than creating a second upgrade or downgrading the host. Bundle staging excludes
Python bytecode and preserves the manifest's ownership of installed files.

`tools-plan` lists the bundle digests to remove in `prune_bundles`. `tools-apply`
removes superseded bundles after saving the active selection and completing its
upgrade journal. `tools-apply`, bootstrap and ordinary deploy report removed
digests in `removed_bundles` and removed operation IDs in
`removed_upgrade_journals`. Plans list the latter in `prune_upgrade_journals`.
Unchanged installs and deploys also finish leftover cleanup. A host with any
feature instance keeps every bundle and completed journal, and reports
`helper_bundles_retained`.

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

Activation validates the release identity, [asks every role whether it can
start](#start-check) and checks the configuration before it stops anything or switches
the `current` pointer. A standard instance then stops its background roles. When
migrations are pending, it obtains an off-host recovery point and then migrates. A
[feature instance](host-capabilities.md) obtains the recovery point first, while every
role still runs, and only then closes its site and stops its roles. When the backup
storage does not answer, its deploy ends with `failed`: nothing was stopped, and nothing
needs a reconciliation. No role of a feature instance can start by itself while its deploy
runs. So a role that ends during the recovery point, or waits for its automatic restart when
it begins, stays away until the deploy starts the new release. A deploy that would leave
this role unchanged fails before it stops anything. When a deploy fails before the stop, its
error names the role, the instance is no longer `healthy`, and `ACTION=restart` starts the
role again. When the role is not `http` and no other role requires it,
`ACTION=restart ROLE=<role>` does it while the site stays open. Every deploy runs `db:seed`,
also when no migration is pending, so seeders must be safe to repeat. A feature instance
takes no recovery point on its first release. Activation then switches the
pointer, starts HTTP, waits for readiness, and starts the declared background
roles. On a standard instance, deploying the healthy current release again does
not migrate, seed or restart. A feature instance has no such shortcut: the deploy
checks migrations, runs `db:seed` and restarts its enabled units that are
running, failed or restarting, unless a maintenance hold or a stopped required
role keeps them stopped.
Readiness checks every role and verifies its running executable through
`/proc/<pid>/exe` against the selected release. `ACTION=status` returns live observations per role;
`ACTION=logs ROLE=scheduler` reads that role's journal.
HTTP readiness requires status 200 and exactly `{"ready":true}` at `/health/ready`,
within 4096 bytes. When the live maintenance probe reports down, `/health/live`
must instead return status 200 and exactly `{"status":"ok"}`, within the same bound. Keep both paths
reachable while paused through `http.server.maintenance_read_paths`. The
application declares both routes: the framework's `http.probes` routes answer with
other bodies. Listener PID, executable identity and stability checks still apply.

A release that adds, removes or changes a realtime channel starts without a wait when no
channel keeps history and the previous release closed its connections as it stopped. A
killed release holds its connections until their leases end, up to the connection TTL (30
seconds by default). With history, the release waits for the stored channel policy to
expire, up to twice that time. With `Realtime.Shared` HTTP starts after the wait, so the
whole site is away for that time and nginx answers 503 (see
[what visitors see during a command](#what-visitors-see-during-a-command)); otherwise
only the realtime listener starts later. The start fails when a channel of the previous release keeps
history longer than the wait, or when a process of that release still has connections.

To avoid such a wait, deploy the change under a new namespace. The default namespace
contains the name of the realtime connection, so a new name is enough: rename the
connection under `services.realtime.connections`, and set that name in
`services.realtime.default` and, when the application sets it, in
`Realtime.Connection`. The deploy grants the new keys before the switch, and the old
ones expire. Browsers reconnect as after every deploy. See
[rolling deploys and cutover](websocket-distributed.md#rolling-deploys-and-cutover).

When a new release does not become ready, a standard instance switches back to
the previous release and starts it; a first release has none to return to. A
feature instance does not switch back. Cleanup stops the services of the deploy,
and they stay stopped until you
[reconcile the failure](host-capabilities-troubleshooting.md#recover-from-a-failed-or-interrupted-operation)
and then deploy a corrected release or roll back. A migration or seeder that fails ends
the deploy [before the switch](#a-failed-migration-or-seeder).

The nonroot report can read systemd state and HTTP readiness, but Linux may deny
access to another account's executable link. In that case it reports
`running_release_unverified` and an unknown overall instance status. A privileged
report must prove the executable identity; a matching unit configuration alone
does not establish which release is running.

A rollback names a retained `TARGET`, the `EXPECTED_CURRENT` release and a durable
operation UUID. The local CLI asks for an unset `TARGET` and takes an unset
`EXPECTED_CURRENT` from status. It records the operation under
`.deploy/operations/` and prints its ID before sending the request. A feature
rollback can replay the same intent and UUID while its request and result remain
together. After that trail retires, a new feature rollback requires a fresh UUID. Changing the intent refuses. Rollback selects code
and does not reverse database migrations. A feature rollback refuses a target that
lacks an applied migration, has a pending one, or never completed its own migrations
and seeding. `ACTION=reconcile` inspects interrupted
operations and requires process identity evidence before adopting a live release.
An unproven outcome remains blocked for reconciliation.

For a standard instance, confirm `ACTION=rollback` directly with `EXPECTED_CURRENT`.
Release plans and rollback plan tokens are available only for feature instances.

A standard instance prunes release directories after each deploy that starts,
whether it succeeds or fails. A deploy that ends with `code_recovery_failed` or
`role_enablement_pending` prunes nothing. It keeps the
`retention.server_releases` highest versions, plus the current, previous and last
attempted releases. Feature instances follow
[feature release retention](#feature-release-retention).

Feature rollback can review any retained target with its recorded declaration and published artifact
trees, including after its last launch record has been cleaned. Review verifies each tree against
the target's member inventory. If review returns `rollback_artifacts_required`, upload the
original archive to recreate an absent tree. If a member could not be read, check access and
retry. An administrator must restore a publication that failed content verification.

A fresh feature rollback review returns `rollback_payload_absent` when it proves
that the target directory is gone. Deploy that source again. An exact completed
receipt can still replay while its operation trail is retained. An authorizing
review keeps its target on the host. A review token has no clock expiry. History
compaction can retire the review, and a later deploy can make it stale.

Configuration edits accept 1 through 16 string-valued settings in one revision.
The running release's `config:inspect` and `config:check` commands own key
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

A release that requires a setting the server does not have is refused by the start
check or the configuration check. No service has stopped at that point, and the release stays
on the host. While it is the newest release there, `ACTION=config` also accepts
the keys it declares:

1. Run `make deploy`. It is refused.
2. Run `ACTION=config make deploy` with every newly required setting in one
   change. The running release restarts and ignores keys it does not declare.
3. Run `make deploy` again.

One change holds at most 16 settings. A release that newly requires more must
give the others a default.

When the newer release still cannot load with the change, because a value is
wrong, a required setting is missing or a name is misspelled, the change is
refused with `configuration_rejected`. A key that neither release declares is
refused with `unknown_configuration`. Both leave the settings unchanged.

A failed restart after configuration publication is `failed_applied`: the new
revision is on disk, and the operator can submit a corrective revision. The
operation's known outcome does not leave an unresolved lock. Public state records
configuration key names and redaction markers; private recovery metadata holds
secret-derived hashes. Generic editing cannot change allocated service identity
or encryption keys independently.

## What visitors see during a command

A standard instance keeps its site open and restarts HTTP once. A feature instance closes
its site while its roles are stopped, and nginx answers 503.

| Command | Standard instance | Feature instance |
| --- | --- | --- |
| Deploy | One restart of HTTP | Closed from the stop of the roles until every role is ready |
| Deploy with a migration | The same. The recovery point and the migrations run while the site serves. Whole command: 18 to 21 seconds. | The site serves during the recovery point. It is closed for the migrations, the seeders and the start. Whole command: 52 to 57 seconds. |
| Deploy of a release that [cannot start](#start-check) | Nothing changes. Refused after 3 to 4 seconds. | Nothing changes. Refused after 10 seconds. |
| Deploy of a release that does not become ready | The application does not answer until the tool gives up after 90 seconds. Then the release before starts again by itself. Whole command: 105 to 107 seconds. | Closed until you run `ACTION=reconcile` and then a rollback or a corrected deploy. The first command itself ends after 118 seconds. |
| Failed migration | The site serves with the release before. Its background roles wait for `ACTION=reconcile`. | Closed until `ACTION=reconcile` and the corrected deploy, or a rollback when no migration was applied |
| Rollback | One restart of HTTP. Whole command: 15 to 16 seconds. | Closed from the stop of the roles until every role is ready |
| `ACTION=config` | HTTP stops, the setting is stored, and HTTP starts | Closed from the stop of the roles until every role is ready |
| Reboot of the server | No answer until the roles are ready again | The same. From the reboot until the instance was healthy: 45 seconds. |
| [Move to another server](deployment-recovery.md#plan-a-move) | From the stop of the old server until DNS names the new one and its release is ready. The takeover command alone: 106 to 108 seconds. | The same. The takeover command alone: 135 to 154 seconds. |

The times are those of the test servers for v1.6.0: small virtual machines with Ubuntu 24.04
and 26.04, an almost empty database and a backup storage beside them. Each is the time of the
whole command with the upload of the release, and visitors wait for a part of it only. What
makes a command longer is a large database, a slow migration or seeder, a slow line to the
backup storage, the start of the application, and a changed realtime channel, whose wait is
described above.

One restart of HTTP takes longer when requests are open. The server first refuses new
connections, and then gives the open requests up to 10 seconds
(`http.ServerConfig.ShutdownTimeout`). On a Mac, the server of the Starter was away for 0.06
seconds without an open request, and for 10 seconds with one that did not end. So a slow
download, an event stream or an upload makes everybody wait.

When nginx gets no usable answer from the application of a standard instance, for example
during a restart, it answers with status 503, `Retry-After: 5` and a small page that loads
itself again every 5 seconds. An answer of the application passes unchanged, also its own
502. The locations of
[protected uploads](deployment-uploads.md) keep the plain answer of nginx. A server that an
earlier tool version prepared gets this page with the next `ACTION=prepare make bootstrap`
after `ACTION=tools-apply`. That command reloads nginx and restarts nothing.

## Start check

Before a deploy, a rollback or `ACTION=config` stops a service, every built-in role
(`http`, `worker` and `scheduler`) answers whether it can start. The tool runs the
command of the role with the leading flag `--check-start`: the program of the release,
the service account, and the configuration that the service will have. The command loads
its configuration, builds its application and ends where the application would start.
Nothing connects, listens or runs. The roles answer one after the other, within 90
seconds each.

A role that cannot start refuses the operation, and the running release keeps serving:

```text
Deployment stopped: role_start_refused: Release 20261224T021500Z-abcdef12 cannot start.
worker: register provider media failed (*errors.errorString). Nothing was stopped or
switched. To repeat the check on the server, run as root: cd /var/lib/foundry/… && runuser …
```

The reason is the framework's text and the Go types of the error. It never holds the
text of an application error, which can contain private data. The repeated command
prints that text only for an error that the command returned itself, not for one inside
a provider.

A deploy and a rollback ask the roles that the release will run, and `ACTION=config`
asks the running roles that the change restarts. On a feature instance the review does
it, before you confirm. A disabled role is not asked, except by a deploy on a standard
instance, which enables every role.

After a refused deploy on a standard instance, `ACTION=status` shows `failed` for that
attempt, although the release before keeps serving. The next deploy needs no
`ACTION=reconcile`.

Readiness still decides after the switch. The check cannot see what fails when providers
boot: a database or Redis that does not answer, a port that is in use, or a realtime
channel policy. A role that runs another program (`executable`) is not asked.

The field `start_check` shows the answer of each role, in the result or, for a deploy or
a rollback of a feature instance, in the review:

```json
"start_check": {
  "http": "can_start",
  "scheduler": "can_start",
  "worker": "can_start"
}
```

| Answer | Warning | Meaning |
| --- | --- | --- |
| `can_start` | none | The role loaded its configuration and built its application. |
| `unsupported` | `start_check_unsupported` | The command does not know the flag, so the operation continues without the check. The release was built with an older framework, or its own console does not [declare its service commands](developer-tooling-and-testing.md#let-a-deploy-check-a-service-command). |
| `skipped` | `start_check_skipped` | The role uses a service bundle, or a [shared directory](host-capabilities-shared-directories.md) that another role writes. It can need these files to start, and only its service has them, so the role was not asked. |

An application that takes something exclusive while it is built, such as a lock file, an
embedded database or a port, fails the check while the running release holds it. Take it
when providers boot.

## A failed migration or seeder

The deploy ends before the switch. The error names the migration, the statement and
PostgreSQL's code:

```text
Deployment stopped: migration_failed: Migration app/000012_orders failed at statement 2:
SQLSTATE 42P07 duplicate_table. Migrations of this deploy that stay applied: 1. …
```

[What the codes mean](migrations-and-seeding.md#read-a-failed-migration) tells what to
look for. The message of PostgreSQL can contain stored values, so only the log on the
server has it:

```sh
sudo sh -c 'tail -n 40 /var/log/postgresql/postgresql-*-foundry.log'
```

A seeder that fails ends the deploy the same way, but the error does not name it.

Each ordinary migration runs in its own transaction. One that fails leaves nothing
behind, and the ones before it stay applied. The tool restores no backup and reverses no
migration. On a standard instance the HTTP role of the release before keeps serving, and
its background roles stay stopped:

1. Run `ACTION=reconcile make deploy`. It starts the roles that ran before, with the
   release before, and restarts HTTP, which interrupts it for a moment. It runs no
   migration or seeder.
2. Correct the migration that failed. Keep every applied migration exactly as it was.
3. Deploy the corrected release.

Until then the running release does not know the migrations that stay applied:
`ACTION=migrate-status` answers `reconciliation_required`, and the report of root names
`migration_status_unavailable`. After a nontransactional migration that stopped in the
middle, every deploy is refused with `migration_reconciliation` until you make
[the Go call](migrations-and-seeding.md#concurrent-indexes-and-nontransactional-statements).

A feature instance serves nothing after the failure. See
[its way back](host-capabilities-troubleshooting.md#after-a-failed-migration).

## Feature release retention

If the host runs an older bundle, update it with `ACTION=tools-plan` and
`ACTION=tools-apply` before deploying. Release retention runs after a fresh
successful feature deploy. Each pass keeps the newest `retention.server_releases`
canonical directories by version,
then protects the current, previous and last-attempt releases and releases used
by managed readers. Those readers include installed and loaded services, held
and continuing copies, in-flight starts, boot and open, and unfinished or
still-authorizing release reviews. Missing or inconsistent evidence keeps the
affected release. Unknown reader scope stops the pass.
Every workload unit and both admission coordinators must be settled. A queued
job, missing observation, or unlisted state skips removal.

- Workload units allow `active/running` with a proved invocation origin, `inactive/dead`, and `failed/*`.
- The boot coordinator allows `active/exited` with no live cgroup process, `inactive/dead`, and `failed/*`.
- The opener allows `inactive/dead` and `failed/*`.

All non-running states require zero main and control PIDs and proof that any
reported cgroup contains no live processes.

The host attempts up to four eligible directories, oldest first. Eligibility
requires an owned manifest and matching persisted declaration. The locked scan
has up to 10 seconds within a 15-second budget for observations and renames.
The collector checks the budget between evidence reads and before each rename.
The host renames each candidate into `releases-removing/` and syncs both parents
before collecting eligible copied maps with the time left in the 15-second budget.
Once a rename begins, both syncs run to completion unless a filesystem call fails.
After releasing the host and instance locks, the host deletes the detached trees
it renamed in that pass. Filesystem latency can extend the lock hold or response
time. The response waits for the deletion attempts and includes a
`release_retention` block. The deploy is already committed, and replay returns
the durable receipt. See [retention counters and leftovers](host-capabilities-troubleshooting.md#release-retention).

The host keeps declaration records, earlier publication records, artifacts,
helper bundles, secret snapshots and selection history. The
declaration records preserve same-version identity. An exact schema-2 archive can
be reviewed and deployed again after its directory is removed. Changed manifest
bytes for that version return `release_conflict`. Rebuild a retired schema-1
archive as a current release. Declaration records can keep growing.

A fresh successful feature deploy can also remove up to eight copied source-map
keys. The host keeps keys with a canonical release or a reference from any
remaining release manifest. An incomplete inventory keeps the maps. Backlogs
drain over eligible deploys. Pruned maps can return not-found. An interrupted
removal can leave a partial key, and redeploying the same version while that key
exists can leave some maps missing.

The map helper acts with the application account's authority inside that account's
own data directory. It retains the host lock through exit, including if the
manager dies, and uses the same deadline.

Keep direct deploy and recovery archives outside release storage. Release lifetime
protection covers same-instance paths in managed launches. Concurrent planning and
diagnostics can fail or return partial results. Interactive shell directories,
hand-written release paths, cross-instance references and administrator changes to
mounts or managed paths fall outside the lifetime guarantee.

`ACTION="keys rotate"` replaces the active encryption ID and key atomically and
retains the prior active key and all older keys. A ring holds at most 32 keys.
A feature instance refuses it with `capability_unavailable`.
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
A failed or uncertain [migration or seeder](#a-failed-migration-or-seeder) leaves them
stopped until `ACTION=reconcile`.

Production builds require a clean committed tree and use `git archive` of HEAD.
Other environments may use a dirty snapshot, recorded in release provenance. Build ownership
records prevent a second build from overwriting an orphaned container's output.
No automatic cleanup removes an unproven active Docker writer.

Both source snapshots preserve relative symlinks whose targets and link chains
stay inside the snapshot root, including `system/.agents/skills -> ../.claude/skills`.
Copying preserves each link without copying its target. Absolute or escaping
symlinks, cycles, entries beneath symlinked directories, hardlinks, and special
files are refused.
