# Host capabilities: secret configuration templates and release-carried artifacts

Rendering secrets into a daemon's own configuration files and shipping an artifact from the application repository. Application agents read it when declaring a service's files.

## Secret configuration templates

Use `rendered-template` for a daemon that reads secrets from its own configuration
file. Declare `format` as `ini`, `yaml`, `json`, or `text`. Use `recreate` with the
same `format` when the daemon rewrites the file. Template rendering is a fixed
framework preparation step after start admission. It never executes a shell,
application hook, or template expression.

The optional `path` defaults to `value` and is relative to that config's directory
inside the invocation view. Absolute paths, traversal, and empty path components
are refused. An argv reference such as `{"config":"settings"}` resolves the
declared file. `directory_environment` may be `HOME` or `XDG_CONFIG_HOME`; the
framework sets that variable to this config's directory in both the unit and
workload environment. Duplicate claims and conflicts with explicit role
environment entries refuse. Existing `{"config_root":"self"}` still names the
bundle config view, not this invocation directory.

A config entry can instead declare a `files` map for a program that reads a whole
configuration tree. The only entry fields are `files` and optional
`directory_environment`. Each map key is a relative POSIX destination inside
`current/config/<name>`. Each value requires `source` and `mode`, and accepts
`format` and `bindings` under the same rules as a single-file config. Entry-level
`source`, `mode`, `format`, `path`, and `bindings` cannot be combined with `files`.
Per-file `path` and `directory_environment` are not accepted.

Rendered files are re-serialized according to their declared format, so source
formatting is not a preservation guarantee. In particular, `format: json` parses
and re-serializes the whole document as compact JSON. Other rendered formats
apply their own substitution and escaping rules.

A tree contains 1 to 32 files. Each path has at most 8 components. Absolute paths,
backslashes, empty components, `.` and `..` components, duplicate keys, and files
that are parents of other files are refused. `directory_environment` requires at
least one file with a template `format`. All files share that directory environment;
an argv reference such as `{"config":"settings"}` resolves the tree directory.

Each file retains its mode, rendering, size limit, and permissions. Intermediate
directories for `recreate` files are private and writable by the account of the role.
Preparation rejects symlink ancestry. A `seed-once` member uses a framework-created
link to its persistent service-owned seed. Its edits survive starts, as with a
single-file seed. Other files are prepared afresh from the selected release.
Each numbered copy receives its own tree and seeds.

Release review includes every member's declaration and source digest. Rollback
prepares the target release's tree. Backup retains the selected release and private
secret snapshots; recovery renders a fresh tree. Runtime edits and local seed state
remain outside backup coverage.

Placeholders have these forms:

| Placeholder | Value |
| --- | --- |
| `{{secret.TOKEN_FILE}}` | Current private value of this role's declared `secret_files.TOKEN_FILE` alias |
| `{{binding.api.address}}` | Resolved endpoint address |
| `{{binding.api.port}}` | Resolved endpoint port, encoded as a string |
| `{{binding.api.url}}` | Resolved endpoint URL, including brackets for IPv6 |
| `{{binding.tool.path}}` | Resolved executable path |

Names come from the role's existing `secret_files` and `bindings` declarations.
`address`, `port` and `url` need a TCP or HTTP endpoint binding; `path` needs an
executable binding. A Unix endpoint cannot be used in a template.
There are no expressions, loops, conditions, or arbitrary file reads. Unknown
placeholders, undeclared secrets, mismatched binding kinds, and unresolved bindings
fail preparation before the workload runs. Inserted values are never interpreted
again as placeholders.

Encoding applies to the complete containing value, including literal prefixes and
suffixes:

| Format | Template syntax and encoding |
| --- | --- |
| `json` | Valid JSON with placeholders inside string values, for example `{"password":"{{secret.TOKEN_FILE}}"}`. Keys cannot contain placeholders. Output uses JSON string escaping. |
| `yaml` | Single-line block mappings and sequences with plain identifier keys. Put placeholders in unquoted values. Output uses double-quoted scalars with escaped backslashes, controls, and line separators, preserving other Unicode as UTF-8. The closing quote precedes the line ending, preventing continuation into the next setting. Static quoted scalars and JSON flow values are accepted; multiline scalars, multiline quotes, tags, anchors, aliases, directives, and complex keys are refused. |
| `ini` | Section headers and `key=value` assignments. Placeholders belong only after `=`. Output is a raw value. CR, LF, NUL, other controls, Unicode line separators, surrounding whitespace, backslashes, quotes, `#`, and `;` are refused because portable INI escaping cannot preserve them reliably. A trailing backslash can consume the next assignment as a continuation. `]` and ordinary Unicode remain literal values. |
| `text` | The entire file is one value. Controls and Unicode line separators are refused, including a final newline. No newline is appended, so a trailing backslash has no following line to continue. |

