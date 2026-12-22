# Large-upload ingress

The optional `uploads` profile: declaring routes and limits, provisioning the five upload filesystems and the runtime settings derived from them. Application agents and operators read it when an endpoint accepts very large bodies.

<a id="large-upload-ingress"></a>
## Large-upload ingress

The environment profile accepts an optional `uploads` object.
On an existing host, apply any required bundle update with reviewed
`tools-plan` and `tools-apply` before bootstrap.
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

Upload templates and literal-only routes are available with clients and hosts at the
protocol floor. Install the host bundle before bootstrap. Ordinary instances keep their
configured upload allocation fixed.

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

A route without parameters uses only ASCII letters, digits, `_`, `-` and `/`, and
cannot be `/` alone.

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
The planner requires sized volumes. Separate directories or bind mounts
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
the isolated instance account. The HTTP, worker and scheduler units receive
`ReadWritePaths` for those instance-owned children under `ProtectSystem=strict`;
custom services do not. Runtime validation checks mount identity, size,
permissions, and service-identity writability before activation.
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

<a id="mount-a-reused-upload-volume"></a>
To mount a volume that already holds these five filesystems (a volume moved
to a rebuilt server), skip the creation and formatting commands. If
`/dev/<volume-group>/<pool>` is absent after attaching the volume, activate the
group with `sudo vgchange -ay <volume-group>`. Then remove the old `data`
directories as described below.

```sh
upload_instance='<registered-instance-name>'
upload_vg='<existing-upload-volume-group>'
for upload_pool in proxy request attachment staging small; do
	upload_lv="/dev/$upload_vg/$upload_pool"
	upload_mount="/var/lib/foundry/uploads/$upload_instance/$upload_pool"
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

All five upload pools must be mounted before planning (`upload_storage_missing`
or `upload_storage_mount` otherwise). When a `data` directory already exists on
a mounted pool, planning and provisioning accept it only if it is a mode-`0700`
directory owned and writable by the pool's service identity (`www-data` for
`proxy`, the instance account for the other four); otherwise they refuse with
`upload_storage_ownership` (`Upload runtime storage must be owned and writable
by its service identity.` or `Upload runtime directories require mode 0700.`).
On a rebuilt empty server, the instance account does not exist yet during
planning (bootstrap creates it during apply), so an existing `data` child on the
four instance-owned pools (`request`, `attachment`, `staging`, `small`) fails
with `upload_storage_ownership` whatever its numeric owner, and `proxy/data`
also fails whenever `www-data` is absent or does not own it. Bootstrap never
deletes or changes ownership of an existing `data` directory. At application
startup, `data/.foundry-upload-owner` carries only the format string
`foundry-upload-owner 2\n` (no instance ID) and a kernel lock; an unreadable or
unwritable marker, an unknown format, or an unknown leftover entry refuses
serving with `fault.Invalid`, and a live lock holder refuses with
`fault.Conflict`. When reusing an upload volume from a replaced instance,
confirm the replaced server is stopped and no needed local files remain, then
remove `/var/lib/foundry/uploads/<instance>/<pool>/data` on each instance-owned
pool (`request`, `attachment`, `staging`, `small`) before running
`make bootstrap` so bootstrap creates fresh mode-`0700` `data` directories for
the new account; a `proxy/data` directory that is mode `0700`, writable, and
owned by an existing `www-data` passes and may stay.

Runtime configuration comes from one derivation in
[`uploads.py`](../../tools/deploy/lib/uploads.py):

| Runtime setting | Owner and use |
| --- | --- |
| `TRANSPORT__UPLOAD_DIRECTORY` | Small-upload root, the small volume's `data` child |
| `APP__HTTP__UPLOADS__ENABLED` | `true` when the profile declares `uploads` |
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
the container saturation and quota scenarios remain required.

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
not upgrade the host tooling. A host below the protocol floor is
recreated. Preserve the ordinary deploy and readiness steps after
the tools upgrade.

Do not interpret generated paths or a
passing nginx render test as certification of small-request isolation under full
downstream quotas. R2 conditional multipart create and replace support objects up to `MaxObjectBytes`.
