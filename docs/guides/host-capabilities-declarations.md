# Host capabilities: declaring services and loading bindings

Declaration ownership, a worked example of an app with a relay, and loading the resulting bindings in the application. Application agents read it when adding a custom service.

<a id="recipe-declarations"></a>
## Declaration ownership

| File | Owns |
| --- | --- |
| `deploy/project.json` | Schema-1 project UUID and slug; retain this identity across environments. |
| `deploy/topology.json` | Schema-2 role names, commands, packages, artifact pins, listener intent, readiness, dependencies and binding names. |
| `deploy/environments/production.json` | Schema-3 host/instance identity, placement, public ports, source CIDRs, DNS intent and existing environment settings. |
| `deploy/files/` | Nonsecret configuration templates referenced by topology. |
| Application source | Binding consumption, HTTP authorization callback and business authorization. |
| Operator's DNS provider | External records remain operator-owned. Managed records use explicit Cloudflare zone and per-record ownership. |

The application release builder includes the topology and verified artifact
payloads. Operators supply placement and exposure policy in the profile. Do not
put allocated private addresses, generated role descriptors or host filesystem
paths into either declaration.

### Worked example: app with an authenticated media relay

This example defines an HTTP app plus a generic relay. Supply a Linux relay binary
that implements the argument interface below: a loopback HTTP control server with
`GET /ready`, a PROXY-v1-aware TCP media server, and an HTTP authorization callback client.
The artifact URL, checksum, UUIDs, hostnames, addresses and CIDRs below are
**documentation placeholders**. Replace them with your published artifact and
actual deployment values. This is not a downloadable product configuration.

The relay must send each publish/read authorization decision to
`<authorize-base-url>/internal/media/authorize`, including the client's credential,
requested action and resource. The app authenticates that credential and checks
resource permission. The relay must deny on timeout, malformed response, error or
denial; it must not treat a reachable callback as authorization. Implement this
callback in the app and the corresponding client in the relay. Foundry supplies
the private callback endpoint, not this protocol or business policy. Never log the
forwarded credential. Use a relay readiness check that does not require the app
callback, because the app starts after the relay.

`deploy/topology.json`:

```json
{
  "schema": 2,
  "roles": [
    {
      "name": "http",
      "kind": "builtin",
      "packages": ["jq"],
      "requires": ["relay"],
      "maintenance": "continue",
      "bindings": {
        "relay": {"endpoint": {"role": "relay", "listener": "control", "scheme": "http"}},
        "relay_public": {"public_listener": {"role": "relay", "listener": "ingress"}},
        "json": {"executable": {"package": "jq", "path": "/usr/bin/jq"}}
      }
    },
    {
      "name": "relay",
      "kind": "executable",
      "executable": {"artifact": "relay", "entry": "server"},
      "requires": [],
      "bindings": {
        "authorization": {"endpoint": {"role": "http", "listener": "http", "scheme": "http"}}
      },
      "arguments": [
        {"literal": "--control-address"}, {"listener_address": "control"},
        {"literal": "--control-port"}, {"listener_port": "control"},
        {"literal": "--listen-address"}, {"listener_address": "ingress"},
        {"literal": "--listen-port"}, {"listener_port": "ingress"},
        {"literal": "--authorize-base-url"}, {"binding": "authorization"},
        {"literal": "--authorize-path"}, {"literal": "/internal/media/authorize"}
      ],
      "listeners": {
        "control": {"transport": "tcp", "bind": "loopback"},
        "ingress": {"transport": "tcp", "bind": "public", "tls": "none", "authentication": true, "proxy_protocol": "v1"}
      },
      "readiness": {"kind": "http", "listener": "control", "path": "/ready", "status": 200, "timeout_seconds": 30},
      "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5, "window_seconds": 60, "stop_seconds": 30},
      "limits": {"memory_bytes": 268435456, "cpu_percent": 100, "tasks": 64, "file_descriptors": 1024},
      "maintenance": "continue",
      "state": {"kind": "disposable"}
    }
  ],
  "artifacts": {
    "relay": {
      "version": "1.0.0",
      "format": "tar.gz",
      "platforms": {
        "linux-arm64": {
          "url": "https://downloads.example.org/relay/1.0.0/relay-linux-arm64.tar.gz",
          "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
        }
      },
      "executables": {"server": "bin/media-relay"}
    }
  }
}
```

