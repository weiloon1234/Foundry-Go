# Host capabilities: numbered copies

Declaring, selecting, rolling back and consuming numbered copies of a custom role. Application agents and operators read it when a role runs more than once.

## Numbered copies

Set a custom executable role's count in profile 3 `placement`:

```json
{"placement": {"http": 1, "relay": 3, "worker": 1}}
```

A count of zero means unplaced. Wrappers are unsupported.

Copies have stable ordinals from 1 through the count. `ROLE=relay` selects every
placed relay copy. Each copy gets its own systemd unit, private TCP allocation,
config view, seed files, and persistent state directory. Copy 1 uses the singleton
paths; later copies use `relay@2`, `relay@3`, and so on under the instance's service
runtime and state trees. Unix listeners keep the declared socket name for copy 1
and append `@2`, `@3`, and so on for later copies. Shrinking and growing never
renames surviving copies. Persisted selections, descriptor leaves, reports and
copy displays use the same `role` or `role@N` key. Private snapshot keys append
`.secret` to that key. Socket leaves apply the same suffix to the declared name.
Systemd custom units retain `foundry-app-<instance>-<role>@<ordinal>.service`,
including `@1`, because the ordinal is the template instance. Environment variable
keys retain uppercase underscore components required by the configuration interface.
Existing copy-1 maintenance markers retain `<role>-1.hold`; new copies use
`<role>@N.hold`. These exceptions preserve deployed singleton contracts.
Use `{"copy_number": "self"}` in typed arguments or
environment references for the decimal ordinal; JSON field bindings receive an
integer.

Copies of one role run under the same service account on one host. A program with
its own single-instance check, common in desktop and GUI applications, treats copy
2 as a duplicate of copy 1. Add the program's multi-instance flag to the role's
arguments. For OBS Studio this is `--multi`. Without it, a headless copy waits on
the "already running" dialog before it logs anything or opens its listener, and
readiness fails.

Role-level network confinement and shared-directory grants apply to every copy.
If regrowth restores a deliberately disabled copy, dependents that cannot remain
in the running selection enter the reviewed stop scope. Their exit and network
closure must be proved before the transition can complete.

Readiness verifies each copy's process, listener ownership, stability, and BPF
attachments where confinement is declared. Dependencies include every prerequisite
copy. Units at the same dependency level are queued together without blocking.
Each unit's readiness timeout starts at its own systemd monotonic process-start
timestamp and includes its stability proof. Each selected unit has its own
observer thread and at most one open probe socket, bounded by the 256-unit
instance cap. Network probes never wait for another unit's observer. Only short
local inspections (`systemctl show`, `ss`, and related status commands) share a
16-slot semaphore; their existing timeouts include time waiting for a slot.
Failed inspections release that slot before persisting safe command metadata.
Thread and file journal locks share the remaining inspection deadline, and both
waits honour cancellation. If the deadline expires or cancellation prevents a
write, the caller still receives `command_failed` with a notice that the journal
entry was not recorded. Inspect the failed command privately on the host.
Each unit has its own probe cadence and stability window. A unit that finishes
early remains under observation while slower peers finish; a lost probe or changed process invalidates
its proof. Failure or deadline expiry closes active probe sockets, kills and
reaps owned command groups, and joins every worker before returning. Every worker
outcome is collected. Specific inspection or confinement errors take precedence
over generic readiness failure, in inventory order, including errors raised
during cancellation. Concurrent command failures append to the private journal
under thread and file locks. Consumers start only after their prerequisites pass.
The last level is watched together with every unit that keeps running, so one
stability window proves the whole running set. Until the last level is proved, a unit
that ran before and misses a probe must hold a new window within its own readiness
timeout; after that, a missed probe ends the wait. Each opening step then requires the same processes to be ready. When the
set was last seen ready longer ago than one window, for example because a certificate was
issued, the step watches it for a whole window again. One more window with the routes
open precedes the commit.
Startup and final readiness still share one overall 90-second deadline.

