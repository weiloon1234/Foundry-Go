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
project identity and certificates in the files listed below apply to both.

<a id="agent-entry"></a>
## Agent entry

- [Declare host capabilities](host-capabilities-declarations.md#recipe-declarations)
- [Invoke pinned deployment tools](#recipe-deploy)
- [Probe release storage](deployment-storage.md#recipe-storage-probe)
- [Upgrade the host tools after a new framework pin](deployment-releases.md#recipe-upgrade-tools)
- [Prepare readiness](production-operations.md#recipe-startup-readiness)

## Task files

Read the row for your task and the file it names. Each file works alone and links the others where it depends on them. Files marked "contributor" are for framework work, not for applications.

| Task | Where | Reader |
| --- | --- | --- |
| Deploy, restart, stop, read status, logs, migration status, maintenance mode, server shell, host report | this file (Invocation, Host report) | operator |
| Declare project identity, environment profile and topology schema 1; validate offline in CI | [deployment-declarations.md](deployment-declarations.md) | application agent, operator |
| Roll back, change configuration, rotate encryption keys, upgrade the tool bundle | [deployment-releases.md](deployment-releases.md) | operator |
| Register the storage probe; declare R2 attachment disks | [deployment-storage.md](deployment-storage.md) | application agent, operator |
| Supply bootstrap secrets; replace backup keys, age recipients or the DNS token | [deployment-credentials.md](deployment-credentials.md) | operator |
| Host layout, PostgreSQL, Redis, foreign services, capacity, Cloudflare and certificates | [deployment-host-services.md](deployment-host-services.md) | operator |
| Backups, restore drills, point-in-time recovery | [deployment-backups.md](deployment-backups.md) | operator |
| Recover onto a replacement host | [deployment-recovery.md](deployment-recovery.md) | operator |
| Large-upload ingress and upload volumes | [deployment-uploads.md](deployment-uploads.md) | application agent, operator |
| Custom services, host capabilities, numbered copies | [host-capabilities.md](host-capabilities.md) | application agent, operator |
| Container and VM acceptance, bundle interfaces | [deployment-acceptance.md](deployment-acceptance.md) | contributor |

## Prepare a new server

On Ubuntu 24.04 or 26.04, update the installed packages before bootstrap or recovery.
Use an SSH account with noninteractive sudo access.
Foundry only installs new packages and refuses an apt transaction that would change an
installed dependency. See [package installation](deployment-host-services.md#postgresql-redis-and-foreign-services).

```sh
if command -v cloud-init >/dev/null; then cloud-init status --wait || true; fi
sudo -n env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 update &&
sudo -n env DEBIAN_FRONTEND=noninteractive apt-get -y --no-remove -o DPkg::Lock::Timeout=600 \
  -o Dpkg::Options::=--force-confold -o APT::Get::Always-Include-Phased-Updates=true dist-upgrade &&
apt list --upgradable
```

On a server created minutes ago, first-boot initialization (cloud-init) can
still be using apt; the first line waits for it to finish. The lock timeout
lets apt wait up to ten minutes for another package run, such as unattended
upgrades. The upgrade keeps locally modified configuration files. If an upgrade requires
removing a package, it stops so the operator can resolve the dependency.
Resolve any remaining upgrades or holds before continuing. Reboot if required,
then reconnect over SSH.

```sh
if [ -f /var/run/reboot-required ]; then sudo -n reboot; fi
```

Configure UFW when the application declares public TCP listeners. UFW is
recommended for other instances. Run the whole firewall block in one SSH session so it allows
the management port before enabling UFW. For a CDN-only origin, replace the general
443 allow below with one allow for each permitted CDN source range. The last
field of `SSH_CONNECTION` is the server port for that connection. By default,
`sudo -i` and `sudo bash` discard `SSH_CONNECTION`, so the block exits before
making changes in those shells. Use dual-family UFW (`IPV6=yes` in `/etc/default/ufw`).
Prepare review for public TCP listeners requires the `nft` executable from
`nftables` before bootstrap installs any packages. The tools do not include it
in their platform package plan.

```sh
(
  set -eu
  : "${SSH_CONNECTION:?Run this in the server SSH session}"
  ssh_port=${SSH_CONNECTION##* }
  sudo -n env DEBIAN_FRONTEND=noninteractive apt-get -y -o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confold install ufw nftables
  sudo -n ufw allow "${ssh_port}/tcp"
  sudo -n ufw default deny incoming
  sudo -n ufw default allow outgoing
  sudo -n ufw default deny routed
  sudo -n ufw allow 443/tcp
  sudo -n ufw --force enable
  sudo -n ufw status verbose
)
```

The HTTPS site needs TCP 443 on each address family its clients use. To serve
the HTTP redirect as well, run `sudo -n ufw allow 80/tcp`. Certificate issuance and renewal use
Cloudflare DNS. A cloud firewall must allow the same intended ports and source
ranges. Foundry cannot inspect it from the host.

Prepare refuses with `firewall_inactive` when declared public TCP listeners need
active, boot-enabled UFW. Prepare warns with `firewall_https_closed` when active
UFW drops direct inbound TCP 443 on both IPv4 and IPv6. This observation covers
packets reaching the host's input filter on that port. A tunnel or redirect can
deliver traffic another way, and the host cannot establish public reachability.
Foundry never adds a persistent allow for its own listener ports.
See [runtime listener rules](host-capabilities-operations.md#runtime-listener-rules).

For large uploads, [provision the upload filesystems](deployment-uploads.md#provision-the-upload-filesystems).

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
| `ACTION=reconcile make deploy` | Settle an operation that failed or was interrupted without a proven result. It starts the roles that should run; [on a feature instance](host-capabilities-troubleshooting.md#recover-from-a-failed-or-interrupted-operation) it starts nothing |
| `ACTION=config make deploy` | Submit up to 16 related configuration values together |
| `ACTION=report make deploy` | Read the public host report without sudo |
| `ACTION=sync make deploy` | Show the local profile and topology diff against the registry |
| `ACTION=capacity make deploy` | Review and apply RAM-based PostgreSQL and Redis sizing |
| `ACTION=nginx-connections CONNECTIONS=4096 make deploy` | Review and [raise the number of connections](deployment-host-services.md#connections-that-nginx-accepts) that nginx accepts, for every site of the server |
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
If it stopped while installing the host's first bundle, run it again with the
same Foundry-Go pin: a newer bundle cannot replace an unfinished first install.
Once the bundle is installed, to resume with a newer pin, run `tools-plan` and
`tools-apply` first. Otherwise the bootstrap plan stops with
`host_upgrade_required`.

Put a deployed instance into maintenance mode and resume it with:

```sh
ENVIRONMENT=production ACTION=down CONFIRM=yes make deploy
ENVIRONMENT=production ACTION=up CONFIRM=yes make deploy
```

Both actions show status and require confirmation. Register
`application.MaintenanceCommands()` in the active application's CLI registry
and configure a shared `maintenance.store` that uses neither the `null` nor the
`memory` driver.
The commands publish to that store, so other applications sharing the same
maintenance namespace also pause or resume. The tools read the live shared
record through `maintenance:status`, including changes made directly with artisan.
A release without `maintenance:status` is treated as serving.

On a standard instance, `ACTION=down` and `ACTION=up` stop and start no systemd
units: `http`, `worker`, and `scheduler` keep running and pause or resume new
admission through the shared `maintenance.store` (HTTP returns 503, workers
stop reserving new jobs, and the scheduler stops admitting new occurrences while
already-admitted work finishes). On a feature instance, `ACTION=down`
additionally stops and holds roles declared `maintenance: "stop"`, and
`ACTION=up` restores only eligible copies that remain enabled and either were
running before `down` or were added or enabled during maintenance;
a plain `ACTION=restart` while maintenance is active keeps applicable holds. To
stop every application process for data maintenance, run
`ACTION=stop CONFIRM=yes make deploy` without `ROLE`, then start declared roles
again with `ACTION=restart CONFIRM=yes make deploy` (and `ACTION=up` first if
shared maintenance is active on a feature instance so held copies start too).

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

Each fresh successful feature deploy can remove older host release directories.
A fresh rollback review returns `rollback_payload_absent` when its target directory is gone.
Deploy that source again to restore the payload. See [feature release retention](deployment-releases.md#feature-release-retention).

Config changes, encryption key rotation, and rollback preserve enablement. They
apply their change and restart only enabled roles, including during failure
recovery. With no enabled roles, they start nothing and retain `stopped`. With
only some roles enabled, they check those roles and retain `degraded`. They only
record full health after every declared role is enabled and ready. Their internal
stops never disable units, so interruption cannot silently change reboot behavior.
A web-only instance does not prepare or validate a disabled worker's connection.

A named restart enables and verifies only its selected role. Plain restart, and a
deploy on a standard instance, are the deliberate ways to start everything. Plain
restart enables every role; a standard deploy enables every role after readiness
succeeds. A feature deploy keeps disabled roles disabled. Failed deploy recovery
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
Buildx for release builds. The builder resolves Go from the app's `go.mod` and
Node from `engines.node` in `web/package.json`. The build reads that file even
when the app has no frontend. It builds `cmd/artisan`, packages
`config/deploy.toml`, and includes public assets and private source maps when
present. Existing `client` and `web` packages use their declared build scripts.
The module's build tools are mounted read-only separately from the app source.

A frontend build runs the code of its npm packages, so it has a container of its own. On
your computer the same packages run with your account, for example under `npm install`.
That container gets a copy of the source snapshot, the npm cache and a directory to hand
its output over. The Go build then starts from the snapshot again and takes from that output:

- `public/` and `storage/private-source-maps/<version>/`;
- the new files below `client/` and `web/`, so that Go code can embed a folder such as
  `web/dist`. The installed packages (`node_modules`) are not among them. A new file that a
  `//go:embed` line covers becomes part of the program, so keep such a line as narrow as the
  output that it needs.

Every other file is the one of the snapshot. The build is refused with
`frontend_changed_sources` and the name of the file when the frontend build

- writes outside `client/`, `web/`, `public/` and `storage/`;
- changes a file in `client/` or `web/` that Go code embeds and that is in the snapshot. Remove
  the output of a build from Git (`git rm --cached`) and let Git ignore it;
- changes a Go package below one of these folders, or adds a source file to it.

The builder compiles `cmd/artisan` and the declared application executables with as many
Go packages at once as the Docker engine has CPUs, but no more than one for each 2 GiB of
its memory. A release artifact's own build command sets its own limit. No compiler runs on
the server.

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
builder image. Both started with an empty Go build cache and compiled one package at a
time. Expect roughly five times the native build time. Acceptance and rehearsal host runs still require native
platforms; this support applies to compiling and packaging releases.

Caches are named `foundry-go-cache-<project-id>-<architecture>` for Go and
`foundry-npm-cache-<project-id>-<architecture>` for npm. Earlier versions kept both in
`foundry-cache-<project-id>-<architecture>`, to which npm packages could write. The tool
does not read that volume again and removes it after a completed build. A volume without the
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
command ran, bounded 8 KiB tails of `stderr` and, after a non-zero exit or invalid
output, of `stdout` (decoded leniently with control characters other than newline
and tab removed), and bounded per-target `problems` and unexpected-state
`migrations` when history needs reconciliation (at most 64 entries total across
both, each at most 1 KiB), then exits non-zero. The
failure text is the application's own console output and goes only to the operator
who ran the action; the host report never includes application output or logs.

This action requires host tools of the [current generation](deployment-releases.md#tool-protocol-and-upgrades); a host whose tools lack it is updated
with `ACTION=tools-plan` and `ACTION=tools-apply`. Like `config-keys` and `sync`,
`migrate-status` is unavailable while a tools upgrade is pending.

### Server shell

If the installed tools need an update, follow the [tool upgrade procedure](deployment-releases.md#tool-protocol-and-upgrades).
With a release deployed on the host, run:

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

## Host report

`ACTION=report make deploy` runs `foundry-host-report` without changing the selected
release or services. A privileged feature report can prepare the console binding
descriptor for its application probes. Every item in `problems` needs a look.
`complete` is false when there are any. Unknown
values are `null`, never zero or false.

| Field | Source | Problem codes |
| --- | --- | --- |
| `host.failed_units` | systemd failed units, at most 32 | `units_failed`, `failed_units_unavailable` |
| `host.network.public_listeners` | TCP ports listening off loopback, excluding verified confined sockets | `unexpected_public_listener` for a socket outside the declared public listener inventory, the verified external listeners and ports 22, 80 and 443, or `network_unavailable` if the observation fails |
| `host.network.external_listeners` | One row for each address of a declared [listener of another service](deployment-declarations.md#public-listeners-of-other-services), with its `state`: `verified`, `absent` or `owner_unverified`. A range also has `open_ports`, the number of its ports that the service has open. The field is `null` when the sockets cannot be observed. | `external_listener_absent` when nothing listens on a declared `port`; `external_listener_owner_unverified` when a process outside the service has the socket open, or its processes are not visible, as without root; `external_listeners_unavailable` |
| `host.network.firewall` | `ufw status`, root only | None: a cloud firewall cannot be seen from the host |
| `host.network.http_ports` | Root only. Active UFW input policy for TCP 80 and 443 under `ipv4` and `ipv6`. Each port is `open`, `closed` or `null` when unknown. The field is `null` when UFW is inactive or unavailable. | `firewall_https_closed` when 443 is closed on both families for an instance with a current release or feature selection, outside rehearsal, whose recorded status is other than `stopped`. See [Prepare a new server](#prepare-a-new-server). |
| `host.ssh` | `sshd -T`, root only: password login and root login settings | `ssh_password_login` |
| `host.resources` | Memory and disk | `memory_low` under 10% available; `disk_low` under 10% or 2 GiB available |
| `host.database_connections` | `possible`: what the `http`, `worker` and `scheduler` roles of all instances can open with the default pool. `accepted`: what PostgreSQL accepts from them. `null` before PostgreSQL is prepared. See [database connections](deployment-host-services.md#database-connections-of-all-instances). | None: a larger `possible` hurts only under load. `database_connections_unavailable` when an instance cannot be read |
| root report, selected instance `boot_admission.boot`, `boot_admission.open` | Exact units’ `active_state`, `result`, `invocation_id` and `exec_main_start_timestamp_monotonic` (microseconds as a decimal string). Each phase’s `last_failure` is null or contains `error_code`, UTC `failed_at` and `boot_id`. | `boot_coordinator_failed`, `boot_opener_failed` while that unit is failed |
| root report, selected instance `boot_admission.closure` | Private closure’s `state`, `recorded_boot_id` and UTC `observed_at`. An unavailable observer can return only `boot_admission.state=unknown`. | `boot_closure_missing`, `boot_closure_stale` when the coordinator has a recorded start this boot and a role is enabled |
| instance `certificate` | TLS handshake on 443 | `certificate_expiring` under 14 days; `certificate_invalid`, `certificate_check_unavailable`, `certificate_renewal_unverified`, `certificate_effective_renewal_unverified` |
| instance `backup` | Backup receipts | `backup_missing`, `backup_failed`, `backup_state_invalid`; `backup_stale` when the last complete backup is too old, or when the configuration changed after it. The `detail` names the second cause, and the next backup clears it |
| None | Root only: the storage settings of the application and of the backups | `backup_bucket_shared`, `backup_key_shared` when the application has the bucket or the access key of the [backup repository](deployment-storage.md#separate-storage-for-backups); `backup_access_unavailable` when the settings cannot be read |
| instance `migrations` | Live application `migrate:status`, root only (5-second limit, capped by remaining report budget) | `migration_status_unavailable` (detail: `The probe exceeded its 5-second limit. Run ACTION=migrate-status to see how long the command takes.` on probe timeout; `Run ACTION=migrate-status to see why.` for every other failure) |
| instance `maintenance` | Live application `maintenance:status`, root only (5-second limit, capped by remaining report budget) | `maintenance_probe_unavailable`; `maintenance_still_admitting` while a role that maintenance stops still runs under a down record |

The report runs as the SSH user of the operator. For the root-only rows run
`sudo foundry-host-report --pretty` on the server: a nonroot report leaves out their
problems, and their fields are `null`. Only maintenance adds a
problem there, and only when readiness is false, asking the operator to run the report
as root to distinguish maintenance from an outage. Both application console probes
(`migrate:status` and `maintenance:status`) use a 5-second per-probe limit capped by
the remaining report budget, while local host checks stay at 1 second. The report
never includes application output or logs; run `ACTION=migrate-status` to inspect
why migration status is unavailable or how long the command takes.

The report runs only when someone asks for it, and nothing alerts on a failed or missing
backup or certificate renewal. The tool sends no alerts.

## Fresh bootstrap on a rebuilt empty server

This procedure prepares a rebuilt, empty Ubuntu server from an existing
environment profile without restoring PostgreSQL data. To keep the replaced
server's database, credentials, and backup history, use `ACTION=recover`
instead; see [replacement-host recovery](deployment-recovery.md).

1. **Remove the conflicting SSH host key** for the replaced server when the
   rebuilt server keeps the same hostname or IP (`ssh-keygen -R <address>`, or
   `ssh-keygen -R '[<address>]:<port>'` for a non-default SSH port). Even with
   `host.host_id` cleared, SSH refuses a changed host key.
2. **Verify and install the rebuilt server's SSH host key** before connecting
   (for example, read its fingerprint from the provider console and add the
   verified key to `~/.ssh/known_hosts`). Limit: with `host.host_id` cleared to
   `null`, the first bootstrap connection uses `StrictHostKeyChecking=accept-new`
   and otherwise accepts whatever SSH host key answers at that address; nothing
   in the deploy tool distinguishes a rebuilt empty server from the address
   pointing at a wrong machine.
3. **Prepare the server** as in [Prepare a new server](#prepare-a-new-server):
   package update, reboot when required, and the firewall block.
4. **Clear `host.host_id` to `null`** in `deploy/environments/<env>.json` (and
   update `host.address` if the server's address changed). A bound profile
   meeting an empty server is refused to prevent duplicating an existing host
   UUID. (If a prior bootstrap on the old server was interrupted before
   finishing, also remove `.deploy/bootstrap/<instance-id>.json`.)
5. **Prepare an empty backup bucket** (or empty `/foundry` in the backup bucket).
   One repository path (`/foundry`) belongs to one cluster; backup configuration
   against a non-empty path without a readable stanza from this host refuses
   with `backup_repository_not_empty`, directing you to supply an empty bucket
   or, if the path holds a previous server's backups, recover them onto a new
   empty server (`ACTION=recover` requires an empty server without a registry).
   The prepare review does not inspect the bucket, because the backup tool is
   not installed yet; the refusal comes during apply, after PostgreSQL is
   installed and before anything is written to the bucket. After emptying the
   path, rerun the same prepare on the same server: it continues and keeps the
   assigned `host.host_id`. See [backups](deployment-backups.md).
6. **Mount upload volumes and remove old `data` directories**, if the profile
   declares `uploads`. All five pools must be mounted before planning; because
   the instance account does not exist yet during planning on a rebuilt server,
   any existing `data` child on the instance-owned pools (and `proxy/data` if
   `www-data` is absent or does not own it) fails with
   `upload_storage_ownership` whatever its numeric owner. After confirming the
   replaced server is stopped and no needed local files remain, remove the old
   `data` child on each instance-owned pool (`request`, `attachment`,
   `staging`, `small`) before `make bootstrap`; a `proxy/data` directory that
   is mode `0700`, writable, and owned by an existing `www-data` passes and may
   stay. To mount a volume that is already formatted, use the
   [reused volume steps](deployment-uploads.md#mount-a-reused-upload-volume).
7. **Run `ENVIRONMENT=<env> ACTION=prepare make bootstrap`** and supply the
   private bootstrap inputs. The tool assigns a new `host.host_id` and saves
   it to `deploy/environments/<env>.json`. For a production profile, commit
   the updated environment file before building a release. If the server's IP
   address changed, point externally managed DNS records at the new address
   (bootstrap issues its TLS certificate through DNS-01 validation and does not
   update application `A`/`AAAA` records).
8. **Deploy with `ENVIRONMENT=<env> ACTION=deploy make deploy`.** Leaving
   `.deploy/operations/`, `.deploy/builds/`, and
   `.deploy/releases/<instance-id>.json` in place is safe for bootstrap and
   `ACTION=deploy`: `ACTION=deploy` and `ACTION=status` refresh
   `.deploy/releases/<instance-id>.json` from the new server before building or
   selecting a release, `.deploy/builds/` holds no host UUID and is needed if an
   interrupted local build container remains, and `.deploy/operations/` only
   rejects an explicit reuse of an old `OPERATION` UUID. Only if you run
   standalone `make release` before the first `ACTION=status` or `ACTION=deploy`
   must you remove `.deploy/releases/<instance-id>.json` (or run `ACTION=status`
   first), because local release pruning refuses a status cache bound to the old
   `host_id`.