`deploy/environments/production.json`:

```json
{
  "schema": 3,
  "environment": "production",
  "instance_id": "127246a5-4fa2-49e5-8174-c04ac7f1c967",
  "host": {"address": "host.example.org", "port": 22, "host_id": null},
  "runtime_environment": "production",
  "domain": "app.example.org",
  "certbot_email": "ops@example.org",
  "architecture": "arm64",
  "public_env": {},
  "edge_origin_lockdown": false,
  "retention": {"server_releases": 5, "local_releases": 3, "pre_migration_dumps": 5},
  "placement": {"http": 1, "relay": 1},
  "listeners": {
    "relay.ingress": {
      "ports": [8554],
      "source_cidrs": ["203.0.113.0/24"],
      "dns": {
        "mode": "external",
        "hostname": "stream.example.org",
        "public_addresses": ["203.0.113.10"],
        "proxied": false
      }
    }
  }
}
```

The relay listens on **allocated private** addresses and ports, including its
`ingress` backend. Nginx owns the public port 8554 and forwards permitted traffic
to that backend. Do not hard-code 8554 in the relay's argv. The app's `relay`
binding reaches the private control listener; the relay's `authorization` binding
reaches the app's selected private HTTP allocation. Bindings do not create
`requires` edges, so this bidirectional communication has no dependency cycle.
Only the app requires the relay to be ready before startup.

`authentication: true` is an acknowledgement of service responsibility, not an
authentication implementation. Source CIDRs and loopback bindings do not replace
client authorization. `tls: "none"` adds no encryption: use it only where the
protocol/network's confidentiality properties are acceptable. To terminate TLS
at nginx instead, use `tls: "edge"`; the profile still supplies the hostname and
DNS-only addresses, and the existing certificate owner provisions its certificate.
Edge TLS still requires service authentication.

<a id="recipe-separate-account"></a>
### A program under its own account

Every role runs under the system account of its instance. That account can read the
application's settings, among them the database password and the storage keys, and its data
directory. Whoever takes control of one role through a defect can read all of this as well.

A program of somebody else that accepts connections from outside, such as the relay above,
needs none of it. Give it an account of its own in the topology:

```json
{
  "name": "relay",
  "kind": "executable",
  "account": "separate"
}
```

`"separate"` is the only value. A role without the field keeps the account of the instance.

| The program | Files |
| --- | --- |
| Can read | Its executable and the release, its prepared configuration and binding descriptor, and a copy of each secret that its `secret_files` declare |
| Can write | Its state directory, whose `data` folder is its working directory |
| Cannot open | `app.env`, every other secret, the data directory and uploads of the application, and shared directories |

The network is not separated. The program can still connect to the loopback ports of other
roles, PostgreSQL and Redis; the last two ask for a password that it cannot read.

