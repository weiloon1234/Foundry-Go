"""Legacy supervision and immutable host-capability declaration parsing.

parse_topology/parse_profile own feature schemas; shared readers dispatch to
those same parsers without changing the legacy schema projections.
"""
from __future__ import annotations

from dataclasses import dataclass
from enum import Enum
from typing import TYPE_CHECKING
if TYPE_CHECKING:
    from dns import Record
import ipaddress
import re
from urllib.parse import urlsplit
from typing import Union
import hashlib
import json
from pathlib import Path

from contracts import SERVICE_ROLES, fields, read_json, require, unit_name


def validate_topology(value: dict, *, registered: bool = False) -> dict:
    """Validate roles; a registry projection also carries its canonical SHA-256."""
    if isinstance(value, dict) and value.get("schema") == TOPOLOGY_SCHEMA:
        parsed = parse_topology(value, registered=registered)
        return {**parsed.projection(), "sha256": parsed.sha256}
    fields(value, "schema roles sha256" if registered else "schema roles", "topology")
    require(type(value["schema"]) is int and value["schema"] == 1
            and isinstance(value["roles"], list), "invalid_topology", "Topology requires schema 1 and roles.")
    names = []
    for role in value["roles"]:
        fields(role, "name", "topology role")
        require(role["name"] in SERVICE_ROLES and role["name"] not in names,
                "invalid_topology", "Declare each supported role at most once.")
        names.append(role["name"])
    require("http" in names, "invalid_topology", "The HTTP role is required.")
    projection = {"schema": 1, "roles": [{"name": name} for name in names]}
    checksum = hashlib.sha256(json.dumps(projection, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    if registered:
        require(value["sha256"] == checksum, "invalid_topology", "Topology checksum mismatch.")
    return {**projection, "sha256": checksum}


def load_topology(app_root: Path) -> dict:
    """Load the explicit application's deploy/topology.json; never infer roles."""
    return validate_topology(read_json(Path(app_root) / "deploy/topology.json"))


def instance_units(entry: dict) -> dict[UnitIdentity, str]:
    """Expand all placed roles to canonical concrete systemd units."""
    topology = parse_topology(entry["topology"], registered=True)
    placement = (parse_profile(entry["profile"], topology).placement if topology.schema == TOPOLOGY_SCHEMA
                 else tuple((role.common.name, 1) for role in topology.roles))
    return {identity: role_unit_name(entry["name"], role, identity.ordinal)
            for identity, role in expand_placement(topology, entry["profile"]["instance_id"], placement).items()}


def role_unit_name(name, role, ordinal=1):
    contract_int(ordinal, 1, MAX_ROLE_COPIES)
    require(not isinstance(role, BuiltinRole) or ordinal == 1, "invalid_profile", "Built-in roles have only copy 1.")
    return unit_name(name, role.common.name) if isinstance(role, BuiltinRole) else f"foundry-app-{name}-{role.common.name}@{ordinal}.service"


def selected_units(entry: dict, role="all", *, roles=None) -> dict[UnitIdentity, str]:
    units = instance_units(entry)
    if roles is not None:
        require(isinstance(roles, (list, tuple, set, frozenset)) and all(item in units for item in roles)
                and len(roles) == len(set(roles)), "invalid_role", "Select declared unit identities.")
        selected = set(roles)
    else:
        from services import select_role_units
        selected = set(select_role_units(units, role))
    return {identity: unit for identity, unit in units.items() if identity in selected}


# The frozen parsers are also the validation owners for shared lifecycle readers.
from contracts import (ARCHIVE_SCHEMA, FEATURE_PROFILE_SCHEMA, MAX_ARTIFACTS, MAX_LISTENERS, MAX_ROLES,
                       MAX_ROLE_COPIES, MAX_UNITS, UnitIdentity, UnixEndpoint,
                       TOPOLOGY_SCHEMA, PROFILE_SCHEMA, canonical_digest, contract_digest, contract_document,
                       contract_int, contract_list, contract_map, contract_name, contract_names,
                       contract_object, contract_path, contract_text, dns_hostname, plain, public_address,
                       validate_profile, socket_name)


@dataclass(frozen=True)
class PackageExecutable:
    package: str
    path: str


@dataclass(frozen=True)
class ArtifactExecutable:
    artifact: str
    entry: str


@dataclass(frozen=True)
class ApplicationExecutable:
    application: str


Executable = Union[PackageExecutable, ArtifactExecutable, ApplicationExecutable]


def package_name(value):
    require(isinstance(value, str) and re.fullmatch(r"[a-z0-9][a-z0-9+.-]{0,127}", value),
            "invalid_topology", "Use an archive package name without versions, options or repositories.")
    return value


def parse_executable(value) -> Executable:
    require(isinstance(value, dict), "invalid_topology", "Invalid executable reference.")
    if "package" in value:
        contract_object(value, ("package", "path"))
        return PackageExecutable(package_name(value["package"]), contract_path(value["path"], absolute=True))
    if "artifact" in value:
        contract_object(value, ("artifact", "entry"))
        return ArtifactExecutable(contract_name(value["artifact"]), contract_name(value["entry"]))
    contract_object(value, ("application",))
    return ApplicationExecutable(contract_name(value["application"]))


class ArgumentKind(str, Enum):
    LITERAL = "literal"
    CONFIG = "config"
    LISTENER_PORT = "listener_port"
    LISTENER_ADDRESS = "listener_address"
    LISTENER_SOCKET_DIRECTORY = "listener_socket_directory"
    LISTENER_SOCKET_NAME = "listener_socket_name"
    LISTENER_SOCKET_PATH = "listener_socket_path"
    BINDING_SOCKET_DIRECTORY = "binding_socket_directory"
    BINDING_SOCKET_NAME = "binding_socket_name"
    BINDING_SOCKET_PATH = "binding_socket_path"
    BUNDLE = "bundle"
    COPY_NUMBER = "copy_number"
    STATE_PATH = "state_path"
    RUNTIME_PATH = "runtime_path"
    SECRET_FILE = "secret_file"
    BINDING = "binding"
    CONFIG_ROOT = "config_root"
    DATA_ROOT = "data_root"
    SHARED_DIRECTORY_PATH = "shared_directory_path"


LISTENER_SOCKET_ARGUMENTS = frozenset({ArgumentKind.LISTENER_SOCKET_DIRECTORY, ArgumentKind.LISTENER_SOCKET_NAME,
                                       ArgumentKind.LISTENER_SOCKET_PATH})
BINDING_SOCKET_ARGUMENTS = frozenset({ArgumentKind.BINDING_SOCKET_DIRECTORY, ArgumentKind.BINDING_SOCKET_NAME,
                                      ArgumentKind.BINDING_SOCKET_PATH})


def _secret_file_name(value):
    """Secret argv references name the same environment key as secret_files."""
    require(isinstance(value, str) and re.fullmatch(r"[A-Z][A-Z0-9_]{0,119}_FILE", value),
            "invalid_topology", "Secret environment references require _FILE names.")
    require(not value.startswith(("FOUNDRY_", "DEPLOY_", "APP__", "LD_", "PYTHON")),
            "invalid_topology", "Secret file variables cannot override framework or loader settings.")
    return value


@dataclass(frozen=True)
class Argument:
    kind: ArgumentKind
    value: str

    @classmethod
    def parse(cls, value):
        require(isinstance(value, dict) and len(value) == 1, "invalid_topology", "Arguments require exactly one tag.")
        tag, item = next(iter(value.items()))
        require(tag in tuple(k.value for k in ArgumentKind), "invalid_topology", f"Unknown argument reference {plain(tag)}.")
        if tag == "literal":
            # Empty argv elements are meaningful; controls are not.
            require(isinstance(item, str) and len(item.encode("utf-8", errors="surrogatepass")) <= 4096
                    and not any(0xD800 <= ord(c) <= 0xDFFF for c in item)
                    and all(ord(c) >= 32 and ord(c) != 127 for c in item), "invalid_topology", "Invalid literal argument.")
        elif tag in ("copy_number", "config_root", "data_root"):
            require(item == "self", "invalid_topology", "Copy ordinal reference must select self.")
        elif tag in ("state_path", "runtime_path"):
            contract_path(item)
        elif tag == "secret_file":
            _secret_file_name(item)
        else:
            contract_name(item)
        return cls(ArgumentKind(tag), item)


@dataclass(frozen=True)
class EndpointBinding:
    role: str
    listener: str
    scheme: str


@dataclass(frozen=True)
class CopiesBinding:
    role: str
    listener: str
    scheme: str
    secret: str | None = None


@dataclass(frozen=True)
class PublicListenerReference:
    role: str
    listener: str


@dataclass(frozen=True)
class ExecutableBinding:
    executable: Executable


@dataclass(frozen=True)
class BundleDirectoryBinding:
    mount: str


Binding = Union[EndpointBinding, ExecutableBinding, BundleDirectoryBinding, PublicListenerReference, CopiesBinding]


def parse_binding(value) -> Binding:
    require(isinstance(value, dict) and len(value) == 1, "invalid_topology", "Bindings require exactly one tag.")
    if "bundle" in value:
        return BundleDirectoryBinding(contract_name(value["bundle"]))
    if "executable" in value:
        return ExecutableBinding(parse_executable(value["executable"]))
    if "public_listener" in value:
        listener = contract_object(value["public_listener"], ("role", "listener"))
        return PublicListenerReference(contract_name(listener["role"]), contract_name(listener["listener"]))
    if "copies" in value:
        copies = contract_object(value["copies"], ("role", "listener", "scheme"), ("secret",))
        require(copies["scheme"] in ("tcp", "http", "unix"), "invalid_topology", "Unsupported copy endpoint scheme.")
        return CopiesBinding(contract_name(copies["role"]), contract_name(copies["listener"]), copies["scheme"],
                             contract_name(copies["secret"]) if "secret" in copies else None)
    contract_object(value, ("endpoint",))
    endpoint = contract_object(value["endpoint"], ("role", "listener", "scheme"))
    require(endpoint["scheme"] in ("tcp", "http", "unix"), "unsupported_capability", "Unsupported private endpoint scheme.")
    return EndpointBinding(contract_name(endpoint["role"]), contract_name(endpoint["listener"]), endpoint["scheme"])


@dataclass(frozen=True)
class ConfigFile:
    source: str
    mode: str
    bindings: tuple[tuple[str, Argument], ...]
    format: str | None = None
    path: str = "value"
    directory_environment: str | None = None

    def iter_files(self):
        return (self,)

    @classmethod
    def parse(cls, value):
        contract_object(value, ("source", "mode"), ("bindings", "format", "path", "directory_environment"))
        source = contract_path(value["source"])
        require(source.startswith("deploy/files/"), "invalid_topology", "Config sources belong under deploy/files/.")
        require(value["mode"] in ("immutable", "seed-once", "recreate", "rendered-json", "rendered-template"),
                "invalid_topology", "Unknown configuration mode.")
        format = value.get("format")
        require(("format" not in value and value["mode"] != "rendered-template") or
                (format in ("ini", "yaml", "json", "text") and value["mode"] in ("rendered-template", "recreate")),
                "invalid_topology", "Templates require a format and rendered-template/recreate mode; seed-once is not safe for rotation.")
        path = contract_path(value.get("path", "value"))
        directory_environment = value.get("directory_environment")
        require(("directory_environment" not in value or directory_environment in ("HOME", "XDG_CONFIG_HOME"))
                and (not {"path", "directory_environment"}.intersection(value) or format is not None),
                "invalid_topology", "Template directories may supply only HOME or XDG_CONFIG_HOME.")
        require(format is None or "bindings" not in value, "invalid_topology",
                "Templates use placeholders, not JSON pointer bindings.")
        bindings = value.get("bindings", {})
        require(isinstance(bindings, dict) and len(bindings) <= 128
                and (not bindings or value["mode"] in ("rendered-json", "recreate")),
                "invalid_topology", "Only rendered-json/recreate config accepts field bindings.")
        result = []
        for pointer, raw in sorted(bindings.items()):
            contract_text(pointer)
            require(pointer.startswith("/") and not re.search(r"~(?![01])", pointer),
                    "invalid_topology", "Invalid JSON pointer.")
            argument = Argument.parse(raw)
            require(argument.kind in (ArgumentKind.LISTENER_ADDRESS, ArgumentKind.LISTENER_PORT,
                                      ArgumentKind.BUNDLE, ArgumentKind.BINDING, ArgumentKind.COPY_NUMBER,
                                      ArgumentKind.SECRET_FILE),
                    "invalid_topology", "Config fields require typed nonsecret bindings.")
            result.append((pointer, argument))
        pointers = [p for p, _ in result]
        require(not any(b.startswith(a + "/") for a in pointers for b in pointers if a != b),
                "invalid_topology", "Configuration pointers overlap.")
        return cls(source, value["mode"], tuple(result), format, path, directory_environment)


@dataclass(frozen=True)
class ConfigTree:
    files: tuple[ConfigFile, ...]
    directory_environment: str | None = None

    def iter_files(self):
        return self.files

    @classmethod
    def parse(cls, value):
        from dataclasses import replace
        contract_object(value, ("files",), ("directory_environment",))
        files = value["files"]
        require(isinstance(files, dict) and 1 <= len(files) <= 32,
                "invalid_topology", "Configuration trees require 1 to 32 files.")
        paths = [contract_path(path) for path in files]
        require(all(len(path.split("/")) <= 8 for path in paths)
                and not any(b.startswith(a + "/") for a in paths for b in paths if a != b),
                "invalid_topology", "Configuration tree paths exceed depth 8 or overlap.")
        result = []
        for path in sorted(paths):
            declaration = contract_object(files[path], ("source", "mode"), ("format", "bindings"))
            result.append(replace(ConfigFile.parse(declaration), path=path))
        environment = value.get("directory_environment")
        require("directory_environment" not in value or
                environment in ("HOME", "XDG_CONFIG_HOME") and any(file.format is not None for file in result),
                "invalid_topology", "Template directories may supply only HOME or XDG_CONFIG_HOME.")
        return cls(tuple(result), environment)


def parse_config(value):
    return ConfigTree.parse(value) if isinstance(value, dict) and "files" in value else ConfigFile.parse(value)


class ProxyProtocol(str, Enum):
    V1 = "v1"


@dataclass(frozen=True)
class Listener:
    transport: str
    bind: str
    tls: str | None
    authentication: bool
    socket: str | None = None
    wildcard: bool = False
    proxy_protocol: ProxyProtocol | None = None

    @classmethod
    def parse(cls, value):
        proxy_protocol = None
        if isinstance(value, dict) and "proxy_protocol" in value:
            require(value.get("transport") == "tcp" and value.get("bind") == "public",
                    "invalid_topology", "proxy_protocol is only supported on public TCP stream listeners.")
            require(value["proxy_protocol"] == ProxyProtocol.V1.value,
                    "unsupported_capability", "proxy_protocol must be v1; the supported nginx packages do not send v2.")
            proxy_protocol = ProxyProtocol(value["proxy_protocol"])
        if isinstance(value, dict) and value.get("transport") == "unix":
            contract_object(value, ("transport", "socket"))
            return cls("unix", "private", None, False, socket_name(value["socket"]))
        contract_object(value, ("transport", "bind"), ("tls", "authentication", "wildcard", "proxy_protocol"))
        require(value["transport"] == "tcp", "unsupported_capability", "UDP listeners require a later capability.")
        require(value["bind"] in ("loopback", "public"), "invalid_topology", "Invalid listener intent.")
        wildcard = value.get("wildcard", False)
        require(type(wildcard) is bool and (not wildcard or value["bind"] == "loopback"),
                "invalid_topology", "Wildcard TCP listeners must be private and use an explicit boolean.")
        if value["bind"] == "public":
            require(value.get("tls") in ("edge", "none") and value.get("authentication") is True,
                    "unsupported_capability", "Public TCP requires tls edge or none and explicit application authentication acknowledgement.")
        else:
            require("tls" not in value and "authentication" not in value,
                    "invalid_topology", "Private listeners do not declare public edge policy.")
        return cls("tcp", value["bind"], value.get("tls"), value.get("authentication", False),
                   wildcard=wildcard, proxy_protocol=proxy_protocol)


@dataclass(frozen=True)
class Probe:
    kind: str
    listener: str
    timeout_seconds: int
    path: str | None
    status: int | None
    body: str | None

    @classmethod
    def parse(cls, value):
        contract_object(value, ("kind", "listener"), ("timeout_seconds", "path", "status", "body"))
        require(value["kind"] in ("tcp", "http", "unix"), "invalid_topology", "Only local TCP/HTTP/Unix readiness is supported.")
        if value["kind"] == "http":
            path = contract_text(value.get("path"))
            require(path.startswith("/") and not path.startswith("//") and not any(c in path for c in "?#\\"),
                    "invalid_topology", "Readiness uses a local HTTP path without query or fragment.")
            status = contract_int(value.get("status"), 200, 299)
            body = contract_text(value["body"], limit=1024) if "body" in value else None
        else:
            require(not set(value).intersection(("path", "status", "body")), "invalid_topology", "Socket probes have no HTTP fields.")
            path, status, body = None, None, None
        return cls(value["kind"], contract_name(value["listener"]),
                   contract_int(value.get("timeout_seconds", 30), 1, 300), path, status, body)


@dataclass(frozen=True)
class RestartPolicy:
    policy: str
    delay_seconds: int
    burst: int
    window_seconds: int
    stop_seconds: int

    @classmethod
    def parse(cls, value):
        contract_object(value, ("policy", "delay_seconds", "burst"), ("window_seconds", "stop_seconds"))
        require(value["policy"] in ("on-failure", "always", "no"), "invalid_topology", "Invalid restart policy.")
        return cls(value["policy"], contract_int(value["delay_seconds"], 1, 300), contract_int(value["burst"], 1, 20),
                   contract_int(value.get("window_seconds", 60), 1, 3600), contract_int(value.get("stop_seconds", 30), 1, 300))


@dataclass(frozen=True)
class ResourceLimits:
    memory_bytes: int
    cpu_percent: int
    tasks: int
    file_descriptors: int

    @classmethod
    def parse(cls, value):
        contract_object(value, ("memory_bytes", "cpu_percent", "tasks"), ("file_descriptors",))
        return cls(contract_int(value["memory_bytes"], 1024**2, 2**50),
                   contract_int(value["cpu_percent"], 1, 6400), contract_int(value["tasks"], 1, 65536),
                   contract_int(value.get("file_descriptors", 1024), 16, 1048576))


@dataclass(frozen=True)
class StatePolicy:
    kind: str
    acknowledged: bool
    recovery_owner: str | None = None

    @classmethod
    def parse(cls, value):
        contract_object(value, ("kind",), ("acknowledged", "recovery_owner"))
        require(value["kind"] in ("disposable", "external", "local-unprotected"), "invalid_topology", "Invalid service state policy.")
        require((value["kind"] == "local-unprotected" and value.get("acknowledged") is True)
                or (value["kind"] != "local-unprotected" and "acknowledged" not in value),
                "invalid_topology", "Unprotected local state requires an explicit acknowledgement.")
        owner = None
        if "recovery_owner" in value:
            require(value["kind"] == "external", "invalid_topology", "Only external state names a recovery owner.")
            owner = contract_text(value["recovery_owner"], limit=256)
            require(owner == owner.strip() and bool(owner.strip()),
                    "invalid_topology", "External recovery owners must be nonblank public labels without surrounding whitespace.")
        return cls(value["kind"], value.get("acknowledged", False), owner)


@dataclass(frozen=True)
class ReleaseArtifactSource:
    path: str
    build: tuple[str, ...]

    @classmethod
    def parse(cls, value):
        contract_object(value, ("release",))
        source = value["release"]
        contract_object(source, ("path",), ("build",))
        path = contract_path(source["path"])
        require(path.startswith("deploy/artifacts/"), "invalid_topology",
                "Release artifact sources belong under deploy/artifacts/.")
        build = contract_list(source["build"], contract_text, minimum=1, maximum=64) if "build" in source else ()
        return cls(path, build)


@dataclass(frozen=True)
class ReleaseArtifactPlatform:
    source: ReleaseArtifactSource

    def accepts_digest(self, checksum):
        # The release inventory, rather than a remote download pin, owns this digest.
        return contract_digest(checksum) == checksum


@dataclass(frozen=True)
class ArtifactPlatform:
    url: str
    sha256: str

    def accepts_digest(self, checksum):
        return self.sha256 == checksum

    @classmethod
    def parse(cls, value):
        if isinstance(value, dict) and "source" in value:
            contract_object(value, ("source",))
            return ReleaseArtifactPlatform(ReleaseArtifactSource.parse(value["source"]))
        contract_object(value, ("url", "sha256"))
        url = contract_text(value["url"], limit=2048)
        try:
            parsed = urlsplit(url)
            valid = (parsed.scheme == "https" and parsed.hostname and not parsed.username
                     and not parsed.password and "?" not in url and "#" not in url and "@" not in parsed.netloc
                     and parsed.port in (None, 443) and not any(c in url for c in "\\ %"))
            if valid:
                try:
                    address = ipaddress.ip_address(parsed.hostname)
                except ValueError:
                    dns_hostname(parsed.hostname)
                else:
                    valid = address.is_global and not address.is_multicast and not getattr(address, "ipv4_mapped", None)
        except ValueError:
            valid = False
        require(valid, "invalid_topology", "Artifacts require a public HTTPS origin without credentials, query or fragment.")
        return cls(url, contract_digest(value["sha256"]))


@dataclass(frozen=True)
class ArtifactProvenance:
    source_revision: str
    build_inputs: str
    license: str
    service_abi: str

    @classmethod
    def parse(cls, value):
        contract_object(value, ("source_revision", "build_inputs", "license", "service_abi"))
        return cls(*(contract_text(value[k]) for k in ("source_revision", "build_inputs", "license", "service_abi")))


@dataclass(frozen=True)
class Artifact:
    version: str
    format: str
    platforms: tuple[tuple[str, ArtifactPlatform | ReleaseArtifactPlatform], ...]
    executables: tuple[tuple[str, str], ...]
    bundles: tuple[tuple[str, str], ...]
    modules: tuple[str, ...]
    provenance: ArtifactProvenance | None

    @classmethod
    def parse(cls, value):
        contract_object(value, ("version", "format", "platforms"), ("executables", "bundles", "modules", "provenance"))
        version = contract_path(value["version"])
        require("/" not in version and len(version) <= 128, "invalid_topology", "Invalid artifact version label.")
        require(value["format"] in ("file", "tar.gz"), "unsupported_capability", "Unsupported artifact format.")
        platforms = value["platforms"]
        require(isinstance(platforms, dict) and 1 <= len(platforms) <= 2
                and platforms.keys() <= {"linux-amd64", "linux-arm64"}, "invalid_topology", "Unsupported artifact platforms.")
        executables = contract_map(value.get("executables", {}), contract_path, maximum=64)
        bundles = contract_map(value.get("bundles", {}), contract_path, maximum=64)
        modules = contract_list(value.get("modules", []), contract_path, maximum=256)
        require(executables or bundles, "invalid_topology", "Artifacts must export an executable or bundle.")
        require(len(set(modules)) == len(modules) and all(any(m.startswith(p + "/") for _, p in bundles) for m in modules),
                "invalid_topology", "Modules must be unique declared bundle members.")
        require(value["format"] != "file" or (len(executables) == 1 and not bundles and not modules),
                "invalid_topology", "File artifacts export one executable only.")
        provenance = ArtifactProvenance.parse(value["provenance"]) if "provenance" in value else None
        require(not bundles or provenance is not None, "invalid_topology", "Bundle exports require source/build/license/ABI provenance.")
        return cls(version, value["format"], tuple((k, ArtifactPlatform.parse(v)) for k, v in sorted(platforms.items())),
                   executables, bundles, modules, provenance)


@dataclass(frozen=True)
class ApplicationBinary:
    go_package: str | None
    platforms: tuple[tuple[str, str], ...]

    @classmethod
    def parse(cls, value):
        require(isinstance(value, dict) and len(value) == 1, "invalid_topology", "Application executable requires one build source.")
        if "go_package" in value:
            package = contract_text(value["go_package"])
            require(package.startswith("./cmd/"), "invalid_topology", "Declare a local cmd package.")
            contract_path(package[2:])
            return cls(package, ())
        contract_object(value, ("platforms",))
        platforms = value["platforms"]
        require(isinstance(platforms, dict) and 1 <= len(platforms) <= 2
                and platforms.keys() <= {"linux-amd64", "linux-arm64"}, "invalid_topology", "Invalid application binary platforms.")
        parsed = tuple((k, contract_path(v)) for k, v in sorted(platforms.items()))
        require(all(p.startswith("deploy/bin/") for _, p in parsed), "invalid_topology", "Application binaries belong under deploy/bin/.")
        return cls(None, parsed)


@dataclass(frozen=True)
class ArtifactMount:
    artifact: str
    bundle: str
    area: str
    path: str

    @classmethod
    def parse(cls, value):
        contract_object(value, ("artifact", "bundle", "area", "path"))
        require(value["area"] in ("config", "data"), "invalid_topology", "Bundles must use a service-local config/data area.")
        return cls(contract_name(value["artifact"]), contract_name(value["bundle"]), value["area"], contract_path(value["path"]))


@dataclass(frozen=True)
class RoleCommon:
    name: str
    packages: tuple[str, ...]
    requires: tuple[str, ...]
    bindings: tuple[tuple[str, Binding], ...]
    maintenance: str
    artifact_mounts: tuple[tuple[str, ArtifactMount], ...]
    confinement: str | None = None


# The command of the release's own program that runs each built-in role.
BUILTIN_COMMANDS = {"http": "serve", "worker": "queue:work", "scheduler": "schedule:work"}


@dataclass(frozen=True)
class BuiltinRole:
    common: RoleCommon


@dataclass(frozen=True)
class ExecutableRole:
    common: RoleCommon
    executable: Executable
    arguments: tuple[Argument, ...]
    configs: tuple[tuple[str, ConfigFile | ConfigTree], ...]
    secret_files: tuple[tuple[str, str], ...]
    listeners: tuple[tuple[str, Listener], ...]
    readiness: Probe
    restart: RestartPolicy
    limits: ResourceLimits
    state: StatePolicy
    environment: tuple[tuple[str, Argument], ...]
    recovery_rehearsal_safe: bool = False
    separate_account: bool = False


Role = Union[BuiltinRole, ExecutableRole]


def has_own_account(role):
    return isinstance(role, ExecutableRole) and role.separate_account


def _closed_to(role, used, what):
    require(not used, "invalid_topology", f"Role {role} has a separate account and cannot use {what}: "
            "only the account of the instance can open it.")


def _separate_account(role, value, bindings, listeners):
    """Refuse, before a server is involved, what would fail when the program starts."""
    if "account" not in value:
        return False
    require(value["account"] == "separate", "invalid_topology",
            'A role runs under the account of its instance unless it declares "account": "separate".')
    _closed_to(role, any(listener.transport == "unix" for _, listener in listeners) or any(
        isinstance(binding, (EndpointBinding, CopiesBinding)) and binding.scheme == "unix" for _, binding in bindings), "a Unix socket")
    _closed_to(role, any(isinstance(binding, CopiesBinding) and binding.secret is not None for _, binding in bindings),
               "the secret file of another role")
    return True


def _role(value):
    require(isinstance(value, dict), "invalid_topology", "Role must be an object.")
    require("proxy_protocol" not in value, "invalid_topology",
            "Declare proxy_protocol on a public TCP stream listener, not on a role; the built-in HTTP role uses forwarded headers.")
    require(not set(value).intersection(("wrapper", "instances")),
            "unsupported_capability", "Wrappers and numbered services require a later capability.")
    common = ("packages", "requires", "bindings", "maintenance", "artifact_mounts", "network")
    custom = ("executable", "arguments", "configs", "secret_files", "listeners", "readiness", "restart", "limits", "state", "environment",
              "recovery_rehearsal_safe", "account")
    contract_object(value, ("name", "kind"), common + custom)
    name = contract_name(value["name"])
    require(value["kind"] in ("builtin", "executable"), "invalid_topology", "Unknown role kind.")
    builtin = value["kind"] == "builtin"
    require((name in SERVICE_ROLES) == builtin, "invalid_topology", "Built-in names are reserved.")
    packages = contract_list(value.get("packages", []), package_name, maximum=128)
    require(len(packages) == len(set(packages)), "invalid_topology", "Duplicate package requirements.")
    requires = contract_names(value.get("requires", ["http"] if name in ("scheduler", "worker") else []))
    maintenance = value.get("maintenance", "serve" if name == "http" else "stop")
    require(maintenance in ("continue", "serve", "stop"), "invalid_topology", "Invalid maintenance policy.")
    confinement = None
    if "network" in value:
        network = contract_object(value["network"], ("confinement",))
        require(network["confinement"] == "loopback" and name != "http", "invalid_topology",
                "Role confinement must be loopback; the public HTTP role cannot be confined.")
        confinement = network["confinement"]
    shared = RoleCommon(name, packages, requires, contract_map(value.get("bindings", {}), parse_binding, maximum=128), maintenance,
                        contract_map(value.get("artifact_mounts", {}), ArtifactMount.parse, maximum=64), confinement)
    if builtin:
        require(not set(value).intersection(custom), "invalid_topology", "Built-in runtime commands cannot be overridden.")
        return BuiltinRole(shared)
    contract_object(value, ("name", "kind", "executable", "readiness", "restart", "limits", "state"), common + custom)
    rehearsal_safe = value.get("recovery_rehearsal_safe", False)
    require(type(rehearsal_safe) is bool, "invalid_topology", "Recovery rehearsal safety requires an explicit boolean.")
    configs = contract_map(value.get("configs", {}), parse_config, maximum=64)
    listeners = contract_map(value.get("listeners", {}), Listener.parse, maximum=MAX_LISTENERS)
    require(all(not listener.wildcard or confinement == "loopback" for _, listener in listeners),
            "invalid_topology", "Wildcard listeners require role network confinement to loopback.")
    require(confinement is None or all(listener.bind != "public" for _, listener in listeners),
            "invalid_topology", "A loopback-confined role cannot declare a public listener.")
    args = contract_list(value.get("arguments", []), Argument.parse, maximum=128)
    require(sum(len(a.value.encode()) for a in args) <= 32768, "invalid_topology", "Argument vector is too large.")
    secrets = value.get("secret_files", {})
    require(isinstance(secrets, dict) and len(secrets) <= 64,
            "invalid_topology", "Secret environment references require _FILE names.")
    environment = value.get("environment", {})
    require(isinstance(environment, dict) and len(environment) <= 64
            and all(isinstance(k, str) and re.fullmatch(r"[A-Z][A-Z0-9_]{0,127}", k)
                    and not k.endswith("_FILE") and not k.startswith(("APP__", "LD_", "PYTHON"))
                    and k not in ("PATH", "HOME", "USER", "LOGNAME", "SHELL") for k in environment),
            "invalid_topology", "Environment must be bounded explicit nonsecret settings; use secret_files for secrets.")
    env = tuple((k, Argument.parse(v)) for k, v in sorted(environment.items()))
    require(not any(key.removesuffix("_FILE") in environment for key in secrets),
            "invalid_topology", "A service secret file cannot also have a value environment variable.")
    require(all(a.kind is not ArgumentKind.SECRET_FILE for _, a in env),
            "invalid_topology", "Secret paths require the secret_files owner.")
    return ExecutableRole(shared, parse_executable(value["executable"]), args, configs,
                          tuple((_secret_file_name(k), secret_reference(v)) for k, v in sorted(secrets.items())), listeners,
                          Probe.parse(value["readiness"]), RestartPolicy.parse(value["restart"]),
                          ResourceLimits.parse(value["limits"]), StatePolicy.parse(value["state"]),
                          env, rehearsal_safe, _separate_account(name, value, shared.bindings, listeners))


@dataclass(frozen=True)
class SharedDirectory:
    state: str
    max_bytes: int
    writers: tuple[str, ...]
    readers: tuple[str, ...]

    @classmethod
    def parse(cls, value):
        contract_object(value, ("state", "max_bytes", "writers", "readers"))
        require(value["state"] == "disposable", "invalid_topology", "Shared directories must be disposable.")
        from contracts import shared_directory_limit
        size = shared_directory_limit(value["max_bytes"])
        writers = contract_list(value["writers"], contract_name, minimum=1, maximum=MAX_ROLES)
        readers = contract_list(value["readers"], contract_name, maximum=MAX_ROLES)
        require(len(set(writers + readers)) == len(writers + readers),
                "invalid_topology", "Shared directory roles must be unique and have one access mode.")
        return cls("disposable", size, writers, readers)

    def access(self, role):
        return "read-write" if role in self.writers else "read-only" if role in self.readers else None


def secret_reference(value):
    if isinstance(value, str):
        return contract_name(value)
    contract_object(value, ("secret",), ("scope",))
    require("scope" not in value or value["scope"] == "copy", "invalid_topology", "Unknown secret scope.")
    return contract_name(value["secret"])


@dataclass(frozen=True)
class SecretDeclaration:
    prompt: str
    scope: str = "role"

    @classmethod
    def parse(cls, value):
        contract_object(value, (), ("prompt", "scope"))
        require("scope" not in value or value["scope"] == "copy", "invalid_topology", "Unknown secret scope.")
        return cls(contract_text(value.get("prompt", "Service secret"), limit=256), value.get("scope", "role"))


@dataclass(frozen=True)
class Topology:
    schema: int
    roles: tuple[Role, ...]
    artifacts: tuple[tuple[str, Artifact], ...]
    application_executables: tuple[tuple[str, ApplicationBinary], ...]
    secrets: tuple[tuple[str, SecretDeclaration], ...]
    sha256: str
    canonical_json: str
    shared_directories: tuple[tuple[str, SharedDirectory], ...] = ()

    def projection(self):
        """Owned wire snapshot; the immutable parsed declaration remains authoritative."""
        return json.loads(self.canonical_json)


SERVICE_SECRET_PREFIX = "FOUNDRY_SERVICE_SECRET__"


def service_secret_component(name):
    return contract_name(name).upper().replace("-", "_")


def service_secret_keys(names):
    """Map declaration names to the reserved private configuration namespace."""
    result, aliases = {}, set()
    for name in sorted(names):
        key = SERVICE_SECRET_PREFIX + service_secret_component(name)
        require(key not in aliases and key + "_FILE" not in aliases,
                "invalid_topology", "Service secret names collide in the configuration namespace.")
        result[key] = name
        aliases.update((key, key + "_FILE"))
    return result


def parse_topology(document, *, registered=False) -> Topology:
    value = contract_document(document)
    require(isinstance(value, dict) and type(value.get("schema")) is int,
            "invalid_topology", "Topology requires an integer schema.")
    if value["schema"] == 1:
        legacy = validate_topology(value, registered=registered)
        projection = {k: v for k, v in legacy.items() if k != "sha256"}
        roles = tuple(_role({**r, "kind": "builtin"}) for r in projection["roles"])
        return Topology(1, roles, (), (), (), legacy["sha256"], json.dumps(projection, sort_keys=True, separators=(",", ":")))
    require(value["schema"] == TOPOLOGY_SCHEMA, "unsupported_schema", "Unsupported topology schema.")
    contract_object(value, ("schema", "roles", *(["sha256"] if registered else [])),
                    ("artifacts", "application_executables", "secrets", "shared_directories"))
    roles = contract_list(value["roles"], _role, maximum=MAX_ROLES, minimum=1)
    names = {r.common.name for r in roles}
    require(len(names) == len(roles) and "http" in names, "invalid_topology", "Roles must be unique and include HTTP.")
    shared = contract_map(value.get("shared_directories", {}), SharedDirectory.parse, maximum=32)
    require(all(set(directory.writers + directory.readers) <= names for _, directory in shared),
            "invalid_topology", "Shared directories must reference declared roles.")
    for role in roles:
        granted = {name for name, directory in shared if directory.access(role.common.name)}
        require(not granted & dict(role.common.bindings).keys(),
                "invalid_topology", "Shared directory names must not collide with role binding names.")
        _closed_to(role.common.name, granted and has_own_account(role), "a shared directory")
    artifacts = contract_map(value.get("artifacts", {}), Artifact.parse, maximum=MAX_ARTIFACTS)
    binaries = contract_map(value.get("application_executables", {}), ApplicationBinary.parse, maximum=64)
    secrets = contract_map(value.get("secrets", {}), SecretDeclaration.parse, maximum=128)
    for raw_role in value["roles"]:
        for reference in raw_role.get("secret_files", {}).values():
            if isinstance(reference, dict) and "scope" in reference:
                require(secret_reference(reference) in dict(secrets)
                        and dict(secrets)[reference["secret"]].scope == reference["scope"],
                        "invalid_topology", "Secret reference scope must match its declaration.")
    service_secret_keys(dict(secrets))
    graph = {r.common.name: (*r.common.requires, *(b.role for _, b in r.common.bindings if isinstance(b, CopiesBinding)))
             for r in roles}
    visited, visiting = set(), set()
    def visit(name):
        require(name in names and name not in visiting, "invalid_topology", "Unknown role dependency or dependency cycle.")
        if name in visited:
            return
        visiting.add(name)
        for dependency in graph[name]:
            visit(dependency)
        visiting.remove(name)
        visited.add(name)
    for name in graph:
        visit(name)
    require(sum(len(r.listeners) for r in roles if isinstance(r, ExecutableRole)) <= MAX_LISTENERS,
            "invalid_topology", "Too many listeners.")
    sockets = [listener.socket for role in roles if isinstance(role, ExecutableRole)
               for _, listener in role.listeners if listener.transport == "unix"]
    require(len(sockets) == len(set(sockets)), "invalid_topology", "Unix socket names must be unique within the instance.")
    role_map, artifact_map, binary_map = {r.common.name: r for r in roles}, dict(artifacts), dict(binaries)
    def executable(reference, role):
        if isinstance(reference, PackageExecutable):
            require(reference.package in role.common.packages, "invalid_topology", "Executable package must be declared by its consuming role.")
        elif isinstance(reference, ArtifactExecutable):
            require(reference.artifact in artifact_map and reference.entry in dict(artifact_map[reference.artifact].executables),
                    "invalid_topology", "Unknown artifact executable export.")
        else:
            require(reference.application in binary_map, "invalid_topology", "Unknown application executable.")
    for role in roles:
        mounts = dict(role.common.artifact_mounts)
        for mount in mounts.values():
            require(mount.artifact in artifact_map and mount.bundle in dict(artifact_map[mount.artifact].bundles),
                    "invalid_topology", "Unknown artifact bundle export.")
        for _, binding in role.common.bindings:
            if isinstance(binding, ExecutableBinding):
                executable(binding.executable, role)
            elif isinstance(binding, BundleDirectoryBinding):
                require(binding.mount in mounts, "invalid_topology", "Bundle binding requires a service-local mounted export.")
            else:
                target = role_map.get(binding.role)
                listeners = dict(target.listeners) if isinstance(target, ExecutableRole) else {"http": None} if binding.role == "http" else {}
                require(binding.listener in listeners, "invalid_topology", "Unknown endpoint listener.")
                if isinstance(binding, CopiesBinding):
                    require(isinstance(target, ExecutableRole), "invalid_topology", "Copies require an executable provider.")
                    require(binding.secret is None or binding.secret in dict(target.secret_files).values()
                            and dict(secrets).get(binding.secret) is not None
                            and dict(secrets)[binding.secret].scope == "copy",
                            "invalid_topology", "Copies secrets must be copy-scoped and declared by their provider.")
                if isinstance(binding, PublicListenerReference):
                    require(isinstance(target, ExecutableRole) and listeners[binding.listener].bind == "public",
                            "invalid_topology", "Public listener bindings require a declared public listener.")
                else:
                    unix = listeners[binding.listener] is not None and listeners[binding.listener].transport == "unix"
                    require((binding.scheme == "unix") == unix, "invalid_topology", "Endpoint scheme must match the listener transport.")
                    require(not unix or binding.role in role.common.requires,
                            "invalid_topology", "Unix endpoint consumers must require their provider role.")
        destinations = [(m.area, m.path) for m in mounts.values()]
        if isinstance(role, ExecutableRole):
            destinations += [("config", name) for name, _ in role.configs]
        require(not any(a == b and (p == q or p.startswith(q + "/") or q.startswith(p + "/"))
                        for i, (a, p) in enumerate(destinations) for b, q in destinations[i+1:]),
                "invalid_topology", "Service-local config and bundle destinations overlap.")
        if not isinstance(role, ExecutableRole):
            continue
        executable(role.executable, role)
        listeners, configs = dict(role.listeners), dict(role.configs)
        require(role.readiness.listener in listeners, "invalid_topology", "Readiness requires a declared listener.")
        require(listeners[role.readiness.listener].proxy_protocol is None, "invalid_topology",
                "Readiness requires a separate non-PROXY listener; local TCP/HTTP probes do not send PROXY headers.")
        require((role.readiness.kind == "unix") == (listeners[role.readiness.listener].transport == "unix"),
                "invalid_topology", "Readiness kind must match the listener transport.")
        require(all(secret in dict(secrets) for _, secret in role.secret_files), "invalid_topology", "Unknown secret reference.")
        references = list(role.arguments) + [a for _, a in role.environment] + [
            a for config in configs.values() for file in config.iter_files() for _, a in file.bindings]
        for argument in references:
            if argument.kind in LISTENER_SOCKET_ARGUMENTS:
                require(argument.value in listeners and listeners[argument.value].transport == "unix",
                        "invalid_topology", "Socket references require a Unix listener.")
            if argument.kind in BINDING_SOCKET_ARGUMENTS:
                binding = dict(role.common.bindings).get(argument.value)
                require(isinstance(binding, EndpointBinding) and binding.scheme == "unix",
                        "invalid_topology", "Socket binding references require a Unix endpoint.")
            if argument.kind in (ArgumentKind.LISTENER_PORT, ArgumentKind.LISTENER_ADDRESS):
                require(argument.value in listeners and listeners[argument.value].transport == "tcp",
                        "invalid_topology", "Address and port references require a TCP listener.")
            targets = {ArgumentKind.CONFIG: configs, ArgumentKind.LISTENER_PORT: listeners,
                       ArgumentKind.SHARED_DIRECTORY_PATH: {name for name, directory in shared if directory.access(role.common.name)},
                       ArgumentKind.LISTENER_ADDRESS: listeners, ArgumentKind.BUNDLE: mounts,
                       ArgumentKind.SECRET_FILE: dict(role.secret_files), ArgumentKind.BINDING: dict(role.common.bindings)}
            require(argument.kind not in targets or argument.value in targets[argument.kind],
                    "invalid_topology", "Unknown role argument/config reference.")
            require(argument.kind is not ArgumentKind.BINDING or
                    not isinstance(dict(role.common.bindings)[argument.value], (PublicListenerReference, CopiesBinding)),
                    "invalid_topology", "Public listener records are available through the runtime descriptor, not scalar binding arguments.")
    projection = {k: v for k, v in value.items() if k != "sha256"}
    checksum = canonical_digest(projection)
    require(not registered or value["sha256"] == checksum, "invalid_topology", "Topology checksum mismatch.")
    return Topology(TOPOLOGY_SCHEMA, roles, artifacts, binaries, secrets, checksum,
                    json.dumps(projection, sort_keys=True, separators=(",", ":")), shared)


@dataclass(frozen=True)
class PublicListenerBinding:
    ports: tuple[int, ...]
    source_cidrs: tuple[str, ...]
    hostname: str
    public_addresses: tuple[str, ...]
    dns_mode: str = "external"
    zone_id: str | None = None
    records: tuple[Record, ...] = ()

    @classmethod
    def parse(cls, value):
        require(not isinstance(value, dict) or "proxy_protocol" not in value, "invalid_profile",
                "Declare proxy_protocol on the topology's public TCP stream listener, not in profile bindings.")
        contract_object(value, ("ports", "source_cidrs", "dns"))
        ports = contract_list(value["ports"], lambda p: contract_int(p, 1, 65535), minimum=1, maximum=MAX_ROLE_COPIES)
        require(len(set(ports)) == len(ports), "invalid_profile", "Public ports must be unique.")
        def cidr(item):
            try:
                network = ipaddress.ip_network(item, strict=True) if isinstance(item, str) else None
            except ValueError:
                network = None
            require(network is not None and str(network) == item, "invalid_profile", "Source CIDRs must be canonical.")
            return item
        cidrs = contract_list(value["source_cidrs"], cidr, minimum=1, maximum=64)
        dns = contract_object(value["dns"], ("mode", "hostname", "public_addresses", "proxied"), ("zone_id", "records"))
        require(dns["mode"] in ("external", "managed") and dns["proxied"] is False,
                "unsupported_capability", "Public TCP requires DNS-only records.")
        addresses = contract_list(dns["public_addresses"], public_address, minimum=1, maximum=16)
        require(len(set(cidrs)) == len(cidrs) and len(set(addresses)) == len(addresses), "invalid_profile", "Duplicate network bindings.")
        require({ipaddress.ip_network(c).version for c in cidrs} <= {ipaddress.ip_address(a).version for a in addresses},
                "invalid_profile", "Source CIDRs require a bound address family.")
        records, zone = (), None
        if dns["mode"] == "managed":
            from dns import Record, provider_id
            require("records" in dns and "zone_id" in dns, "invalid_profile", "Managed DNS requires a zone and per-record ownership.")
            records = contract_list(dns["records"], Record.parse, minimum=1, maximum=16)
            zone = provider_id(dns["zone_id"])
            require(len({r.ownership_id for r in records}) == len(records)
                    and len({r.address for r in records}) == len(records)
                    and {r.address for r in records} == set(addresses),
                    "invalid_profile", "Managed records must cover explicit public addresses exactly once.")
        else:
            require("records" not in dns and "zone_id" not in dns, "invalid_profile", "External DNS has no managed ownership fields.")
        return cls(ports, cidrs, dns_hostname(dns["hostname"]), addresses, dns["mode"], zone, records)


@dataclass(frozen=True)
class DeploymentProfile:
    schema: int
    instance_id: str
    host_id: str | None
    architecture: str
    placement: tuple[tuple[str, int], ...]
    listeners: tuple[tuple[str, PublicListenerBinding], ...]
    canonical_json: str

    def projection(self):
        return json.loads(self.canonical_json)


def parse_placement(value):
    """Parse schema-3 role counts within the copy and unit bounds."""
    placement = contract_map(value, lambda v: contract_int(v, 0, MAX_ROLE_COPIES), maximum=MAX_ROLES)
    require(sum(count for _, count in placement) <= MAX_UNITS,
            "invalid_profile", "An instance permits at most 256 concrete units.")
    return placement


def expand_placement(topology, instance_id, placement):
    """One declaration per concrete identity, ordered by declaration then ordinal."""
    counts = dict(placement)
    require(len(counts) == len(placement) and parse_placement(counts) == tuple(sorted(placement)),
            "invalid_profile", "Invalid placement counts.")
    require(set(counts) == {r.common.name for r in topology.roles} and counts.get("http") == 1,
            "invalid_profile", "Placement must explicitly cover every role and place HTTP.")
    units, sockets = {}, set()
    for role in topology.roles:
        count = counts[role.common.name]
        require(not isinstance(role, BuiltinRole) or count <= 1,
                "invalid_profile", "Built-in roles permit only zero or one copy.")
        require(not count or all(counts[d] for d in role.common.requires),
                "invalid_profile", "Placed role prerequisites must be placed.")
        require(not count or all(not isinstance(b, (EndpointBinding, PublicListenerReference)) or counts[b.role]
                                 for _, b in role.common.bindings),
                "invalid_profile", "A placed consumer cannot bind an unplaced listener.")
        for ordinal in range(1, count + 1):
            identity = UnitIdentity(instance_id, role.common.name, ordinal)
            units[identity] = role
            if isinstance(role, ExecutableRole):
                for name, listener in role.listeners:
                    if listener.transport == "unix":
                        endpoint = UnixEndpoint.for_listener(instance_id, identity.role, name, listener.socket, ordinal=ordinal)
                        require(endpoint.path not in sockets, "invalid_profile", "Expanded Unix socket names overlap.")
                        sockets.add(endpoint.path)
    return units


def validate_feature_profile(value, project=None):
    """Validate topology-independent profile fields through their frozen owners."""
    require(type(value.get("schema")) is int and value["schema"] == FEATURE_PROFILE_SCHEMA,
            "unsupported_schema", "Feature profiles require schema 3.")
    require("placement" in value and "listeners" in value, "invalid_profile", "Profile 3 requires placement and listener bindings.")
    legacy = {k: v for k, v in value.items() if k not in ("placement", "listeners")}
    legacy["schema"] = PROFILE_SCHEMA
    validate_profile(legacy, project)
    placement = parse_placement(value["placement"])
    raw = value["listeners"]
    require(isinstance(raw, dict) and len(raw) <= MAX_LISTENERS, "invalid_profile", "Invalid public listener bindings.")
    listeners = tuple((n, PublicListenerBinding.parse(v)) for n, v in sorted(raw.items()))
    names, owners = {}, {}
    for _, binding in listeners:
        dns_identity = (binding.dns_mode, binding.zone_id, binding.public_addresses, binding.records)
        require(binding.hostname not in names or names[binding.hostname] == dns_identity,
                "invalid_profile", "Listeners sharing a hostname must share the exact DNS declaration.")
        names[binding.hostname] = dns_identity
        for record in binding.records:
            identity = (binding.hostname, binding.zone_id, record)
            require(record.ownership_id not in owners or owners[record.ownership_id] == identity,
                    "invalid_profile", "A DNS ownership ID must identify exactly one record.")
            owners[record.ownership_id] = identity
    from external_listeners import require_disjoint
    from firewall import PUBLIC_PORTS
    ports = [p for _, listener in listeners for p in listener.ports]
    require(len(ports) == len(set(ports)) and not PUBLIC_PORTS.intersection(ports),
            "invalid_profile", "Public listener ports overlap or conflict with reserved host services.")
    require_disjoint(value, ports)
    return placement, listeners


def public_listener_policies(topology, placement, listeners):
    """Validate public port ownership for the placed copies."""
    counts = dict(placement)
    expected = {role.common.name + "." + name: listener for role in topology.roles
                if isinstance(role, ExecutableRole) and counts[role.common.name]
                for name, listener in role.listeners if listener.bind == "public"}
    require(len(dict(listeners)) == len(listeners) and set(dict(listeners)) == set(expected),
            "invalid_profile", "Bind every placed public listener exactly once.")
    require(all(len(binding.ports) == counts[name.split(".")[0]] for name, binding in listeners),
            "invalid_profile", "Bind one public port per placed copy, ordered by ordinal.")
    return expected


def parse_profile(document, topology: Topology, project=None) -> DeploymentProfile:
    value = contract_document(document)
    require(isinstance(value, dict), "invalid_profile", "Invalid deployment profile.")
    if topology.schema == 1:
        require(value.get("schema") == PROFILE_SCHEMA, "unsupported_schema", "Topology 1 requires profile 2.")
        validate_profile(value, project)
        placement, listeners = tuple((r.common.name, 1) for r in topology.roles), ()
    else:
        placement, listeners = validate_feature_profile(value, project)
        expand_placement(topology, value["instance_id"], placement)
        public_listener_policies(topology, placement, listeners)
        platform = "linux-" + value["architecture"]
        require(all(platform in dict(a.platforms) for _, a in topology.artifacts)
                and all(a.go_package or platform in dict(a.platforms) for _, a in topology.application_executables),
                "invalid_profile", "Missing target architecture artifact or executable.")
    return DeploymentProfile(value["schema"], value["instance_id"], value["host"]["host_id"], value["architecture"],
                             placement, listeners, json.dumps(value, sort_keys=True, separators=(",", ":")))
