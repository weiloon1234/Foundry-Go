# Deployment declarations and offline validation

The files an application commits for deployment (project identity, environment profile, topology schema 1, `config/deploy.toml`), the [public listeners of other services](#public-listeners-of-other-services) on the same server, and the `ACTION=validate` check that runs them offline in CI. Application agents and operators read it before bootstrap and whenever a profile changes.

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

The Makefile recipe in the [deployment guide](deployment.md#recipe-deploy) and `Makefile.example` suppress recipe echo with `@`.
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
compatibility with an installed service. Setting names and values of
`config/deploy.toml` are checked by the application's
`./artisan config:check --config config/deploy.toml`, not here. On a machine without the
server's settings this command names a wrong setting name first, and can then report a
service that only the server's settings declare. Each deployment runs the check with the
server's settings. Runtime secret contents, application configuration semantics, and live
host/provider readiness still require release and deployment checks.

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
and `checks`. Each check contains `kind`, an application-relative
`path`, nullable `profile` and `role`, `status` (`passed`, `failed`, or `skipped`),
and `errors` containing `code` and `detail`.
A `detail` names the missing or unknown field of a JSON declaration, and the line and
column of a syntax error. Existing validators retain their error codes. A skipped dependent check reports
`validation_dependency`. The result contains no rendered configuration or secret values.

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

An application that declares custom services or numbered copies uses topology
schema 2 with profile schema 3; see [host capabilities](host-capabilities.md).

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

## Public listeners of other services

A server can run a service that Foundry does not manage, such as a TURN server, an
MQTT broker or a game server. `ACTION=report` names its public TCP port as
`unexpected_public_listener`, on a server with [host features](host-capabilities.md)
also its UDP port, and `complete` stays false. The optional `external_listeners` object
of a schema 2 or schema 3 environment profile declares such a port:

```json
{
  "external_listeners": {
    "turn-tls": {"service": "coturn.service", "transport": "tcp", "addresses": ["203.0.113.10"], "port": 5349},
    "turn": {"service": "coturn.service", "transport": "udp", "addresses": ["203.0.113.10"], "port": 3478},
    "turn-relay": {"service": "coturn.service", "transport": "udp", "addresses": ["203.0.113.10"],
                   "port_range": {"first": 49152, "last": 65535}}
  }
}
```

A profile declares up to 32 listeners. You choose their names: a lowercase
letter, then up to 63 lowercase letters, digits, `-` and `_`.

| Field | Value |
| --- | --- |
| `service` | The full name of the systemd service that has the socket open. The services that Foundry manages are refused, such as `nginx.service` |
| `transport` | `tcp` or `udp` |
| `addresses` | The 1 to 16 addresses on which the service listens. A report shows each one as `socket.address`; declare `::ffff:203.0.113.10` as `203.0.113.10`. `0.0.0.0` and `::` mean a socket that listens on every address, and match nothing else |
| `port` | A port that is always open |
| `port_range` | In place of `port`: the `first` and `last` port that the service opens when it needs them. None of them has to be open |

A report accepts a socket when its transport, address and port are declared and every
process that has it open belongs to the declared service. The control group of the
service decides that, not the name of a program. The declaration covers no other socket:
a report still judges a port that another process opens as it did before. The
[host report](deployment.md#host-report) lists each declared listener with its state.

Foundry never starts, stops, configures, updates or backs up the service, and opens no
firewall port for it. The declaration changes what a report accepts. Foundry also does
not choose a declared TCP `port` for a role of its own. Give the service a system
account of its own and keep it updated: a program with the account of an instance can
read the configuration of that instance, with its database password and storage keys.
A recovery to another server
keeps the declaration, but does not bring the service: install it there, and update
`addresses` when they changed. Until then the report names a listener with a `port` as
absent. One with a `port_range` is `verified` while nothing else uses those ports, also
when the service is missing, so declare a fixed port of the service too.

One profile declares a service for the whole server. To add, change or remove a
declaration:

1. Update the tools on the server with `ACTION=tools-plan` and `ACTION=tools-apply`.
   Tools from before this key refuse the profile.
2. With a schema 2 profile, run `ACTION=prepare make bootstrap`. Its review names each
   change, and it restarts no application. Until then the commands that work on the
   instance, such as a deploy, are refused with `profile_drift`. A schema 3 profile
   changes with the next deploy, whose review lists the change under
   `external_listeners`, and a rollback restores the declaration of that release.
3. Run `ACTION=report`.

Three limits:

- A report on a server without [host features](host-capabilities.md) looks for unexpected
  TCP sockets only. It checks a declared UDP listener, but does not name an undeclared one.
- The ports 22, 80 and 443 over TCP are never named, so they cannot be declared.
- Some sockets cannot be proven, and stay `owner_unverified`: those of a socket-activated
  service, which systemd itself holds open, and those of the kernel, such as WireGuard's.
  A published port of a Docker container belongs to `docker.service`.
