# Host capabilities: Unix sockets and loopback-confined roles

Private Unix socket listeners and roles confined to loopback. Application agents read it when connecting a daemon to its consumer.

<a id="recipe-unix-sockets"></a>
## Unix socket listeners

To connect a headless Wayland compositor to a consumer such as OBS, add this role
to your topology's `roles` and set `placement.compositor` to `1` in the profile.
Keep the required builtin `http` role. The executable package must be available
on the host's distribution; bootstrap installs declared packages.

```json
{
  "name": "compositor",
  "kind": "executable",
  "packages": ["weston"],
  "executable": {"package": "weston", "path": "/usr/bin/weston"},
  "arguments": [
    {"literal": "--backend=headless"},
    {"literal": "--renderer=pixman"},
    {"literal": "--socket"},
    {"listener_socket_name": "wl0"}
  ],
  "environment": {"XDG_RUNTIME_DIR": {"listener_socket_directory": "wl0"}},
  "listeners": {"wl0": {"transport": "unix", "socket": "wl0"}},
  "readiness": {"kind": "unix", "listener": "wl0", "timeout_seconds": 30},
  "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
  "limits": {"memory_bytes": 268435456, "cpu_percent": 100, "tasks": 64},
  "maintenance": "continue",
  "state": {"kind": "disposable"}
}
```

Add these fields to the consuming role, retaining its executable, arguments,
configuration, readiness, restart, limits and state declarations. Merge existing
`requires`, `bindings` and `environment` entries. For OBS, prepare its own settings
and control listener separately; this binding supplies its Wayland connection.

```json
{
  "requires": ["compositor"],
  "bindings": {
    "display": {"endpoint": {"role": "compositor", "listener": "wl0", "scheme": "unix"}}
  },
  "environment": {
    "QT_QPA_PLATFORM": {"literal": "wayland"},
    "XDG_RUNTIME_DIR": {"binding_socket_directory": "display"},
    "WAYLAND_DISPLAY": {"binding_socket_name": "display"}
  }
}
```

