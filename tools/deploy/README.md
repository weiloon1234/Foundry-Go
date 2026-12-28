# Deployment tools

Applications invoke this bundle through their pinned `go tool foundry deploy`.
The [deployment guide](../../docs/guides/deployment.md) owns operator commands,
confirmation rules, host prerequisites, and recovery procedures.

| Path | Responsibility |
| --- | --- |
| `local/cli.py` | Local release selection, private input, plan review, confirmation, and SSH requests |
| `server/manage.py` | Request validation and registered-instance dispatch |
| `lib/release.py` | Release lifecycle and configuration |
| `lib/upgrades.py` | Immutable bundle installation and protocol negotiation |
| `lib/backup.py` | PostgreSQL and encrypted key/config backups |
| `protocol.json` | Wire protocol and tool generation |

The bundle uses protocol 2.0 and generation 20. Hosts and clients must run generation
20 or later. The local command checks the installed host's `hello` response before
staging any bundle; the candidate checks again before planning or installation.
A host below generation 20 receives `tools_upgrade_floor`. Recreate it on
supported tools and recover it from backups before deploying. Every manager-protocol action except `hello`, including
reads, checks its caller's client generation. `ACTION=report` uses the standalone
report command, and `ACTION=logs FOLLOW=yes` runs `journalctl` directly; neither
uses manager-protocol negotiation.
The historical bootstrap registration value does not constrain current clients.

Installed runtime bytes must match the selected bundle exactly. Same-generation
bundle updates are supported and retain the journaled boot-coordinator re-pin.

The bundle rejects deployment attempts containing `result` metadata and backup
receipts without `fresh_at` or journals without `configuration_revision`. A
configuration change that fails after it was applied uses `outcome: failed_applied`.
The baseline release of the upgrade phase (the oldest published release at
`minimum_host_generation`) shares the release archive format and protocol 2.0, so
it can activate the candidate archive during foreign-upgrade acceptance.

Use `tools-plan`, confirmed `tools-apply`, then an ordinary deploy. Ready instances
receive current unit templates followed by a daemon reload; enablement is preserved
and roles are not restarted by the tool upgrade.

Artifact views render each bind endpoint separately as `BindReadOnlyPaths="SRC":"DST"`.
A tool upgrade rewrites existing artifact-view units in this form. Configuration
digests and immutable launch records describe the declarations and views, not
rendered unit text, so rewriting a unit does not invalidate them. A rewritten
bind takes effect on the next service start.

Hosts with any feature instance keep every tool bundle and completed upgrade
journal because feature boot and runtime references need them. On these hosts,
`tools-plan` returns empty `prune_bundles` and `prune_upgrade_journals` lists.
Plans, tool installation, bootstrap and deploy results carry the informational
`retention` notice with code `helper_bundles_retained`. Nothing is pruned on
these hosts.

On other hosts, plans list superseded bundle digests in `prune_bundles`. After
selection, registry publication and journal completion, installation runs the
selected bundle's pruning code with the host lock inherited. Only canonical digest directories are removed;
symlinks and unexpected entries require administrator review. An upgrade journal that
the registry claims, or that got past its intent, blocks pruning until it
completes. A journal left before the registry claim (no intent, or an unclaimed
intent) has changed nothing: it blocks nothing and stays on the host.
Plans also list completed journals for other bundles in `prune_upgrade_journals`.
`tools-apply`, bootstrap and ordinary deploy return `removed_bundles` and
`removed_upgrade_journals`. Unchanged installs and deploys also prune leftovers.
Before deleting journals, pruning atomically writes their target and previous bundle
digests, excluding the active digest, into the root-owned mode-0600 retired ledger
at the `retired_tools` path in `lib/contracts.py`'s `HOST_PATHS`. The ledger is a
schema-validated, sorted, de-duplicated list. A missing ledger means no recorded
retirements; invalid content fails closed with `invalid_retired_tools`.
The ledger and remaining completed journals prevent retired bundles from being
selected again. Active-bundle journals remain unchanged for operation replay.
After the ledger is durable, pruning atomically renames each obsolete journal into
the root-owned mode-0700 `upgrade_deletions` area declared in `HOST_PATHS`, on the
same filesystem and outside the upgrades directory. Read-only planning checks the
existing deletion area's device, or its parent's device before first use, against
the upgrades directory and rejects incompatible layouts before selection. Pruning
rechecks the requirement. It syncs both parents before
removing the journal's files. Every prune first finishes already queued deletions,
including directories whose intent has been removed. Plans include those operation
IDs; apply and resume do not mistake them for unfinished upgrades. Names, paths and
links are validated before deletion.