For example, a YAML value can combine `{{binding.api.url}}` with a literal path.
Encoding protects the configuration format; it does not percent-encode URL query
components. For a callback URL containing a shared secret, store the complete URL
as the private value, as in the MediaMTX example below.

Every admitted start reads the protected release template and current private
secret files. The rendered baseline and read-only output are root-owned mode
`0640`, readable by the instance group. `recreate` makes an instance-owned mode
`0600` copy beneath private writable directories, allowing replacement by rename.
The next start discards that copy's edits. A complete view is published atomically;
failed preparation cannot select partial output. Existing invocation retention,
cleanup, and size limits apply. `seed-once` templates are refused because a
persistent seed would retain the old secret after rotation.

Secret intake, rotation, and backups keep their existing owner. Declaring
`secret_files` also supplies the private file path in the corresponding `_FILE`
variable; the value never enters the environment. Rotation restarts the affected
enabled, running consumers, which render again. Framework argv, units, release
files, diagnostics, reports, and public state contain no rendered secret values.
Applications remain responsible for what they write to their own logs.

### OBS config tree

Declare a top-level secret:

```json
{"secrets":{"obs-password":{"prompt":"OBS WebSocket password"}}}
```

Add these fields to the OBS executable role:

```json
{
	"secret_files": {"WS_PASSWORD_FILE": "obs-password"},
	"configs": {
		"obs-home": {
			"directory_environment": "HOME",
			"files": {
				".config/obs-studio/global.ini": {
					"source": "deploy/files/obs/global.ini",
					"mode": "recreate",
					"format": "ini"
				},
				".config/obs-studio/basic/profiles/stream/basic.ini": {
					"source": "deploy/files/obs/basic.ini",
					"mode": "recreate",
					"format": "ini"
				},
				".config/obs-studio/basic/profiles/stream/streamEncoder.json": {
					"source": "deploy/files/obs/streamEncoder.json",
					"mode": "recreate",
					"format": "json"
				}
			}
		}
	}
}
```

Put this nonsecret template in `deploy/files/obs/global.ini`:

```ini
[Basic]
Profile=stream
ProfileDir=stream

[OBSWebSocket]
ServerPassword={{secret.WS_PASSWORD_FILE}}
```

Put the profile in `deploy/files/obs/basic.ini`:

```ini
[General]
Name=stream

[Output]
Mode=Advanced

[AdvOut]
Encoder=obs_x264
```

Put the encoder settings in `deploy/files/obs/streamEncoder.json`:

```json
{"keyint_sec": 1}
```

Advanced output uses the profile's encoder settings. Simple output's default
keyint of 250 delays HLS segments and RTSP joins. The example sets a one-second
keyframe interval for the x264 encoder.

Supply `FOUNDRY_SERVICE_SECRET__OBS_PASSWORD` through the existing hidden
configuration intake or private `FOUNDRY_SECRET_CONFIG_FILE`. Choose a password
representable by the INI rules above. OBS finds all three writable files beneath
`$HOME/.config/obs-studio/`. Each invocation starts from the release templates
with the current password. To use `XDG_CONFIG_HOME`, set `directory_environment`
to that name and remove `.config/` from all three destination keys.

### MediaMTX-style YAML

Declare a top-level secret for the complete authentication callback URL:

```json
{"secrets":{"media-auth-url":{"prompt":"Media authentication callback URL"}}}
```

