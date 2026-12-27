# Host capabilities: topology and profile field reference

The fields of topology schema 2 and profile schema 3. Several tasks consult it; read the task file first.

## Topology field reference

Every topology needs a builtin `http` role. `http`, `scheduler` and `worker` are
reserved builtin names; their framework commands cannot be overridden. Custom
roles have `kind: "executable"` and a nonreserved name. Placement is separate from
role declaration. An executable may reference a pinned artifact export as in the [worked example](host-capabilities-declarations.md#worked-example-app-with-an-authenticated-media-relay),
a package plus an absolute path, or an `application` executable name declared in
`application_executables` with `go_package: "./cmd/<name>"` or platform-specific
paths under `deploy/bin/`. The build takes those files from Git, so a file that an ignore rule such as
`bin/` matches needs `git add -f`.

- **Packages:** role-local lists of literal distribution package names. There are
  no repository additions, version expressions or apt options in this field. A
  package executable binding must name a package in that consuming role's list.
  A declared package executable must resolve to a file the declared package owns
  on the target release, so check `dpkg -S` on the resolved path.
  Tool-only dependencies need no custom service role: the example's `json`
  binding resolves a verified executable without starting a daemon. Framework
  package defaults remain fenced unless their owner explicitly hands them off.

  Reviewed plans bind required package versions, the proposed installation, and
  foreign unit configuration. Unrelated dpkg changes and foreign runtime activity
  during review or payload download do not invalidate approval. After downloads,
  installation records a fresh package inventory and service baseline before mutation.
  Within one boot, Foundry unit observations remain exact throughout review and
  installation, except that the start and the end of a scheduled certificate renewal
  or backup are ignored. A failed run, a stopped timer or a changed unit still refuses.
  A bootstrap plan also binds the host registry: when a backup finishes before the
  confirmation, review a new plan.

  From that baseline, package installation refuses configuration changes to any preexisting unit and
  runtime changes to independently managed services, including starts, stops,
  failures and restarts. It ignores runtime changes to numeric `user@` and
  `user-runtime-dir@` session services, transient units, static bus-activated
  services (`Type=dbus` or `BusName=`), static run-to-completion oneshots
  (`RemainAfterExit=no`, such as Ubuntu Pro's hook-started `esm-cache.service`) and
  services triggered only by timers.
  Other static services, including state-holding oneshots, may change freely while
  they were inactive; once active, stopping, failing or restarting them still
  refuses installation. Services triggered by a socket or path, such as
  `ssh.service`, `dbus.service` or `systemd-fsckd.service`, may also start or exit
  cleanly while idle, but restarting or failing a running one still refuses;
  their socket's `ActiveState` stays compared.
  Timer, path, target and socket units ignore only
  `SubState` changes and still compare `ActiveState`. Session and transient units that appear
  or disappear are ignored. A new instance of a template that existed before
  installation, such as `modprobe@sd_mod.service`, is not unowned activation when
  it is not running or is a run-to-completion oneshot. These rules also apply when
  resuming an interrupted package installation. Between attempts, packages outside
  the approved transaction may change, but none may be left incomplete, and a unit
  file that such a change adds still refuses as unowned activation. When the
  install journal records a boot ID, the first resume after a server reboot reads
  the runtime state of preexisting units and services again before it runs package
  commands. It still compares their configuration with the first record, and
  ignores transient units. Within one boot, a service that started or restarted
  during the installation is refused once with `package_service_changed`, and the
  message names every such service. Check them, then run the action again: it goes on
  from the state it finds then. A running service that stopped, or one that failed,
  stays refused until it runs again or the server is rebooted, and a changed unit
  configuration until it is restored.
- **Artifacts:** `version` is a single path component. `platforms` maps
  `linux-amd64` and/or `linux-arm64` to an HTTPS `url` and 64-hex `sha256` of the
  download, or a [release source](host-capabilities-service-files.md#release-carried-artifacts). Declared URLs cannot
  carry credentials, query strings or fragments. Redirect targets may carry signed
  queries, as GitHub release downloads require. Each request preserves the target's
  path and query; every hop still requires public HTTPS, public resolved addresses,
  a verified peer, and no credentials or fragments. Downloads allow at most five
  redirects and verify the payload against the declared SHA-256. Signed queries
  are excluded from origin evidence and errors. Artifact paths use the declared
  digest, so expiring queries do not change artifact identity. Declare
  the selected profile platform for every artifact. An artifact version cannot
  be reused with changed bytes. `executables` maps export names to relative
  members. `file` exports exactly one executable; `tar.gz` can also export
  `bundles`, a map of names to relative directories. Optional `modules` names
  members beneath those directories. Bundles require `provenance` with
  `source_revision`, `build_inputs`, `license` and `service_abi` strings; the
  deploy requires `service_abi` to match the observed consuming package version.
  An artifact with bundles must be mounted by at least one custom role, and every
  custom role that mounts it must run a package executable of that one version.
- **Bundle views:** a role's `artifact_mounts` maps local names to
  `{"artifact":"assets","bundle":"templates","area":"config","path":"templates"}`
  (or area `data`). A binding `{"bundle":"<mount-name>"}` or argv
  `{"bundle":"<mount-name>"}` selects its protected service-local view. These are
  not arbitrary host mounts. The package-version ABI restriction above applies.
- **Argv:** `arguments` is a list of single-tag objects, each one argument; it is
  not a shell command. `literal` does not interpolate variables. `listener_address`
  and `listener_port` refer to that role's listener. `binding` names a declared
  binding and supplies an executable path, bundle path, TCP/HTTP endpoint URL or Unix
  socket path. `config`
  names a declared configuration. `state_path` and `runtime_path` contain relative
  paths; `config_root`, `data_root` and `copy_number` use the value `self`
  (`copy_number` resolves to the placed copy's ordinal).
  `secret_file` supplies a private file path, never secret bytes. `bundle` names an
  artifact mount and `shared_directory_path` a [shared directory](host-capabilities-shared-directories.md).
  The `listener_socket_*` and `binding_socket_*` forms are in [Unix socket listeners](host-capabilities-private-listeners.md#unix-socket-listeners).
  Maximum 128 arguments, 32 KiB combined values, 4096 bytes per literal.
- **Listeners:** TCP uses `bind: "loopback"` or `"public"`. Loopback listeners
  omit `tls` and `authentication`. Public listeners require `tls: "edge"` or
  `"none"` and `authentication: true`. A public declaration still uses a private
  service backend. Its public address is owned by the profile and nginx.
  Public TCP listeners may opt into `proxy_protocol: "v1"` as described in [outbound PROXY protocol](host-capabilities-public-listeners.md#outbound-proxy-protocol).
  Unix listeners use `{"transport":"unix","socket":"wl0"}` and are always private;
  they have no `bind`, `tls` or `authentication` fields or profile listener entry.
- **Readiness:** one local `tcp`, `http` or `unix` probe naming a declared listener
  of the matching transport. Unix readiness connects to its declared path socket.
  `timeout_seconds` is 1–300 (default 30). HTTP requires a local `path` without
  query/fragment and a 200–299 `status`; optional `body` is at most 1024 bytes.
  TCP and Unix probes have no HTTP fields. Command and remote probes are not supported.
  A PROXY-enabled public listener requires readiness on a separate non-PROXY listener.
  Opening also checks the complete enabled set's identities, probes and stability.
- **Restart:** required `policy` (`on-failure`, `always`, `no`), `delay_seconds`
  (1–300), and `burst` (1–20). Optional `window_seconds` is 1–3600 (default 60);
  `stop_seconds` is 1–300 (default 30). Automatic starts still pass admission.
- **Limits:** required `memory_bytes` (1 MiB–2^50), `cpu_percent` (1–6400), and
  `tasks` (1–65536); optional `file_descriptors` (16–1048576, default 1024).
  CPU 100 means one CPU's quota. Units also receive framework-owned hardening;
  declarations cannot inject systemd directives or a shell wrapper.
- **State:** required `kind` is `disposable`, `external`, or `local-unprotected`.
  The last additionally requires `acknowledged: true`; the others omit it.
  Only `external` accepts `recovery_owner`, a public label of at most 256 UTF-8
  bytes, with no controls or surrounding whitespace. Omission preserves older
  declarations but blocks a complete-coverage claim. Null and empty labels refuse.
  This declaration does not turn service-local state into a backup guarantee.
- **Account:** custom executable roles may declare `account: "separate"` to run under a
  system account of their own, which cannot open the settings, secrets and data of the
  application. See [a program under its own account](host-capabilities-declarations.md#a-program-under-its-own-account).
- **Recovery rehearsal:** custom executable roles may declare the strict boolean
  `recovery_rehearsal_safe`, default false. It allows planning an HTTP prerequisite
  under isolation; it neither starts unrelated roles nor authorizes public exposure.
- **Maintenance:** `continue` or `stop`; the `serve` spelling is accepted as `continue`. HTTP continues by default; other feature roles stop.
  HTTP must continue. Every `requires` prerequisite and endpoint-binding provider
  of a continuing role must also continue. Invalid graphs name the consumer,
  provider and binding before deployment. Endpoint bindings do not add startup
  ordering or implicitly start a disabled provider.
  Executable bindings never create maintenance prerequisites: they name installed
  files (a package path, an artifact entry or an application executable), and
  stopping a role for maintenance does not remove or change those files.
  Feature `down` closes exposure and stops only roles declared `stop`; HTTP and
  continuing services retain their processes and exposure. Root-owned persistent
  per-copy markers prevent held units from starting after reboot or automatic
  restart. Actual systemd enablement remains unchanged. `up` restores the remembered
  running copies that are still declared and enabled; a deliberate disable wins.
  Standard instances use application maintenance state for built-in worker and scheduler admission.
- **Dependencies:** `requires` names role prerequisites and must be acyclic;
  `copies` binding edges count in that cycle check. Defaults are `[]`, except
  scheduler/worker default to `["http"]`. Enabled roles require enabled
  prerequisites. Executable and endpoint bindings resolve values;
  they do not implicitly start a service or add a dependency edge. Unix endpoint
  consumers must explicitly include the provider in `requires`.
- **Bindings:** each name selects `{"endpoint":{"role":"relay","listener":"control","scheme":"http"}}`,
  `{"executable":{"package":"jq","path":"/usr/bin/jq"}}`,
  an artifact/application executable reference under `executable`, or a bundle
  reference. Endpoint schemes are `http`, `tcp` and `unix`; builtin HTTP's listener name
  is `http`. An enabled consumer cannot bind an unplaced endpoint producer.
  `{"public_listener":{"role":"relay","listener":"ingress"}}` supplies a
  public listener record through the runtime descriptor. It has no implicit argv
  or environment conversion. `{"copies":{"role":"renderer","listener":"control","scheme":"http"}}`
  [lists every placed copy](host-capabilities-copies.md#lists-of-placed-copies).
- **Secrets and other fields:** top-level `secrets` declares each secret with an
  optional `prompt` and `scope: "copy"`; a role's `secret_files` maps `_FILE` names to them,
  as in [secret configuration templates](host-capabilities-service-files.md#secret-configuration-templates).
  Role `network` and listener `wildcard` are in [loopback-confined roles](host-capabilities-private-listeners.md#loopback-confined-roles-and-wildcard-private-listeners).
  Top-level `shared_directories` is in [shared file directories](host-capabilities-shared-directories.md).

Custom `configs` map names to either a single-file declaration or a `files` map
under one config directory. Each file declares `source` under `deploy/files/` and `mode`:
`immutable`, `seed-once`, `recreate`, `rendered-json`, or `rendered-template`. Per-start preparation
rebuilds `recreate` files; `seed-once` retains the initial seed across starts.
Only `recreate` and `rendered-json` entries without a `format` accept `bindings`,
a map from JSON pointers to typed listener address/port, bundle, binding,
copy-number or `secret_file` path values. Do not insert secret values here.
Custom `environment` is an explicit map of nonsecret typed argv values; reserved
process/application names and `_FILE` names are rejected.
See [secret configuration templates](host-capabilities-service-files.md#secret-configuration-templates) for tree
limits and shared directory environments, and the [OBS config tree](host-capabilities-service-files.md#obs-config-tree)
for a complete example.

## Profile field reference

Profile 3 retains the existing profile fields, adding `placement` and `listeners`.
`placement` must name every role. HTTP is exactly 1; other built-ins are 0 or 1.
Custom executable roles accept 0–128, with at most 256 concrete units per instance.
All prerequisites of a placed role must also be placed. The builder validates the
profile architecture against artifact platform coverage.

The profile `listeners` map uses `<role>.<listener>` keys for exactly the public
custom listeners of placed roles. Loopback listeners have no profile entry. Each has:

- `ports`: one explicit port per placed copy, ordered by ordinal, 1–65535 and
  unique across the profile; 22, 80 and 443 are reserved. These are public ports,
  not allocated private ports. See [numbered ports](host-capabilities-public-listeners.md#one-public-port-per-copy).
- `source_cidrs`: 1–64 unique canonical CIDRs. Each address family must have a
  corresponding public bound address. Choose the actual permitted clients;
  `0.0.0.0/0` is an intentional allow-all IPv4 policy, not a safe default.
- `dns`: `mode: "external"` or `"managed"`, a `hostname`, 1–16 literal `public_addresses`, and
  `proxied: false`. Addresses must be bindable on the host. The profile does not
  provision interfaces or upstream NAT. Managed mode also requires `zone_id` and
  `records`, described in [managed Cloudflare DNS](host-capabilities-public-listeners.md#managed-cloudflare-dns).

`domain` remains the app's HTTP hostname; each raw TCP listener has its own
`dns.hostname`. `edge_origin_lockdown` is the existing HTTP edge policy, not a
replacement for raw TCP source CIDRs. Leave `host_id` null only for initial
bootstrap; retain the committed host binding afterward. Generate and preserve a
separate instance UUID for each environment.