Deployment actions include `validate`, `deploy`, `status`, `rollback`, `restart`,
`stop`, `down`, `up`, `logs`, `migrate-status`, `shell`, `config`, `keys rotate`,
`reconcile`, `report`, `sync`, `capacity`, `nginx-connections`, `tools-plan`, `tools-apply`, `upgrade-resume`, `backup-configure`,
`backup-run`, `restore-drill`, `backup-keys-rotate`, `backup-recipients-rotate`,
and `dns-token-rotate`.

Before the next deploy, run `ACTION=tools-plan` and apply the reviewed plan with
`ACTION=tools-apply`. Maintenance actions require the application's
`application.MaintenanceCommands()` and a shared `maintenance.Store`.
Lifecycle checks use liveness when `maintenance:status` reports a pause, and
readiness otherwise, including when an older release lacks the status command.
`up` clears the pause and verifies readiness. `ACTION=shell` opens a terminal in the current
release using the saved SSH connection. Install the current generation from [protocol.json](protocol.json) before first use.
`BYPASS=yes` returns a generated bypass path once to the operator without persisting it. See the deployment guide for parameters.

`ACTION=logs [ROLE=http] [LINES=100]` reads recent journal entries for a declared
role. `LINES` must be an integer from 1 to 2000. Snapshots exceeding the 4 MiB JSON
limit are rejected; reduce `LINES` or add `FOLLOW=yes` to stream directly over SSH.
Follow mode uses the saved target and key, strict host-key checking, and root or
passwordless `sudo -n`. It allows interactive authentication without requesting a
remote terminal, including when stdout is a terminal. Ctrl-C ends the stream quietly; SSH
connection failures still fail. `FOLLOW` accepts only `yes` when supplied, and
other actions reject both variables.

`ACTION=migrate-status` runs the current release's `artisan migrate:status --database primary`
as the instance user with a fixed 90-second timeout. It does not change any release,
state, journal attempt, lock, or service; on feature instances it writes the same
idempotent console binding descriptor that the report's probe writes.
It requires root or passwordless `sudo -n`, needs no `CONFIRM`, and rejects `ROLE`,
`COPY`, `LINES`, and `FOLLOW`. Like `config-keys` and `sync`, it is unavailable while
a tools upgrade is pending. When the status is readable, it prints JSON with
`available: true`, `pending`, per-target `schema`, `applied`, `pending`, and
`disabled_pending`, rounded `seconds`, and `report_limit_seconds` (`5.0`). When
`seconds` exceeds `report_limit_seconds`, the readable response also includes
`"exceeds_report_limit": true` (omitted otherwise) to indicate that the command took
longer than the host report's 5-second limit and would time out in `ACTION=report`;
the client still exits zero because the status is available. When it is not readable,
it prints JSON with `available: false`, a closed `reason`, the tool's `code` and
`detail`, `seconds`, `report_limit_seconds`, `exit_code` when the command ran,
bounded 8 KiB tails of `stderr` and, after a non-zero exit or invalid output, of
`stdout` (decoded leniently with control characters other than newline and tab
removed), and
bounded per-target reconciliation `problems` and unexpected-state `migrations` (at
most 64 entries total across both, each at most 1 KiB), then exits non-zero. The
failure text is the application's own console output and goes only to the operator
who ran the action; the host report never includes application output or logs. The
host report runs its `migrate:status` and `maintenance:status` application probes
under a 5-second per-probe limit (`MIGRATION_REPORT_TIMEOUT`, capped by the remaining
report budget), while local host checks keep the 1-second `CHECK_TIMEOUT`. Its
`migration_status_unavailable` problem carries the fixed detail `The probe exceeded
its 5-second limit. Run ACTION=migrate-status to see how long the command takes.`
when the probe exceeds its limit, and `Run ACTION=migrate-status to see why.` for
every other failure. Bootstrap installs generation 20. Update an existing
generation-20 bundle with `ACTION=tools-plan` and `ACTION=tools-apply`.

## Public TCP listeners

Executable roles may declare a public TCP listener with either edge TLS or plain
transport. Both require the service to authenticate every client:

```json
{"transport": "tcp", "bind": "public", "tls": "none", "authentication": true}
```