Both processes run as the instance account; a role with
[its own account](host-capabilities-declarations.md#a-program-under-its-own-account) cannot
provide or bind a Unix socket. The framework owns
`/run/foundry/services/<instance UUID>/sockets`; its protected parent prevents the
application from replacing that directory. The directory belongs to the instance
account with mode `0700`. Unit staging creates the mount target, and every admitted
start creates or verifies the directory before dispatch. Only roles providing or
binding a Unix listener receive its `ReadWritePaths` entry, including builtin
consumers. `PrivateTmp`, `ProtectSystem` and address-family restrictions stay in
place. Roles that share the instance account are not isolated from each other.

The following references work in argv and explicit nonsecret environment entries:

| Provider reference (value is listener name) | Consumer reference (value is binding name) | Result |
| --- | --- | --- |
| `listener_socket_directory` | `binding_socket_directory` | Shared socket directory |
| `listener_socket_name` | `binding_socket_name` | Socket file name, such as `wl0` |
| `listener_socket_path` | `binding_socket_path` | Full absolute socket path |

Declared socket names contain 1–32 ASCII letters, digits, dots, underscores or
hyphens, starting with a letter or digit. `@` is reserved for derived copy suffixes;
a declaration cannot use a name such as `wl0@2`. Names must be unique across the
instance's roles. The same codec validates derived names against their ordinal.
A 32-character name at ordinal 128 produces a 103-byte path, below the enforced
107-byte Unix socket path limit. The suffix stays literal in systemd arguments;
Unix listener inspection compares the full absolute path, including `@N`.
Paths, abstract sockets, slashes, traversal and public Unix bindings are refused.
Unix listeners allocate no TCP ports and create no firewall or nginx rules.
`listener_address` and `listener_port` remain TCP-only.

Before starting a provider, preparation examines only its declared socket names
without following links. It removes a socket only after a bounded connection
attempt reports connection refused. A live socket, uncertain liveness, a regular
file, a directory or a symlink fails the start and is retained for inspection.
Other names are untouched. Both readiness and stale-socket liveness run in a
bounded helper as the instance account. Root reads the helper source from the
verified bundle and passes it to the isolated Python process, so the instance
account does not need access to the bundle directory. The helper opens the directory
and socket leaf without following symlinks, then connects to the pinned socket inode. Readiness
also checks the connected peer's UID and unit cgroup, holding a kernel peer pidfd
to reject exit or PID reuse during inspection. Missing kernel support or uncertain
peer identity fails readiness; there is no privileged connection fallback. The
existing process identity, listener ownership and stability checks still apply.
Tool-driven startup waits for the provider before starting its dependent; boot
ordering and automatic restarts retain the existing dependency semantics.

`deployment.Bindings.Endpoint` returns a Unix endpoint with `Scheme == deployment.Unix`,
`Network() == "unix"`, `Path`, `Directory` and `Name`; `Address` and `Port` are zero.
Its `URL()` is `unix:///...`. Existing TCP/HTTP endpoints retain their address,
port and URL behavior. See the compiled consumer source in
[`hostcapabilities/unix.go`](../../tests/fixtures/consumer/hostcapabilities/unix.go).

Unix endpoint bindings count as maintenance prerequisites. A continuing consumer
cannot depend on a provider declared to stop. Backups retain the declarations and
binding records, but never archive the runtime socket directory or its contents.
Recovery prepares a fresh directory and starts providers through the same readiness
path.

## Loopback-confined roles and wildcard private listeners

Some daemons accept a control port without accepting a listen address; obs-websocket
is one example. Declare `"network": {"confinement": "loopback"}` on the role and
`"wildcard": true` on each such private TCP listener.

The following complete role is a small worked example of the same binding behavior.
Add it alongside the required built-in `http` role in topology schema 2, and add
`"control": 1` to profile schema 3's `placement`. This example uses Ubuntu 24.04's Python 3.12 packages; on another host, declare
the versioned package that owns the resolved executable. It needs no public listener binding:

```json
{
  "name": "control",
  "kind": "executable",
  "packages": ["python3.12", "python3.12-minimal"],
  "executable": {"package": "python3.12-minimal", "path": "/usr/bin/python3.12"},
  "network": {"confinement": "loopback"},
  "arguments": [
    {"literal": "-I"}, {"literal": "-m"}, {"literal": "http.server"},
    {"listener_port": "api"}, {"literal": "--bind"}, {"literal": "0.0.0.0"}
  ],
  "listeners": {"api": {"transport": "tcp", "bind": "loopback", "wildcard": true}},
  "readiness": {"kind": "tcp", "listener": "api", "timeout_seconds": 15},
  "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
  "limits": {"memory_bytes": 67108864, "cpu_percent": 100, "tasks": 16},
  "state": {"kind": "disposable"}
}
```

A consumer declares `requires: ["control"]` and an endpoint binding with role
`control`, listener `api`, and scheme `http`. Its descriptor contains the allocated
loopback address and port. For an OBS role, apply the same network/listener fields,
use the pinned OBS executable and its service-local configuration, and populate
the websocket server port setting through a typed `rendered-json` field binding
to `{"listener_port": "api"}`. Keep daemon
authentication enabled and pass its password through a declared secret file/template.
A TCP readiness probe checks the listener; it does not authenticate a websocket session.

Foundry renders `IPAddressDeny=any` and `IPAddressAllow=localhost` into the role's
systemd unit. Every admitted start and readiness check verifies the effective IPv4
and IPv6 policy and attached ingress/egress BPF programs on the live cgroup. Missing
cgroup-v2/BPF support, an unobservable attachment or a policy override refuses the
start or activation. The same verifier owns recovery rehearsal isolation.

Confinement applies to the whole role, including outbound IP traffic: it can talk
to loopback services and Unix sockets, but cannot connect to remote databases,
remote APIs or external stream destinations. A role that streams off-host cannot
use this confinement policy. Public listeners on confined roles and confinement of
the public built-in HTTP role are rejected. A wildcard declaration without
confinement is rejected even in recovery rehearsal.

Readiness accepts `0.0.0.0`, `[::]` or `*` only on the allocated port, retaining
process identity, ownership and stability checks. The port remains reserved across
all host addresses and both IP families, including stopped historical allocations.
A new allocation cannot collide with another instance, a public edge listener or
Foundry's shared services. Such listeners create no firewall openings or nginx
routes. Reports list them under `private_listeners` with their wildcard and
confinement declarations, and show the live confinement proof separately. Failed
proof or foreign ownership cannot hide a wildcard socket from exposure findings.