The topology refuses the field on a role that needs what only the account of the instance
opens: a [Unix socket](host-capabilities-private-listeners.md#unix-socket-listeners) that it
provides or binds, a [shared directory](host-capabilities-shared-directories.md), or a
`copies` binding with a secret file. A program that loads the settings of the application,
such as a command of the application itself, cannot use the field either: it cannot open the
`env_file` that its descriptor names.

The release plan names a new account under `created_accounts`, and the deployment creates it
before it stops anything. The account has no home directory, shell or further group, and all
copies of the role share it. It stays on the server when the role is removed, as the files of
the role do. If the name already belongs to an account or group of somebody else, the plan
refuses with `service_account`.

A role can move to its own account, and back, with an ordinary release. Its state directory
is another one then, so the program starts without its earlier files, which stay on the
server. The release plan therefore refuses the move with `service_account` unless the running
release declares the state of the role as `disposable`. A rollback is never refused for this
reason: the release before finds its own files again.

<a id="recipe-bindings"></a>
## Load bindings in the application

Use `github.com/weiloon1234/Foundry-Go/deployment` during assembly, once per process.
The framework unit sets `FOUNDRY_DEPLOY_RUNTIME_FILE` to the role's descriptor.
The schema-2 descriptor contains the unit identity, selected release/environment
and deployment digest, plus schema-1 role bindings. Do not write or discover this
file yourself. It is invocation-specific; private HTTP allocation is selected
with the journaled effective environment, not guessed from the profile.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `deployment`, `fault`.

This example loads the relay's control endpoint, JSON tool and public listener from the worked example:

<!-- compiled-source: tests/fixtures/consumer/hostcapabilities/bindings.go#host-capability-bindings -->
```go
// RelayDependencies contains the relay addresses and tool used by the app.
type RelayDependencies struct {
	// Control addresses the relay's private HTTP control listener.
	Control deployment.Endpoint
	// Public describes the relay's profile-selected public listener.
	Public deployment.PublicListener
	// JSON is the package-owned jq executable for JSON processing.
	JSON deployment.Executable
}

// LoadRelayDependencies runs once during application assembly.
// The caller explicitly chooses its local-development path when present is false.
func LoadRelayDependencies() (dependencies RelayDependencies, present bool, err error) {
	bindings, present, err := deployment.LoadBindings()
	if err != nil || !present {
		return RelayDependencies{}, present, err
	}
	control, err := bindings.Endpoint("relay")
	if err != nil {
		return RelayDependencies{}, true, err
	}
	jsonTool, err := bindings.Executable("json")
	if err != nil {
		return RelayDependencies{}, true, err
	}
	public, err := bindings.PublicListener("relay_public")
	if err != nil {
		return RelayDependencies{}, true, err
	}
	return RelayDependencies{Control: control, Public: public, JSON: jsonTool}, true, nil
}
```

Inject `RelayDependencies` into the component that calls the relay. `Control.URL()`
returns a `url.URL` with the allocated private host/port; append control paths with
the URL API. `JSON.Path` is an absolute verified path, not a PATH lookup;
execute it with an argument vector when the application needs jq for JSON processing.
`Executable` also carries `SHA256`. `Bundle(name)` returns a `BundleDirectory`
with its service-local `Path` and `SHA256`.

`PublicListener(name)` returns the declared role and listener, profile-owned
`Hostname`, public `Port`, ordered `Ports`, and `PublicAddresses`, plus topology-owned `TLS` and
`Transport`. TLS is `deployment.TLSEdge` or `deployment.TLSNone`; transport is
`deployment.TCPTransport`. The application chooses its protocol scheme, such as
`rtsp`, and constructs a URL with `net.JoinHostPort` and `net/url`.
The binding contains no secrets and does not assert current readiness or grant
access. Authentication remains the listener's application responsibility.

The listener must be public and placed. The binding does not add a startup
prerequisite; declare `requires` when startup must wait for its provider.
Public listener records are delivered through the runtime descriptor, not scalar
argv, environment, or rendered-config binding references. Each lookup returns
an owned address slice. The process retains its startup snapshot, and changed
bindings restart consumers through the existing deployment lifecycle.

Role-binding schema 1 includes an optional `public_listeners` collection. The
writer omits it when empty. A consuming binary must support this collection
before you declare a public listener binding.

`SharedDirectory(name)` returns a disposable shared-file binding described in [shared file directories](host-capabilities-shared-directories.md).

`LoadBindings` returns `present == false` without error only when the environment
selector is absent. An explicitly invalid selector or malformed descriptor is an
error. The caller must choose any local-development alternative explicitly; it
must not turn errors into defaults. Missing named lookups return `fault.Missing`.
`Bindings.Unit()` identifies instance, role and ordinal. Keep the immutable
snapshot and inject only
the concrete values each component needs. `deployment.Detect()` reads the same
role descriptor; when the selector is absent, it reads `config/deploy-runtime.json`
below the running executable's directory instead. Neither loader downloads
artifacts nor replaces host verification.