Use `"tls": "edge"` for TLS termination at nginx. With `"tls": "none"`, traffic
is **unencrypted**, including application credentials sent over the connection.
`authentication: true` is an acknowledgement of service authentication, not an
nginx authentication mechanism. Plans and reports state these responsibilities.

Both modes use nginx stream forwarding to the service's allocated loopback
endpoint. Profile listener bindings select public ports, IPv4/IPv6 addresses,
source CIDRs and external or managed DNS. The service never binds directly to
the public address. Firewall proof, runtime-only opening, boot closure and stale
nginx session handling are shared. Plain listeners need no certificate issuance,
renewal or TLS probe; HTTP and edge-TLS certificates keep their lifecycle.
Previously retained TLS SANs remain available for rollback.

See the [public listener guide](../../docs/guides/host-capabilities-public-listeners.md)
for topology-aware planning, rendering, certificates and reporting. Provisioning
and lifecycle call the network implementation through `lib/feature_network.py`.

Run the local tests and documentation checks from the worktree root:

```sh
make deploy-tools-check
bash -n tools/deploy/tests/run_acceptance.sh tools/deploy/tests/run_ci_acceptance.sh
make docs-check
```

The default suite uses temporary instance state and process/service fakes. It runs one
process per test file, several at a time; `python3 -B -m unittest test_services` from
`tools/deploy/tests` runs a single file.
To reproduce a readiness test that fails only on a slow or loaded runner, run
`python3 -B readiness_stress.py --repeat 4 --output /tmp/readiness-stress test_services`
from `tools/deploy/tests`. The script splits the repetitions across four tasks in a
pool of up to four workers and starts two CPU-burning processes. `--repeat` must be
at least 4 and `--output` must name a directory that does not exist yet.
Real-systemd contracts are opt-in locally and run in framework CI.
The same [Verify and security workflow](../../.github/workflows/verify.yml) runs
container acceptance on native amd64 Ubuntu 24.04 runners for pushes that change a
[deployment path](../../docs/guides/deployment-acceptance.md#container-acceptance),
for the weekly schedule and for manual dispatches. Pull requests skip this matrix. Its six cells cover Ubuntu
24.04 and 26.04, each with `--fresh`, `--foreign --upgrade`, and
`--fresh --feature-preview`.
Each cell builds one archive, divides its phases between two hosts that work side by
side, has a 60-minute timeout, and runs independently with fail-fast disabled. The same
trigger also runs eight real-SSH VM jobs (`tests/run_vm_acceptance.sh`: the operator and
recovery scenarios of each topology on Ubuntu 24.04 and 26.04).
Failure artifacts retain only top-level `.log`, `.txt`,
and `.out` files for 14 days. Private files and directories are excluded, and
the runner still cleans up its containers, volumes, and private material.

The CI entry point requires a new log directory and one OS/mode pair:

```sh
ACCEPTANCE_LOG_DIR="$RUNNER_TEMP/deploy-acceptance-logs" \
  make deploy-container-acceptance-amd64 DEPLOY_ACCEPTANCE_UBUNTU=24.04 \
  DEPLOY_ACCEPTANCE_MODE=foreign-upgrade
```

The [acceptance fixture](../../tests/fixtures/deploy-acceptance/) supplies the archive
for every phase. Its checked-in module uses `v0.0.0` with a local replacement for
native tooling. `build_acceptance.py` uses the release packager to publish
this checkout into a private file proxy, copies the fixture through the deploy source
allowlist, and drops the replacement only in that copy. The copy requires the unique
candidate version and retains the original Git provenance; the archive digest binds
its rewritten source bytes. Workspaces remain beneath the repository's ignored
`.cache/deploy-acceptance/` directory, including after a failed Docker build.
Only the acceptance build container receives the read-only proxy mount and Go proxy
environment. Only the framework module bypasses the checksum database; public
modules still use `sum.golang.org`. The production builder rejects local
replacements and has no proxy configuration option.
On a native arm64 Docker host, the build step can run independently of host scenarios:

```sh
framework="$PWD"
build_info=$(mktemp -d)
python3 tools/deploy/tests/build_acceptance.py --architecture arm64 \
  --archive-file "$build_info/archive.txt"
archive=$(cat "$build_info/archive.txt")
tools/deploy/tests/run_acceptance.sh --ubuntu 24.04 --platform linux/arm64 \
  --archive "$archive" --framework-root "$framework" --fresh
```

The opt-in `--upgrade` phase tests the oldest published release at `minimum_host_generation`,
selected by `baseline_version` in `tests/run_ci_acceptance.sh`, independently of the fixture's
candidate framework. The CI entry point above resolves that tag and passes its
unmodified module-cache tools through `--tools-root`. The same candidate application
archive serves both baseline and candidate tools. When their bundle digests match,
the phase asserts an unchanged result and registry; otherwise it asserts replacement.
The foreign-service isolation checks run in either case.

On both hosts the runner bootstraps and deploys using the published bundle, upgrades through
the candidate's `tools-plan`/`tools-apply`, then deploys again. It proves the active
bundle matches the candidate and excludes removed files, role files and loaded
units have no `ExecStartPre`, roles are healthy, and the report is clean except
for the same container-only failed units tolerated by the host phase. The host,
role, backup, edge, and replacement-host recovery phases then run normally.
Omitting `--upgrade` runs those phases directly.

Phase diagnostics identify artisan calls visible in an exception traceback.
Only a failed `config:check` is re-invoked (read-only, ten-second limit); its stderr
sample is limited to 4 KiB/eight lines with only fixed diagnostic phrases exposed.
No failed migration, seed, restore, or other mutation is replayed.

See [container acceptance](../../docs/guides/deployment-acceptance.md#container-acceptance)
for retained phase logs and the remaining external-service acceptance requirements.

The opt-in upload profile lives in `lib/uploads.py` and
`server/templates/nginx-upload.conf`. Install it through reviewed `tools-plan`
and `tools-apply`. Bootstrap validates administrator-provisioned, independently
sized upload volumes, creates private service directories, and renders the
runtime values, service write paths, and HTTP/HTTPS upload locations together.
Existing profiles without `uploads` keep their proxy behavior. See
[large-upload ingress](../../docs/guides/deployment-uploads.md#large-upload-ingress).

### Feature deployments

Shared registry/profile/topology readers dispatch through the frozen feature
parsers. Provisioning and lifecycle calls use the integrated package, artifact and
network owners without changing app declarations.

Feature deployments use the topology-2, profile-3 and archive-2 contracts. Every placed copy of a custom
service (see [numbered copies](../../docs/guides/host-capabilities-copies.md)) receives typed
argv, a hardened unit, local probes, per-start configuration and protected bundle views. Wrappers (`wrapper`, `instances`)
and UDP listeners are refused with `unsupported_capability`. Topology-schema-1
applications keep their paths on supported hosts.

`feature_lifecycle.py` owns provision/deploy/restart/stop orchestration. Provision
passes declared package requirements to the reviewed package transaction. Deploy
verifies and publishes release artifacts before building frozen `Deployment`,
`UnitSpec` and `RuntimeResolution` records. Pending admission precedes stops,
migrations and selection. Validation starts run in dependency/readiness order with
one allowance per unit and a live operation executor. Immediately before public
opening, the entire enabled set must pass identity, probe and stability checks
together under the original shared deadline. The last start level is proved in that
same stability window instead of one of its own. Each opening step requires the same
processes to be ready, for a whole window again after a step that took longer than one,
and a last window with the public side open precedes the commit.
Boot opens with the same checks. Completion commits admission.
A failed transition remains pending for reconciliation; it never rolls back code
or credentials automatically.

Bootstrap also plans `libnginx-mod-stream`, the owned top-level stream include,
the persistent closed HTTP site and the pre-nginx boot coordinator. Public TCP
plans show the exact UFW before-file projections and bind installation to the
reviewed observation digest. An existing nginx configuration is digest-bound;
a fresh one must match the pristine conffile from the reviewed nginx-common
package. Reopening other instances after UFW adoption requires fresh health and
admission through their own restart. Unchanged selected instances instead validate
runtime exposure against their committed listener bindings without reloading UFW.
The shared pre-nginx coordinator skips the route directory when the instance reference record
names the current boot. Missing and prior-boot records use the closed initializer.
At boot the per-instance coordinator checks queued workload starts against systemd ordering,
prepares every copy and publishes closure before systemd admits the workloads. A reviewed
tools upgrade advances its verified bundle pin and reinstalls the per-instance boot
and opener units on ready selected feature instances. Both check the active nginx
unit. Restarting nginx leaves these per-instance units alone. Bootstrap checks the pinned bundle, fixed
runtime, coordinator files and edge ownership before network mutations.

Package default masks remain in place until an owned service takes responsibility.
Nginx receives its handoff after configuration validation. Redis releases
only the journal-owned `redis-server@.service` mask after its shared allocation is
durable, before preparing and starting `redis-server@foundry.service`. The stock
`redis-server.service` stays masked. PostgreSQL uses a concrete Foundry unit and
`pg_ctlcluster --skip-systemctl-redirect`, so its distro service/template stay
masked. Certbot's defaults also stay masked; Foundry's renewal timer invokes the
certbot executable directly. Hosts without journaled masks need no Redis handoff.

Each unit's privileged `ExecStartPost` verifies the selected executable and
invocation before transferring its admission receipt from the preparation helper
to the running MainPID. Workloads retain their service account and sandbox.
`ExecStart` reads only the prepared `dispatch.json`, whose fields name the unit, account,
directory, executable, arguments and environment. The account of a role with
`"account": "separate"` (`lib/role_accounts.py`) can read no launch record: the generation
record of its unit names the role's descriptor instead, and the root phases load
`launch.json` themselves. `runtime_v1.py` stays unchanged.
Reports use selected UnitSpecs and network resolution/closure records, so custom
artifact executables are not mistaken for a different application release.

HTTP allocation is a journaled runtime selection. Every role gets an immutable,
root-owned mode-0640 effective environment derived from current private values.
Units, console commands and runtime descriptors select that same resolution.
Environment hashes stay private. Automatic restart reuses the exact selected
resolution; it never reallocates a port. The boot coordinator proves closure and
starts the enabled selection in readiness order before requesting public opening.

Application code calls `deployment.LoadBindings()` once at assembly. Its result
is an immutable snapshot with typed `Executable`, `Endpoint`, `Bundle`,
`PublicListener`, `SharedDirectory` and `Copies` lookups by name; missing names
return `fault.Missing`. The explicit
`FOUNDRY_DEPLOY_RUNTIME_FILE` selects a schema-2 role descriptor containing the
frozen schema-1 `RoleBindings`. An invalid explicit descriptor is an error, never
an empty/default binding set. `deployment.Detect()` uses that same descriptor.
Console calls made by the deploy tool use the HTTP descriptor without
`shared_directories` and without the copies' `secret_file` paths; they hold no
shared-directory grants. Commands typed
in `ACTION=shell` receive no deployment bindings. The HTTP unit
continues to receive its full descriptor. Application assembly must treat
`fault.Missing` as no grant and use shared files only in granted roles.
The app-facing declarations and loader are independent of tool hardening.

A feature instance accepts `activate`, `rollback`, `restart`, `stop`, `config-set`,
`down` and `up` (`check_operation` in `lib/feature_lifecycle.py`); `down` and `up` apply
each role's `maintenance` policy. It refuses these operations with `capability_unavailable`
and a message naming the operation (`UNSUPPORTED` in `lib/feature_lifecycle.py`):

- Key rotation (`keys-rotate`; `release.py` `keys_rotate` for a profile-3 instance).
- Host capacity changes (`capacity-plan`, `capacity-apply`) on a host with a feature
  instance, and any action outside the feature host's supported set, including
  `dns-token-rotate` (`upgrades.py` host-capability check).
- Reprovisioning a selected feature instance when its profile, package requirements
  or owned network/boot files have changed (`provision.py`); unchanged bootstrap
  remains inspectable.
- Reconciliation of an interrupted replacement-host recovery: `ACTION=reconcile` releases
  every other operation that failed or was interrupted (`operations.py` `reconcile`;
  `operation_reconcile_unavailable` otherwise), and until then each request that meets
  the unresolved operation refuses (`feature_lifecycle.py` `request_operation`).
- Helper-bundle pruning: automatic retention returns the `helper_bundles_retained`
  notice and retains every bundle and upgrade journal (`upgrades.py` `prune_tools`),
  and a direct pruning run refuses (`_prune_bundles`). Each
  start removes the receipts, pins and views of earlier starts of its unit whose
  executors are proven gone; a bound held by entries that cannot be proven gone refuses
  the start. New reviews and operation requests can remove
  the instance's operation journals, cleanup owners, trails, staging and operation pins
  older than the newest 50 finished operations (`admission.py` `compact_history`, called
  from `feature_lifecycle.py` `compact_history`).
- A service bundle whose consuming roles lack matching package-version evidence, and
  activation that would install newly required packages (`feature_lifecycle.py`).

A fresh successful feature deploy can remove up to four old release directories.
Selection history survives retention.
See [feature release retention](../../docs/guides/deployment-releases.md#feature-release-retention).

Public opening requires all three adapters in `listeners.py`, reached through
`lib/feature_network.py`:

| Function | Handoff |
| --- | --- |
| `feature_allocate(host, entry, topology, profile, operation_id, *, retained=None)` | No effects; returns allocated endpoints and nginx projection SHA-256 |
| `feature_close(host, entry, transition, resolution, units, *, boot_proof=None, cleanup=False)` | Idempotently withdraws ingress, then returns observed, complete `ClosureEvidence` covering exact units and endpoints; `cleanup=True` says that nothing starts afterwards, and leaves out an endpoint that an old nginx worker can still reach; cleanup may first call it while units are still running, then again after proven exit |
| `feature_open(host, entry, resolution, evidence, *, deadline=None)` | Opens only the validated selection and returns `True` after verification |

No caller fabricates closure when that integration is missing. The fixed
`runtime-v1` entry point pins an invocation to an immutable tool bundle before
importing its helper. The operation executor runs independently of its SSH
observer. Its `ExecStopPost` uses that same invocation pin to run independent
cleanup even after executor death. Activation verifies the loaded cleanup owner
before effects. Without a durable success receipt matching committed admission,
the selected registry record and the operation journal, cleanup withdraws exposure,
stops every transition workload and proves exit and closure. Its durable unresolved
record blocks subsequent starts, including validation starts, until `ACTION=reconcile`
releases it. An ingress-only observation never counts as complete closure.

Artifact/release staging lives in `/opt/foundry/<instance>/operations/<operation>`
outside the release inventory. Verified completion removes only that operation's
staging. Unfinished operations keep their staging while they remain pinned. A finished operation keeps its records
while pinned or among the newest 50 finished operations. Reviews without a journal or cleanup owner keep the
newest 50 attributable trails and any pinned trail. Cleanup first moves the trail into an instance-owned removal directory, then removes its staging and the retired trail.
An operation's shared pin and trail follow the trail's instance identity. Cleanup leaves a pin without
a trail in place until reboot.

A cached review returns its saved plan before its own pass. Local operation retirement precedes the shared trail scan. Each bounded directory has up to 32 removal attempts under one 15-second deadline. It removes unreferenced private intents, saved launches and their effective environments.
Use a fresh operation UUID for each new operation. If the manager reports that the live receipt is unavailable, `ACTION=status` shows the current state and recent attempts. Request inputs must be outside cleanup-managed history.
Rollback review derives artifact paths and digests from the retained release declaration and verifies the
published trees. Status and root reports show both intent directories and runtime resolution use.
See [Start receipts and their cleanup](../../docs/guides/host-capabilities-troubleshooting.md#start-receipts-and-their-cleanup).
All feature tool bundles are retained.

The opt-in real-systemd scenario uses a newly built ordinary deploy-acceptance
archive. It adds an artifact-backed relay, a declared package and numbered copies,
and verifies the HTTP app reaches its services through the Go binding loader. It
runs `down` and `up`, which stop and start only the roles that maintenance stops,
then changes copy counts, removes old releases and runs cold boot transactions.
The relay declares a plain public TCP listener on port 8554. A separate dual-family
network namespace receives the fixture's HTTP readiness bytes through nginx stream;
this tests plain TCP forwarding, not RTSP protocol handling. Real UFW and nginx
observations verify closure before activation and after stop, and the host report
must list the listener. A plain stop/restart cycle must re-enable every placed copy,
restore readiness and public access, and record healthy before the final stop.
The acceptance image includes UFW, iptables and nftables;
bootstrap installs nginx and its stream module through the normal package owner.
Run:

```sh
python3 tools/deploy/tests/build_acceptance.py --architecture arm64 --archive-file /tmp/b24-archive-path
bash tools/deploy/tests/run_acceptance.sh --ubuntu 24.04 --platform linux/arm64 \
  --archive "$(cat /tmp/b24-archive-path)" --framework-root "$PWD" --fresh --feature-preview
```

Use matching `amd64`/`linux/amd64` arguments for that architecture. This is a
container-only acceptance scenario; ordinary Python tests never invoke it.

The integrated runner also executes `tests/acceptance_uploads.py` after edge
acceptance. It uses the acceptance fixture, rendered nginx and service sandbox,
150 seconds of silent storage publication, slow clients and dedicated quota
volumes.
Resource and live R2 certification are separate gates.
