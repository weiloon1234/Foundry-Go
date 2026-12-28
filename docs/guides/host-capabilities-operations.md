# Host capabilities: support, commands and operation

What a feature instance (topology schema 2, profile schema 3) supports and refuses, the server-action matrix, host preparation and the operating commands, and maintenance holds. Operators and application agents read it first.

<a id="recipe-preview"></a>
## Capabilities and limitations

Feature execution fails explicitly when an unsupported operation is requested.
Feature instances support
service-secret intake and delivery, configuration changes and holds, rollback to
feature or standard releases, release reactivation, maintenance down/up, backup
configuration and runs, replacement of the backup keys and recipients, restore drills and
replacement-host recovery. The
following are limitations; unsupported lifecycle operations return
`capability_unavailable`.

| Limitation | Consequence |
| --- | --- |
| Encryption key rotation | The dedicated `keys rotate` action is unsupported for feature instances. Generic edits cannot change the keyring contract. |
| Changed reprovisioning of a selected instance | Changes to its profile, package requirements or owned network/boot files refuse. Unchanged re-bootstrap is supported. |
| Newly required packages at activation | Bootstrap installs packages; deployment cannot silently add missing packages. |
| Role and copy scope | Only `restart`, `stop` and `logs` take a `ROLE`/`COPY` scope; dependency and maintenance checks still apply. |
| Automatic reconciliation of interrupted lifecycle operations | Unresolved cleanup blocks later starts until an [explicit `reconcile`](host-capabilities-troubleshooting.md#recover-from-a-failed-or-interrupted-operation) releases the instance. No action releases an interrupted replacement-host recovery. |
| Bundle ABI without package-version evidence | Bundle consumers must use package executables with one matching observed service package version. An artifact executable cannot supply this ABI proof. |
| Feature release, artifact and helper retention | A fresh successful deploy can remove up to four eligible release directories and up to eight eligible copied source-map keys. Artifacts, helper bundles and upgrade journals stay on the host. See [feature release retention](deployment-releases.md#feature-release-retention) and [start receipt cleanup](host-capabilities-troubleshooting.md#start-receipts-and-their-cleanup). |
| Host capacity changes involving features | `ACTION=capacity` is refused while a feature instance is on the server, also for a standard instance of that server. |

### Operator commands

`make bootstrap ACTION=inspect` reads the host through staged candidate tools,
including before its first registry exists. `ACTION=prepare` then reviews and
applies bootstrap. `make release` builds locally; `ACTION=deploy` reviews and
activates that archive.

“Supported” below means the feature owner handles the operation; ordinary identity,
plan, readiness and capability-generation checks still apply. On a fresh host,
instance operations require `ACTION=prepare` first; release-dependent operations
also require a selected deployment. Tool upgrades require an installed registry.
Recovery uses its separate empty replacement-host contract, not an existing live
instance. `hello` returns before the client capability gate.

| Server actions (local operator path) | Fresh host | Existing feature instance | Evidence in `tools/deploy/tests` |
| --- | --- | --- | --- |
| `hello`, `inspect` | Supported; no registry required | Supported, read-only | `test_operator_feature_path.py` |
| `bootstrap-plan`, `bootstrap-apply` | Supported | Unchanged preparation supported; changed selected declarations refuse | `test_operator_feature_path.py`, `test_feature_wiring.py` |
| `release-plan`, `activate` (`deploy`) | Prepare first | Supported, reviewed feature transition | `test_operator_feature_path.py`, `vm_acceptance.py` |
| `status`, `logs`, `report`, `sync`, `config-keys`, `migrate-status` | Prepare first (`report` can inspect an empty host directly) | Supported | `test_operator_feature_path.py`, `test_feature_wiring.py`, `vm_acceptance.py` |
| `rollback`, `restart`, `stop`, `down`, `up`, `config-set` | Prepare/deploy first | Supported, scoped lifecycle/configuration owners | `test_feature_wiring.py`, `test_feature_copies.py`, `test_feature_maintenance.py` |
| `backup-configure`, `backup-run`, `restore-drill` | Prepare first; backup/drill need a deployment/backup | Supported by feature backup/recovery owners | `test_feature_recovery.py`, `acceptance_feature_recovery.py` |
| `recover-plan`, `recover-apply` | Supported with recovery material | Replacement-host recovery only | `test_feature_recovery.py`, `acceptance_feature_recovery.py` |
| `tools-plan`, `tools-apply`, `upgrade-resume` | Prepare first | Supported by upgrade protocol | `test_feature_wiring.py` |
| `capacity-plan`, `capacity-apply` | Refused | No feature admission transition for resizing; retain allocation, inspect `status` | `test_operator_feature_path.py` |
| `nginx-connections-plan`, `nginx-connections-apply` | Prepare first | Supported; [changes the main nginx configuration](deployment-host-services.md#connections-that-nginx-accepts) and no instance | `test_nginx_connections.py`, `acceptance_nginx.py` |
| `keys-rotate` | Refused | No feature keyring transition; retain keyring, use `config` for service secrets only | `test_operator_feature_path.py` |
| `backup-keys-rotate`, `backup-recipients-rotate` | Prepare first | Supported; each one [writes a fresh recovery archive](deployment-credentials.md#credential-replacement). The first replaces the access keys for all instances of the host | `test_operator_feature_path.py`, `test_feature_recovery.py` |
| `dns-token-rotate` | Refused | No coordinated managed-record credential rotation; inspect DNS evidence in `status`. Run on a standard instance in the same zone, it replaces the shared token for feature instances too | `test_operator_feature_path.py` |
| `reconcile` | Refused: no operation to release | [An operation that failed or was interrupted in any phase](host-capabilities-troubleshooting.md#recover-from-a-failed-or-interrupted-operation); completes its cleanup and selection and starts nothing. The instance ends `stopped`, `degraded` after a partial operation, or as it was when nothing had stopped | `test_feature_reconcile.py`, `test_feature_cleanup.py`, `test_feature_copies.py`, `test_operator_feature_path.py`, `vm_acceptance.py` |

Deliberate refusals return `capability_unavailable` before mutation. The exhaustive
server-action regression checks both fresh and registered feature gates; the VM
operator acceptance (`vm_acceptance.py`, amd64 only) runs bootstrap
inspect/prepare, reviewed deployment, status, logs, report and existing-host
inspect through the real CLI and installed launcher. The direct-request
acceptance phases are separate.

## Secrets, review, rollback and configuration rules

Service secrets use the existing private configuration intake. Declare names in
`secrets` and map service `_FILE` variables through `secret_files`; explicit
`secret_file` arguments and per-start configuration references also receive paths.
The [secret template mode](host-capabilities-service-files.md#secret-configuration-templates) can place their values
inside private prepared files.
Supply `FOUNDRY_SERVICE_SECRET__<UPPERCASE_NAME>` keys through hidden input or
`FOUNDRY_SECRET_CONFIG_FILE`. Hyphens in names become underscores. SSH sends values
on stdin. Unknown names, namespace collisions and simultaneous value/`_FILE`
forms are rejected. Files are root-owned, mode 0640, with the instance group.

Deploy stages the archive and obtains a `release-plan` before confirmation. Newly
required secrets are collected and snapshotted privately during review, before
any service stops. The plan binds an operation UUID, archive and deployment,
current configuration revision, allocations, enablement and host/network
observations; changed inputs invalidate it. Public plans expose opaque intent IDs
and redacted key names, never values or their hashes.

`ACTION=config` rotates service secrets through a configuration revision and the
existing private backup owner. It restarts affected enabled, running services and
any consumers whose endpoint bindings change. Unchanged services retain their
processes and exposure; deliberately stopped services stay stopped. An interrupted
publication remains pending for reconciliation. Do not infer that old credentials
were restored from an unsuccessful operation.

Rollback and reactivation validate the target release against **current** private
configuration and the complete current keyring before withdrawing ingress. They
never restore a historical secret snapshot, migrate backwards or run seeders.
Fresh runtime allocations keep old nginx references away from the target code.
Surviving roles retain actual systemd enablement. Removed roles retain enablement
evidence for later rollback; without that evidence they remain disabled, along
with dependent roles, and the plan reports the resulting selection.

Every newly activated release retains its complete validated topology and profile
under the release state owner, keyed by archive digest and topology digest.
Rollback requires that target-owned record and verifies its digests. A retained
release without a persisted declaration refuses with `rollback_declaration_missing`:
“Deploy a current release instead.” Neither caller-supplied topology nor the
current release can reconstruct it. Missing or mismatched declarations refuse
before stopping services.

Feature rollback can review any retained target with its recorded declaration and published artifact
trees, including after its last launch record has been cleaned. Review verifies each tree against
the target's member inventory. If review returns `rollback_artifacts_required`, upload the
original archive to recreate an absent tree. If a member could not be read, check access and
retry. An administrator must restore a publication that failed content verification.

Application configuration changes use the application's `config:inspect` and
`config:check`, including private file aliases, storage validation and Redis grant
reconciliation, and the [start check](deployment-releases.md#start-check) of the roles
that they restart. A known published revision whose startup fails is `failed_applied`.
After independent cleanup proves closure, a corrective revision or a reviewed
deploy or rollback can proceed; ordinary starts remain held meanwhile. Unknown publication or cleanup outcomes
still require reconciliation. Rollback to a standard release uses its schema-1 runtime
descriptor and current credentials while retaining sticky feature admission.
Service secrets remain private for later roll-forward.

Current tools keep feature workload units enabled after startup and read systemd
enablement for committed admission, restart selection, and reporting. Systemd
starts enabled units at boot with the declared `After=` ordering. The exposure
coordinator verifies the enabled, unheld set before opening traffic. A declared
`requires` dependency does not add systemd `Wants=` or `Requires=` links that could
start a disabled unit.

The per-instance boot coordinator wants nginx and waits for it to become active.
Under the admission lock it checks every copy and backend in the previous and
selected inventories. A live process or helper, an occupied backend or an
unreadable liveness observation prevents withdrawal. At host boot, an enabled
copy can have an inactive, process-free start job waiting behind the executing
coordinator. Boot verifies the exact manager jobs and their loaded ordering,
including enabled maintenance-held copies. This proof assumes normal systemd ordering
because the manager does not expose a root caller's `ignore-dependencies` override,
and the exclusive admission lock still serializes Foundry admissions. Systemd evaluates their hold
markers after the coordinator finishes. An unexpected start of a disabled copy
refuses boot. Workload admission and the opener enforce their normal operation
and selection checks after closure.

Once the instance is quiescent, the coordinator invalidates the old boot closure,
withdraws ingress and prepares every copy's paths. It checks the jobs again during
closure and just before publishing the new admission record. If a job changes or
preparation fails, workloads cannot use the old record. The opener requires the
coordinator, runs after the workloads and checks nginx and readiness before opening.
Restarting nginx leaves the per-instance coordinator and opener alone. The shared
pre-nginx prerequisite leaves the entire instance route directory untouched when
its reference record names the current boot. This also preserves staging residue
and invalid route files. With a missing or prior-boot record it initializes closed.
An opening that nginx rejects restores the route files it replaced when its
rollback writes succeed. A failed restore, or an opener process killed between
writing a route and validating it, can leave a file nginx rejects; route files
live under `/run`, so a reboot clears them.

Selective secret rotations preserve unchanged
units and their exposure. Boot coordinators validate their per-role generation and
load the current whole-instance selection. During a pending transition, retention
allows only the exact existing live workload to continue. A replacement invocation
needs a validation permit covering its unit and addresses; retaining an earlier
launch origin does not grant permission to start.

## Unsupported declarations

| Unsupported declaration | Result |
| --- | --- |
| Supervising wrappers (`wrapper`, `instances`) | `unsupported_capability` |
| Outbound PROXY v2 and inbound PROXY to nginx | Unsupported; outbound v1 is supported (v2 refuses with `unsupported_capability`) |
| UDP listeners | `unsupported_capability` |
| Artifact formats other than `file` and `tar.gz` | `unsupported_capability` |

These declaration failures use schema/capability validation errors rather than
silently dropping fields. In particular, plain TCP **is** supported: declare
`tls: "none"` explicitly and acknowledge application authentication.

<a id="recipe-host"></a>
## Host preparation and operations

Use the application's pinned framework tool and the thin Make targets from the
[deployment invocation guide](deployment.md#recipe-deploy). Feature topology
requires a host and client at the protocol floor, including for config trees.
Use a Foundry-Go pin containing the required tool generation and the host's
existing profile to review and apply the forward-only tool upgrade. A fresh host
gets the pinned tools during bootstrap.

```sh
ENVIRONMENT=production ACTION=tools-plan make deploy
ENVIRONMENT=production ACTION=tools-apply PLAN_TOKEN='<reviewed-token>' OPERATION='<stable-uuid-v4>' make deploy
```

Keep the operation UUID for a tool-upgrade resume. Review the plan; the apply
command asks for confirmation. Tool generation is independent of the framework's
semantic version: verify that the selected bundle meets the required generation;
a version label alone does not establish support.

Same-generation bundle updates are supported. Installed runtime bytes must match
the selected bundle exactly. Existing invocation pins and cleanup remain valid.

Every tools upgrade also advances an installed network-boot coordinator to the
candidate bundle. Its pin change is recorded in the upgrade journal, atomically
published, reloaded and checked against systemd's loaded command before tools
selection. Resume repeats the reload and verification even if the file already
has the new pin. Application registry writes refuse a stale coordinator. Tools-upgrade intent writes may
precede the advance only while application state remains unchanged.

On hosts with selected feature instances, run `tools-plan` and `tools-apply`
with the updated tools. Apply rewrites the workload units, coordinator and opener
of ready instances and reloads systemd. A later activation also rewrites the
units using the selected tools. The updated boot behavior takes effect once the
host selects the bundle and loads its unit definitions. A helper already
dispatched continues with its invocation pin.

Before bootstrap, [prepare the new server](deployment.md#prepare-a-new-server)
and have the [bootstrap secret inputs](deployment-credentials.md#bootstrap-prompts-and-secrets)
ready, including the certificate's DNS token. The host generates the PostgreSQL
and Redis passwords. Bootstrap plans the nginx stream module and declared
packages. Review any firewall or ownership refusal before applying the plan.

<a id="runtime-listener-rules"></a>
Do **not** add a persistent `ufw allow 8554/tcp` rule: Foundry owns the listener's
source-filtered runtime opening. It validates live and persistent rules, keeps
persistent feature exposure closed, and opens only after admission and health.
A UFW reload withdraws runtime exposure; use a healthy whole-instance restart to
re-establish it. Boot reconciliation also starts the admitted selection and proves
health before reopening. Unresolved cleanup keeps starts closed.

With the declarations and real artifact values in place:

```sh
ENVIRONMENT=production ACTION=prepare make bootstrap
ENVIRONMENT=production ACTION=deploy RELEASE=build make deploy
ENVIRONMENT=production ACTION=report make deploy
ENVIRONMENT=production ACTION=logs ROLE=relay LINES=200 make deploy
ENVIRONMENT=production ACTION=logs ROLE=relay FOLLOW=yes make deploy
ENVIRONMENT=production ACTION=restart make deploy
ENVIRONMENT=production ACTION=stop make deploy
```

Bootstrap runs `bootstrap-plan`, presents findings and confirmation, then runs
`bootstrap-apply`. It installs declared packages and reserves closed exposure.
Deployment builds/downloads/verifies artifact payloads, prepares the instance,
starts enabled roles in dependency order and opens ingress last. A later
deploy or rollback starts an enabled role that is failed or restarting. It does
not start one that an operator stopped (inactive), or the roles that require it. The public port
must be closed before first activation and after stop. Plain restart re-enables every
declared role and placed copy, including after stop, and resumes the selected
instance through admission and readiness in dependency order. It starts the selected
release with its recorded settings on new private ports, and writes its service files
again. Maintenance holds
still prevent held copies from starting; use `up` to lift them. Named restarts
retain their selected scope and refuse held copies. Report lists the listener under its instance with
exposure and DNS observations. Read status after a lost SSH connection; a lost
reply does not establish whether the operation completed.

An operation that starts roles again first checks what their start needs. It is refused
while everything still runs when one of these does not hold:

- What a starting role uses from the release is unchanged since the deploy: its program and
  the programs that it binds (`service_executable`), its mounted files (`service_bundle`)
  and its configuration files (`service_config_source`). `ACTION=config` checks every file
  of the release (`release_conflict`). Restore the file that the refusal names, or deploy
  a release that contains another version of it.
- The program of a role that keeps running is still the one on record (`service_executable`).
  After an upgrade of the package that contains it, run a plain `ACTION=restart`: it records
  and starts the installed version. Until then an operation that would keep this role
  running, such as a restart of another role, is refused, and after a reboot the instance
  stays closed.
- No service of the instance has a systemd override, such as one from `systemctl edit`
  (`provision_conflict`).
- Each shared directory still has its owner and mode (`shared_directory_owner`). A deploy
  or rollback to another release discards the directories, so there only the owner counts.

An override, a changed mounted file and such a shared directory refuse every operation that
writes the service files again, so also `down` and the restart or stop of another role. A
plain `ACTION=stop` checks none of this.

## Maintenance holds and shared application state

While the shared record is confirmed down, HTTP readiness checks accept the
framework's 503 maintenance response as `status: "maintenance"`. Process identity,
listener ownership and stability checks still apply. Continuing custom roles
keep their declared probes; held roles are not probed. An unavailable shared
record or a different HTTP failure does not establish maintenance readiness.
`up` lifts the shared pause before requiring normal HTTP readiness.

Use deploy `down` for immediate fencing of supervised service listeners. Direct
`artisan down` and maintenance changes from another host only update the shared
application record. The next privileged instance action reconciles that record
through the owned lifecycle operation. If that is refused before anything changes, for
example because a program changed on disk or the last restart of a role failed, the
requested action still runs and the next one tries again. While a role runs that the
pause should stop, or roles run and an enabled one is still held, `ACTION=status` names
the cause as `maintenance_not_followed`. A host report identifies stopped-policy services
that are still admitting while the shared record is down.

Restore drills, backups, logs, configuration-key inspection, release planning and
stop may reconcile toward down or do nothing; they never restore held workloads
or open their listeners as a reconciliation side effect. After an external
`artisan up`, use deploy `up` or `status` to restore those copies separately.

Each copy has its own root-owned persistent hold marker beneath the instance
control directory. A hold preserves systemd enablement. `up` releases every
hold and restores only copies that remain enabled and declared (it does not start
a copy that was not running before `down`, unless that copy was added or enabled
during maintenance); stopping one copy during maintenance keeps that
copy disabled after `up`, without changing its siblings.

Held copies are reported separately from failed or unexpectedly inactive services.
HTTP uses its maintenance liveness contract while paused. Deploy, configuration,
restart and boot retain persistent holds; an unavailable shared store never clears
them. `up` removes markers only under pending admission after closure is proven.
If readiness then fails, the operation reports failure and closes the affected
services; it does not claim the application pause was restored. After cleanup
proves closure, an explicit `up` can retry the held selection.

Release and rollback plans expect public exposure only for enabled copies without
active holds. A copy that is not running and has no published route is expected
to be closed.
Changing a held role to `maintenance: "continue"` restores it if it
was running before maintenance and remains enabled; the transition must pass its
readiness checks. Failed startup reinstates the hold through independent cleanup.
If the shared store cannot be observed, a declaration change cannot remove an
existing marker. A later successful observation reconciles the policy. A deliberate
disable still prevents restoration.