Add these fields to the media executable role. The daemon needs no file of the application,
so it runs under [an account of its own](host-capabilities-declarations.md#a-program-under-its-own-account):

```json
{
	"account": "separate",
	"secret_files": {"AUTH_CALLBACK_URL_FILE": "media-auth-url"},
	"configs": {
		"settings": {
			"source": "deploy/files/mediamtx.yaml",
			"mode": "rendered-template",
			"format": "yaml",
			"path": "mediamtx.yaml"
		}
	},
	"arguments": [{"config": "settings"}]
}
```

Put this template in `deploy/files/mediamtx.yaml`, matching the configuration keys
of the pinned daemon version:

```yaml
authMethod: http
authHTTPAddress: {{secret.AUTH_CALLBACK_URL_FILE}}
```

Supply `FOUNDRY_SERVICE_SECRET__MEDIA_AUTH_URL` privately. The argv element is only
the prepared configuration path. A daemon that uses a `--config` flag can instead
declare `[{"literal":"--config"},{"config":"settings"}]`. The callback URL is
written as one YAML double-quoted scalar, so quotes, comment markers, YAML
indicators, and Unicode in the private value cannot add YAML keys or lines.

## Release-carried artifacts

Service views use the verified release inventory digest for release-carried
bundles, with the same platform, ABI, ownership and read-only mount checks as
downloaded bundles.

For an artifact that belongs to the application repository, replace the platform's
`url` and `sha256` fields with a typed `source` object:

```json
{
  "linux-arm64": {
    "source": {
      "release": {
        "path": "deploy/artifacts/linux-arm64/obs-extension.tar.gz"
      }
    }
  }
}
```

The path names one file beneath `deploy/artifacts/` in the frozen application
snapshot. Declare a separate platform entry for each supported architecture.
The builder copies that exact file, computes SHA-256, and records the digest in
`deployment.artifacts` and the release file inventory. It performs no download.
The source declaration stays unchanged, so the bootstrap topology hash remains
stable. The release inventory identifies the acquired bytes.

To produce the file inside the archive builder, add an argument vector to the
`release` object:

```json
{
  "path": "deploy/artifacts/linux-arm64/obs-extension.tar.gz",
  "build": ["sh", "deploy/build-obs-extension.sh"]
}
```

The command runs once for the selected platform from the writable snapshot root,
after the application build and before artifact acquisition. It receives
`ARCHITECTURE`, `GOOS=linux`, `GOARCH`, and the builder's target `CC`. It has a
20-minute deadline. Arguments undergo no shell expansion. Keep the build script
and its inputs in the repository; ignored or excluded files are not build inputs.
The command finds the [output of the frontend builds](deployment.md#invocation), but not
their installed packages. Let a frontend build make a file that needs npm packages, and copy it
here: the code of packages that this command installs can change the finished program and the
Go cache.
The output must not exist before this command runs. A nonzero exit, missing file,
symlink, hard link, duplicate source path, or source change during copying fails
the build. The builder does not search directories or expand globs.

The default `DEPLOY_BUILDER_ARCHITECTURE=native` uses the Docker server's
architecture and cross-compiles Go for the profile's target. An artifact that
links against target-architecture userland, such as apt `libobs-dev`, can select
`DEPLOY_BUILDER_ARCHITECTURE=target` so its command runs in that architecture's
Linux userland. Explicit `amd64` and `arm64` are also accepted. Builder images
and caches are isolated per architecture, and `DOCKER_DEFAULT_PLATFORM` has no
effect on this selection. A non-native builder must pass the pinned Ubuntu
`dpkg --print-architecture` preflight before building.

Emulated target builders are supported for release builds when the Docker engine
can run `linux/<architecture>`, as checked by that preflight. Expect roughly five
times the native build time; see the
[deployment guide](deployment.md#invocation) for the measurement.
Use one when a release-built artifact needs target-architecture packages, such as
an OBS plugin linked against the target's `libobs-dev`. Acceptance and rehearsal
host runs still require native platforms.

```sh
DEPLOY_BUILDER_ARCHITECTURE=target ENVIRONMENT=acceptance-local ACTION=build make release
```

Keep the artifact's existing `format`, exports, modules, and provenance fields.
For example, package an OBS shared library and shader beneath a bundle directory
in a `tar.gz` file, declare the library in `modules`, and export that directory
through `bundles`. The normal Linux architecture checks, bundle ABI evidence,
expansion bounds, and immutable publication still apply.
Change `version` when the bytes change. This source does not permit replacing an
already published artifact version or bypassing the package-service ABI
requirement. A platform cannot combine `source` with `url` or a handwritten
`sha256`.

Build with the application's usual entry point:

```sh
ENVIRONMENT=acceptance-local ACTION=build make release
```
