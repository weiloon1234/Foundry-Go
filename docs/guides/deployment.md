# Deployment operator contract

Foundry-Go owns the Python deployment tooling under `tools/deploy`. Applications
own their identity, profiles, topology, and nonsecret application configuration.
The bundle implements layout v2, dedicated shared services, role lifecycle,
Cloudflare certificates, and off-host recovery. Container acceptance is a
release requirement; unit tests do not establish live package or provider behavior.

This guide covers a standard instance: topology schema 1 and an ordinary
application. An instance with custom services or declared host capabilities
(topology schema 2 and profile schema 3, which the tools register as a feature
instance) follows the [host capabilities guide](host-capabilities.md) for its
maintenance, rollback, configuration, backup and recovery operations, and for the
operations a feature instance refuses. Bootstrap, tools upgrades, SSH, credentials,
project identity and certificates below apply to both.

<a id="agent-entry"></a>
## Agent entry

- [Declare host capabilities](host-capabilities.md#recipe-declarations)
- [Invoke pinned deployment tools](#recipe-deploy)
- [Probe release storage](#recipe-storage-probe)
- [Prepare readiness](production-operations.md#recipe-startup-readiness)

## Validate declarations offline

Run the deploy target with `ACTION=validate` to check every profile in
`deploy/environments`:

```sh
ACTION=validate make deploy
```

To check one profile, use the `ENVIRONMENT` selector:

```sh
ENVIRONMENT=production ACTION=validate make deploy
```

Sibling profiles are always checked for valid identities and duplicate instance
UUIDs, as they are for release and deploy. Selection limits detailed results to
the named profile. Without `ACTION`, select `validate` from the action menu before
the tool opens local settings or connects to a host.

For CI, request the versioned JSON result and retain the command's exit status:

```sh
ACTION=validate FORMAT=json make deploy > deploy-validation.json
# Equivalent direct invocation:
go tool foundry deploy deploy --action validate --format json
```

The Makefile recipe below and `Makefile.example` suppress recipe echo with `@`.
For an older unsilenced application Makefile, use `make -s deploy` in CI.

Install Python 3.11 or later and cache the application's pinned Go toolchain and
Foundry-Go module before running CI without network access. Validation uses no
SSH, Docker, downloads, secret input files, or host state. It does not create or
read `.deploy` settings. Explicit validation does not prompt.

The action checks project identity, topology, selected profiles, placement and
copy counts, public listeners including PROXY and managed DNS fields, upload
routes, shared directories, and release artifact and bundle declarations.
Topology checks include maintenance dependencies: a continuing role cannot require
or bind an endpoint of a stopped role, and HTTP must remain running. Invalid graphs
report `maintenance_graph`. Bootstrap planning checks new or changed topologies
before host inspection. An unchanged registered topology can resume bootstrap even
if the tools that registered it accepted an invalid graph; release planning still rejects that
graph before activation.
It parses `config/deploy.toml` and renders declared service configuration through
the runtime renderer with synthetic secret and binding values. Artifact checks
cover declarations, not payload existence, downloads, builds, checksums, or ABI
compatibility with an installed service. Runtime secret contents, application
configuration semantics, and live host/provider readiness still require release
and deployment checks.

For each selected profile, validation checks `deploy/<environment>-bindings.json`
when present, including rehearsal profile and network restrictions and storage
disk bindings. For another in-application binding file, use
`--environment acceptance-lab --bindings deploy/lab.json` with the direct command.
This checks declarations without requiring private file permissions or preparing
test credentials. Container storage certification remains a rehearsal check.
Binding files must use public source paths. Private paths, symbolic links, hard
links, and non-regular files are refused before their contents are read.
Directory components are opened without following links, so concurrent parent
replacement cannot redirect a read. These declaration-only privacy rules do not
change release source selection, including application packages named `secrets`.

Exit status is 0 when every check passes and 1 for invalid declarations. Text is
the default. `FORMAT=json` or `--format json` returns schema 1 with `action`, `ok`,
`minimum_generation`, and `checks`. Each check contains `kind`, an application-relative
`path`, nullable `profile` and `role`, `status` (`passed`, `failed`, or `skipped`),
nullable `minimum_generation`, and `errors` containing `code` and `detail`.
Existing validators retain their error codes. A skipped dependent check reports
`validation_dependency`. The overall generation is the maximum required by the
selected profiles, or `null` when invalid declarations prevent its calculation.
The result contains no rendered configuration or secret values.

<a id="recipe-deploy"></a>
## Invocation

`go tool foundry deploy` runs the Python tool from the application's pinned
Foundry-Go module and refuses a known tool/framework version mismatch. It passes
`--dir`, which defaults to the current directory, to the Python tool as the
application directory. An application Makefile can contain these thin targets:

```makefile
.PHONY: bootstrap deploy release
bootstrap deploy release:
	@GOWORK=off go tool foundry deploy --dir "$(CURDIR)" "$@"
```

The operator's machine needs Python 3.11 or later. Deployment rules stay in the
Python tool. The application directory must contain `go.mod`. Framework tools
remain in the selected module, and local state remains in the application directory.

| Command or action | Purpose |
| --- | --- |
| `make bootstrap` | Select or create an environment, then inspect or plan preparation |
| `ACTION=inspect make bootstrap` | Inspect public identity and host state |
| `ACTION=recover make bootstrap` | Recover an existing instance onto an empty replacement server |
| `make release` | Build a local release archive |
| `ENVIRONMENT=production ACTION=status make deploy` | Read the selected instance status |
| `ACTION=down make deploy` | Put the selected instance into maintenance mode |
| `ACTION=up make deploy` | Leave maintenance mode and verify readiness |
| `ACTION=shell make deploy` | Open an interactive server shell in the current release |
| `ACTION=logs ROLE=http LINES=500 make deploy` | Read the selected role's recent journal entries |
| `ACTION=logs ROLE=worker FOLLOW=yes make deploy` | Stream the selected role's journal until Ctrl-C |
| `ACTION=migrate-status make deploy` | Read migration status or a bounded failure diagnosis for the selected instance |
| `ACTION=deploy make deploy` | Select or build a release, then request activation |
| `ACTION=config make deploy` | Submit up to 16 related configuration values together |
| `ACTION=report make deploy` | Read the public host report without sudo |
| `ACTION=sync make deploy` | Show the local profile and topology diff against the registry |
| `ACTION=capacity make deploy` | Review and apply RAM-based PostgreSQL and Redis sizing |
| `ACTION=tools-plan make deploy` | Stage the selected framework bundle and inspect an upgrade plan |
| `ACTION=tools-apply make deploy` | Apply the reviewed tool plan with `PLAN_TOKEN` and `OPERATION` |
| `ACTION=upgrade-resume make deploy` | Resume that same tool operation after interruption |
| `ACTION=backup-configure make deploy` | Reconcile the persisted backup binding and schedules |
| `ACTION=backup-run BACKUP_KIND=full make deploy` | Complete a database and encrypted key/config backup |
| `ACTION=restore-drill BACKUP_ID=<UUID> make deploy` | Restore an isolated PostgreSQL recovery target |

`ENVIRONMENT` selects an existing profile. `RELEASE` selects an exact retained
release version, or `build`. Interactive operations request confirmation after
showing their plan. `CONFIRM=yes` supplies that confirmation in automation.
Tool upgrades require the reviewed `PLAN_TOKEN` and a stable UUIDv4 in `OPERATION`.
An interrupted `make bootstrap` has already registered its tool bundle on the host.
To resume it with a newer Foundry-Go pin, run `tools-plan` and `tools-apply` first.
Otherwise the bootstrap plan stops with `host_upgrade_required`.

Put a deployed instance into maintenance mode and resume it with:

```sh
ENVIRONMENT=production ACTION=down CONFIRM=yes make deploy
ENVIRONMENT=production ACTION=up CONFIRM=yes make deploy
```

Both actions show status and require confirmation. The active application must be
built on Foundry-Go v0.22.0 or later, register `application.MaintenanceCommands()`
in its CLI registry, and configure a shared non-null `maintenance.store`.
The commands publish to that store, so other applications sharing the same
maintenance namespace also pause or resume. The tools read the live shared
record through `maintenance:status`, including changes made directly with artisan.
A release without `maintenance:status` is treated as serving.

`down` accepts these optional environment variables; `up` rejects all of them
when set, including empty values:

| Parameter | Meaning |
| --- | --- |
| `MESSAGE` | Public UTF-8 message, at most 512 bytes, without control characters |
| `RETRY` | Whole Retry-After seconds from 0 through 86400 |
| `ALLOW` | Comma-separated IP addresses or CIDRs, at most 64 entries |
| `EXCEPT` | Comma-separated `[METHOD ]/path[/*]` rules, at most 64 entries; methods are uppercase |
| `BYPASS=yes` | Generate a bypass secret; other non-empty values are rejected |

For example:

```sh
ENVIRONMENT=production ACTION=down MESSAGE="Upgrading, back soon" RETRY=60 \
  ALLOW="203.0.113.0/24" EXCEPT="POST /hooks/*" BYPASS=yes CONFIRM=yes make deploy
```

`BYPASS=yes` prints `bypass_path` once, in the JSON response to this action.
Keep that path private: visiting it grants the maintenance bypass cookie. The
path is never saved in server state, operation receipts, local `.deploy` files,
logs, journals, or error messages. It cannot be retrieved from `status` or `report`.

While the live probe reports maintenance, deploy, restart, configuration restarts,
reconciliation and rollback verify `/health/live` instead of `/health/ready`.
They still verify listener PID, executable identity, stability and background
roles. Readiness remains false while paused because it describes admission of new
work. `up` clears the shared pause and verifies normal readiness; a readiness
failure reports `readiness_failed` and leaves maintenance off without rolling back.
Inspect `ACTION=logs ROLE=http` in that case.

`status` and root `report` show the live `maintenance: {"down":true,"since":"<UTC timestamp>"}`
or `maintenance: {"down":false}`. The `since` field is absent when the store has no
timestamp. An unsupported status command produces `maintenance: null`.
A root report labels HTTP readiness as `maintenance` while the probe reports down,
without treating the expected not-ready response as a problem. Other service
failures remain problems. Non-root reports leave `maintenance` null and do not
probe. When readiness is false, they add `maintenance_probe_unavailable` with an
instruction to run the report as root to distinguish maintenance from an outage.

`ACTION=restart` and `ACTION=stop` accept `ROLE=http`, `ROLE=worker`, or
`ROLE=scheduler` when that role is declared in the instance topology. Without
`ROLE`, both actions operate on all declared roles. An explicitly empty `ROLE=`
is an error. Confirmation names the selected role. A named action leaves the
other roles unchanged. Pending background recovery must first complete through
a plain restart. Restart waits for the selected role within the existing
90-second readiness budget; background roles do not require HTTP readiness.
Named actions record `degraded`, since they do not establish whole-instance
health; naming the only role a topology declares acts as the plain action. Reports
show inactive roles and raise `role_inactive` and `instance_degraded` as applicable;
a deliberately `stopped` instance raises neither. A plain restart or deploy starts and verifies
every declared role, including when deploying the same release again.

Unit enablement is the single source of truth for which roles should run.
A named `ACTION=stop` disables and stops its unit. Plain `ACTION=stop` disables
and stops every declared role. Stops therefore survive a reboot, and bootstrap
reruns preserve enablement. After upgrading the tools on a stopped instance,
run `ACTION=stop` again. The report raises `stopped_role_enabled` when an inactive
role on a stopped or degraded instance is still enabled and would start on reboot.
On a degraded instance, use `ACTION=stop ROLE=<role>` for that inactive role
to preserve the roles that are running.

Rollback requires the target release's persisted declaration. A retained release
without it refuses with `rollback_declaration_missing` before stopping services;
deploy a current release instead. Rollback cannot reconstruct a declaration from
a supplied topology or the current release.

Config changes, encryption key rotation, and rollback preserve enablement. They
apply their change and restart only enabled roles, including during failure
recovery. With no enabled roles, they start nothing and retain `stopped`. With
only some roles enabled, they check those roles and retain `degraded`. They only
record full health after every declared role is enabled and ready. Their internal
stops never disable units, so interruption cannot silently change reboot behavior.
A web-only instance does not prepare or validate a disabled worker's connection.

A named restart enables and verifies only its selected role. Plain restart and
deploy are the deliberate ways to start everything. Plain restart enables every
role; deploy enables every role after readiness succeeds. Failed deploy recovery
starts only the roles enabled before deployment, preserving disabled backgrounds
for later configuration changes or rollback. If final enablement or completion
fails after a deploy starts enabling previously disabled roles, the deploy stays
pending for reconciliation. It does not disable units or automatically restore
the old release.

Attempts record their selected role or enabled role set. Reconcile and failure
recovery honor that selection. Deploy reconciliation starts and enables all roles
only when the attempt reached the switch or health phase and its target release
is active. Otherwise it restores the recorded role set without enabling units.
A failed restart reconciliation records a terminal failure, allowing another
restart, stop, or deploy. Attempts recorded without a role selection act on
all roles. Replaying a completed rollback or key rotation with the same
operation ID returns its recorded result without starting disabled roles.

The local tooling uses Python 3.11 or later, Git, Bash, OpenSSH, and Docker with
Buildx for release builds. The inherited builder resolves Go from the app's
`go.mod` and Node from `web/package.json`. It builds `cmd/artisan`, packages
`config/deploy.toml`, and includes public assets and private source maps when
present. Existing `client` and `web` packages use their declared build scripts.
The module's build tools are mounted read-only separately from the app source.
No compiler runs on the server.

`DEPLOY_BUILDER_ARCHITECTURE` selects the builder's Linux userland:

- `native` (default) uses the Docker **server** architecture.
- `target` uses the environment profile's `architecture`.
- `amd64` or `arm64` selects that architecture explicitly.

Every image build and builder run passes `--platform linux/<architecture>`;
`DOCKER_DEFAULT_PLATFORM` does not select the builder. The target Go architecture
still comes from the profile. Builder fingerprints, image tags, BuildKit names,
containers and cache volumes are scoped by builder architecture. The local
`.deploy/builds/<operation>.json` records `builder_architecture`; the host release
manifest retains its existing contract and target `architecture`.
When the builder differs from the Docker server, a preflight runs the pinned
Ubuntu base and checks `dpkg --print-architecture`. A failure refuses the build
with instructions to enable Rosetta/binfmt or use a native builder.

Emulated target builders are supported for release builds when the Docker engine
can run `linux/<architecture>`, as checked by that preflight. They are slower than
native builders. On an Apple-silicon Mac with Docker Desktop's Rosetta, the
deploy-acceptance fixture release took 511 seconds with an emulated amd64 builder.
A native arm64 build of the same input took 111 seconds, including building its
builder image. Both started with an empty Go build cache. Expect roughly five times
the native build time. Acceptance and rehearsal host runs still require native
platforms; this support applies to compiling and packaging releases.

Caches are named `foundry-cache-<project-id>-<architecture>`. A volume without the
architecture suffix is never touched by the tool; after confirming no builder uses it,
an operator can remove it with `docker volume rm foundry-cache-<project-id>`.

The release builder pins Ubuntu, Go, and Node images by multi-architecture index
digest in `tools/deploy/docker/build-inputs.json`. To add a Go version or Node
major, add its reviewed digest there before building. Apt packages float within
noble: `ports.ubuntu.com` has no snapshot service, so arm64 silently ignores
`apt-get update --snapshot`. The manifest's `build_inputs` records the image
digests, Go, Node, npm, and C compiler versions, and a hash of the sorted package
inventory. Archive headers use the source commit's committer time, or zero for a
non-production build without a commit, and gzip headers omit the filename and
use time zero. Packaging the same stage with the same inputs produces identical
archive bytes. The release ID remains an input because the app embeds it.
Byte-identical compiler output across machines is not claimed.

Except for `ACTION=shell` and `ACTION=logs FOLLOW=yes`, SSH requires noninteractive authentication. All actions
require an established host key. `make
bootstrap` of a profile not yet bound to a server, and recovery to a replacement
address, record an unknown host key on first contact (OpenSSH `accept-new`), which trusts whatever answers at that address. To verify
it instead, add the key to `known_hosts` first. A changed key is always refused, and
every other operation requires the recorded key. The private
key path saved for a host in `.deploy/settings.json` is enough: the tool offers only
that key and, on macOS, unlocks it from Keychain, so no SSH config entry is needed.
A key whose passphrase isn't in Keychain must be loaded into an SSH agent. Personal
aliases must resolve to the hostname and port in the committed profile. Host
mutations require root or passwordless `sudo -n`. Private configuration values
travel through stdin, never command-line arguments.

### Journal logs

`ACTION=logs` reads the last 100 journal entries. `ROLE` selects a role declared in
`deploy/topology.json`; it defaults to `http` and is prompted for in a terminal.
`LINES` accepts an integer from 1 to 2000, inclusive, for snapshots and follow mode.

```sh
ENVIRONMENT=production ACTION=logs ROLE=http LINES=500 make deploy
ENVIRONMENT=production ACTION=logs ROLE=worker LINES=200 FOLLOW=yes make deploy
```

Snapshots return JSON without a terminal and print the journal text in a terminal.
The server rejects snapshots whose encoded JSON, including its trailing newline,
exceeds 4 MiB. Large individual entries can reach this limit even within the
2,000-entry maximum. Reduce `LINES` or use `FOLLOW=yes` if the snapshot is too large.

`FOLLOW=yes` streams directly over SSH using your saved target and key, strict
host-key checking, and root or passwordless `sudo -n`. It allows interactive SSH
authentication without requesting a remote terminal, so output can also be piped.
Ctrl-C ends the stream quietly. SSH connection
failures still report an error. Follow mode makes no server JSON request and
needs no `CONFIRM`.

`FOLLOW` accepts only `yes` when supplied. Other actions reject both `LINES` and
`FOLLOW`, including empty values.

### Migration status

`ACTION=migrate-status` runs the current release's `artisan migrate:status --database primary`
as the instance user with a fixed 90-second timeout, independent of the host report
budget. It does not change any release, state, journal attempt, lock, or service; on
feature instances it writes the same idempotent console binding descriptor that the
report's probe writes. It requires root or passwordless `sudo -n`, needs no `CONFIRM`,
and rejects `ROLE`, `COPY`, `LINES`, and `FOLLOW`.

```sh
ENVIRONMENT=production ACTION=migrate-status make deploy
```

When the status is readable, the action prints JSON with `instance`, `live_version`,
`available: true`, `pending`, per target the `schema`, counts of `applied` and
`pending` migrations, and `disabled_pending`, rounded `seconds`, and
`report_limit_seconds` (`5.0`), then exits zero. If `seconds` exceeds
`report_limit_seconds`, the readable response also includes
`"exceeds_report_limit": true` (absent otherwise) to show that the command succeeded
within the action's 90-second timeout but would exceed the host report's 5-second
limit; the client still exits zero because the status is available. When it is not
readable, it prints JSON with `available: false`, a closed `reason`, the tool's
`code` and `detail`, rounded `seconds`, `report_limit_seconds`, `exit_code` when the
command ran, bounded 8 KiB tails of `stderr` and invalid `stdout` (decoded leniently
with control characters other than newline and tab removed), and bounded per-target
`problems` and unexpected-state `migrations` when history needs reconciliation (at
most 64 entries total across both, each at most 1 KiB), then exits non-zero. The
failure text is the application's own console output and goes only to the operator
who ran the action; the host report never includes application output or logs.

This action requires generation-20 host tools. Upgrade a generation-19 host once
with `ACTION=tools-plan` and `ACTION=tools-apply`. Like `config-keys` and `sync`,
`migrate-status` is unavailable while a tools upgrade is pending.

### Server shell

Upgrade the host to the current tool generation with `ACTION=tools-plan` and `ACTION=tools-apply`
before first use. Build and deploy a release on Foundry-Go v0.22.0 or later, then run:

```sh
ENVIRONMENT=production ACTION=shell make deploy
```

The shell lands in `/opt/foundry/<instance>/current`. It uses your saved SSH target
and key, requires a known host key and a terminal on stdin and stdout, and needs
no `CONFIRM`. Exit the shell to return to your local terminal.

Run `./artisan down`, `./artisan up`, or `./artisan maintenance:status` there
without flags. These commands use the release profile and run as the app user
when the shell is root. The server tool writes `config/deploy-runtime.json` into
each release it unpacks or activates, supplying the instance, user, environment
file, and work directory without secrets. The archive format is unchanged.
The deploy tool reads the shared maintenance record, so a down from either place
keeps deploys and restarts working.

## Application input and identity

| File | Owner and contents |
| --- | --- |
| `deploy/project.json` | Tracked schema 1 project UUID and stable lowercase slug |
| `deploy/environments/<environment>.json` | Tracked schema 2 instance identity and public host profile |
| `deploy/topology.json` | Tracked schema 1 process roles |
| `config/deploy.toml` | Tracked nonsecret application settings |
| `.deploy/settings.json` | Ignored personal SSH settings |
| `.deploy/bootstrap/<instance UUID>.json` | Ignored pending host binding, mode 0600 |
| `.deploy/recovery/<instance UUID>.json` | Ignored recovery intent and replacement host binding, mode 0600 |
| `.deploy/releases/<instance UUID>.json` | Ignored public release-version cache |
| `dist/releases/<project UUID>/<instance UUID>/` | Completed local releases |

A project identity has this shape:

```json
{"schema": 1, "id": "10000000-0000-4000-8000-000000000001", "slug": "example"}
```

A schema 2 environment profile has this shape. Example UUIDs are placeholders for
new UUIDv4 identities, not identities to copy between applications.

```json
{
  "schema": 2,
  "environment": "production",
  "instance_id": "30000000-0000-4000-8000-000000000003",
  "host": {"address": "origin.example.com", "port": 22, "host_id": null},
  "runtime_environment": "production",
  "domain": "app.example.com",
  "certbot_email": "ops@example.com",
  "architecture": "amd64",
  "public_env": {},
  "edge_origin_lockdown": true,
  "retention": {"local_releases": 3, "server_releases": 5, "pre_migration_dumps": 7},
  "backup_policy": {"interval_hours": 24, "full_retention_days": 35, "pitr_days": 28}
}
```

Project, instance, and host UUIDs identify different owners. Renaming a checkout
does not change its project. A different product needs a new project UUID, and
each environment needs a different instance UUID. Slugs contain at most 20
characters. The combined `<project>-<environment>` name contains at most 31.

Bootstrap persists its pending marker before committing the host binding. A
retry may initialize a registry only when the saved binding and pending marker
match. A previously bound profile without that marker cannot initialize a new
empty host. The marker remains after interrupted preparation and disappears
only after the server confirms the expected host UUID.

Cloudflare is mandatory and implicit. Profiles have no `edge: none` option.
`edge_origin_lockdown` controls per-site origin restrictions. Domain values are
single lowercase ASCII DNS names. Profiles contain no credentials, disk names,
native-image selection, or application feature defaults. `public_env` accepts
only literal public `VITE_*` values.

`sync` shows a diff and never rewrites local identity or host registry state.
Changing a profile does not authorize adoption of unrelated server resources.

## Process topology

The application's `deploy/topology.json` declares supervision:

```json
{"schema": 1, "roles": [{"name": "http"}, {"name": "scheduler"}]}
```

`http` is required. `scheduler` and `worker` may each appear once. Every declared
role is required for readiness. No worker is implied by the project name or
configuration. Roles use framework-owned commands, not shell commands from JSON.

`tools/deploy/lib/topology.py` validates the declaration and records its canonical
SHA-256. `instance_units(entry)` is the single owner of the role-to-unit mapping:

| Role | Concrete systemd instance file |
| --- | --- |
| `http` | `foundry-http@<name>.service` |
| `scheduler` | `foundry-scheduler@<name>.service` |
| `worker` | `foundry-worker@<name>.service` |

The worker runs `queue:work --connection <app.worker.connection>`. Its connection
must be explicit in `config/deploy.toml` or the corresponding server environment
setting, including a supported `_FILE` alias. Restart resolves that selection
into the root-owned `worker.env` consumed by systemd. No product-specific queue
name is assumed.

## Host layout and registry

`tools/deploy/lib/contracts.py` owns resource derivation. The registry has schema
2 and layout version 2. Its root fields are `schema`, `layout_version`, `host_id`,
`revision`, `created_at`, `updated_at`, `tools`, `shared`, `projects`, and
`instances`. Instance keys are UUIDs. Each instance records its profile,
allocations, topology, framework generation, provisioning progress, and
configuration revision.

| Path | Purpose |
| --- | --- |
| `/etc/foundry/registry.json` | Root-owned public registry, mode 0644 |
| `/etc/foundry/host-secrets.json` | Root-only shared-service credentials, mode 0600 |
| `/etc/foundry/pki/` | Foundry CA and service TLS material |
| `/etc/foundry/cloudflare/zones/<zone-id>.ini` | Root-only DNS token, mode 0600 |
| `/etc/foundry/instances/<name>/` | Isolated private configuration, directory mode 0750 |
| `/var/lib/foundry/instances/<name>/state.json` | Public redacted release and operation state |
| `/var/lib/foundry/private/instances/<name>/` | Root-only journals and backup staging |
| `/var/lib/foundry/upgrades/<operation UUID>/` | Durable tool upgrade records |
| `/var/lib/foundry/reports/host-v2.json` | Public report snapshot |
| `/run/lock/foundry/host.lock` | Host mutation lock |
| `/run/lock/foundry/instances/<instance UUID>.lock` | Instance mutation lock |
| `/usr/local/lib/foundry/tools/<bundle digest>/` | Immutable installed tool bundle |
| `/usr/local/lib/foundry/current` | Active bundle pointer |
| `/usr/local/sbin/foundry-host` | Stable root mutation launcher |
| `/usr/local/bin/foundry-host-report` | Nonroot report entry point |
| `/opt/foundry/<name>/releases/<release>/` | Immutable application artifacts |
| `/opt/foundry/<name>/current` | Active application release pointer |
| `/var/lib/foundry/apps/<name>/` | Application-owned durable working directory |

Mutating operations take the host lock before the instance lock. A second
deployment, scheduled backup or certificate renewal waits up to 10 minutes for
the running one, then fails with `operation_locked` without changing anything.

The Linux account is `<project>-<environment>`. Database names use `f_` followed
by the instance UUID's 32 hexadecimal digits. Redis usernames use
`foundry-<instance UUID>`. The allocator selects HTTP ports from 8100 through
8999. Registry allocations bind these resources to UUID ownership markers.
Spelling alone never authorizes reuse.

Control paths reject symlink ancestors. Validated `current` pointers are explicit
exceptions. Atomic publication sets owner, group, and mode on the temporary file
and fsyncs it before replacement, then fsyncs the parent directory. An unchanged write must
match both content and metadata.

## Tool protocol and upgrades

[`tools/deploy/protocol.json`](../../tools/deploy/protocol.json) owns the current protocol and tool generation. The stable
launcher dispatches to the active immutable bundle. `hello` reports host metadata
without a mutation. Requests include the client's protocol, framework version,
generation, and bundle digest. The current tool generation is 20. Hosts and clients
must run generation 19 or later. Every manager-protocol action except `hello`,
including reads, negotiates the actual client generation. `ACTION=report` uses the
standalone report command, and `ACTION=logs FOLLOW=yes` runs `journalctl` directly;
neither uses manager-protocol negotiation. The generation recorded at bootstrap
does not block a current client. When a generation-20 client invokes an action that
a generation-19 host does not know, the client reports `host_upgrade_required` and
instructs the operator to run `ACTION=tools-plan` then `ACTION=tools-apply`.
The retired-bundle ledger still prevents selecting an older retired bundle.

Tool upgrades require an installed host generation of at least 19. `tools-plan`
checks the installed host's generation through `hello` before
staging anything. The candidate also enforces this floor before planning or
installation. Older hosts receive `tools_upgrade_floor`: "The host must already
run generation 19 tools before this upgrade." Installed runtime bytes must match
the selected bundle exactly. Same-generation bundle updates remain supported.
Every bundle change still re-pins the boot coordinator through the upgrade journal.

Before the next deploy or maintenance action, upgrade a supported older host
to the current generation through `tools-plan` and `tools-apply`:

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

Rollback requires an explicit retained `TARGET`, `EXPECTED_CURRENT`, and durable
operation UUID. The local CLI records the operation under `.deploy/operations/`
and prints its ID before sending the request. Repeating the same intent and UUID
returns its recorded result; changing the intent refuses. Rollback selects code
and does not reverse database migrations. `ACTION=reconcile` inspects interrupted
operations and requires process identity evidence before adopting a live release.
An unproven outcome remains blocked for reconciliation.

Configuration edits accept 1 through 16 string-valued settings in one revision.
The current application's `config:inspect` and `config:check` commands own key
validation, including supported `_FILE` aliases. The server snapshots referenced
files under the instance configuration directory before activation. It validates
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

<a id="recipe-storage-probe"></a>
## Storage probe

For an instance with cloud disks, deployment runs the release's
`artisan deploy:storage-probe` after `config:check` and before switching releases.
Storage or credential configuration edits run it against the candidate settings
before publication. Unchanged settings and unrelated edits do not run it.
Rollback, restart, recovery (rehearsal and takeover), and capacity changes do not
run the probe.

The command writes, reads, compares, and deletes a random 32-byte object on every
configured disk, one disk at a time. Each bucket briefly contains an object named
`foundry-deploy-probe/<32 random hex characters>` within the disk's namespace.
Write, read, and delete share a 20-second budget per disk. Failed reads and writes
with applied or unknown outcomes get a separate 10-second cleanup attempt.
The probe boots only storage infrastructure, without opening database or Redis
connections.

A failed probe refuses the deployment or configuration edit. Its safe report names
the disk, stage, and storage error code. Check that disk's bucket and credentials.
If deletion fails, `leftover_key` identifies the probe object to remove. No list
permission is needed to prove deletion. A release without this command is refused
with `storage_probe_unavailable` when the instance has cloud disks. Register the
command in the application's console catalog and rebuild the release.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`.

Inputs: `ctx context.Context`, `builder *application.Builder`, `output io.Writer`.

The command catalog and settings loader remain application-owned. Compose the
builder with web serving disabled, then call the public helper:

<!-- compiled-source: tests/fixtures/consumer/tooling/readiness.go#storage-probe -->
```go
return application.ProbeStorage(ctx, builder, output)
```

The helper writes one JSON object, including failures, and returns a non-usage
error if any disk fails. Keep stdout for this report. Exit status 2 tells the
deploy tool that the command is unavailable.

## Bootstrap prompts and secrets

The CLI creates project and instance UUIDs when their files do not exist. Its
public prompts collect the project slug, environment, canonical SSH hostname,
port, runtime environment, public domain, and certificate contact email. Host
inspection discovers the architecture. `deploy/topology.json` must already declare
the application's roles. Bootstrap presents package, allocation, and site findings
before applying the digest-bound plan.

Secret prompts do not echo input. Automation supplies private file paths through
these environment variables:

| Variable | File contents |
| --- | --- |
| `FOUNDRY_SECRET_CLOUDFLARE_DNS_TOKEN_FILE` | Zone-scoped Cloudflare token |
| `FOUNDRY_SECRET_BACKUP_S3_FILE` | JSON object with `endpoint`, `region`, `bucket`, `access_key_id`, and `secret_access_key` |
| `FOUNDRY_SECRET_AGE_RECIPIENTS_FILE` | Nonempty JSON array of public age recipients |
| `FOUNDRY_SECRET_APP_STORAGE_FILE` | JSON object with `credentials` and `disks` tables |
| `FOUNDRY_SECRET_ENCRYPTION_FILE` | Optional JSON object with `key_id` and `key` |
| `FOUNDRY_SECRET_CONFIG_FILE` | JSON object of 1 through 16 configuration keys and string values for `ACTION=config`, or the initial application configuration at bootstrap |

The client sends these values in the JSON request on SSH stdin under `secrets`.
Values never belong in command arguments, tracked profiles, or release archives.
The server records bootstrap intake as root-only mode 0600
`/etc/foundry/instances/<name>/bootstrap-secrets.json`, bound to the instance UUID.
App-readable runtime values are separate from root-only control credentials.
Rerun `make bootstrap` with corrected private inputs while their consuming step
is unfinished: `app_storage` and `configuration` until `configuration`,
`backup_s3` and `age_recipients` until `backup`, and `cloudflare_dns_token` until
`certificate`. Only supplied inputs change. Encryption cannot be replaced through
bootstrap. Once a step completes, use `ACTION=config` or the corresponding
credential replacement command below; missing initialized secrets require recovery.

A backup correction preserves the repository cipher passphrase and host/cluster
identity. It is refused if any instance completed `backup`, local history records
backup use or an unresolved attempt, or repository inspection cannot prove an empty
repository. Corrected credentials are inspected through a private temporary
pgBackRest configuration before replacing the selected settings. A destination
change must also prove the old destination empty. DNS correction preserves the
recorded zone and is refused if any instance in that zone completed `certificate`.
These guards prevent a failed new instance from overwriting shared working secrets.

Bootstrap also accepts initial application configuration that the first deploy
needs before any release exists, such as default-admin seed credentials
(`ADMINS__SEED__SUPERADMIN_PASSWORD`). The same key rules as `ACTION=config`
apply. Encryption and storage keys use their own inputs. Interactive bootstrap
asks for it once; leave it blank when the application needs none. Later changes
use `ACTION=config`.

When encryption input is absent, the server generates the key ID and 32-byte key
together. Key material uses canonical unpadded base64url. The initial previous-key
table is empty. Recovery identities for age remain in the operator's password
manager or offline custody, never on the production host.

## Credential replacement

All replacement actions require confirmation (`CONFIRM=yes` for reviewed
automation). Use the private input files above; never pass a credential value in
an argument. The host lock and affected instance locks serialize replacements
with deployments and bootstrap. Each affected root-only bootstrap record is
atomically updated, so a later bootstrap with no secrets keeps the replacement.
Do not leave old secret input files selected when rerunning bootstrap: explicit
stale values for completed steps are still refused.

| Action | Private input | Scope and verification |
| --- | --- | --- |
| `backup-keys-rotate` | `FOUNDRY_SECRET_BACKUP_S3_FILE` | Shared backup repository; `pgBackRest check` verifies the new keys |
| `backup-recipients-rotate` | `FOUNDRY_SECRET_AGE_RECIPIENTS_FILE` | Selected instance; immediately uploads and download-checks a fresh encrypted key archive |
| `dns-token-rotate` | `FOUNDRY_SECRET_CLOUDFLARE_DNS_TOKEN_FILE` | Every instance using the recorded Cloudflare zone; zone lookup and renewal dry-runs verify the token |

For example, after preparing a private replacement backup JSON file:

```sh
FOUNDRY_SECRET_BACKUP_S3_FILE=/private/path/backup.json \
  make deploy ENVIRONMENT=production ACTION=backup-keys-rotate
```

Backup key replacement accepts only the existing endpoint, region and bucket.
It preserves the repository cipher passphrase and host/cluster identity. A failed
check restores the previous settings and pgBackRest configuration. Success writes
a fresh recovery archive for every configured instance because those archives
contain repository credentials. If archive refresh fails after replacement, the
command reports that the keys were replaced and archives remain incomplete;
inspect `ACTION=status` before explicitly retrying the same values.

Recipient replacement keeps old archives untouched. Download a fresh archive and
**prove decryption with the new identity before discarding the old identity**.
Keep identities needed for retained old archives. An archive upload failure leaves
the new recipients selected and reports incomplete archive refresh; inspect status
before retrying. Decryption identities remain off the production host.

DNS token replacement requires a token for the instance's recorded zone. The zone
`.ini` is shared by its instances and is replaced atomically. Renewal dry-runs use
`--no-random-sleep-on-renew`; failure restores the previous token.

Replace application R2 keys with `ACTION=config`, using
`FOUNDRY_SECRET_CONFIG_FILE` to supply `APP__SERVICES__CREDENTIALS` as a JSON string
(or its supported `_FILE` alias). The initial `app_storage` and `configuration`
bootstrap values can correct `app.env` until its `configuration` step completes.
Later applies preserve the selected file; a missing file after `configuration`
completes requires recovery instead of recreation from old bootstrap values.

The CLI reuses one SSH master per invocation, with a 120-second persistence window
and a private per-user control directory under `/tmp`. It closes the master when
the invocation finishes. Connection establishment gets three attempts with a
30-second timeout; keepalives tolerate eight missed replies. Commands are never
automatically replayed. SSH exit 255 means the connection failed or dropped, and
a mutating command's outcome is unknown. Run `ACTION=status` before retrying;
follow the existing reconciliation procedure for an unresolved operation.

## PostgreSQL, Redis, and foreign services

The tool installs distro packages only as pure new installs and never upgrades,
reinstalls, or removes an installed package, so it cannot change a foreign service's
dependencies. Before `make bootstrap` on a new server or `ACTION=recover` on a
replacement, bring the server's installed packages up to date
(`apt-get update && apt-get -y upgrade`, then reboot if required). Otherwise a cloud
image older than the current archive can make a dependency upgrade necessary, and the
plan is refused with `package_plan_refused`, naming each installed package apt would
change and its versions.

Foundry uses the distro PostgreSQL major for the supported Ubuntu release:
16 on Ubuntu 24.04 and 18 on Ubuntu 26.04. Its cluster is `<major>/foundry`, with
`postgresql@<major>-foundry.service`, its own configuration and data directories,
and an explicit Unix socket for peer administration. TCP allocation starts at
55432 and can use the next free port through 55531. Runtime configuration uses
the recorded allocation. App connections require verified TLS and exact
instance database and role grants.

The cluster runs as the dedicated system user and group `foundry-postgres`,
with `nologin` and home `/var/lib/foundry/postgresql`. Data lives beneath that
home at `<major>/foundry`; configuration lives at `/etc/postgresql/<major>/foundry`.
`pg_createcluster --user foundry-postgres` initializes the matching database
superuser. Peer administration uses that account on `/run/foundry/postgresql`
at the allocated port. The distro `postgres` account and foreign clusters are
not used. `postgres.cluster_owner()` exposes the service identity;
`postgres.cluster_settings(host, registry)` includes its `archive_command`,
which PostgreSQL executes directly as `foundry-postgres`.

An interrupted first creation can retry under its private install journal.
Only a journaled creation that has never attempted a start, has no successful
start record, and contains only recognized initdb artifacts may be dropped
with `pg_dropcluster <major> foundry` and recreated at the same allocation.
Start artifacts, user database/relation files, unknown paths, active services,
nonempty server logs, and uncertain ownership require operator reconciliation.
Established clusters are never reset by this recovery path.

Redis uses `redis-server@foundry.service`, `/etc/foundry/redis/`, and
`/var/lib/foundry/redis/`. Its TLS port is 56379 and its plaintext listener is
disabled. The default ACL user is disabled. Each instance receives only literal
key and channel prefixes reported by its application's `redis:keys` command,
including validated dot-delimited child namespaces. ACL changes preserve other
users' bytes and retain private transition journals. Redis uses AOF with
`appendfsync everysec`, RDB snapshots, and `noeviction`; host failure can lose
roughly the last second of acknowledged Redis writes.

Installed compatible binaries are reused. Missing packages require an apt
simulation containing only new installations at approved versions. An upgrade,
removal, reconfiguration of an existing package, or unrelated broken package
blocks provisioning. Installation uses `NEEDRESTART_SUSPEND=1` and a journaled
`policy-rc.d` that denies service starts. An existing unknown policy causes a
refusal. Recovery is limited to the owned transaction.

Every accepted nginx binary, including one installed outside distro packages,
must expose its effective configuration through `nginx -T`. Uninspectable
configuration and conflicting domain declarations block provisioning.

Foreign PostgreSQL clusters and Redis instances are never adopted, authenticated
to, reconfigured, or restarted. Package-created unused defaults may be disabled
only when the installation journal proves they were absent beforehand; their
data remains intact. Shared nginx changes affect only the owned site and use
configuration validation followed by a graceful reload. Foreign configuration,
PostgreSQL and Redis process identities, data, and reachability must remain
unchanged. Nginx retains its master PID while a reload may replace workers.
## Service capacity

New PostgreSQL and Redis allocations use the smaller of the server's `MemTotal`
and its numeric cgroup v2 `memory.max` limit, in MiB (`M`). At least 1536 MiB is
required. Recovery sizes for the replacement host. Allocations are recorded;
resuming provisioning, deploying, or upgrading tools never resizes them.
Existing allocations keep their recorded values, including defaults from earlier tool
generations, until an operator explicitly runs:

```sh
ENVIRONMENT=production ACTION=capacity make deploy
```

The command prints current and proposed values and the units that will restart,
then asks for confirmation. PostgreSQL and Redis restart through their owned
units, causing a brief application interruption. Apply verifies effective
settings and readiness for instances recorded as `healthy` or `rolled_back` before
acknowledging the new allocations. Never-deployed and stopped instances stay as they are.
Shrinking is supported. When values already match, apply does nothing. Rehearsals,
pending recovery and interrupted deployments cannot change capacity.

Sizing uses these rules (memory amounts below are in MiB):

- PostgreSQL `shared_buffers`: `M / 4`, rounded down to 64, capped at 8192.
  `effective_cache_size`: `M / 2`, rounded down to 64.
- `max_connections`: `floor(M / 40)`, clamped to 40–200.
  `work_mem`: `floor(M / 8 / max_connections)`, clamped to 4–16.
- `maintenance_work_mem`: `M / 16`, rounded down to 16, clamped to 64–1024.
  Recorded PostgreSQL budget: shared buffers + maintenance memory + connections × work memory.
- Redis `maxmemory`: `M / 8`, rounded down to 64, clamped to 128–4096.
  Its recorded budget is twice `maxmemory`; `maxclients` remains 256.

| RAM (MiB) | shared_buffers | effective_cache_size | Connections | work_mem | maintenance_work_mem | Redis (MiB) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1536 | 384MB | 768MB | 40 | 4MB | 96MB | 192 |
| 1950 | 448MB | 960MB | 48 | 5MB | 112MB | 192 |
| 3900 | 960MB | 1920MB | 97 | 5MB | 240MB | 448 |
| 7900 | 1920MB | 3904MB | 197 | 5MB | 480MB | 960 |
| 32000 | 8000MB | 16000MB | 200 | 16MB | 1GB | 3968 |
| 64000 | 8GB | 32000MB | 200 | 16MB | 1GB | 4096 |

These are allocation defaults, not workload measurements or hard process memory
limits. After an interruption, rerun `ACTION=capacity` to resume the approved
sizes; changing RAM does not replace an unfinished plan. If a systemd job is still
pending, wait and rerun the command. The tool retries a restart when needed and
verifies the new invocation. If restarting keeps failing, recreate the server with
`ACTION=recover`. A new resize refuses while a scheduled backup is running; wait
for it to finish and rerun. Other mutations remain blocked while a capacity
transition is pending.

## Cloudflare and certificates

Each site replaces forwarding headers and trusts `CF-Connecting-IP` only from
the versioned Cloudflare ranges. Optional origin lockdown is site-local, with
loopback available for host probes. Ranges older than 90 days produce a warning;
older than 180 days block site planning while existing configuration remains
renderable for recovery. No server-side network fetch updates the range file.

The token needs Zone Read and DNS Edit for exactly one active zone containing
the profile domain. Bootstrap resolves that zone and stores its token at
`/etc/foundry/cloudflare/zones/<zone-id>.ini`, root-owned mode 0600. Existing
credentials are immutable during ordinary bootstrap; rotation requires an
explicit operator procedure.

Certbot uses DNS-01 with `python3-certbot-dns-cloudflare`. The owned lineage is
named for the domain. Reuse checks instance ownership, hostname, expiry, renewal
configuration, token path, timer state, and the reload hook. Foundry uses
`--config-dir /etc/foundry/letsencrypt`,
`--work-dir /var/lib/foundry/letsencrypt`,
`--logs-dir /var/log/foundry/letsencrypt`, and `--no-directory-hooks` for issuance,
renewal, and the renewal dry-run. The `foundry-certbot-renew.timer` and service
renew these isolated lineages. An explicit private `cli.ini` excludes inherited
Certbot options; owned renewal files may not contain pre/post hooks. The deploy
hook runs `nginx -t` before gracefully reloading nginx. Foundry never reads or
changes `/etc/letsencrypt` or manages the distro `certbot.timer`. A03 readiness
checks apply only inside Foundry's certificate namespace. Provisioning requires
a renewal dry-run with deploy hooks. After valid production issuance, a failed
dry-run is deferred only when a separate probe of the Let's Encrypt staging
directory fails to connect, times out, or returns HTTP 5xx. Other dry-run failures
remain fatal. A deferred check prints a warning and journals `renewal_deferred`
on the instance certificate entry. The renewal timer continues unchanged.

While deferred, the host report raises `certificate_renewal_unverified` and sets
`complete` to false. The certificate output includes the last check time and safe
failure detail. The next deploy retries, including an unchanged-release deploy.
A successful retry clears the marker. A failed retry preserves the problem and
updates its detail without failing deployment. `dns-token-rotate` still requires
successful dry-runs for every affected instance.

Container acceptance uses a guarded synthetic CA path described below. It does
not call Cloudflare or Let's Encrypt and cannot establish real DNS-01 provider
acceptance.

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
`uploads` profile below, the deploy tool requires all five pools even when the
publication disk is R2. The current ingress contract does not omit unused pools
based on the selected storage adapter.

R2 attachment cleanup relies on write-once original and variant-generation keys,
conditional creation, writer fencing, and durable retirement before unconditional
delete. R2 is not advertised as supporting conditional delete. Existing variant
keys remain readable. See [attachments](attachments.md) for the storage lifecycle.
An S3 stand-in object probe proves transport behavior. Real attachment round
trips and R2 credential isolation still require application acceptance.

## Backups

Backups cover PostgreSQL data (full/differential backups and WAL for point-in-time
recovery) and an age-encrypted key/config archive. Attachments remain in the
application's object storage and are not copied.
The database backup schedule and `ACTION=backup-run` do not capture Redis queues.

pgBackRest provides continuous WAL archiving for the dedicated Foundry cluster.
WAL is uploaded about once a minute while there is activity, so losing a server
loses about the last minute of commits when archiving is healthy. On an idle
database nothing new is uploaded because nothing changed. A tool upgrade applies
this timeout to existing servers with a reload, not a restart. Each upload adds
one object to the backup bucket, retained for the point-in-time recovery window.

Its S3 repository uses HTTPS with certificate verification, a distinct backup
bucket, and a server-generated repository encryption passphrase. The private
repository binding is `/etc/foundry/backup/repository.json`. pgBackRest reads its
credentials from `/etc/foundry/pgbackrest/foundry.conf`, owned by `foundry-postgres` with
mode 0600. Every instance sharing
the cluster must use the same repository and preserve its passphrase.

The first successful deploy takes an initial full database backup and an encrypted
key/config archive when backups are configured and no backup has completed. This
runs after activation succeeds, for both standard and feature instances. Bootstrap
only configures backups and schedules. Feature archives include the selected
deployment.

The backup owner saves its operation UUID as `state.backup.initial_operation_id`
before starting. Retried deployments reuse that UUID. An uncertain outcome requires
explicit reconciliation as described below. A failed initial backup leaves the
deployment successful, records the backup attempt, and returns a `backup_missing`
warning. Once any backup completes, later deployments skip this initial backup.
Rollback does not trigger it.
Use `ACTION=status make deploy` and check `state.backup.last_complete_id` to verify
completion.

`ACTION=report make deploy` reports `backup_missing` when backups are configured
but no completed backup is recorded, with the command to create one
(`ACTION=backup-run BACKUP_KIND=full make deploy`).

The installed schedule runs a full database backup on Sunday at 02:00 UTC and
a differential backup daily at 05:00 UTC. If no base backup exists, the first
differential request takes a full backup. Each database run also archives each
configured instance's keys and configuration. These two timers use persistence
and up to ten minutes of jitter. Retention is cluster-wide and time-based. `repo1-retention-full-type=time` and
`repo1-retention-full=35` retain full backups for 35 days, with their differential
backups and required WAL, to cover at least 28 days of PITR. Per-instance bundle
counts never control expiration. Profiles may omit `backup_policy` or select
`interval_hours: 24`, `full_retention_days: 35`, and `pitr_days: 28`.

Bootstrap writes `APP__FEATURES__ATTACHMENTS__CONFIG__CLEANUP_GRACE=72h` with the
storage configuration; raise it through a configuration change when needed.
A database restore older than the application's attachment cleanup grace may
reference objects the application has already removed. Backups do not read or
require this setting.

`ACTION=backup-run` creates a completed receipt after the database backup and
age-encrypted key/config archive succeed. The receipt contains `backup_id`,
`pgbackrest_label`, `key_archive`, completion time, and configuration revision;
a recovery bundle also records its named `restore_point`. The archive contains
the instance configuration and referenced files, including active and retained
keys and repository recovery material. New archives also contain
`recovery/instance.json`: the nonsecret registry entry with topology, profile,
allocations excluding UID and GID, and `release_commit` for the running release.
Older archives remain recoverable using
the application's `deploy/topology.json` and the HTTP port in `app.env`. Only public age recipients are stored
on the host. `rclone` uploads and verifies only the encrypted key/config archive.
`ACTION=backup-configure` accepts `backup_s3` and `age_recipients`; application
storage credentials remain part of bootstrap runtime configuration.

Before pending migrations, the lifecycle checks the latest full or differential
backup. If it is less than 24 hours old, the lifecycle reuses it. Otherwise it
takes a differential, or a full when the repository has no base. It then creates
a named PostgreSQL restore point and forces WAL archival. Migrations do not
create an extra full backup each time.

A bundle records its database point and key archive separately under its
operation UUID. Completed phases survive retries. Unknown outcomes require
explicit reconciliation. The host report considers a completed bundle fresh
when its database point is younger than the 24-hour backup interval plus ten
minutes of timer jitter and the 30-minute backup deadline, and its configuration
revision matches the current revision.
A new key archive cannot make an old database point fresh.

Each scheduled database run has a separate journal beneath
`/etc/foundry/backup/operations/`. A failed bundle retains its evidence and does
not block the next scheduled database backup or other instances' components.
Instance journals live beneath `/var/lib/foundry/private/instances/<name>/backups/`.
Use the registered bundle's `lib/backup.py` as root for explicit reconciliation:

```sh
python3 -I /usr/local/lib/foundry/current/lib/backup.py reconcile INSTANCE_UUID OPERATION_UUID
python3 -I /usr/local/lib/foundry/current/lib/backup.py reconcile-scheduled OPERATION_UUID
```

If the database outcome is unknown, inspect pgBackRest's inventory and append the
original completed label to the command. Reconciliation checks that label against
the recorded inventory and operation time window, then checks WAL availability.
It never takes another database backup under the unknown operation. A named
restore point with an unknown outcome remains unresolved because recreating the
same name would make recovery ambiguous. After investigating an unprovable outcome, append `--abandon` instead of a
label to preserve its evidence and prevent further reuse. Abandonment does not
claim rollback or absence of uploaded data. Start a new recovery operation. Unknown key or object uploads are copied and checked
again only during explicit reconciliation. Existing completed components remain
selected.

### Repository credential custody

The Foundry cluster and pgBackRest run as the dedicated `foundry-postgres` OS
account. PostgreSQL's `archive_command` invokes `pgbackrest archive-push` directly
as that account with the Foundry configuration, as `pgbackrest check` requires.
If the archive command cannot be rebound during
an upgrade, reconcile the pending upgrade to restore WAL archival. The shared distro `postgres` account receives no
repository credential access.

Repository credentials and the encryption passphrase stay in private files.
They are absent from process arguments and environments. Restore drills use the
same pgBackRest configuration. Root-run rclone commands use temporary mode-0600
configuration files. The encrypted off-host key archive includes the repository
recovery material.

A tool upgrade rebinds the owned backup services and timers and the live
`archive_command`. When backups are configured, its plan lists a PostgreSQL reload
if the archive command changes, the cluster lacks `archive_timeout`, the HBA
policy changes, or its publication is unfinished. The plan and PostgreSQL
preparation share these comparisons; the plan token binds this
effect. It verifies systemd's loaded commands and PostgreSQL's live
setting before clearing the upgrade operation. A failed rebind leaves the upgrade
pending so a retry can complete it.

### PITR and restore drills

`ACTION=restore-drill BACKUP_ID=<completed UUID>` restores into a newly owned
`/var/lib/foundry/postgresql/drills/<drill ID>/` cluster. Optional `TARGET_TIME`
selects a timestamp with timezone for PITR, such as `2026-11-02T07:55:00Z`. Without a timestamp, the drill uses
the receipt's named pre-migration point or its first consistent recovery point.
The drill pauses WAL replay at the selected target and checks the database
catalog. Its PostgreSQL instance listens only on a private Unix socket and uses
peer authentication as `foundry-postgres`; it has no TCP listener or app roles running.

The drill persists its identity, paths, target, and phase before allocation.
Retries with the same backup and target options reattach to that drill. The
restore command and PostgreSQL replay each use a named systemd service. The
drill uses a fresh configuration, HBA, and service unit. It cannot overwrite
live data or start application schedulers. Successful temporary resources are
removed only after both services have stopped, their main PIDs are zero, and
their cgroups contain no processes. Retained or failed drills preserve their
paths and phases for inspection. Interrupted restore allocation can be retried
only after proving process exit for those same owned resources.

Database drill success does not establish business invariants, age decryption,
or an atomic snapshot across database and objects. Recovery acceptance must
retrieve and decrypt the key archive with an operator-held age identity, verify
its members, and replay a timestamp-bounded row change. Keep the release artifact and operator recovery identities independently
recoverable. Use replacement-host recovery below to rebuild a managed server.
The drill does not rebind host identity or change traffic routing.

### Recovering onto a replacement host

Keep the existing project and environment profile. Download and decrypt the key
archive on your Mac, then extract it into a private directory. Keep the age private
identity outside that directory and off every server. Recovery reads the decrypted
files and streams them over SSH stdin. It never requests the age private identity.

Choose a new, empty Ubuntu server with the backup's PostgreSQL major: Ubuntu 24.04
provides PostgreSQL 16, and Ubuntu 26.04 provides PostgreSQL 18. Bring its installed
packages up to date first (`apt-get update && apt-get -y upgrade`, then reboot if
required): the tool only installs new packages and refuses a package plan that would
upgrade installed ones (`package_plan_refused`), which a cloud image older than the
current archive otherwise triggers. The release must
match the server architecture and the restored schema. `RELEASE` accepts the same
retained version or `build` selection as deployment. In both modes, recovery runs
the selected release's own `migrate:status` and refuses pending migrations,
applied migrations unknown to the release, or changed/incomplete history. It
never runs migrations or seeds. New key archives record the running release's
commit in `recovery/instance.json`; a schema refusal names that commit. For old
archives, the commit is reported as unknown. After takeover, upgrade through
normal `make deploy`, which takes its own recovery point before migrations.

Before starting roles, recovery records the selected release.
Interrupted startup reuses that record for the same approved archive;
the instance is marked healthy only after readiness succeeds. No additional operator
step is required.

To prove the backup while the old server remains alive, run:

```sh
ENVIRONMENT=production ACTION=recover \
  RECOVER_HOST=replacement.example.com RECOVER_MODE=rehearsal \
  FOUNDRY_RECOVERY_DIR=/absolute/private/decrypted-backup \
  RELEASE=<retained-version> make bootstrap
```

`RECOVER_MODE` is required and has no default. Personal SSH prompts work as in
bootstrap. The replacement uses the profile's SSH port. Optional `TARGET_TIME`
selects a timestamp with timezone, such as `2026-11-03T07:55:00Z`. Without a target,
recovery selects the latest completed backup and replays available archived WAL.
A time target selects the newest completed backup preceding that time and requires
WAL through the target.

`recover-plan` is read-only. It rejects existing Foundry registries, resources and
accounts, unsupported operating systems, and missing or mismatched recovery
members. The plan binds the source archive, release, profile, mode, target and
framework bundle to a token. Apply first installs only the `pgbackrest` package
and its required dependencies through the existing guarded package installer.
It then uses `info` with a private temporary configuration to inspect the repository.

If no completed backup exists, or its PostgreSQL major differs from the target,
apply refuses before creating accounts, a registry, databases or other services.
It deletes the temporary credentials and records the refusal in
`/var/lib/foundry-recovery/operation.json`. The package transaction and journal
remain. Recreate the server on the matching Ubuntu release before trying again.

A **rehearsal** restores the database with archiving off, creates new local PKI and
Redis, and starts only HTTP on localhost. It does not issue a public certificate,
install backup timers, start workers or the scheduler, or write to the backup
repository. Its registry state is `rehearsal`; deploy and other mutations refuse
that state. The local profile keeps its original host. A rehearsal cannot be
promoted to takeover. Recreate the server to take over.

Before a **takeover**, stop the old server. Two servers archiving to the same
repository can corrupt recovery. Then run:

```sh
ENVIRONMENT=production ACTION=recover \
  RECOVER_HOST=replacement.example.com RECOVER_MODE=takeover \
  CONFIRM_OLD_SERVER_GONE=yes \
  FOUNDRY_RECOVERY_DIR=/absolute/private/decrypted-backup \
  RELEASE=<retained-version> make bootstrap
```

Without `CONFIRM_OLD_SERVER_GONE=yes`, takeover requires the typed confirmation
`OLD SERVER STOPPED`. `CONFIRM=yes` confirms the printed plan only; it does not
replace the old-server confirmation.

Takeover restores and promotes PostgreSQL, enables WAL archiving, and runs
`pgbackrest check`. It rebuilds local PKI, Redis ACLs, role units and nginx, and
issues a certificate using the recovered Cloudflare token. HTTP starts and passes
readiness before workers and the scheduler start. After all roles are ready,
the tool completes a full database backup and an encrypted key archive, then
enables the normal backup timers.

The instance UUID, database and role names, passwords, encryption keys, and
repository cipher passphrase survive recovery. The replacement gets a new host
UUID, cluster ownership token, CA and service certificates. Its registry records
`recovered_from`. On takeover success, the tool updates `host.address` and
`host.host_id` in the local environment profile. **Commit that profile change and
point DNS at the new server.** DNS is the remaining manual traffic-cutover step.

Repeat the same command with the same recovery folder and release to resume an
interrupted operation. Keep `.deploy/recovery/<instance UUID>.json`; it retains
the operation and replacement host UUIDs and the selected release archive. A
retry reuses that archive, including when the original command used `RELEASE=build`.
The marker is removed after confirmed success and the takeover profile update,
so a completed rehearsal can be followed by takeover on a new empty server.
Completed phases stay completed, and readiness is checked again before backup
and completion. An
active restore attaches to its existing systemd unit. A lost restore completion
record or an uncertain backup outcome never triggers an automatic new restore or
backup. Inspect the private recovery journal and the relevant service or backup
journal. Backup uncertainty uses the reconciliation commands documented above.
An unprovable restore requires recreating the target.

Recovery restores PostgreSQL and configuration. Redis starts empty. Attachments
remain in the existing application bucket; a database target older than attachment
cleanup grace can reference removed objects. Readiness and table comparisons do
not prove application-specific invariants, existing ciphertext decryption, or
large-database restore times. Verify those against representative application data
before routing production traffic.

Replacement-host recovery installs the current tool generation on an empty target. For existing
hosts, follow the [tool upgrade procedure](#tool-protocol-and-upgrades).

## Host report

`ACTION=report make deploy` runs `foundry-host-report`, which only reads. Every
item in `problems` needs a look. `complete` is false when there are any. Unknown
values are `null`, never zero or false.

| Field | Source | Problem codes |
| --- | --- | --- |
| `host.failed_units` | systemd failed units, at most 32 | `units_failed`, `failed_units_unavailable` |
| `host.network.public_listeners` | TCP ports listening off loopback | `unexpected_public_listener` for anything but 22, 80 and 443; `network_unavailable` |
| `host.network.firewall` | `ufw status`, root only | None: a cloud firewall cannot be seen from the host |
| `host.ssh` | `sshd -T`, root only: password login and root login settings | `ssh_password_login` |
| `host.resources` | Memory and disk | `memory_low` under 10% available; `disk_low` under 10% or 2 GiB available |
| instance `certificate` | TLS handshake on 443 | `certificate_expiring` under 14 days; `certificate_invalid`, `certificate_renewal_unverified` |
| instance `backup` | Backup receipts | `backup_missing`, `backup_stale`, `backup_failed` |
| instance `migrations` | Live application `migrate:status`, root only (5-second limit, capped by remaining report budget) | `migration_status_unavailable` (detail: `The probe exceeded its 5-second limit. Run ACTION=migrate-status to see how long the command takes.` on probe timeout; `Run ACTION=migrate-status to see why.` for every other failure) |
| instance `maintenance` | Live application `maintenance:status`, root only (5-second limit, capped by remaining report budget) | `maintenance_probe_unavailable` |

The root-only fields are `null` for a nonroot reader. Only maintenance adds a
problem, and only when readiness is false, asking the operator to run the report
as root to distinguish maintenance from an outage. Both application console probes
(`migrate:status` and `maintenance:status`) use a 5-second per-probe limit capped by
the remaining report budget, while local host checks stay at 1 second. The report
never includes application output or logs; run `ACTION=migrate-status` to inspect
why migration status is unavailable or how long the command takes.

The report runs only when someone asks for it, and nothing alerts on a failed or missing
backup or certificate renewal. The tool sends no alerts.

## Container acceptance

`make deploy-tools-check` runs the tooling's service-free unit tests, and
`make verify` includes it. Container acceptance exercises real services.

Framework CI covers native amd64 in the
[Verify and security workflow](../../.github/workflows/verify.yml) on
`ubuntu-24.04` runners. Five independent cells cover Ubuntu 24.04 and 26.04,
each with `--fresh` and `--foreign --upgrade`, plus a `--fresh --feature-preview`
cell on 24.04, with fail-fast disabled and a 60-minute timeout per cell. The
matrix runs on the weekly schedule, on manual dispatches, and on pushes that change
a path under `tools/deploy/`, `tests/fixtures/deploy-acceptance/` or `.github/`
(a push to a tag or `release/*` branch, a new or forced branch push, and a push whose
changed files cannot be determined run it too). Pull requests skip these longer
service runs.
Each job builds its own archive, avoiding an artifact transfer and keeping
each cell self-contained. A native arm64 run of the same matrix is a
maintainer-run check.

CI invokes the Makefile entry point with a log directory that does not exist:

```sh
ACCEPTANCE_LOG_DIR="$RUNNER_TEMP/deploy-acceptance-logs" \
  make deploy-container-acceptance-amd64 DEPLOY_ACCEPTANCE_UBUNTU=24.04 \
  DEPLOY_ACCEPTANCE_MODE=foreign-upgrade
```

Use `DEPLOY_ACCEPTANCE_MODE=fresh` for the fresh-host cell and `feature` for the feature-preview cell. On failure, CI uploads
only top-level `.log`, `.txt`, and `.out` files for 14 days. It excludes `.private-*`
files and directories, environment files, keys, and certificates. The
runner cleanup removes disposable containers, volumes, and private material.

The runner accepts an application release archive and the integrated framework
root, with Ubuntu 24.04 or 26.04, arm64 or amd64, and `--foreign` or `--fresh`.
The dedicated `tests/fixtures/deploy-acceptance` app supplies all existing phases
and the opt-in v0.42.1 / generation-19 baseline upgrade phase. From the framework checkout, build one Linux
archive through the normal deploy builder and run both arm64 cells:

```sh
framework="$PWD"
build_info=$(mktemp -d)
python3 tools/deploy/tests/build_acceptance.py --architecture arm64 \
  --archive-file "$build_info/archive.txt"
archive=$(cat "$build_info/archive.txt")
for ubuntu in 24.04 26.04; do
  tools/deploy/tests/run_acceptance.sh --ubuntu "$ubuntu" --platform linux/arm64 \
    --archive "$archive" --framework-root "$framework" --fresh
done
```

The checked-in fixture uses `v0.0.0` and a local replacement so native tooling sees
this checkout. The acceptance builder uses the existing release packager to create
a private candidate proxy, then drops the replacement and requires that candidate
only in an isolated fixture copy. It exposes the proxy through a read-only mount
and environment variables only for the acceptance build. Only the framework module
bypasses the checksum database. The production builder still rejects local
replacements. The helper uses the acceptance profile and writes the completed
archive path to a new file. See the [deploy tests](../../tools/deploy/README.md)
for the packaging and workspace details.

For `foreign-upgrade`, the CI entry point resolves the single `baseline_version`
variable in `tools/deploy/tests/run_ci_acceptance.sh` independently of the candidate
fixture. It supplies the published v0.42.1 / generation-19 tools through `--tools-root`.
The same candidate application archive serves both sets of tools.
The runner mounts that bundle read-only. It bootstraps and deploys with those tools,
then upgrades through the candidate's `tools-plan` and `tools-apply` and deploys
normally. Equal bundle digests must produce an unchanged result and registry;
different digests must replace the bundle. Assertions cover the exact active
candidate bundle, absence of removed
files from that bundle, role files and loaded units without `ExecStartPre`, healthy
roles, preserved client registration, and a clean report. The report tolerates
only the same container-only failed units as the ordinary host phase. Superseded
bundles and completed journals for other bundles are pruned. The retired-bundle
ledger preserves rejection of older bundles, while active journals preserve replay.
Pre-existing PostgreSQL, Redis and nginx data, configuration and processes remain
covered by the foreign-service isolation assertions.

The runner prints its private log directory and retains phase logs on success or
failure. Use `FOUNDRY_ACCEPTANCE_KEEP=1` to retain a failed host for inspection.
CI runs the amd64 matrix. Arm64 host scenarios can run separately on a native
Docker host; the Python unit suite does not execute either matrix.

Run each platform on a native Docker host of that architecture. QEMU user
emulation of amd64 on arm64 cannot complete it: Ubuntu 24.04's `rclone`
crashes in the Go runtime, and Ubuntu 26.04's systemd cannot create unit mount
namespaces.

The archive must implement the console commands used by deployment, declare
scheduler configuration and Redis inventories, and expose readiness. It needs
HTTP and scheduler roles, `.coordination` lease and `.portal-runtime` cache child
namespaces, and a schedule running at least once every 60 seconds. Its successful
handler must emit a JSON `msg` matching `ACCEPTANCE_SCHEDULE_MESSAGE`, whose
default is `acceptance schedule completed`. Fixture identity is generated for
the disposable host. The runner uses VersityGW as an HTTPS S3 stand-in with a
test CA trusted inside that host. The image is pinned to
`versity/versitygw:v1.10.0@sha256:89cad13cc981986ee284cbafea4613f9533ce6fd5f37a2c96c4c4fb8adb3a316`.
The `s3` network alias matches the certificate SAN. The POSIX backend stores
buckets in a dedicated volume. Acceptance creates the application and backup
buckets through the S3 API. The stand-in and clients use region `us-east-1`.
The runner keeps private logs and uses isolated containers and storage. It does
not publish host ports.

The foreign fixture records configuration bytes, PostgreSQL and Redis PIDs,
data, and reachability before bootstrap and compares them after deployment and
recovery. T1 checks verified PostgreSQL TLS success before and after each
cross-instance denial, so an unavailable database cannot satisfy isolation.
Other phases cover scheduler occurrence, exact Redis grants, atomic key/config
changes, rollback replay, interrupted-switch reconciliation, backup freshness,
WAL replay, age recovery, attachment copies, nginx, and certificate renewal.
`acceptance_recover.py` then uses the bootstrapped source as host A and creates
empty hosts B and C. It compares per-table counts and hashes on rehearsal B and
requires the repository object listing to remain unchanged while A is alive.
After stopping A, it checks takeover C, a later deployment, a new backup, and a
restore drill. Completed temporary drills must leave no failed `foundry-restore-*`
unit or journal entry containing `abnormal database system shutdown`.

Synthetic certificates require `FOUNDRY_ACCEPTANCE_SYNTHETIC_CERT=1`, the Docker
marker (or the guarded VM marker described below), runtime environment `testing`, an `acceptance*` profile environment,
a `.acceptance.invalid` hostname, and private CA files under
`/etc/foundry/acceptance-ca/`. Production profiles refuse the switch.
The fixture exercises owned lineage files, renewal
configuration, timer checks, certificate validation, and nginx reload using a
local CA. Real Cloudflare and Let's Encrypt integration needs separate authorized
provider acceptance.

Python unit tests cover state machines and fault paths. Release-tool tests cover
source packaging. Neither proves Ubuntu package side effects, live TLS/service
behavior, restore correctness, or the application console contract. Those remain
requirements of the CI amd64 and the maintainer-run arm64 container matrices before production use.

## VM acceptance

The `deploy-vm-amd64` jobs in `.github/workflows/verify.yml` run on the weekly
schedule, on manual dispatches and on pushes that change a deployment path (the
same rule as the container matrix; pull requests skip them), for Ubuntu 24.04 and 26.04. Per release, one `operator` job
covers both topologies, and one `recovery` job runs per topology. Recovery has a
90-minute job deadline and a 75-minute acceptance step. Operator retains its
60-minute job deadline and 50-minute step. They boot the official Ubuntu
server cloud image with QEMU/KVM. [VM image inputs](../../tools/deploy/docker/vm-inputs.json)
pin each release's serial, immutable URL and SHA-256; the runner checks the digest
before boot.

Both scenarios use fresh overlays for the deploy-acceptance fixture's schema-2 topology
(HTTP and two relay copies) and standard topology (HTTP, scheduler and worker).
The normal `cli.py` entry point uses real SSH and a passwordless sudo administrator.
The operator scenario bootstraps A and builds three releases. The first two must
be healthy with every placed unit running. The third fails readiness, followed
by reconciliation and rollback to a healthy release. The second deploy and feature
rollback are confirmed after all CLI SSH sessions expire. The sequence checks
status, logs and report, then tools-plan and tools-apply when needed. The existing
candidate fixture builder supplies the checkout's module proxy; the transport is not mocked.

Each recovery job runs its topology through three fresh guests. On A, it
checks the first deploy's initial full backup, writes a unique database marker
through HTTP, and requests another full backup through the CLI. The runner uses
`rclone` and `age` to download and decrypt the recovery archive into a private
`FOUNDRY_RECOVERY_DIR`. B rehearses recovery while A stays alive and reads the marker
on localhost. A deploy attempt must return the designed refusal: feature's local
release/profile mismatch or standard's server-side `rehearsal_read_only`. In both
topologies, a separate `backup-run` request must reach B and return
`rehearsal_read_only`, proving the server's mutation guard. The runner
queries B's PostgreSQL server to prove `archive_mode=off`. It compares repository
object hashes, sizes and modification times before and after rehearsal. Existing
objects must remain unchanged; new objects must be WAL from A's observed archive ID
and timeline. A's scheduled backup timers are paused during this comparison, while
A stays live and continues WAL archiving. The runner
destroys B and stops A before C takes over. C must preserve the marker, record
`recovered_from`, pass status and report checks, complete a new full backup and key
archive, enable backup timers, and update the local profile to C.

Standard's first deploy records a pre-migration `recovery` bundle with a named
restore point; feature's first deploy records a `full` bundle. Both must reference
a full pgBackRest backup and a completed encrypted key archive. Feature bundles
must claim complete coverage; their key archives alone exclude PostgreSQL and do
not claim complete instance coverage. Explicit and post-takeover backups use
`full` receipts in both modes.

Both scenarios require a clean privileged report after each healthy deployment or
rollback. The CLI report must contain only the exact expected unprivileged findings. For
standard instances, Linux may prevent executable-link inspection, producing
`running_release_unverified` and `instance_state_inconsistent`. Feature instances
cannot read private selection records, producing `runtime_selection_unavailable`,
`running_release_mismatch`, `instance_state_inconsistent`,
`declared_network_unavailable`, and `instance_degraded`. The installed report also
runs under sudo and must return `complete=true` with no problems. Admission files
remain private. `steps.log` records elapsed seconds for boot, cloud-init and upgrade,
bootstrap, deploy, backup, rehearsal and takeover, including failed phases.
Failed builds publish only the CLI's final designed refusal line, with secrets
redacted; raw Docker, npm and Go output stays private.

Every guest uses the same pinned image, cloud-init, package upgrade and required
reboot, and CA trust. At most two 4 GiB guests run together. Recovery guests use
distinct loopback addresses with the source profile's SSH port, preserving the
release's profile declaration for `RECOVER_HOST`. Each guest has its own
known-hosts file, overlay and serial log. The private fixture copy adds the
marker endpoint in existing inventoried source files so it survives the CLI build
snapshot, and declares its loopback relay prerequisites safe for rehearsal.
The tracked fixture is unchanged. Disposable recovery targets may retain only the
acceptance CA directory and its regular certificate and key files under `/etc/foundry`.
Production preflight retains its empty-host requirement. Recovery reuses one retained
release per topology; it does not repeat the operator scenario's delayed confirmations.

Stock logind sessions, apt hooks/timers and D-Bus activation remain enabled.
Cloud-init reports whether fwupd and PackageKit are present and installs missing
Ubuntu packages to mirror droplet activity. It does not disable services or
preinstall the framework's dependencies. No real Cloudflare, R2 or managed DNS is
used. The existing pinned S3 stand-in runs on the runner, published only on
loopback; QEMU user networking exposes it to the guest through `10.0.2.2`.
SSH uses a random loopback port and private per-run OpenSSH configuration and keys.

Acceptance-only behavior on a VM requires `FOUNDRY_DISPOSABLE_HOST=1` and a regular,
root-owned, mode-0600 `/etc/foundry-disposable-acceptance-vm` marker. Symlinks and
missing, writable or non-root-owned markers are refused. Cloud-init installs this
marker and the acceptance environment for SSH/sudo and synthetic renewal services.
Synthetic certificates still require the testing profile, acceptance environment,
reserved hostname and private CA. Other container-only rehearsal guards are not
extended to VMs.

On an amd64 Linux developer machine with Docker, the repository's Go toolchain,
Python 3.11+, OpenSSH, curl, OpenSSL, age, rclone, QEMU and cloud-image-utils installed,
and read/write access to `/dev/kvm`, run:

```sh
tools/deploy/tests/run_vm_acceptance.sh --ubuntu 24.04
```

Use `--topology feature` or `--topology standard` for a focused CI follow-up.
Use `--scenario recovery` for backup and replacement-server acceptance. The default
`--scenario operator` retains the operator lifecycle sequence.
The [documented KVM udev rule](https://github.com/ReactiveCircus/android-emulator-runner#running-hardware-accelerated-emulators-on-linux-runners)
is installed by the workflow. There is no software-emulation fallback on macOS.
Set `ACCEPTANCE_LOG_DIR` to a new directory to select the evidence destination.
The runner prints step names and exit codes, collects running/failed units, and
saves redacted serial logs. CI uploads only its explicit public log allowlist on
failure. Raw app/build output, keys, private inputs, seed and disk overlays are
removed along with QEMU and task-owned Docker resources on exit or cancellation.
VM execution is a separate acceptance gate; Python tests do not prove it passes.

## Bundle interfaces

These interfaces are internal to one installed bundle. `contracts.py` owns
identity and path derivation; `topology.instance_units(entry)` owns role names.
Registry and profile inputs must pass their validators. Inspection results are
bounded public data, never secret values or secret-derived hashes.

`postgres.cluster_settings(host, registry)` returns the allocated shared-service
settings. Backup configuration adds its archive command and passes those settings
to `postgres.prepare(host, registry, shared_service_plan=plan)`. PostgreSQL owns
the archive transition journal and cluster reload. Redis key and channel
inventories pass together through the same widen/narrow transition owner.

`server/manage.py` receives the stdin envelope and routes lifecycle, backup, and
upgrade commands under the owning locks. Certificate and backup provisioners
consume the same instance-bound `bootstrap-secrets.json`. Reports project public
state; private operation receipts stay beneath the private instance directory.
Tool inventory requires every runtime module, range file, and service/nginx
template, and the release source policy includes each exceptional asset by exact
path. Removing a required component makes the bundle incomplete before install.

<a id="large-upload-ingress"></a>
## Large-upload ingress

The environment profile accepts an optional `uploads` object.
Install the bundle with reviewed `tools-plan` and `tools-apply` before bootstrap.
The tool upgrade alone does not enable a route or modify an active application's
configuration. Declare upload resources before the instance's first configuration.
Changing an already configured instance's upload allocation requires a separate
reviewed migration; bootstrap refuses that change with `upload_profile_change`.

This one-HTTP-process example permits a 512 MiB file with 8 MiB for multipart
framing and fields. Literal paths are exact decoded nginx locations. List every upload
alias explicitly; ordinary routes retain the 25m body limit and 120s upstream
read-idle timeout.

```json
"uploads": {
  "schema": 1,
  "routes": ["/attachments/video"],
  "body_bytes": 545259520,
  "file_bytes": 536870912,
  "request_slots": 4,
  "proxy_slots": 4,
  "attachment_slots": 2,
  "staging_slots": 2,
  "staging_object_bytes": 1073741824,
  "request_total_seconds": 1800,
  "attachment_total_seconds": 1200,
  "storage_total_seconds": 900,
  "proxy_read_idle_seconds": 1860,
  "client_body_idle_seconds": 60,
  "proxy_send_idle_seconds": 60,
  "send_idle_seconds": 60,
  "connect_seconds": 10,
  "pools": {
    "proxy": 67108864,
    "request": 3221225472,
    "attachment": 2147483648,
    "staging": 3221225472,
    "small": 268435456
  }
}
```

The application must register matching paths, file limits, encoded body
limits, and total deadlines using `MultipartAdmission`, `BodyLimit`, and `Timeout`.
The [HTTP upload guide](http-uploads.md#admit-large-multipart-requests-before-capture)
shows the typed assembly. Confirm that each path has a body-accepting method,
such as POST, PUT or PATCH, and review the runtime route and generated nginx
location together before advertising the endpoint. Ingress declarations select
paths; application routing still owns methods, authentication and authorization.

The release archive has no required, complete route inventory. Its `manifest.json`
describes payload files and deployment topology. The build carries the executable,
configuration and public assets, plus explicitly declared artifacts. Generated
OpenAPI or contract files are not guaranteed archive members or complete listings
of runtime routes. Release planning therefore does not claim a route drift check.
Automating this check needs a versioned, release-bound inventory of every registered
method and path, including private routes, with body acceptance metadata.

### Parameterized upload routes

Declare a resource-scoped endpoint with the router's single-segment syntax:

```json
"routes": ["/api/v1/resources/{resource}/media"]
```

Upload templates and literal-only routes are available with generation-19 or later
clients and hosts. Install the host bundle before bootstrap. Ordinary instances keep their
configured upload allocation fixed. Stored instance generation floors carry forward
through rollback and recovery.

Parameter names use `[A-Za-z_][A-Za-z0-9_]*` and must be unique within a route.
The deploy tool consumes the syntax exported by the router's
[`internal/httppath` parser](../../internal/httppath/pattern.go), regenerated with
`go generate ./internal/httppath`. A trailing slash is exact: `/media` and
`/media/` are separate declarations. Catch-all parameters are not supported.
Each parameter matches one non-empty segment of at most 1024 decoded bytes,
excluding `/`, control characters, `.` and `..`. A profile permits at most 32
routes, 2048 UTF-8 bytes per route, and eight parameters per route. Query strings
and operator-supplied regular expressions are not route syntax. Routes cannot
overlap `/.well-known/`, including templates whose first parameter could match
that reserved prefix.

Literal declarations keep `location =` rendering. A template produces one
case-sensitive `location ~` with an anchored expression. Literal segments are
regex-escaped, then the whole expression is quoted for nginx. Only the tool's
fixed segment expression expands a parameter. Overlapping templates and literals
are rejected in either declaration order, so nginx regex order cannot select a
different upload policy. The ordinary `/` prefix keeps the default 25m limit.

Nginx selects locations using its decoded, normalized URI. The generated server
explicitly keeps `merge_slashes on`. Template locations require an origin-form
target, `/path` with an optional `?query`, in the original `$request` line.
The allow-list accepts ASCII letters, digits, `-._~!$&'()*+,;=:@`, slash separators
and valid `%HH` triplets. Query values also allow `/` and `?`. Other characters,
including non-ASCII text, must be percent-encoded. Raw `#`, backslash, spaces,
NUL and control bytes are refused, as are absolute-form targets such as
`http://example.test/path`. Checking `$request` preserves the target form that
`$request_uri` can lose. HTTP 1.0, 1.1, 2.0 and 3.0 request lines are supported.

Path segments additionally exclude encoded slashes and controls, doubled slashes
and dot segments, including percent-encoded dots. A target that fails this check
receives HTTP 400 if it selects a template location. Paths outside the template
keep the default limit. Query values do not participate in path normalization or
segment limits, but must satisfy the query allow-list. Literal locations keep
their existing decoded path behavior. See nginx's
[location rules](https://nginx.org/en/docs/http/ngx_http_core_module.html#location).

The exported grammar declares `utf8_required: true` and
`upload_ingress_utf8_enforced: false`. Ingress matches decoded bytes without a
PCRE UTF-8 mode. The Go router's `validateParameterText` and `httppath.ValidText`
reject invalid UTF-8, such as `%FF`, after ingress has admitted the request body.
Such requests retain the same connection-slot, body-size and segment-length
limits as a valid but nonexistent resource ID. Portable UTF-8 enforcement in
nginx has not been verified across both supported Ubuntu releases.

### Provision the upload filesystems

Provision five distinct, writable ext4 or XFS filesystems at
`/var/lib/foundry/uploads/<instance>/{proxy,request,attachment,staging,small}`.
Use dedicated, fully allocated block volumes with capacity reserved underneath
the filesystem. Thin provisioning is not compliant: overcommit breaks the
per-pool capacity guarantee, so one pool can exhaust storage promised to another.
This version supports sized volumes;
project-quota provisioning is not implemented. Separate directories or bind mounts
on one filesystem do not qualify. Planning never formats, mounts, or resizes a
volume, and it refuses missing, read-only, aliased, or oversized mounts.

Each `pools` value is the maximum filesystem capacity in bytes, not its current
free space. Mounted usable capacity must exceed the corresponding live budget
and stay within this maximum. Include filesystem metadata and retained cleanup
headroom. Request capacity is `request_slots × body_bytes`. Attachment capacity
is `attachment_slots × file_bytes` per declared service process. Staging capacity
is `staging_slots × staging_object_bytes` per declared service process. The planner
multiplies the last two by the number of topology roles. Increase their volume
sizes for HTTP, worker, and scheduler together. Replicas and overlapping deployment
generations need additional independent allocations. Published local data needs
its own capacity beyond the disposable staging budget.

Mount parents remain root-controlled. Bootstrap creates a mode-0700 `data` child
on every volume. The proxy child belongs to `www-data`; other children belong to
the isolated instance account. All application service roles receive explicit
`ReadWritePaths` under `ProtectSystem=strict`. Runtime validation checks mount
identity, size, permissions, and service-identity writability before activation.
A full large volume cannot borrow space from the small volume. Nothing sweeps
retained files to make an unhealthy deployment pass.

For one server with one HTTP role, one extra empty block volume of at least
12 GiB can hold five thick LVM logical volumes. The sizes below match the example
profile's pool maxima. They exceed `minimum_bytes`: 128 KiB for proxy, 2080 MiB
for request, 1024 MiB for attachment, 2048 MiB for staging, and 2 MiB for small.
Filesystem metadata and reserved blocks reduce writable capacity, which the
planner checks after formatting. Increase attachment and staging allocations
and profile maxima if the topology declares more roles.

Use only a new, empty volume dedicated to this instance. Replace the device and
instance placeholders, and confirm that the volume contains no existing data
before running the formatting commands. These are administrator provisioning
steps, not commands the deploy tool runs:

```sh
upload_device='/dev/disk/by-id/<new-empty-upload-volume>'
upload_instance='<registered-instance-name>'
upload_vg='foundry_uploads_example'
sudo pvcreate "$upload_device"
sudo vgcreate "$upload_vg" "$upload_device"
for upload_spec in proxy:64M request:3G attachment:2G staging:3G small:256M; do
	upload_pool=${upload_spec%%:*}
	upload_size=${upload_spec#*:}
	upload_lv="/dev/$upload_vg/$upload_pool"
	upload_mount="/var/lib/foundry/uploads/$upload_instance/$upload_pool"
	sudo lvcreate --type linear --size "$upload_size" --name "$upload_pool" "$upload_vg"
	sudo mkfs.ext4 "$upload_lv"
	sudo install -d -o root -g root -m 0755 "$upload_mount"
	upload_uuid=$(sudo blkid -s UUID -o value "$upload_lv")
	printf 'UUID=%s %s ext4 defaults,nodev,nosuid 0 2\n' "$upload_uuid" "$upload_mount" | sudo tee -a /etc/fstab
	sudo mount "$upload_mount"
done
```

Keep every parent directory root-owned and non-writable by group or others.
Review `/etc/fstab` before rebooting. Planning uses `findmnt --mountpoint` to
require each exact mount, a distinct device number, writable ext4 or XFS, and
no bind alias. `statvfs` checks writable capacity above the admission budget and
filesystem size at or below the profile maximum. Runtime checks also verify the
mode-0700 `data` child and its service owner's ability to write. The tool does
not inspect LVM's allocation type or the underlying provider's physical reserve;
the administrator must establish the thick, non-overcommitted backing.

Runtime configuration comes from one derivation in
[`uploads.py`](../../tools/deploy/lib/uploads.py):

| Runtime setting | Owner and use |
| --- | --- |
| `TRANSPORT__UPLOAD_DIRECTORY` | Small-upload root, the small volume's `data` child |
| `APP__HTTP__UPLOADS__SMALL_DIRECTORY` | Typed small-request directory for `MultipartDirectory` |
| `APP__HTTP__UPLOADS__REQUEST__DIRECTORY`, `MAX_ACTIVE`, `MAX_BYTES` | `http.UploadSettings.Request` passed to `NewUploadPool`; `MultipartAdmission` binds its directory |
| `APP__HTTP__UPLOADS__BODY_BYTES`, `FILE_BYTES`, `TIMEOUT` | Encoded/file ceilings and total route deadline |
| `APP__FEATURES__ATTACHMENTS__CONFIG__TEMP_DIRECTORY`, `TIMEOUT` | Attachment preparation spool root and total operation deadline |
| `APP__HTTP__UPLOADS__ATTACHMENT_MAX_ACTIVE` | Large-policy sublimit consumed by the attachment admission owner |
| `APP__HTTP__UPLOADS__STAGING__DIRECTORY`, `MAX_ACTIVE`, `MAX_BYTES` | Separate local staging allocation consumed by the adapter owner |
| `APP__HTTP__UPLOADS__STORAGE_TIMEOUT` | Total publication deadline applied to the application's explicitly selected disk |

Configured application assembly maps `AttachmentMaxActive` into
`attachments.Config.MaxLargeActive`. It must be smaller than `MaxActive` to reserve
small mutation capacity. For a named local disk whose managed root equals
`Staging.Directory`, assembly applies `local.Config.Staging` through the named
storage settings and applies `StorageTimeout`. Unselected disks keep their own
policies. Advanced composition must pass these settings to the corresponding
manager and selected adapter explicitly, as the deploy fixture does.

The local adapter stages and atomically publishes inside its managed root; the
staging directory is that root, not a cross-filesystem temporary directory. Its
large-write pool reserves payload bytes and slots before reading input. Unknown
lengths reserve `MaxObjectBytes`; known sizes at most `SmallObjectBytes` bypass
that pool. Configured deployment assembly sets the small bound to the attachment
buffered ceiling. Disk `MaxActive` must exceed staging `MaxActive`. Retained failed
cleanup remains charged until prune removes it; startup accounts for interrupted
staging. Reserve space for record overhead and published objects as well. Small
publications need a separate disk on the reserved small volume when they must
survive a full large volume.

HTTP request reservations retain their existing `NewUploadPool` cleanup contract.
Directory provisioning and passing unit tests do not certify resource isolation;
the container saturation and quota scenarios remain required. The shared R2
conditional-write restriction remains independent of ingress configuration.

The shared nginx zone limits aggregate uploads across workers and aliases for
one instance, including concurrent HTTP/2 streams. Each upload location returns
503 with `Retry-After: 1` on admission exhaustion. It sets
`proxy_request_buffering off`, `proxy_http_version 1.1`, `proxy_buffering off`,
and `proxy_next_upstream off`. Chunked bodies use the same unbuffered upstream
path. The proxy's residual `client_body_temp_path` has its own quota. Unexpected
whole-body buffering is an acceptance failure, not a reason to expand that quota.

`request_total_seconds` bounds the whole application request from admission.
Attachment and disk totals must fit within it. `proxy_read_idle_seconds` must be
larger than the route total to permit silent storage publication. The example
permits 30 minutes of application work and 31 minutes between upstream reads.
Client-body, upstream-write, and downstream-write timers each bound inactivity;
continuous progress does not reset the application's total deadline. Connect time
has its own bound. Keep cleanup attempts on their separate contexts. Do not send
success headers or fake progress bytes before commit to keep a proxy alive.
Coordinate any outer CDN or load balancer with the same body and silence limits.

After an upstream response, nginx can keep reading and discarding an unfinished
client body. Upload locations set `lingering_time` to
`min(5, request_total_seconds)` seconds and `lingering_timeout` to the smaller of
that value and `client_body_idle_seconds`. This bounds post-response draining and
the associated proxy-slot retention; ordinary locations keep their existing
behavior. Trickle acceptance measures the application's upload slot returning to
its baseline within the route deadline window, with a 408 or connection close.
Client completion time includes nginx draining and is recorded separately.

Acceptance of this upload profile must exercise the rendered proxy, including a successful
publication silent for more than 120 seconds, progressing, stalled, and trickling
clients, fixed-length and chunked bodies, disconnects, and direct application
requests. Independently saturate every pool and fill each test-owned volume.
Verify cleanup accounting, bounded proxy occupancy, and continued small JSON,
small multipart, and small attachment publication. Unit rendering and filesystem
fixtures do not establish those host or provider results.

Run current `tools-plan`, review its changes, then run `tools-apply` before
deploying a release that uses this upload profile. An application-only deploy does
not upgrade the host tooling. Hosts below generation 19 must first reach the
supported upgrade floor. Preserve the ordinary deploy and readiness steps after
the tools upgrade.

Do not interpret generated paths or a
passing nginx render test as certification of small-request isolation under full
downstream quotas. R2 conditional multipart create and replace support objects up to `MaxObjectBytes`.
