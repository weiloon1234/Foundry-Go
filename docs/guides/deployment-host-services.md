# Host layout, shared services and certificates

What the tool installs and owns on a host: registry and paths, PostgreSQL, Redis, foreign-service rules, RAM-based capacity, and Cloudflare and certificate handling. Operators read it when preparing a server or diagnosing host state.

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
| `/usr/local/sbin/foundry-postgresql-dpkg-hook` | Standalone POSIX shell APT dpkg hook restoring active PostgreSQL across package runs |
| `/etc/apt/apt.conf.d/99foundry-postgresql` | APT `DPkg::Pre-Invoke` and `DPkg::Post-Invoke` hook configuration |
| `/usr/local/bin/foundry-host-report` | Nonroot report entry point |
| `/opt/foundry/<name>/releases/<release>/` | Immutable application artifacts |
| `/opt/foundry/<name>/current` | Active application release pointer |
| `/var/lib/foundry/apps/<name>/` | Application-owned durable working directory |

Mutating operations take the host lock before the instance lock. A second
deployment or scheduled backup waits up to 10 minutes for the running one, then
fails with `operation_locked` without changing anything. The certificate renewal
timer runs Certbot directly, without these locks.

The Linux account is `<project>-<environment>`. Database names use `f_` followed
by the instance UUID's 32 hexadecimal digits. Redis usernames use
`foundry-<instance UUID>`. The allocator selects HTTP ports from 8100 through
8999. Registry allocations bind these resources to UUID ownership markers.
Spelling alone never authorizes reuse.

Control paths reject symlink ancestors. Validated `current` pointers are explicit
exceptions. Atomic publication sets owner, group, and mode on the temporary file
and fsyncs it before replacement, then fsyncs the parent directory. An unchanged write must
match both content and metadata.

## PostgreSQL, Redis, and foreign services

The tool installs distro packages only as pure new installs and never upgrades,
reinstalls, or removes an installed package, so it cannot change a foreign service's
dependencies. Follow [Prepare a new server](deployment.md#prepare-a-new-server)
before bootstrap or replacement-host recovery. A phased update left pending can
still be needed by a new dependency. If apt proposes changing an installed
package, `package_plan_refused` identifies the package and the versions involved.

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

The Foundry PostgreSQL cluster keeps `start.conf` set to `manual` so Ubuntu's
`postgresql.service` umbrella does not claim startup ownership. Because Ubuntu's
`postgresql-<major>` package scripts stop every `postgresql@<major>-*` cluster
during a point-release upgrade and only restart `auto` clusters through the
umbrella, Foundry installs two owned files outside the immutable tool bundle:
`/etc/apt/apt.conf.d/99foundry-postgresql` (root-owned, mode 0644) and
`/usr/local/sbin/foundry-postgresql-dpkg-hook` (root-owned, mode 0755). The APT
fragment registers `DPkg::Pre-Invoke` and `DPkg::Post-Invoke` commands that
invoke the POSIX shell helper and end with `|| true` so a hook never fails a
package transaction. Every `systemctl` call in the helper runs under a short
`timeout` (10 seconds, escalating to `SIGKILL` after 2 seconds) so a stalled
manager cannot block package work. The hook depends on `timeout` and `stat` from
`coreutils` on `PATH` and does nothing if either utility is absent, and each
`systemctl` call is cut off after that bound. Before
dpkg runs (`pre`), if `postgresql@<major>-foundry.service` is confirmed active,
the helper creates the marker `/run/foundry-postgresql-dpkg/postgresql-was-active`
inside a root-only mode-0700 directory directly under `/run` (emptied on boot);
otherwise it removes the marker. After dpkg finishes (`post`), if the marker is
a regular file inside that validated root-only directory, the helper removes it
and—only when the Foundry unit is enabled and confirmed `inactive`—runs
`systemctl start --no-block postgresql@<major>-foundry.service`. It never resets
a failed unit, never restarts an already-active unit, and never touches any other
cluster or unit. The state restored is the state when the package run began: a
cluster stopped before a run stays stopped, while one stopped by an operator
during a run may be started again when the run ends. The hook covers package runs
through `apt` (including `unattended-upgrades`), not a direct `dpkg -i`. A
rehearsal host gets the hook too when its recovered cluster becomes managed.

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
`/etc/foundry/cloudflare/zones/<zone-id>.ini`, root-owned mode 0600. After an
instance of the zone completes its certificate step, bootstrap does not replace
the token; use `ACTION=dns-token-rotate`. Before that, a corrected token that
resolves the same zone replaces the stored one.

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
changes `/etc/letsencrypt` or manages the distro `certbot.timer`. Certificate
readiness checks apply only inside Foundry's namespace. Provisioning requires
a renewal dry-run with deploy hooks. After valid production issuance, a failed
dry-run is deferred only when a separate probe of the Let's Encrypt staging
directory fails to connect, times out, or returns HTTP 5xx. Other dry-run failures
remain fatal. A deferred check prints a warning and journals `renewal_deferred`
on the instance certificate entry. The renewal timer continues unchanged.

While deferred, the host report raises `certificate_renewal_unverified` and sets
`complete` to false. The certificate output includes the last check time and safe
failure detail. The next deploy retries, including an unchanged-release deploy; a
[feature instance](host-capabilities.md) retries after its deploy succeeds.
A successful retry clears the marker. A failed retry preserves the problem and
updates its detail without failing deployment. `dns-token-rotate` still requires
successful dry-runs for every affected instance.

Container acceptance uses a guarded synthetic CA path described in [container acceptance](deployment-acceptance.md#container-acceptance). It does
not call Cloudflare or Let's Encrypt and cannot establish real DNS-01 provider
acceptance.

## Troubleshooting

### Readiness returns 503 while the application is running and PostgreSQL is inactive

- **Symptom:** The application HTTP unit stays active and `/health/live` succeeds,
  but `/health/ready` returns HTTP 503. `ACTION=report` shows
  `shared_services.postgresql.active` as `inactive` (or `failed`). With a tool
  bundle that contains the APT hook, both `ACTION=report` and `ACTION=status`
  include a `shared_service_inactive` problem naming `postgresql` and
  `postgresql@<major>-foundry.service`. A bundle without the hook does not report
  `shared_service_inactive`, and an unattended `postgresql-<major>` point upgrade
  on such a host can leave the `manual` cluster stopped.
- **Check:** Run `ENVIRONMENT=production ACTION=report make deploy` (or
  `ENVIRONMENT=production ACTION=status make deploy`) and inspect
  `systemctl status postgresql@<major>-foundry.service` and
  `journalctl -u postgresql@<major>-foundry.service -n 50` on the host. Confirm
  whether `/etc/apt/apt.conf.d/99foundry-postgresql` and
  `/usr/local/sbin/foundry-postgresql-dpkg-hook` are installed.
- **Recovery:** Start the Foundry cluster directly on the host:

  ```sh
  sudo systemctl start postgresql@<major>-foundry.service
  ```

  Verify `ENVIRONMENT=production ACTION=report make deploy` clears the PostgreSQL
  `shared_service_inactive` finding (leaving any unrelated service findings intact)
  and readiness returns 200. If the host's tool bundle has no APT hook, apply the
  bundle of your framework pin with `ACTION=tools-plan` and
  `ACTION=tools-apply` (see
  [tool protocol and upgrades](deployment-releases.md#recipe-upgrade-tools)).
