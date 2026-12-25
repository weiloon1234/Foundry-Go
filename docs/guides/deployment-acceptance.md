# Deployment acceptance for framework contributors

Container acceptance, VM acceptance and the bundle interfaces the deployment tools rely on. Framework contributors read it; applications and operators do not need it.

## Container acceptance

`make deploy-tools-check` runs the tooling's service-free unit tests, and
`make verify` includes it. Container acceptance exercises real services.

Framework CI covers native amd64 in the
[Verify and security workflow](../../.github/workflows/verify.yml) on
`ubuntu-24.04` runners. Six independent cells cover Ubuntu 24.04 and 26.04,
each with `--fresh`, `--foreign --upgrade`, and `--fresh --feature-preview`,
with fail-fast disabled and a 60-minute timeout per cell. The
matrix runs on the weekly schedule, on manual dispatches, and on pushes that change
`tools/deploy/`, `tests/fixtures/deploy-acceptance/`, `.github/workflows/verify.yml`,
`.github/actions/near-ubuntu-packages/`, the application's side of the tools (`deployment/`
and the start check in `cli` and `internal/lifecycle`), `go.mod` or the `Makefile`.
Markdown and the fixture's generated files do not count. A push to a `release/*` branch,
a new or forced branch push, and a push whose changed files cannot be determined run it
too. Pull requests skip these longer service runs.
Each job builds its own archive, avoiding an artifact transfer and keeping
each cell self-contained. A native arm64 run of the same matrix is a
maintainer-run check.

Images and hosts under test keep the package sources of Ubuntu. In CI,
`.github/actions/near-ubuntu-packages` sends those downloads through nginx on the runner, which
takes them from the fastest of eight mirrors inside GitHub's data centres and falls back to the next
one and to Ubuntu's own servers.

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
and the opt-in upgrade phase from the oldest published release at `minimum_host_generation`.
From the framework checkout, build one Linux archive through the normal deploy builder and run both arm64 cells:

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

Each run divides its phases between two disposable hosts, `a` and `b`. They work side
by side and share only the S3 stand-in, where each has buckets of its own. Host `a`
changes the application and becomes the source of the recovery phases; host `b`
exercises the shared services. In a feature run, `a` changes copies, configuration and
maintenance, and `b` removes releases and is recovered. A failed phase ends its own host
only, so one run reports what both found. The log of a phase carries its host, such as
`a-roles.log`.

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
fixture. It supplies the oldest published release at `minimum_host_generation` (the
tools of that tag) through `--tools-root`.
The same candidate application archive serves both sets of tools.
The runner mounts that bundle read-only. It bootstraps and deploys both hosts with those
tools, then upgrades them through the candidate's `tools-plan` and `tools-apply` and
deploys normally. Equal bundle digests must produce an unchanged result and registry;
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

A disposable host, container or VM, holds the certificate renewal and backup timers
with the drop-ins in `HELD_TIMERS` of `tools/deploy/local/containers.py`. A phase
starts the scheduled run it tests. Started by the clock, a run would change the
registry or reload nginx between two steps of another phase.

A disposable container also reserves the ports of PostgreSQL and Redis in its kernel.
Both lie in the range that Linux gives to outgoing connections. A connection of a test
that got one, even a minute after its end, would keep the service from listening there.

The foreign fixture records configuration bytes, PostgreSQL and Redis PIDs,
data, and reachability before bootstrap and compares them after deployment and
recovery. T1 checks verified PostgreSQL TLS success before and after each
cross-instance denial, so an unavailable database cannot satisfy isolation.
Other phases cover scheduler occurrence, exact Redis grants, atomic key/config
changes, rollback replay, interrupted-switch reconciliation, backup freshness,
WAL replay, age recovery, attachment copies, nginx, and certificate renewal.
`acceptance_recover.py` then uses host `a` as the source A and creates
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
same rule as the container matrix; pull requests skip them), for Ubuntu 24.04 and 26.04. Per release,
each scenario runs in one job per topology. Recovery has a
130-minute job deadline and a 75-minute acceptance step; operator has a 105-minute job
deadline and a 50-minute step. The extra job time covers the runner's package
installation; `main` keeps those packages in the Actions cache for each set of installed runner packages. They boot the official Ubuntu
server cloud image with QEMU/KVM. [VM image inputs](../../tools/deploy/docker/vm-inputs.json)
pin each release's serial, immutable URL and SHA-256; the runner checks the digest
before boot. Every guest installs the updates published since its image, so an old pin
makes each job slower. Take a new serial and its digest from the release's signed
`SHA256SUMS`.

Both scenarios use fresh overlays for the deploy-acceptance fixture's schema-2 topology
(HTTP and two relay copies) and standard topology (HTTP, scheduler and worker).
The normal `cli.py` entry point uses real SSH and a passwordless sudo administrator.
The operator scenario bootstraps A and deploys two releases, which must
be healthy with every placed unit running. Three releases follow that must not go live:

1. One whose roles cannot start. The deploy is refused, and every unit of the live
   release keeps its process.
2. One that fails readiness, followed by reconciliation and rollback to a healthy release.
3. One whose second new migration fails. The error names it, `ACTION=reconcile` releases
   the instance, and a corrected release becomes healthy.

The second deploy and feature
rollback are confirmed after all CLI SSH sessions expire. The standard topology waits for
the two minutes after which the shipped CLI ends an idle session. For the feature
topology, the runner's private SSH wrapper shortens them to 15 seconds in the two
confirmed commands only. The sequence checks
status, logs and report, then tools-plan and tools-apply when needed. The feature
topology then reboots the guest and requires the instance to serve again with no
management action. The existing candidate fixture builder supplies the checkout's
module proxy; the transport is not mocked.

The first release build finds neither a builder image nor caches. The runner starts it
beside the first boot, from a copy of the fixture with the same project, and every later
build waits for it. Its failure ends the run.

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
rollback. On a standard instance that was reconciled after the failed migration it names
only `migration_status_unavailable`, because the release that runs again does not know
the migration that stays applied. The CLI report must contain only the exact expected unprivileged findings. For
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
preinstall the framework's dependencies. `fwupd-refresh.service` downloads from a
server outside the test at a random time, so a report may show it as a failed unit;
any other failed unit fails the test. No real Cloudflare, R2 or managed DNS is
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
saves redacted serial logs. Before SSH starts, the guest seed's first `bootcmd` entry writes
the `DefaultEnvironment=FOUNDRY_DISPOSABLE_HOST=1` drop-in and re-executes the service manager, so no
login can overlap the re-execution; the runner then asserts that `systemctl show-environment` carries the
variable. Each guest also runs a read-only, bounded diagnostic that writes marked `FOUNDRY-BOOT-DIAG`
blocks (SSH socket and service state, SSH journal, effective sshd limits, account, cloud-init, load, manager
re-execution, jobs, sessions and the user manager) to its serial console. The runner stops it once SSH
is ready. A guest that never answers SSH is
booted once more from a fresh disk and seed; each failed attempt copies the redacted blocks into `steps.log`
and keeps its serial log. CI uploads only its explicit public log allowlist on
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
Tool inventory collects `protocol.json`, the `lib/` and `server/` files and the
shipped rehearsal files. It requires the files listed as `REQUIRED_FILES` in
`lib/upgrades.py`, so list each required runtime component there. The release
source policy includes each exceptional asset by exact path. Removing a listed
component makes the bundle incomplete before install.