Build the changed profile into a release archive, then review and activate its
release plan. The archived target profile owns the counts. The plan shows added,
removed, changed, and retained copy identities. Growing allocates and starts the added
copies; copies with unchanged effective specifications keep their process and
allocations. Shrinking stops the highest ordinals first, proves their cgroup,
main PID, control PID, jobs, and children have exited, then removes their unit
files and runtime views. Private reservations remain protected by the existing
network closure and old-reference rules. Persistent state and seed files are
retained, including when a copy is later added again. An uncertain stop leaves
resources retained for reconciliation.

Stop-time cleanup validates the invocation's pinned launch record and unit cgroup
even after the copy leaves the selected profile. Admission, preparation, and running
hooks still require a selected or retained origin. Before removing a proven-stopped
unit, shrinking records any failed state in the private operation journal, resets
only that unit's failure, and verifies it is inactive. Failed resets retain its
unit file and runtime views for reconciliation.

## Select and inspect numbered copies

For a placed numbered role, `ROLE=relay` selects every copy. Add `COPY=2` to
select only its second copy for stop, restart, or logs:

```sh
ENVIRONMENT=production ACTION=stop ROLE=relay COPY=2 make deploy
ENVIRONMENT=production ACTION=restart ROLE=relay COPY=2 make deploy
ENVIRONMENT=production ACTION=logs ROLE=relay COPY=2 LINES=200 make deploy
ENVIRONMENT=production ACTION=logs ROLE=relay COPY=2 FOLLOW=yes make deploy
```

The CLI also accepts `--role relay --copy 2`. `COPY` requires an explicit `ROLE`
and a placed ordinal. Other actions reject `COPY`. Selecting a role without
`COPY` keeps its whole-role meaning. A successful individual operation returns
`status: "degraded"` when the complete required set is not healthy. Stopping a
copy does not stop or disable its siblings. Dependency checks still apply across
all required copies; a partial selection cannot bypass an enabled dependent.

Reports preserve the existing `services[role]` entry for a singleton role. A
multi-copy role has `services[role].copies`, ordered by `ordinal`. Each row carries
its unit state, enablement, admission, maintenance hold, process identity,
readiness, listeners, confinement proof, shared-directory grants, and persistent
state paths. Private listener and confinement rows identify the ordinal for
multi-copy roles. Unavailable observations remain null or unverified, and all
copies share the existing report deadline. Held copies have readiness status
`held`; they do not run readiness probes or count as failed copies.

## Roll back a release with removed copies

Rollback uses the retained target's placement. Surviving copies keep their current
systemd enablement. A removed copy uses the enablement recorded before its removal.
The host retains that evidence for later rollback, including recorded disabled
copies. Missing evidence leaves the copy disabled and the instance degraded.

A rollback plan lists absent target copies in `restored_copies`, with `role`,
`ordinal`, `enabled`, and `evidence` set to `recorded` or `missing`. The plan's
`enabled_roles` and `running_roles` show the effective dependency-checked
selection. Persisted copy selections keep `role` for copy 1 and use `role@N` for
later copies. This encoding also applies to maintenance and recovery records;
it does not change the meaning of the public `ROLE` selector.

## Numbered copy consumers

The numbered-copy consumer contract supports distinct secrets and endpoints for each
placed executable copy. Ordinals are dense from 1 through the role's count.
Builtins remain singletons. Custom roles support counts up to 128, with at most
256 placed units per instance.

### Copy-scoped secrets

Declare scope at the topology's existing secret owner:

```json
{
	"secrets": {
		"worker-password": {"scope": "copy", "prompt": "Worker control password"},
		"license": {"prompt": "Shared worker license"}
	}
}
```

The executable role references those names through its file interface:

```json
{
	"secret_files": {
		"PASSWORD_FILE": {"secret": "worker-password", "scope": "copy"},
		"LICENSE_FILE": "license"
	},
	"configs": {
		"settings": {
			"source": "deploy/files/worker.ini",
			"mode": "recreate",
			"format": "ini"
		}
	}
}
```

The short reference `"PASSWORD_FILE": "worker-password"` inherits the declaration's
scope. An explicit reference scope must match that declaration. Omitting scope
preserves the existing shared secret behavior and configuration key names.

For a role named `renderer`, the configuration owner derives
`FOUNDRY_SERVICE_SECRET__COPY__RENDERER__1__WORKER_PASSWORD` for copy 1 and the
corresponding `__2__` key for copy 2. Names are uppercase with hyphens replaced by
underscores. Collisions are rejected. Use the returned requirement keys with the
existing hidden prompts or `FOUNDRY_SECRET_CONFIG_FILE` configuration input. The
`_FILE` input alias remains available; never supply both forms for one key.

