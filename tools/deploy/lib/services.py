"""Topology-2 inventory, literal unit rendering and tool-driven dependencies.

UnitSpec and RuntimeResolution are the handoff from artifact/package and listener
owners. No package installation, listener allocation or lifecycle activation lives
here.
"""
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager, nullcontext
from dataclasses import dataclass, replace
import http.client
import json
import os
from pathlib import Path
import re
import shlex
import socket
import time
import threading

from contracts import (Deployment, RuntimeResolution, UnitIdentity, canonical_digest,
                       contract_digest, contract_path, contract_uuid, instance_paths,
                       marker, record_document, require, SERVICE_ROLES, unit_name, MAX_UNITS, DeployError)
from topology import (ArgumentKind, BuiltinRole, ExecutableRole, PackageExecutable, has_own_account, parse_profile,
                      parse_topology, expand_placement, role_unit_name)

READINESS_INSPECTIONS = 16
READINESS_POLL_SECONDS = .1  # Until a unit is ready.
STABILITY_POLL_SECONDS = .25  # While a ready unit is watched for a change.

RUNTIME_ENTRY = "/usr/local/lib/foundry/runtime-v1"
TEMPLATES = Path(__file__).resolve().parents[1] / "server/templates"


def enabled_units(host, units, timeout=5):
    """Systemd owns deliberate enablement; journals are only observations."""
    result = []
    for role, unit in units.items():
        observed = host.run(["systemctl", "is-enabled", unit], check=False, timeout=timeout)
        status = observed.stdout.strip()
        require(status in {"enabled", "enabled-runtime", "disabled"},
                "service_enablement", "Cannot establish declared role enablement.")
        require(observed.returncode == (1 if status == "disabled" else 0),
                "service_enablement", "Cannot establish declared role enablement.")
        if status in {"enabled", "enabled-runtime"}:
            result.append(role)
    return tuple(result)


def unit_state(host, unit):
    observed = host.run(["systemctl", "show", unit,
        "--property=Id,LoadState,ActiveState,MainPID,ControlPID,ControlGroup,Job", "--no-pager"], timeout=5)
    values = dict(line.split("=", 1) for line in observed.stdout.splitlines() if "=" in line)
    require(values.get("Id") == unit and values.get("LoadState") in ("loaded", "not-found"),
            "feature_stop_unverified", "Selected unit load state is unverified.")
    return values


BOOT_TIMEOUT = 120


def require_boot_nginx(host, deadline):
    from host import ObservationBudget
    try:
        with ObservationBudget(deadline):
            while time.monotonic() < deadline:
                state = unit_state(host, "nginx.service")
                if state["LoadState"] != "loaded":
                    break
                if state.get("ActiveState") == "active":
                    return
                if state.get("ActiveState") not in ("activating", "reloading"):
                    break
                time.sleep(min(.1, max(0, deadline - time.monotonic())))
    except (DeployError, OSError):
        pass
    raise DeployError("boot_nginx_unavailable", "Boot admission requires the loaded, active nginx.service.")


def _empty_processes(host, values):
    import admission
    require(values.get("MainPID") == values.get("ControlPID") == "0" and
            values.get("ActiveState") in ("inactive", "failed"), "feature_stop_unverified",
            "Selected unit still owns a process or is changing state.")
    group = values.get("ControlGroup")
    require(group is not None and (values["LoadState"] != "not-found" or
            values["ActiveState"] == "inactive" and group == ""),
            "feature_stop_unverified", "Missing unit still has runtime state.")
    if group:
        require(group.startswith("/") and group != "/" and ".." not in group.split("/"),
                "feature_stop_unverified", "Invalid service cgroup.")
        root = admission.protected_path(host, host.paths.p("/sys/fs/cgroup" + group), "directory")
        def unreadable(error):
            if isinstance(error, FileNotFoundError):
                raise error
            raise DeployError("feature_stop_unverified", "Cgroup observation is incomplete.") from error
        observed = False
        for index, (directory, _, files) in enumerate(os.walk(root, onerror=unreadable)):
            require(index < 4096,
                    "feature_stop_unverified", "Cgroup observation is incomplete.")
            if "cgroup.procs" not in files:
                continue
            observed = True
            path = admission.protected_path(host, Path(directory) / "cgroup.procs", "file")
            require(not path.read_text().strip(), "feature_stop_unverified", "Selected unit still owns workload processes.")
        require(observed, "feature_stop_unverified", "Cgroup observation is incomplete.")


def _unit_exit(host, unit, deadline=None):
    while True:
        values = unit_state(host, unit)
        try:
            _empty_processes(host, values)
            return values
        except FileNotFoundError:
            now = time.monotonic()
            if deadline is None:
                deadline = now + 5
            require(now < deadline, "feature_stop_unverified", "Cgroup did not settle.")
            time.sleep(min(.05, deadline - now))


def stopped_unit(host, unit):
    values = _unit_exit(host, unit)
    require(values.get("Job") in ("", "0"), "feature_stop_unverified", "Selected unit has a manager job.")
    return values


def _job_unit(host, unit, properties):
    text = host.run(["systemctl", "show", unit, "--all", "--property=" + properties, "--no-pager"], timeout=5).stdout
    return dict(line.split("=", 1) for line in text.splitlines() if "=" in line)


def _manager_jobs(host):
    """ListJobs includes both object paths omitted from the text job table."""
    result = host.run(["busctl", "--system", "--json=short", "call", "org.freedesktop.systemd1",
                       "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "ListJobs"], timeout=5)
    value = json.loads(result.stdout)
    require(isinstance(value, dict) and value.get("type") == "a(usssoo)" and isinstance(value.get("data"), list)
            and len(value["data"]) == 1 and isinstance(value["data"][0], list),
            "feature_stop_unverified", "Unrecognized manager job listing.")
    return value["data"][0]


def boot_job_witness(host, invocation, waiting, eligible):
    """Prove normal systemd start ordering: root's ignore-dependencies submission mode is
    unobservable, and the exclusive admission lock still serializes Foundry admissions.
    """
    if not waiting:
        return ()
    boot, _ = admission_units(invocation.unit.instance_id)
    coordinator = _job_unit(host, boot, "Id,LoadState,ActiveState,Type,MainPID,ControlPID,ControlGroup,InvocationID,Job,Before")
    identifier = coordinator.get("Job", "")
    group = coordinator.get("ControlGroup", "")
    require(identifier.isdecimal() and int(identifier) > 0 and coordinator.get("Id") == boot and
            coordinator.get("LoadState") == "loaded" and coordinator.get("ActiveState") == "activating" and
            coordinator.get("Type") == "oneshot" and coordinator.get("InvocationID") == invocation.process.invocation_id and
            str(invocation.process.pid) in (coordinator.get("MainPID"), coordinator.get("ControlPID")) and
            group.endswith("/" + boot) and "0::" + group in host.paths.p("/proc/self/cgroup").read_text().splitlines(),
            "feature_stop_unverified", "Cannot identify the executing coordinator start job.")
    listing = host.run(["systemctl", "list-jobs", "--full", "--no-pager", "--no-legend", boot, *waiting], timeout=5)
    rows = [line.split() for line in listing.stdout.splitlines() if line.strip()]
    expected = [[identifier, boot, "start", "running"], *([job, unit, "start", "waiting"] for unit, job in waiting.items())]
    require(sorted(rows) == sorted(expected), "feature_stop_unverified", "Selected manager jobs are not stable ordered starts.")
    typed = _manager_jobs(host)
    for job, unit, kind, state in expected:
        escaped = "".join(c if c.isalnum() else f"_{ord(c):02x}" for c in unit)
        row = [int(job), unit, kind, state, "/org/freedesktop/systemd1/job/" + job,
               "/org/freedesktop/systemd1/unit/" + escaped]
        require(row in typed, "feature_stop_unverified", "Manager job or unit object path changed.")
    for unit, job in waiting.items():
        state = _job_unit(host, unit, "Id,LoadState,ActiveState,After,Job")
        require(unit in eligible and unit in coordinator.get("Before", "").split()
                and state.get("Id") == unit and state.get("LoadState") == "loaded" and state.get("ActiveState") == "inactive"
                and state.get("Job") == job and boot in state.get("After", "").split()
                and enabled_units(host, {unit: unit}) == (unit,),
                "feature_stop_unverified", "Waiting start lacks its direct coordinator ordering or enablement.")
    return identifier, tuple(sorted(waiting.items()))


def systemd_word(value, *, command=False):
    """One literal systemd word. Dollar expansion applies only to command argv."""
    require(isinstance(value, str) and all(ord(c) >= 32 and ord(c) != 127 for c in value),
            "service_argument", "Unit values must be literal text without controls.")
    value = value.replace("\\", "\\\\").replace('"', '\\"').replace("%", "%%")
    if command:
        value = value.replace("$", "$$")
    return '"' + value + '"'


def command_line(arguments):
    return " ".join(systemd_word(value, command=True) for value in arguments)


@dataclass(frozen=True)
class RoleState:
    enabled: bool
    running: bool
    held: bool
    pending: bool
    ready: bool


def expanded_unit_names(name, topology, profile):
    instance_paths(name)
    return {identity: role_unit_name(name, role, identity.ordinal)
            for identity, role in expand_placement(topology, profile.instance_id, profile.placement).items()}


def unit_specs(deployment):
    """Index the validated persisted inventory by the same key as names and readiness."""
    return {spec.identity: spec for spec in Deployment.parse(record_document(deployment)).units}


def select_role_units(units, role="all", *, roles=None):
    """Expand role selectors over any UnitIdentity-keyed inventory, preserving order."""
    available = {identity.role for identity in units}
    if roles is None:
        require(isinstance(role, str) and (role == "all" or role in available),
                "invalid_role", "Select a declared topology role.")
        selected = available if role == "all" else {role}
    else:
        require(isinstance(roles, (list, tuple)) and all(isinstance(name, str) and name in available for name in roles)
                and len(roles) == len(set(roles)), "invalid_role", "Select declared topology roles.")
        selected = set(roles)
    return tuple(identity for identity in units if identity.role in selected)



def role_names(identities):
    """Project a copy selection to distinct role policies in selection order."""
    return tuple(dict.fromkeys(identity.role for identity in identities))


class UnitInventory:
    def __init__(self, name, topology, profile, deployment, resolution):
        instance_paths(name)
        self.name = name
        self.topology = parse_topology(topology.projection())
        self.profile = parse_profile(profile.projection(), self.topology)
        self.deployment = Deployment.parse(record_document(deployment))
        self.resolution = RuntimeResolution.parse(record_document(resolution))
        placed = {name for name, count in self.profile.placement if count}
        require(deployment.instance_id == profile.instance_id and deployment.topology_sha256 == topology.sha256
                and deployment.profile_sha256 == canonical_digest(profile.projection())
                and resolution.deployment_sha256 == canonical_digest(record_document(deployment))
                and set(unit_specs(deployment)) == set(expand_placement(self.topology, profile.instance_id, profile.placement))
                and placed == set(resolution.roles),
                "service_inventory", "Unit inventory differs from the selected declaration or resolution.")
        self.roles = {role.common.name: role for role in self.topology.roles if role.common.name in placed}
        self.specs = unit_specs(self.deployment)
        declarations = {r["name"]: r for r in self.topology.projection()["roles"]}
        require(all(spec.declaration_sha256 == canonical_digest(declarations[name.role])
                    for name, spec in self.specs.items()),
                "service_inventory", "Resolved unit policy differs from its declared role.")
        self.units = expanded_unit_names(name, self.topology, self.profile)
        from listeners import private_listeners, unix_endpoints
        require({(UnitIdentity(profile.instance_id, e.role, e.ordinal), e.listener) for e in resolution.endpoints}
                == set(private_listeners(self.topology, self.profile)),
                "service_inventory", "TCP endpoints differ from their placed declarations.")
        expected_unix = unix_endpoints(self.topology, self.profile)
        require(set(resolution.unix_endpoints) == set(expected_unix),
                "service_inventory", "Unix endpoints differ from their instance declarations.")
        for spec in self.specs.values():
            import shared_directories
            require(spec.bindings.shared_directories == shared_directories.bindings(topology, profile.instance_id, spec.identity.role),
                    "service_inventory", "Shared directory bindings differ from their declarations.")
            for binding in spec.bindings.endpoints:
                if binding.scheme == "unix":
                    require(binding.endpoint in expected_unix, "service_inventory", "Unix binding differs from its provider declaration.")
        self.start_order(self.units)

    def copies(self, role):
        require(role in {decl.common.name for decl in self.topology.roles},
                "service_selection", "Unknown selected role.")
        return tuple(identity for identity in self.units if identity.role == role)

    def identity(self, role, ordinal=1):
        identity = UnitIdentity(self.profile.instance_id, role, ordinal)
        require(identity in self.units, "service_selection", "Unknown selected copy.")
        return identity

    def select(self, role="all", *, roles=None, ordinal=None):
        if ordinal is not None:
            require(roles is None and role != "all", "service_selection", "Select a role before selecting a copy.")
            return (self.identity(role, ordinal),)
        return select_role_units(self.units, role, roles=roles)

    def dependencies(self, identity):
        require(identity in self.units, "service_selection", "Unknown selected copy.")
        return tuple(copy for role in self.roles[identity.role].common.requires for copy in self.copies(role))

    def start_order(self, selected):
        selected = set(selected)
        require(selected <= self.units.keys(), "service_selection", "Unknown selected role.")
        require(all(set(self.dependencies(name)) <= selected for name in selected),
                "service_dependency", "Enabled roles must include every prerequisite; use plain restart.")
        ordered = []
        def visit(name):
            if name in ordered:
                return
            for dependency in self.dependencies(name):
                visit(dependency)
            ordered.append(name)
        for name in self.units:
            if name in selected:
                visit(name)
        return tuple(ordered)

    def stop_order(self, selected):
        selected = set(selected)
        require(selected <= self.units.keys(), "service_selection", "Unknown selected role.")
        return tuple(name for name in reversed(self.start_order(self.units)) if name in selected)

    def start_in_order(self, selected, deadline, start, await_ready):
        """Lifecycle adapters share one deadline; a failed provider never starts a consumer.

        Each callback receives one dependency level as a tuple of identities.
        These adapters belong to the framework executor, never to a declaration.
        They do not run on normal boot or automatic systemd restart.
        """
        levels = {}
        for name in self.start_order(selected):
            levels[name] = 1 + max((levels[dependency] for dependency in self.dependencies(name)), default=-1)
        for level in sorted(set(levels.values())):
            names = tuple(name for name, depth in levels.items() if depth == level)
            require(time.monotonic() < deadline, "service_deadline", "Startup exhausted its shared deadline.")
            start(names, deadline)
            require(await_ready(names, deadline) and time.monotonic() < deadline,
                    "readiness_failed", "Prerequisite identity, readiness or stability was not established.")

    def prerequisites(self, selected):
        result = set()
        def visit(name):
            for dependency in self.dependencies(name):
                if dependency not in result:
                    result.add(dependency)
                    visit(dependency)
        for name in selected:
            visit(name)
        return result

    def named_operation(self, action, selected, states):
        """Consume bounded readiness observations; never expand or enable a selection."""
        selected = set(selected)
        require(action in ("restart", "stop") and selected and selected <= self.units.keys()
                and set(states) == set(self.units), "service_selection", "Incomplete named-operation observation.")
        enabled = {name for name, state in states.items() if state.enabled}
        self.start_order(enabled)
        dependents = {name for name, state in states.items() if (state.enabled or state.running)
                      and name not in selected and self.prerequisites({name}) & selected}
        require(not dependents, "service_dependents", "Include dependent roles: " +
                ", ".join(identity.record_key for identity in sorted(selected | dependents)) + "; use plain restart/stop.")
        if action == "restart":
            prerequisites = self.prerequisites(selected) - selected
            rejected = {name for name in prerequisites if not states[name].enabled or
                        states[name].held or states[name].pending or not states[name].ready}
            require(not rejected, "service_prerequisite", "Prerequisites unavailable: " +
                    ", ".join(identity.record_key for identity in sorted(rejected)) + "; use plain restart.")
            require(not any(states[name].held or states[name].pending for name in selected),
                    "service_held", "Selected roles are held or pending reconciliation.")
        return self.stop_order(selected) if action == "stop" else tuple(
            name for name in self.start_order(self.units) if name in selected)


def runtime_base(identity, resolution_id):
    from dataclasses import asdict
    UnitIdentity.parse(asdict(identity))
    return f"/run/foundry/services/{identity.instance_id}/{contract_uuid(resolution_id)}/{identity.record_key}"


@dataclass(frozen=True)
class ServicePaths:
    base: str
    state: str

    @classmethod
    def for_unit(cls, identity, resolution_id, role):
        """A separate account has its own state directory. A change of the account, and its rollback, touch no existing file."""
        state = f"/var/lib/foundry/service-state/{identity.instance_id}/{identity.record_key}"
        return cls(runtime_base(identity, resolution_id), state + "/separate" if has_own_account(role) else state)

    def config(self, name, mode, path="value"):
        from contracts import contract_name
        contract_name(name)
        contract_path(path)
        return (self.state + "/seeds/" + name if mode == "seed-once"
                else self.config_directory(name)) + "/" + path

    def config_directory(self, name):
        from contracts import contract_name
        contract_name(name)
        return self.base + "/current/config/" + name

    def bundle(self, mount):
        return self.base + "/view/" + mount.area + "/" + mount.path

    def secret(self, variable):
        return self.base + "/current/secrets/" + variable


@dataclass(frozen=True)
class BundleView:
    """The release archive supplies immutable inventoried exports; no discovery by directory scan."""
    name: str
    source: str
    destination: str
    artifact_sha256: str
    members: tuple


def bundle_views(role, paths, topology, architecture, artifact_roots, payloads):
    result = []
    for name, mount in role.common.artifact_mounts:
        artifact = dict(topology.artifacts)[mount.artifact]
        require(mount.artifact in artifact_roots, "service_bundle", "Verified artifact installation is missing.")
        root, checksum = artifact_roots[mount.artifact]
        contract_path(root, absolute=True)
        contract_digest(checksum)
        require(dict(artifact.platforms)["linux-" + architecture].accepts_digest(checksum),
                "service_bundle", "Bundle source is not a declared artifact pin.")
        payload = next((p for p in payloads if p.artifact == mount.artifact), None)
        require(payload is not None and payload.sha256 == checksum and payload.platform == "linux-" + architecture,
                "service_bundle", "Bundle inventory differs from the selected artifact pin.")
        prefix = dict(artifact.bundles)[mount.bundle] + "/"
        source = root + "/" + prefix[:-1]
        members = tuple(replace(m, path=m.path[len(prefix):]) for m in payload.members if m.path.startswith(prefix))
        require(members, "service_bundle", "Bundle export is empty.")
        result.append(BundleView(name, source, paths.bundle(mount), checksum, members))
    return tuple(result)


def configuration_digest(role, members, views=(), secret_paths=None):
    """Nonsecret configuration identity shared by resolution and preparation."""
    from dataclasses import asdict
    sources = {m.path: m for m in members}
    from topology import ConfigTree
    require(all(file.source in sources for _, config in role.configs for file in config.iter_files()),
            "service_config_source", "Configuration inventory is incomplete.")
    def declaration(config):
        value = asdict(config)
        if config.format is None:
            for key in ("format", "path", "directory_environment"):
                value.pop(key)
        return value
    def config_identity(name, config):
        if isinstance(config, ConfigTree):
            return (name, {"directory_environment": config.directory_environment,
                           "files": [(file.path, declaration(file), asdict(sources[file.source]))
                                     for file in config.files]})
        return (name, declaration(config), asdict(sources[config.source]))
    return canonical_digest({"configs": [config_identity(name, config) for name, config in role.configs],
                             "bundles": [asdict(view) for view in views],
                             "secret_paths": secret_paths or {}})


def secret_file(role, paths, secret_paths, variable):
    """Where a role reads a declared secret. A separate account cannot open the file of the instance and gets a copy."""
    require(variable in secret_paths, "service_secret", "Declared secret-file reference is unavailable.")
    source = contract_path(secret_paths[variable], absolute=True)
    return paths.secret(variable) if has_own_account(role) else source


def start_record(entry, unit, role, resolution_id):
    """The file that runtime-v1 reads before each action. Only the account of the instance can read the launch record."""
    name = unit.record_key if has_own_account(role) else "launch"
    return f'{entry["allocations"]["paths"]["application"]}/runtime/{resolution_id}/{name}.json'


def config_environment(role, paths):
    """One path-only environment projection for unit files and workload dispatch."""
    result = {}
    if isinstance(role, ExecutableRole):
        for name, config in role.configs:
            key = config.directory_environment
            if key is not None:
                require(key not in result and key not in dict(role.environment),
                        "service_environment", "A configuration directory environment has conflicting declarations.")
                result[key] = paths.config_directory(name)
    return result


def validate_views(role, paths, views):
    config_environment(role, paths)
    expected = dict(role.common.artifact_mounts)
    require({v.name for v in views} == set(expected) and len(views) == len(expected),
            "service_bundle", "Bundle views must exactly cover the declared placements.")
    for view in views:
        contract_path(view.source, absolute=True)
        contract_digest(view.artifact_sha256)
        require(":" not in view.source and view.destination == paths.bundle(expected[view.name]),
                "service_bundle", "Bundle view is outside its protected service-local placement.")


def resolve_argument(argument, role, spec, resolution, paths, views, secret_paths):
    kind, value = argument.kind, argument.value
    if kind is ArgumentKind.LITERAL:
        return value
    if kind is ArgumentKind.CONFIG:
        from topology import ConfigTree
        config = dict(role.configs)[value]
        if isinstance(config, ConfigTree):
            return paths.config_directory(value)
        return paths.config(value, config.mode, config.path)
    if kind is ArgumentKind.SHARED_DIRECTORY_PATH:
        binding = next((b for b in spec.bindings.shared_directories if b.name == value), None)
        require(binding is not None, "service_binding", "Shared directory is not granted to this role.")
        return binding.path
    if kind in (ArgumentKind.LISTENER_PORT, ArgumentKind.LISTENER_ADDRESS):
        endpoint = next((e for e in resolution.endpoints if (e.role, e.ordinal, e.listener) ==
                         (spec.identity.role, spec.identity.ordinal, value)), None)
        require(endpoint is not None, "service_listener", "Declared listener has no selected allocation.")
        return str(endpoint.port) if kind is ArgumentKind.LISTENER_PORT else endpoint.address
    from topology import LISTENER_SOCKET_ARGUMENTS, BINDING_SOCKET_ARGUMENTS
    if kind in LISTENER_SOCKET_ARGUMENTS | BINDING_SOCKET_ARGUMENTS:
        if kind in LISTENER_SOCKET_ARGUMENTS:
            endpoint = next((e for e in resolution.unix_endpoints if (e.role, e.ordinal, e.listener) ==
                             (spec.identity.role, spec.identity.ordinal, value)), None)
        else:
            binding = next((b for b in spec.bindings.endpoints if b.name == value and b.scheme == "unix"), None)
            endpoint = binding.endpoint if binding else None
        require(endpoint is not None, "service_binding", "Declared Unix socket reference is unresolved.")
        if kind in (ArgumentKind.LISTENER_SOCKET_DIRECTORY, ArgumentKind.BINDING_SOCKET_DIRECTORY):
            return endpoint.directory
        if kind in (ArgumentKind.LISTENER_SOCKET_NAME, ArgumentKind.BINDING_SOCKET_NAME):
            return endpoint.name
        return endpoint.path
    if kind is ArgumentKind.BUNDLE:
        return next(view.destination for view in views if view.name == value)
    if kind is ArgumentKind.SECRET_FILE:
        return secret_file(role, paths, secret_paths, value)
    if kind is ArgumentKind.BINDING:
        for binding in (*spec.bindings.executables, *spec.bindings.bundles):
            if binding.name == value:
                return binding.path
        endpoint = next((b for b in spec.bindings.endpoints if b.name == value), None)
        require(endpoint is not None, "service_binding", "Declared binding is unresolved.")
        if endpoint.scheme == "unix":
            return endpoint.endpoint.path
        address = endpoint.endpoint.address
        return f"{endpoint.scheme}://{'[' + address + ']' if ':' in address else address}:{endpoint.endpoint.port}"
    if kind is ArgumentKind.COPY_NUMBER:
        return str(spec.identity.ordinal)
    if kind is ArgumentKind.STATE_PATH:
        return paths.state + "/data/" + value
    if kind is ArgumentKind.RUNTIME_PATH:
        return paths.base + "/current/runtime/" + value
    if kind is ArgumentKind.CONFIG_ROOT:
        return paths.base + "/view/config"
    require(kind is ArgumentKind.DATA_ROOT, "service_argument", "Unsupported argument kind.")
    return paths.base + "/view/data"


@dataclass(frozen=True)
class UnitGeneration:
    unit: UnitIdentity
    resolution: str
    bundle: str
    spec: str

    def arguments(self, action):
        return ["/usr/bin/python3", "-I", RUNTIME_ENTRY, action, self.unit.instance_id,
                self.unit.role, str(self.unit.ordinal), self.resolution, self.bundle, self.spec]

    def command(self, action):
        return command_line(self.arguments(action))

    @classmethod
    def from_arguments(cls, args, action):
        require(len(args) == 10 and args[6].isdecimal(), "admission_journal", "Invalid unit generation command.")
        ref = cls(UnitIdentity(args[4], args[5], int(args[6])), contract_uuid(args[7]),
                  contract_digest(args[8]), contract_digest(args[9]))
        require(ref.arguments(action) == args, "admission_journal", "Unrecognized unit generation command.")
        return ref

    @property
    def filename(self):
        return self.spec + "-" + self.bundle + ".json"


WORKLOAD_HOOKS = {"ExecCondition": "admit", "ExecStartPre": "prepare", "ExecStart": "dispatch",
                  "ExecStartPost": "running", "ExecStopPost": "cleanup"}


def _generation_hooks(commands, coordinator):
    hooks = {"ExecStart": coordinator} if coordinator else WORKLOAD_HOOKS
    expected = set(hooks)
    # The four-hook renderer predates the post-start running receipt.
    if not coordinator and "ExecStartPost" not in commands:
        expected.remove("ExecStartPost")
    require(commands.keys() == expected, "admission_journal", "Unit generation hooks are incomplete or unrecognized.")
    refs = {UnitGeneration.from_arguments(args, hooks[key]) for key, args in commands.items()}
    require(len(refs) == 1, "admission_journal", "Unit generation hooks disagree.")
    return refs.pop()


def _disk_generation(text, coordinator):
    commands = {}
    for line in text.splitlines():
        key, sep, value = line.partition("=")
        if not sep or not key.strip().startswith("Exec"):
            continue
        require(key in WORKLOAD_HOOKS, "admission_journal", "Unrecognized installed unit generation hook.")
        require(key not in commands, "admission_journal", "Unit generation hook is duplicated.")
        prefix = "" if key == "ExecStart" else "+"
        args = shlex.split(value.removeprefix(prefix))
        require(prefix + command_line(args) == value, "admission_journal", "Unrecognized installed unit command.")
        commands[key] = args
    return _generation_hooks(commands, coordinator)


def admission_units(instance):
    return (f"foundry-admission-{instance}.service", f"foundry-admission-open-{instance}.service")


def _generation_names(entry):
    instance = entry["profile"]["instance_id"]
    boot, opener = admission_units(instance)
    coordinators = {boot: "boot", opener: "open"}
    builtin = {unit_name(entry["name"], role) for role in SERVICE_ROLES}
    return coordinators, builtin, "foundry-app-" + entry["name"] + "-"


def _matches_generation(entry, name, ref, coordinator, custom):
    if ref.unit.instance_id != entry["profile"]["instance_id"]:
        return False
    if coordinator:
        return (ref.unit.role, ref.unit.ordinal) == ("http", 1)
    if custom:
        return name == f"foundry-app-{entry['name']}-{ref.unit.role}@{ref.unit.ordinal}.service"
    return ref.unit.ordinal == 1 and name == unit_name(entry["name"], ref.unit.role)


def installed_generations(host, entry, *, checkpoint=None):
    """Read every installed copy, including older placements still on disk."""
    import admission
    coordinators, builtin, prefix = _generation_names(entry)
    directory = host.paths.p("/etc/systemd/system")
    result = {}
    for path in admission.reference_entries(host, directory, checkpoint):
        name = path.name
        custom = name.startswith(prefix) and name.endswith(".service")
        if name not in builtin and name not in coordinators and not custom:
            continue
        if checkpoint:
            checkpoint()
        try:
            text = admission.protected_path(host, path, "file").read_text()
        except FileNotFoundError:
            continue
        if custom and not text.startswith("# " + marker(entry) + "\n"):
            if any(other["name"] != entry["name"] and name.startswith("foundry-app-" + other["name"] + "-")
                   and text.startswith("# " + marker(other) + "\n") for other in host.read_registry()["instances"].values()):
                continue
        action = coordinators.get(name)
        ref = _disk_generation(text, action)
        require(_matches_generation(entry, name, ref, action, custom),
                "admission_journal", "Installed unit generation belongs to another identity.")
        result[name] = ref
    return result


def unit_generations(host, entry, *, checkpoint=None):
    """Read disk and systemd's last loaded commands. A failed reload can leave both in use."""
    disk = installed_generations(host, entry, checkpoint=checkpoint)
    coordinators, builtin, prefix = _generation_names(entry)
    # Wildcards also find loaded copies whose files disappeared. Literal disk names
    # require an answer even for inactive units. The system slice acknowledges an
    # otherwise empty query before the first deployment.
    patterns = ["[f]" + name[1:] for name in sorted(builtin | coordinators.keys())]
    exec_properties = (*WORKLOAD_HOOKS, "ExecStop", "ExecReload")
    fields = {"Id", "LoadState", *exec_properties}
    if checkpoint:
        checkpoint()
    observed = host.run(["systemctl", "show", "--all", "--no-pager", "--property=" + ",".join(sorted(fields)),
                         "system.slice", *sorted(disk), *patterns, prefix + "*.service"], timeout=5)
    require(observed.returncode == 0, "admission_journal", "Cannot read loaded unit generations.")
    loaded = {}
    seen = {}
    for block in observed.stdout.strip().split("\n\n"):
        if not block:
            continue
        if checkpoint:
            checkpoint()
        row = {}
        for line in block.splitlines():
            key, sep, value = line.partition("=")
            require(sep and key in fields and key not in row, "admission_journal", "Invalid loaded unit properties.")
            row[key] = value
        require("Id" in row and "LoadState" in row, "admission_journal", "Loaded unit properties are incomplete.")
        name = row["Id"]
        if name in seen:
            # Both a literal and a glob can select the same loaded unit.
            require(seen[name] == row, "admission_journal", "Conflicting loaded unit properties.")
            continue
        seen[name] = row
        if name == "system.slice":
            require(row["LoadState"] == "loaded", "admission_journal", "System manager state is incomplete.")
            continue
        custom = name.startswith(prefix) and name.endswith(".service")
        require(custom or name in builtin or name in coordinators,
                "admission_journal", "Unexpected loaded unit identity.")
        commands = {}
        for key in exec_properties:
            if row.get(key):
                command = re.findall(r"argv\[\]=(.*?) ;", row[key])
                paths = re.findall(r"\{\s*path=(\S+) ;", row[key])
                require(paths == ["/usr/bin/python3"] and len(command) == 1,
                        "admission_journal", "Loaded unit has an unrecognized generation command.")
                commands[key] = shlex.split(command[0])
        if row["LoadState"] == "not-found" and not commands:
            continue
        require(row["LoadState"] == "loaded", "admission_journal", "Unknown loaded unit state.")
        action = coordinators.get(name)
        require(action or "ExecStartPost" in row, "admission_journal", "Loaded workload properties are incomplete.")
        ref = _generation_hooks(commands, action)
        if custom and ref.unit.instance_id != entry["profile"]["instance_id"]:
            other = host.read_registry()["instances"].get(ref.unit.instance_id)
            if other and _matches_generation(other, name, ref, None, True):
                continue
        require(_matches_generation(entry, name, ref, action, custom),
                "admission_journal", "Loaded unit command belongs to another identity.")
        loaded[name] = ref
    require({"system.slice", *disk} <= seen.keys(), "admission_journal", "System manager omitted requested unit properties.")
    return disk, loaded


def render_unit(inventory, name, entry, bundle_sha256, *, views=(), secret_paths=None, dependency_units=None, memory=None):
    """Render inert units. Installation and observed loaded-unit verification are lifecycle work."""
    require(entry["profile"]["instance_id"] == inventory.profile.instance_id and entry["name"] == inventory.name,
            "service_inventory", "Unit account belongs to another instance.")
    contract_digest(bundle_sha256)
    role, spec = inventory.roles[name.role], inventory.specs[name]
    paths = ServicePaths.for_unit(spec.identity, inventory.resolution.id, role)
    validate_views(role, paths, views)
    generation = UnitGeneration(spec.identity, inventory.resolution.id, bundle_sha256, canonical_digest(record_document(spec)))
    hooks = {action: generation.command(action) for action in ("admit", "prepare", "dispatch", "running", "cleanup")}
    from feature_maintenance import marker_path
    condition = "ConditionPathExists=!" + marker_path(spec.identity) + "\n"
    after = " ".join(dependency_units if dependency_units is not None else
                     (inventory.units[n] for n in inventory.dependencies(name)))
    boot, _ = admission_units(spec.identity.instance_id)
    mounts = "\n".join("BindReadOnlyPaths=" + systemd_word(view.source) + ":" + systemd_word(view.destination) for view in views)
    from unix_sockets import uses_sockets
    from contracts import socket_directory
    socket_paths = (socket_directory(spec.identity.instance_id),) if uses_sockets(role) else ()
    import network_confinement
    import recovery_rehearsal
    confined = role.common.confinement == "loopback" or (recovery_rehearsal.active(entry) and
                isinstance(role, ExecutableRole) and role.recovery_rehearsal_safe)
    import shared_directories
    shared_policy = shared_directories.sandbox(inventory.topology, spec.identity.instance_id, name.role)
    if isinstance(role, BuiltinRole):
        # Keep the existing built-in policies, including upload write paths.
        from provision import _template
        legacy = {**entry, "topology": {"schema": 1, "roles": [{"name": "http"}]}}
        from topology import validate_topology
        legacy["topology"] = validate_topology(legacy["topology"])
        content = _template(TEMPLATES.parent.parent, f"foundry-{name.role}@.service", legacy, memory=memory)
        content = re.sub(r"^ExecStart=.*$", "ExecStart=" + hooks["dispatch"], content, flags=re.M)
        # Worker connection is frozen in argv; a legacy worker.env is not an input.
        content = re.sub(r"^EnvironmentFile=.*\n", "", content, flags=re.M)
        content = content.replace("[Service]\n", "[Service]\nExecCondition=+" + hooks["admit"] +
                                  "\nExecStartPre=+" + hooks["prepare"] + "\nExecStartPost=+" + hooks["running"] +
                                  "\nExecStopPost=+" + hooks["cleanup"] + "\n")
        content = content.replace("[Unit]\n", f"[Unit]\n{condition}After={boot} {after}\n")
        if socket_paths:
            content = content.replace("[Service]\n", "[Service]\nReadWritePaths=" + systemd_word(socket_paths[0]) + "\n")
        if mounts:
            content = content.replace("[Service]\n", "[Service]\n" + mounts + "\n")
        if confined:
            content = content.replace("[Service]\n", "[Service]\n" + network_confinement.FILTER)
        return content.replace("[Service]\n", "[Service]\n" + shared_policy)
    secret_paths = secret_paths or {}
    arguments = tuple(resolve_argument(a, role, spec, inventory.resolution, paths, views, secret_paths) for a in role.arguments)
    require(arguments == spec.arguments, "service_arguments", "Frozen argv differs from the selected typed arguments.")
    environment = [(key, resolve_argument(value, role, spec, inventory.resolution, paths, views, secret_paths))
                   for key, value in role.environment]
    environment += [(key, secret_file(role, paths, secret_paths, key)) for key, _ in role.secret_files]
    environment += list(config_environment(role, paths).items())
    from rehearsal_storage import environment as rehearsal_environment
    environment += list(rehearsal_environment(entry).items())
    import role_accounts
    replacements = {"MARKER": marker(entry), "ROLE": name.role, "INSTANCE": inventory.name,
                    "ACCOUNT": role_accounts.account_name(inventory.name, name, role),
                    "AFTER": f"{boot} {after}", "BASE": contract_path(paths.base, absolute=True),
                    "WRITABLE": " ".join(systemd_word(p) for p in (paths.state, paths.base + "/invocations", *socket_paths)),
                    "ADMIT": hooks["admit"], "PREPARE": hooks["prepare"], "DISPATCH": hooks["dispatch"],
                    "CLEANUP": hooks["cleanup"], "RUNNING": hooks["running"], "RESTART": role.restart.policy,
                    "DELAY": str(role.restart.delay_seconds), "BURST": str(role.restart.burst),
                    "WINDOW": str(role.restart.window_seconds), "STOP": str(role.restart.stop_seconds),
                    "MEMORY": str(role.limits.memory_bytes), "CPU": str(role.limits.cpu_percent),
                    "TASKS": str(role.limits.tasks), "FILES": str(role.limits.file_descriptors),
                    "ENVIRONMENT": "\n".join("Environment=" + systemd_word(key + "=" + value) for key, value in environment),
                    "MOUNTS": mounts}
    content = (TEMPLATES / "custom.service").read_text()
    content = re.sub(r"@([A-Z]+)@", lambda match: replacements[match[1]], content).replace("[Unit]\n", "[Unit]\n" + condition)
    if confined:
        content = content.replace("[Service]\n", "[Service]\n" + network_confinement.FILTER)
    return content.replace("[Service]\n", "[Service]\n" + shared_policy)


def readiness_probe(role, paused=False):
    from topology import Probe
    if isinstance(role, ExecutableRole):
        return role.readiness
    return Probe("http", "http", 90, "/health/live" if paused else "/health/ready", 200, None) if role.common.name == "http" else None


def probe(host, inventory, name, deadline, *, paused=False):
    role = inventory.roles[name.role]
    from host import OperationTimeout, wall_clock_budget, current_observation
    contract = readiness_probe(role, paused)
    if contract is None:
        return True
    remaining = min(contract.timeout_seconds, deadline - time.monotonic())
    if remaining <= 0:
        return False
    try:
        budget = current_observation()
        # The scheduler cancels worker I/O at the absolute deadline. Signal-based
        # budgets remain available for probes called on the main thread.
        with budget.limit(remaining) if budget else wall_clock_budget(remaining):
            return _probe(host, inventory, name, deadline, paused=paused)
    except OperationTimeout:
        return False


@contextmanager
def _probe_socket(endpoint, timeout):
    from host import current_observation
    budget = current_observation()
    sock = socket.socket(socket.AF_INET6 if ":" in endpoint.address else socket.AF_INET, socket.SOCK_STREAM)
    def cancel():
        try:
            sock.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        sock.close()
    try:
        with budget.own(cancel) if budget else nullcontext():
            sock.settimeout(timeout)
            sock.connect((endpoint.address, endpoint.port))
            yield sock
    finally:
        sock.close()


def _probe(host, inventory, name, deadline, *, paused=False):
    """One bounded local probe. Identity/stability checks remain required around it."""
    role, resolution = inventory.roles[name.role], inventory.resolution
    contract = readiness_probe(role, paused)
    endpoint = next((e for e in (*resolution.endpoints, *resolution.unix_endpoints) if (e.role, e.ordinal) == (name.role, name.ordinal) and
                     e.listener == contract.listener), None)
    require(endpoint is not None, "service_listener", "Readiness allocation is missing.")
    remaining = min(contract.timeout_seconds, deadline - time.monotonic())
    if remaining <= 0:
        return False
    try:
        if contract.kind == "unix":
            import unix_sockets
            entry = host.read_registry()["instances"][inventory.profile.instance_id]
            return unix_sockets.ready(host, endpoint, entry["allocations"]["uid"], entry["allocations"]["gid"],
                                      inventory.units[name], min(deadline, time.monotonic() + remaining))
        if contract.kind == "tcp":
            with _probe_socket(endpoint, remaining):
                return True
        with _probe_socket(endpoint, remaining) as sock:
            connection = http.client.HTTPConnection(endpoint.address, endpoint.port, timeout=remaining)
            connection.sock = sock
            try:
                connection.request("GET", contract.path, headers={"Connection": "close"})
                response = connection.getresponse()
                # A literal bounded response, no redirects, proxies or remote URLs.
                body = response.read(65537)
                if len(body) > 65536:
                    return False
                if not isinstance(role, ExecutableRole):
                    from maintenance import classify_readiness
                    observed = classify_readiness({"ready": False, "http_status": response.status}, {"down": paused})
                    if observed.get("status") == "maintenance":
                        return True
                if response.status != contract.status:
                    return False
                if not isinstance(role, ExecutableRole):
                    from release import readiness_body, liveness_body
                    import json
                    try:
                        return (liveness_body if paused else readiness_body)(json.loads(body))
                    except (ValueError, UnicodeError):
                        return False
                return contract.body is None or contract.body.encode() in body
            finally:
                connection.close()
    except (OSError, http.client.HTTPException):
        return False


def recorded_program(host, inventory, name, binding=None):
    """The program that one unit runs, or one that it binds, refused when the file is not the one on record."""
    from admission import protected_path
    from contracts import digest
    role, spec = inventory.roles[name.role], inventory.specs[name]
    if binding is None:
        reference = role.executable if isinstance(role, ExecutableRole) else None
        recorded, checksum = spec.executable, spec.executable_sha256
    else:
        reference = dict(role.common.bindings)[binding.name].executable
        recorded, checksum = binding.path, binding.source_sha256
    path = protected_path(host, host.paths.p(recorded), "file")
    require(path.exists() and path.stat().st_mode & 0o111 and digest(path) == checksum, "service_executable",
            f"{recorded}, a program of {inventory.units[name]}, is not the one on record. " + (
                "After an upgrade of its package, run a plain ACTION=restart." if isinstance(reference, PackageExecutable) else
                "Restore this file, or deploy a release that contains another version of it."))
    return path


def wait_ready(host, inventory, name, deadline):
    return wait_ready_set(host, inventory, (name,), deadline)


def wait_ready_set(host, inventory, names, deadline, *, starting=(), retained=False):
    """Prove each unit within its own budget, and keep proved peers healthy.
    The budget of a unit in starting begins when systemd starts its main process. Until all of these are
    proved, a proved peer outside starting that stops being ready earns a new window and does not end the wait.
    With retained=True, count a unit's stability window from its current main
    process start time unless an observation in this wait found it not ready.
    """
    from host import OperationTimeout, wall_clock_budget
    from release import STABILITY_SECONDS, _matches_executable, service
    require(not (starting and retained), "service_selection",
            "Readiness verification cannot combine starting and retained modes.")
    names = tuple(names)
    require(names, "readiness_failed", "Cannot verify readiness: no units selected.")
    require(len(names) == len(set(names)) and len(names) <= MAX_UNITS and set(names) <= inventory.units.keys(),
            "service_selection", "Select unique, known readiness units within the instance cap.")
    selected, starting = set(names), set(starting)
    require(starting <= selected, "service_selection", "Watch every starting unit.")
    names = tuple(name for name in inventory.units if name in selected)
    paused = False
    if inventory.identity("http") in names:
        import feature_maintenance
        entry = host.read_registry()["instances"].get(inventory.profile.instance_id)
        if deadline <= time.monotonic():
            return False
        try:
            with wall_clock_budget(deadline - time.monotonic()):
                observed = feature_maintenance.live(host, entry) if entry else None
        except OperationTimeout:
            return False
        paused = observed is not None and observed["down"]
    checks, limits = {}, {}
    observation_start = time.monotonic()
    for name in names:
        role = inventory.roles[name.role]
        contract = readiness_probe(role)
        executable = recorded_program(host, inventory, name)
        endpoint = next((e for e in (*inventory.resolution.endpoints, *inventory.resolution.unix_endpoints)
                         if (e.role, e.ordinal) == (name.role, name.ordinal) and contract and e.listener == contract.listener), None)
        local = None
        if endpoint:
            local = endpoint.path if contract.kind == "unix" else (
                f"[{endpoint.address}]:{endpoint.port}" if ":" in endpoint.address else f"{endpoint.address}:{endpoint.port}")
        checks[name] = (role, executable, endpoint, local)
        limits[name] = (contract.timeout_seconds if contract else None)
    def expiry(name, since):
        return min(deadline, since + limits[name]) if limits[name] else deadline
    expires = {name: expiry(name, observation_start) for name in names if name not in starting}
    tokens, stable_since, proved, unready = {}, {}, set(), set()
    from host import ObservationBudget
    # A unit owns its observer for the entire group wait. Only short local
    # commands share capacity; a slow network probe never occupies a peer's slot.
    def observe(name, budget, final=False):
        role, executable, endpoint, local = checks[name]
        with budget:
            budget.check()
            observed = service(host, inventory.units[name], timeout=min(5, budget.deadline - time.monotonic()))
            if observed["ActiveState"] == "failed" or observed["NRestarts"] != "0":
                return False
            if name not in expires:
                start = observed.get("ExecMainStartTimestampMonotonic")
                require(isinstance(start, str) and start.isdecimal(),
                        "service_start_time", "Systemd did not provide the unit's monotonic start timestamp.")
                if int(start) == 0:
                    return True  # The queued start has not reached ExecStart yet.
                started = int(start) / 1_000_000
                require(started <= time.monotonic(), "service_start_time", "Unit start timestamp is in the future.")
                expires[name] = expiry(name, started)
            budget.deadline = deadline if name in proved else expires[name]
            budget.check()
            current = (observed["MainPID"], (observed.get("process") or {}).get("start"))
            if name in tokens and current != tokens[name]:
                return False
            ready = _matches_executable(observed, executable)
            if final:
                budget.check()
                return ready
            if ready and role.common.confinement == "loopback":
                import network_confinement
                network_confinement.isolation(host, inventory, name)
            if ready and endpoint:
                unix = readiness_probe(role).kind == "unix"
                command = ["ss", "-Hxlpn"] if unix else ["ss", "-Hltpn", f"sport = :{endpoint.port}"]
                budget.check()
                listeners = host.run(command, check=False, timeout=min(5, budget.deadline - time.monotonic()))
                local_addresses = {local}
                if isinstance(role, ExecutableRole) and dict(role.listeners)[endpoint.listener].wildcard:
                    local_addresses.update(f"{address}:{endpoint.port}" for address in ("0.0.0.0", "[::]", "*"))
                ready = listeners.returncode == 0 and any(
                    len(line.split()) >= (8 if unix else 5) and line.split()[4 if unix else 3] in local_addresses and
                    f"pid={observed['MainPID']}," in line for line in listeners.stdout.splitlines())
            ready = ready and (probe(host, inventory, name, budget.deadline, paused=True) if paused and name.role == "http"
                               else probe(host, inventory, name, budget.deadline))
            budget.check()
            if not ready:
                unready.add(name)
                stable_since.pop(name, None)
                with judgement:
                    if name in proved and name not in starting and not starting <= proved:
                        proved.remove(name)
                        expires[name] = expiry(name, time.monotonic())
                return name not in proved
            after = service(host, inventory.units[name], timeout=min(5, budget.deadline - time.monotonic()))
            budget.check()
            if (not _matches_executable(after, executable) or after["NRestarts"] != "0" or
                    (after["MainPID"], (after.get("process") or {}).get("start")) != current):
                return False
            budget.check()
            tokens[name] = current
            now = time.monotonic()
            if name not in stable_since:
                since = now
                if retained and name not in unready:
                    start = observed.get("ExecMainStartTimestampMonotonic")
                    invocation = observed.get("InvocationID")
                    if (isinstance(start, str) and start.isdecimal() and int(start) > 0 and
                            after.get("ExecMainStartTimestampMonotonic") == start and
                            isinstance(invocation, str) and invocation and after.get("InvocationID") == invocation):
                        started = int(start) / 1_000_000
                        if started <= now:
                            since = started
                stable_since[name] = since
            if name not in proved and now - stable_since[name] >= STABILITY_SECONDS:
                proved.add(name)
                budget.deadline = deadline
                changed.set()
            return True

    finish, recheck, changed = threading.Event(), threading.Event(), threading.Event()
    judgement = threading.Lock()  # The set is never accepted while a unit loses its proof.
    drained = {name: threading.Event() for name in names}
    inspections = threading.BoundedSemaphore(READINESS_INSPECTIONS)
    budgets = {name: ObservationBudget(expires.get(name, deadline), inspections) for name in names}

    def watch(name):
        budget = budgets[name]
        try:
            while not finish.is_set():
                if not observe(name, budget):
                    return False
                finish.wait(STABILITY_POLL_SECONDS if name in stable_since else READINESS_POLL_SECONDS)
            drained[name].set()
            changed.set()
            while not recheck.wait(.02):
                budget.check()
            return observe(name, budget, final=True)
        except OperationTimeout:
            return False

    pool = ThreadPoolExecutor(max_workers=len(names), thread_name_prefix="foundry-ready")
    futures, cancellation_errors = {}, {}
    succeeded, coordinator_error = False, None
    try:
        for name in names:
            futures[name] = pool.submit(watch, name)
            futures[name].add_done_callback(lambda _: changed.set())
        while time.monotonic() < deadline:
            changed.clear()
            completed = [future for future in futures.values() if future.done()]
            if any(future.exception() is not None or not future.result() for future in completed):
                break
            if len(completed) == len(names):
                succeeded = True
                break
            if any(time.monotonic() >= budget.deadline for budget in budgets.values()):
                break
            with judgement:
                if len(proved) == len(names):
                    finish.set()
            if all(event.is_set() for event in drained.values()):
                recheck.set()
            changed.wait(min(.02, max(0, deadline - time.monotonic())))
    except OperationTimeout:
        pass
    except BaseException as error:
        coordinator_error = error
    finally:
        if not succeeded:
            for name, budget in budgets.items():
                try:
                    budget.cancel()
                except BaseException as error:
                    cancellation_errors[name] = error
        finish.set()
        recheck.set()
        pool.shutdown(wait=True)

    # Inspect every result after joining, including errors raised during cleanup.
    # Completion order must never choose the error reported to an operator.
    failures = []
    for name in names:
        if name in cancellation_errors:
            failures.append((name, cancellation_errors[name]))
        if name in futures:
            try:
                succeeded = futures[name].result() and succeeded
            except OperationTimeout:
                succeeded = False
            except BaseException as error:
                failures.append((name, error))
    if failures:
        first = failures[0][1]
        code = first.code if isinstance(first, DeployError) else "readiness_inspection"
        detail = "; ".join(name.record_key + ": " + (error.code + ": " + error.detail if isinstance(error, DeployError)
                         else "Readiness inspection failed; inspect the operation on the host.") for name, error in failures)
        causes = [error for _, error in failures]
        if coordinator_error is not None:
            causes.append(coordinator_error)
        raise DeployError(code, detail) from BaseExceptionGroup("Readiness observer failures", causes)
    if coordinator_error is not None:
        raise coordinator_error
    return succeeded