Bootstrap and release-plan review request only missing values for placed copies.
Growth from two copies to three requests only copy 3's password. Shrinking to one
keeps copies 2 and 3's private snapshots. Regrowth and rollback reuse those values.
Shrinking does not erase credentials. The existing encrypted configuration backup
includes retained snapshots.

Each unit receives its own `PASSWORD_FILE` path. Its explicit `secret_file`
arguments and template references use the same selected path. For example,
`deploy/files/worker.ini` can contain:

```ini
[control]
password={{secret.PASSWORD_FILE}}
```

`recreate` renders the copy's current value on each start. Private snapshots keep
root ownership, instance-group access, mode 0640, and no-follow reads.
Copy-scoped secrets give each copy its own value. Like role secrets, they are
readable by every role of the instance because roles share one account. Rendered
baselines and recreated configs do not isolate secret values between roles either.
Secret bytes stay out of argv, unit files, descriptors, public plans, and framework
diagnostics. Applications remain responsible for their own logging.

### Lists of placed copies

A scheduler can consume every renderer's control endpoint and password file:

```json
{
	"name": "scheduler",
	"kind": "builtin",
	"requires": ["renderer"],
	"bindings": {
		"renderers": {
			"copies": {
				"role": "renderer",
				"listener": "control",
				"scheme": "http",
				"secret": "worker-password"
			}
		}
	}
}
```

The target must be an executable role with the named listener. `scheme` is `http`
or `tcp` for TCP listeners, and `unix` for Unix listeners. An optional `secret`
must name a copy-scoped secret used by that provider's `secret_files`. Copy binding
edges and explicit `requires` edges must not form a cycle. Declare `requires` when
startup must wait for the provider; Unix consumers require their provider.

`Bindings.Copies(name)` returns `[]deployment.Copy` ordered by `Ordinal`:

<!-- compiled-source: tests/fixtures/consumer/hostcapabilities/guide_workers.go#worker-client-contract -->
```go
type workerClient interface{ Run(context.Context) error }
```

Inputs: `bindings deployment.Bindings`, `NewWorkerClient func(int, deployment.Endpoint, string) workerClient`.

<!-- compiled-source: tests/fixtures/consumer/hostcapabilities/guide_workers.go#host-capabilities-2 -->
```go
var workers []workerClient
copies, err := bindings.Copies("renderers")
if err != nil {
	return nil, err
}
for _, copy := range copies {
	// Pass these concrete values to the application-owned worker client.
	client := NewWorkerClient(copy.Ordinal, copy.Endpoint, copy.SecretFile)
	workers = append(workers, client)
}
```

Each `Copy` contains `Ordinal int`, `Endpoint deployment.Endpoint`, and
`SecretFile string`. TCP endpoints have an address and private port. Unix endpoints
have `Directory`, `Name`, and `Path`, including the copy suffix. `SecretFile` is
empty when no secret path is included. The files use the instance's ordinary
secret-file permissions; a binding supplies paths, not additional isolation.
Each lookup returns an owned slice of values, so caller mutations cannot change
the startup snapshot. Unknown or ungranted names return
`fault.Missing`. Shrinking removes those ordinals from the list. A declared list
can be empty when its provider is unplaced and no prerequisite requires it.

The descriptor adds `bindings.copies` only for consumers that declare a list.
Each entry has `name` and `copies`; each item has `ordinal`, `endpoint`, `scheme`,
and an optional `secret_file`. Empty outer collections are omitted. Existing
roles without list bindings retain their descriptor shape and digests. Upgrade a
consuming binary before declaring a list, because older strict readers reject
new fields. Lists are available through the descriptor, not scalar arguments or
template binding placeholders.

Console calls retain the HTTP descriptor's copy endpoints, as they retain other
HTTP bindings. They omit every `secret_file`, along with `shared_directories`.
This keeps secret paths out of console descriptors while preserving the HTTP
selection rule. The omission limits descriptor contents; it does not restrict
file access for processes using the shared instance account.
