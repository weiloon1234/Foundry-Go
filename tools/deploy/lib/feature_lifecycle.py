"""Feature lifecycle: reviewed transitions, private configuration and scoped admission."""
from contextlib import ExitStack
from dataclasses import asdict, replace
import json
import os
from pathlib import Path
import re
import shutil
import time
import uuid

import admission
import artifacts
import capacity
import dns
import feature_network
import feature_maintenance
import packages
import operations
import role_accounts
import runtime_config
import services
import start_check
from copy_enablement import record_removed_copy_enablement
from contracts import unit_selection_names, unit_selection_identities
from contracts import (AdmissionDisposition, AdmissionRecord, Deployment,
                       DeploymentSelection, DeployError, FEATURE_CAPABILITIES, HostTransition,
                       ProcessIdentity, ReleaseDeclaration, ResolvedBundleBinding, ResolvedEndpointBinding,
                       ResolvedExecutableBinding, RoleBindings, RuntimeResolution, UnitIdentity, UnitSpec,
                       ValidationPermit, atomic_json, atomic_write, canonical_digest, check_path, contract_uuid,
                       digest, is_feature, marker, parse_env, read_json, record_document, require)
from topology import (BUILTIN_COMMANDS, ApplicationExecutable, ArtifactExecutable, BuiltinRole, BundleDirectoryBinding,
                      CopiesBinding, EndpointBinding, ExecutableBinding, ExecutableRole, PackageExecutable, PublicListenerReference, parse_profile, parse_topology, expand_placement)

UNSUPPORTED = {
    "capacity-plan": "Host resizing has no feature admission transition; retain the current allocation and use ACTION=status to inspect it.",
    "keys-rotate": "Encryption keyring rotation has no feature lifecycle transition; retain the current keyring. Use ACTION=config for service secrets only.",
    "dns-token-rotate": "DNS token rotation does not coordinate feature managed-record credentials; retain the configured token and use ACTION=status to inspect DNS evidence.",
    "reprovisioning a selected feature instance": "Changed reprovisioning cannot replace a selected feature deployment; use a reviewed ACTION=deploy for supported declaration changes. Unchanged ACTION=prepare is supported.",
    "helper bundle pruning": "Feature boot and runtime references require retained helper bundles; retain them and use ACTION=tools-plan to review an upgrade.",
}
UNSUPPORTED["capacity-apply"] = UNSUPPORTED["capacity-plan"]
UNSUPPORTED["key rotation"] = UNSUPPORTED["keys-rotate"]


def unsupported_detail(action):
    reason = UNSUPPORTED.get(action, "No feature lifecycle handler implements this operation; use ACTION=status or ACTION=report to inspect the instance.")
    return f"Feature {action} is unsupported. {reason}"


def refuse(action):
    raise DeployError("capability_unavailable", unsupported_detail(action))


def check_operation(action):
    if action not in ("activate", "rollback", "restart", "stop", "config-set", "down", "up"):
        refuse(action)


def absolute(host, path):
    return "/" + Path(path).relative_to(host.paths.root).as_posix()


def load(host, entry):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    selection, resolution = store._selection()
    inventory, launch = load_resolution(host, entry, resolution.id)
    return store, selection, inventory, launch


def load_resolution(host, entry, identifier):
    path = host.paths.opt(entry["name"]) / "runtime" / contract_uuid(identifier) / "launch.json"
    launch = admission.read_owned(host, path, lambda value: value)
    topology = parse_topology(launch["topology"])
    inventory = services.UnitInventory(entry["name"], topology, parse_profile(launch["profile"], topology),
                                       Deployment.parse(launch["deployment"]), RuntimeResolution.parse(launch["resolution"]))
    return inventory, launch


def reconcile(host, project, profile):
    with host.lock("host"), host.lock(profile["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        return operations.reconcile(host, registry, entry)


def observed_status(host, entry):
    """The status of the selected units as they are, for an operation that ended without changing them."""
    import release
    if "deployment_selection" not in entry:
        return "never_deployed"
    try:
        _, _, inventory, _ = load(host, entry)
        holds = feature_maintenance.active_holds(host, entry, inventory)
        states = {name: release.service(host, inventory.units[name])["ActiveState"]
                  for name in services.enabled_units(host, inventory.units) if name not in holds}
        running = tuple(name for name, value in states.items() if value == "active")
        if (any(value not in ("active", "inactive") for value in states.values()) or running and not services.wait_ready_set(
                host, inventory, running, time.monotonic() + release.READINESS_SECONDS, retained=True)):
            return "failed"
    except (DeployError, OSError):
        return "unknown"
    return "stopped" if not running else "healthy" if set(running) | holds == set(inventory.units) else "degraded"


def network_report(host, entry, host_claims, host_confinement=None, host_external=None):
    from contracts import ClosureEvidence
    from report import declared_network
    if "deployment_selection" not in entry:
        topology = parse_topology(entry["topology"], registered=True)
        return declared_network(host, parse_profile(entry["profile"], topology), topology=topology,
                                entry=entry, host_claims=host_claims, host_confinement=host_confinement, host_external=host_external)
    store, selection, inventory, _ = load(host, entry)
    require(entry["deployment_selection"] == record_document(selection),
            "network_selection", "Registry and private network selection differ.")
    path = store.runtime / "boot.json"
    closure = admission.read_owned(host, path, ClosureEvidence.parse) if path.exists() else None
    return declared_network(host, inventory.profile, topology=inventory.topology, entry=entry,
                            resolution=inventory.resolution, closure=closure, host_claims=host_claims,
                            host_confinement=host_confinement, host_external=host_external)


MAX_SELECTED_RELEASES = 4096


def _selected_releases_path(host, entry):
    return admission.AdmissionStore(host, entry["profile"]["instance_id"]).durable / "selected-releases.json"


def _recorded_versions(host, entry):
    import release
    path = _selected_releases_path(host, entry)
    recorded = admission.read_owned(host, path, lambda v: v) if path.exists() else []
    require(isinstance(recorded, list) and len(recorded) <= MAX_SELECTED_RELEASES and all(release.valid_version(v) for v in recorded),
            "release_history", "Invalid retained selection history.")
    return set(recorded)


def _completed_releases(host, entry, state):
    """Releases that the record or an attempt proves complete."""
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    attempts = list(state.get("history", []))
    if (store.durable / "operations").exists():
        attempts.extend(store._operations().values())
    return _recorded_versions(host, entry) | set(filter(None, map(admission.completed_release, attempts)))


def selected_releases(host, entry, state):
    """Releases that an operation may select without running their migrations and seeding."""
    import release
    versions = _completed_releases(host, entry, state)
    versions.update(manifest["version"] for manifest in (state.get("current"), state.get("previous")) if manifest)
    versions -= unfinished_releases(host, entry)
    require(len(versions) <= MAX_SELECTED_RELEASES and all(release.valid_version(v) for v in versions),
            "release_history", "Retained selection history exceeds its supported bounds.")
    return versions


def _unfinished_releases_path(host, entry):
    return admission.AdmissionStore(host, entry["profile"]["instance_id"]).durable / "unfinished-releases.json"


def unfinished_releases(host, entry):
    """Retained releases whose deploy ended before its migrations and seeding were complete. They must not run."""
    path = _unfinished_releases_path(host, entry)
    return set(admission.read_owned(host, path, lambda value: value)) if path.exists() else set()


def record_unfinished_release(host, entry, state, version):
    """The attempts cannot tell this for long, because their history is bounded."""
    import release
    if version not in _completed_releases(host, entry, state):
        atomic_json(_unfinished_releases_path(host, entry), sorted(
            name for name in unfinished_releases(host, entry) | {version} if release.release_path(host, entry, name).is_dir()), mode=0o600)


def record_selection_versions(host, entry, versions):
    """The one writer of selected-releases.json: unites with the recorded file and refuses above its bound."""
    import release
    united = _recorded_versions(host, entry) | set(versions)
    require(len(united) <= MAX_SELECTED_RELEASES and all(release.valid_version(v) for v in united),
            "release_history", "Retained selection history exceeds its supported bounds.")
    path = _selected_releases_path(host, entry)
    admission.protected_directory(host, path.parent, 0o700)
    atomic_json(path, sorted(united), mode=0o600)


def record_selection(host, entry, state, version):
    record_selection_versions(host, entry, selected_releases(host, entry, state) | {version})
    unfinished = unfinished_releases(host, entry)
    if version in unfinished:
        atomic_json(_unfinished_releases_path(host, entry), sorted(unfinished - {version}), mode=0o600)


def compact_history(host, entry, keep):
    """The one request-side trigger of operation history cleanup; call under the host lock, first thing.

    `keep` are the operation ids of the request.
    """
    require(host.host_lock_fd is not None, "operation_locked", "History cleanup requires the caller-held host lock.")
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    try:
        pins = admission.history_pins(entry, host.load_state(entry), keep)
    except (DeployError, OSError):
        return store.history_failed("evidence_refused")
    store.compact_history(entry, pins, fold=lambda versions: record_selection_versions(host, entry, versions))


def transition_request(entry, inventory, operation, *, names=None, previous=None):
    old = entry.get("deployment_selection", {}).get("selected_resolution_id", inventory.resolution.id)
    specs = {**(previous.specs if previous else {}), **inventory.specs}
    return HostTransition(operation, inventory.profile.instance_id, old, inventory.resolution.id,
                          entry["configuration_revision"], tuple(s.identity for name, s in specs.items() if names is None or name in names),
                          canonical_digest(record_document(inventory.deployment)), None)


def executable(host, reference, declaration, release_path, roots):
    if isinstance(reference, PackageExecutable):
        evidence = packages.executable_evidence(host, reference)
        return evidence["path"], evidence["sha256"]
    if isinstance(reference, ArtifactExecutable):
        artifact = dict(parse_topology(declaration.topology_json).artifacts)[reference.artifact]
        path = host.paths.p(roots[reference.artifact][0]) / dict(artifact.executables)[reference.entry]
    else:
        require(isinstance(reference, ApplicationExecutable), "service_executable", "Unknown executable source.")
        path = release_path / dict(declaration.application_executables)[reference.application]
    return executable_file(host, path)


def executable_file(host, path):
    path = admission.protected_path(host, path, "file")
    require(path.is_file() and path.stat().st_mode & 0o111, "service_executable",
            f"{absolute(host, path)} is missing or cannot be executed.")
    return absolute(host, path), digest(path)


def changed_release_units(host, entry, previous, prior_launch, declaration, release_path, roots,
                          profile, private_paths):
    """Compare effective inputs before assigning a new runtime generation."""
    import release
    topology = parse_topology(declaration.topology_json)
    expanded = expand_placement(topology, profile.instance_id, profile.placement)
    prior_declaration = release.runtime_declaration(prior_launch["declaration"])
    secrets = runtime_config.unit_secret_paths(host, entry, topology, paths=private_paths, profile=profile)
    old_members = {member.path: member for member in prior_declaration.inventory}
    members = {member.path: member for member in declaration.inventory}
    def application_members(inventory):
        return {name: member for name, member in inventory.items()
                if name in ("artisan", "config/deploy.toml") or name.startswith("public/")}
    application_changed = application_members(old_members) != application_members(members)
    from listeners import copy_public_bindings
    changed = set(expanded) ^ set(previous.units)
    for identity in set(expanded) & previous.units.keys():
        role = expanded[identity]
        if (role != previous.roles[identity.role] or profile.architecture != previous.profile.architecture
                or topology.shared_directories != previous.topology.shared_directories
                or copy_public_bindings(previous.profile, identity) != copy_public_bindings(profile, identity)):
            changed.add(identity)
            continue
        spec = previous.specs[identity]
        paths = services.ServicePaths.for_unit(identity, previous.resolution.id, role)
        views = services.bundle_views(role, paths, topology, profile.architecture, roots, declaration.artifacts)
        old_views = services.bundle_views(role, paths, previous.topology, previous.profile.architecture,
                                        prior_launch["artifact_roots"], prior_declaration.artifacts)
        if views != old_views:
            changed.add(identity)
        if isinstance(role, BuiltinRole):
            if application_changed or spec.executable_sha256 != digest(release_path / "artisan"):
                changed.add(identity)
        else:
            if (executable(host, role.executable, declaration, release_path, roots)[1] != spec.executable_sha256
                    or any(members.get(config.source) != old_members.get(config.source)
                           for _, entry_config in role.configs for config in entry_config.iter_files())
                    or secrets.get(identity, {}) != prior_launch["secret_paths"].get(identity.record_key, {})):
                changed.add(identity)
        for name, binding in role.common.bindings:
            if isinstance(binding, ExecutableBinding):
                prior = next(value for value in spec.bindings.executables if value.name == name)
                path, checksum = executable(host, binding.executable, declaration, release_path, roots)
                if checksum != prior.source_sha256 or (not isinstance(binding.executable, ApplicationExecutable) and path != prior.path):
                    changed.add(identity)
    return changed


def changed_units(previous, inventory):
    """Return additions, removals and changed effective specs in one identity set."""
    changed = set(previous.units) ^ set(inventory.units)
    old_environments = {value.role: value.sha256 for value in previous.resolution.environments}
    environments = {value.role: value.sha256 for value in inventory.resolution.environments}
    changed.update(identity for identity in set(previous.units) & inventory.units.keys()
                   if previous.specs[identity] != inventory.specs[identity]
                   or old_environments[identity.role] != environments[identity.role])
    return changed


def resolve(host, entry, manifest, declaration, release_path, roots, operation_id, *,
            private_paths=None, values=None, revision=None, previous=None, affected=None, profile=None, preserve_private=False):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    store.require_launch_slot(entry)
    topology = parse_topology(declaration.topology_json)
    profile = parse_profile(profile if profile is not None else declaration.profile_json, topology)
    expanded = expand_placement(topology, profile.instance_id, profile.placement)
    affected = set(affected) if affected is not None else set(expanded)
    reusable = {identity for identity, role in expanded.items()
                if preserve_private and previous is not None and identity in previous.units
                and isinstance(role, ExecutableRole)
                and all(listener.bind == "loopback" for _, listener in role.listeners if listener.transport != "unix")}
    if previous is not None:
        previous_public = dict(previous.profile.listeners)
        current_public = dict(profile.listeners)
        affected.update(unit for unit, role in expanded.items() for _, binding in role.common.bindings
                        if isinstance(binding, PublicListenerReference) and
                        previous_public.get(binding.role + "." + binding.listener) !=
                        current_public.get(binding.role + "." + binding.listener))
        # Listener consumers have changed effective inputs when their provider moves.
        while True:
            consumers = {unit for unit, role in expanded.items() for _, binding in role.common.bindings
                         if (isinstance(binding, (EndpointBinding, PublicListenerReference))
                             and UnitIdentity(profile.instance_id, binding.role, 1) in affected - reusable
                             or isinstance(binding, CopiesBinding) and any(identity.role == binding.role for identity in affected - reusable))}
            if consumers <= affected:
                break
            affected.update(consumers)
    retained = (set(previous.units) & expanded.keys()) - affected if previous else set()
    recorded = previous.specs if previous is not None and previous.deployment.release == manifest["version"] else {}
    def reviewed(unit, reference, checksum, binding=None):
        """A release keeps the programs that it was deployed with. Only an installed package can replace its own."""
        if unit not in recorded or isinstance(reference, PackageExecutable):
            return checksum
        spec = recorded[unit]
        return spec.executable_sha256 if binding is None else next(
            value.source_sha256 for value in spec.bindings.executables if value.name == binding)
    endpoints, nginx = feature_network.allocate(host, entry, topology, profile, operation_id,
        retained=tuple(e for e in previous.resolution.endpoints if UnitIdentity(profile.instance_id, e.role, e.ordinal) in retained | reusable) if previous else None)
    resolution_id = str(uuid.uuid4())
    roles = tuple(role.common.name for role in topology.roles if dict(profile.placement)[role.common.name])
    environments = runtime_config.effective_environments(host, entry, resolution_id,
                   roles, endpoints, values=values)
    if previous:
        prior_environments = {value.role: value for value in previous.resolution.environments}
        changed_environment_roles = {value.role for value in environments
                                     if value.role in prior_environments and value.sha256 != prior_environments[value.role].sha256}
        changed_retained = {identity for identity in retained if identity.role in changed_environment_roles}
        retained = {identity for identity in retained if identity.role not in changed_environment_roles}
        if changed_retained:
            endpoints, nginx = feature_network.allocate(host, entry, topology, profile, operation_id,
                retained=tuple(endpoint for endpoint in previous.resolution.endpoints
                               if UnitIdentity(profile.instance_id, endpoint.role, endpoint.ordinal) in retained | reusable))
            resolution_id = str(uuid.uuid4())
            environments = runtime_config.effective_environments(host, entry, resolution_id, roles, endpoints, values=values)
    # Resolution-independent placeholders are replaced before any record is published.
    from listeners import unix_endpoints
    unix = unix_endpoints(topology, profile)
    seed = RuntimeResolution(resolution_id, "0" * 64, revision or entry["configuration_revision"], roles,
                             endpoints, environments, "0" * 64, "0" * 64, nginx, unix)
    specs = []
    secrets = runtime_config.unit_secret_paths(host, entry, topology, paths=private_paths, profile=profile)
    raw_roles = {role["name"]: role for role in topology.projection()["roles"]}
    for unit, role in expanded.items():
        name = unit.role
        if unit in retained:
            specs.append(previous.specs[unit])
            continue
        paths = services.ServicePaths.for_unit(unit, resolution_id, role)
        views = services.bundle_views(role, paths, topology, profile.architecture, roots, declaration.artifacts)
        executable_bindings, endpoint_bindings, bundle_bindings = [], [], []
        public_listener_bindings = []
        for binding_name, binding in role.common.bindings:
            if isinstance(binding, ExecutableBinding):
                path, checksum = executable(host, binding.executable, declaration, release_path, roots)
                checksum = reviewed(unit, binding.executable, checksum, binding_name)
                executable_bindings.append(ResolvedExecutableBinding(binding_name, path, checksum))
            elif isinstance(binding, EndpointBinding):
                endpoint = next((e for e in (*endpoints, *unix) if (e.role, e.ordinal, e.listener) == (binding.role, 1, binding.listener)), None)
                require(endpoint is not None, "service_binding", "Declared endpoint is unallocated.")
                endpoint_bindings.append(ResolvedEndpointBinding(binding_name, endpoint, binding.scheme))
            elif isinstance(binding, PublicListenerReference):
                import edge
                public_listener_bindings.append(edge.resolve_public_listener_binding(topology, profile, binding_name, binding))
            elif isinstance(binding, CopiesBinding):
                continue
            else:
                require(isinstance(binding, BundleDirectoryBinding), "service_binding", "Unknown binding kind.")
                view = next(v for v in views if v.name == binding.mount)
                bundle_bindings.append(ResolvedBundleBinding(binding_name, view.destination, view.artifact_sha256))
        import shared_directories
        bindings = RoleBindings(name, tuple(executable_bindings), tuple(endpoint_bindings), tuple(bundle_bindings),
                                tuple(public_listener_bindings), shared_directories.bindings(topology, profile.instance_id, name),
                                runtime_config.resolve_copies_bindings(host, entry, topology, profile, role, seed, paths=private_paths))
        if isinstance(role, BuiltinRole):
            binary, checksum = executable_file(host, release_path / "artisan")
            checksum = reviewed(unit, None, checksum)
            command = BUILTIN_COMMANDS[name]
            environment = host.paths.instance_config(entry["name"]) / next(e.path for e in environments if e.role == name)
            args = [command]
            if name == "worker":
                import release
                args += ["--connection", release.worker_connection(host, entry, release_path, env_file=environment)]
            args += ["--config", absolute(host, release_path / "config/deploy.toml"), "--env-file",
                     absolute(host, environment)]
            config_sha = canonical_digest({"config": manifest["files"]["config/deploy.toml"], "revision": seed.private_revision,
                                           "environment_path": next(e.path for e in environments if e.role == name)})
        else:
            binary, checksum = executable(host, role.executable, declaration, release_path, roots)
            checksum = reviewed(unit, role.executable, checksum)
            config_sha = services.configuration_digest(role, declaration.inventory, views, secrets[unit])
            draft = UnitSpec(unit, binary, checksum, (), canonical_digest(raw_roles[name]), bindings, config_sha)
            args = [services.resolve_argument(a, role, draft, seed, paths, views, secrets[unit]) for a in role.arguments]
        specs.append(UnitSpec(unit, binary, checksum, tuple(args), canonical_digest(raw_roles[name]), bindings, config_sha))
    deployment = Deployment(profile.instance_id, manifest["version"], manifest["schema"], topology.sha256,
                            canonical_digest(profile.projection()), tuple(specs))
    resolution = replace(seed, deployment_sha256=canonical_digest(record_document(deployment)),
                         bindings_sha256=canonical_digest([record_document(s.bindings) for s in specs]),
                         readiness_sha256=canonical_digest([raw_roles[name].get("readiness", name) for name in roles]))
    inventory = services.UnitInventory(entry["name"], topology, profile, deployment, resolution)
    return inventory, secrets


def save_launch(host, entry, inventory, declaration, roots, secret_paths, *, before_publish=None):
    path = host.paths.opt(entry["name"]) / "runtime" / inventory.resolution.id / "launch.json"
    if admission._mode(path) is None:
        admission.AdmissionStore(host, inventory.profile.instance_id).require_launch_slot(entry)
    descriptors = {name.record_key: runtime_config.write_binding_descriptor(host, entry, inventory.deployment,
                   inventory.resolution, spec, candidate=True) for name, spec in inventory.specs.items()}
    launch = {"schema": 1, "topology": inventory.topology.projection(), "profile": inventory.profile.projection(),
              "deployment": record_document(inventory.deployment), "resolution": record_document(inventory.resolution),
              "declaration": declaration.projection(), "artifact_roots": roots, "secret_paths": {identity.record_key: paths for identity, paths in secret_paths.items()},
              "descriptors": descriptors}
    if path.exists():
        require(read_json(path) == launch, "runtime_resolution_conflict", "Immutable launch record already differs.")
    destination = path if before_publish is None else path.with_name(".pending-launch.json")
    host.owned_write(destination, json.dumps(launch, sort_keys=True) + "\n", mode=0o640, group=entry["name"])
    if before_publish is not None:
        before_publish()
        publish_pending_launch(host, entry, inventory.resolution.id)
    return launch


def renew(host, entry, state, previous, launch, operation_id, *, names=None):
    """Record the same release again for the named units, or for every unit.

    An old nginx session keeps the addresses that it was started with. What starts again therefore gets others,
    except a named unit that nginx has no route to. Without names the settings are those of the previous record.
    """
    import release
    declaration, roots = release.runtime_declaration(launch["declaration"]), launch["artifact_roots"]
    require((state["current"] or {}).get("version") == previous.deployment.release,
            "runtime_resolution_conflict", "The recorded release differs from the selected one.")
    values = None if names is not None else parse_env(
        runtime_config.effective_environment_path(host, entry, previous.resolution).read_text(encoding="utf-8"))
    inventory, paths = resolve(host, entry, state["current"], declaration,
        release.release_path(host, entry, previous.deployment.release), roots, operation_id,
        values=values, previous=previous, affected=names, profile=previous.profile.projection(), preserve_private=names is not None)
    return inventory, save_launch(host, entry, inventory, declaration, roots, paths)


def publish_pending_launch(host, entry, identifier):
    """Promote the exact sealed recovery candidate under the caller's host lock."""
    directory = host.paths.opt(entry["name"]) / "runtime" / contract_uuid(identifier)
    target = admission.protected_path(host, directory / "launch.json", "file")
    require(admission._mode(target) is None, "runtime_resolution_conflict", "The recovery launch already exists.")
    admission.AdmissionStore(host, entry["profile"]["instance_id"]).require_launch_slot(entry)
    pending = admission.protected_path(host, directory / ".pending-launch.json", "file")
    candidate = admission.read_owned(host, pending, lambda value: value)
    require(candidate["resolution"]["id"] == identifier and candidate["profile"]["instance_id"] == entry["profile"]["instance_id"],
            "recovery_conflict", "The staged recovery launch belongs to another identity.")
    pending.rename(target)
    admission._fsync_directory(directory)


def prepare_shared_directories(host, entry, inventory):
    import shared_directories
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    with store._lock("shared-directories"):
        shared_directories.prepare(host, inventory.topology, inventory.profile.instance_id,
                                   entry["allocations"]["uid"], entry["allocations"]["gid"])


def unit_sources(host, entry, inventory, launch, origins):
    """Each unit with the record and the bundles that it starts from. A unit that keeps running keeps its own record."""
    from release import runtime_declaration
    for name, spec in inventory.specs.items():
        source, source_launch = load_resolution(host, entry, origins[name]) if name in origins else (inventory, launch)
        require(source.specs[name] == spec, "admission_retained", "Retained generation differs from its selected specification.")
        role = source.roles[name.role]
        views = services.bundle_views(role, services.ServicePaths.for_unit(name, source.resolution.id, role),
                                      source.topology, source.profile.architecture, source_launch["artifact_roots"],
                                      runtime_declaration(source_launch["declaration"]).artifacts)
        yield name, source, source_launch, views


def check_programs(host, inventory, starting, kept):
    """Refuse before a stop a program that is not the one on record, which the readiness check refuses after it."""
    import release
    for name in sorted(kept):
        program, observed = services.recorded_program(host, inventory, name), release.service(host, inventory.units[name])
        require(observed["ActiveState"] != "active" or release._matches_executable(observed, program), "service_executable",
                f"{inventory.units[name]} still runs an earlier file of {inventory.specs[name].executable}. "
                "Run a plain ACTION=restart first.")
    for name in sorted(starting):
        for binding in (None, *inventory.specs[name].bindings.executables):
            services.recorded_program(host, inventory, name, binding)


def check_installation(host, entry, previous, inventory, launch, starting, retained, *, keep_shared):
    """Refuse before a stop what install_units, or the preparation of a start, refuses after it."""
    import provision
    import release
    import shared_directories
    provision._unit_checks(host, entry, inventory.units)
    role_accounts.prepare(host, entry, inventory)
    for name in starting:
        role = inventory.roles[name.role]
        if isinstance(role, ExecutableRole):
            runtime_config.check_data_owner(host, services.ServicePaths.for_unit(name, inventory.resolution.id, role),
                                            role_accounts.ids(host, entry, name, role)[0])
    for unit in services.admission_units(inventory.profile.instance_id):
        check_path(host.paths.p("/etc/systemd/system/" + unit), "file")
    kept = admission.AdmissionStore(host, inventory.profile.instance_id).origins(previous.resolution)
    origins = {name: kept.get(name, previous.resolution.id) for name in retained}
    bundles = {view.source: view for *_, views in unit_sources(host, entry, inventory, launch, origins) for view in views}
    for view in bundles.values():
        runtime_config.verify_bundle(host, view)
    members = {member.path: member for member in release.runtime_declaration(launch["declaration"]).inventory}
    for source in sorted({file.source for name in starting for _, config in getattr(inventory.roles[name.role], "configs", ())
                          for file in config.iter_files()}):
        runtime_config._service_source(host, release.release_path(host, entry, inventory.deployment.release), members[source])
    if keep_shared:  # They did not change, so this mounts only what is missing.
        prepare_shared_directories(host, entry, inventory)
    else:
        shared_directories.check_discard(host, previous.topology, inventory.profile.instance_id,
                                         entry["allocations"]["uid"], entry["allocations"]["gid"])


def install_units(host, registry, entry, inventory, launch, tools_dir):
    import provision
    import upgrades
    checksum = upgrades.tool_bundle(tools_dir)[2]
    require(registry["tools"]["bundle_sha256"] == checksum, "host_upgrade_required", "Install the selected preview tools first.")
    operations.install_runtime(host, tools_dir)
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    provision._unit_checks(host, entry)
    role_accounts.prepare(host, entry, inventory)
    prepare_shared_directories(host, entry, inventory)
    memory = capacity.memory_mib(host)
    generations = {}
    for name, source, source_launch, views in unit_sources(host, entry, inventory, launch, store.origins(inventory.resolution)):
        spec = inventory.specs[name]
        reference = services.UnitGeneration(spec.identity, source.resolution.id, checksum, canonical_digest(record_document(spec)))
        generation = store.durable / "generations" / reference.filename
        admission.protected_directory(host, generation.parent, 0o700)
        generations[name] = {"unit": asdict(spec.identity), "resolution_id": source.resolution.id,
                            "launch_file": services.start_record(entry, spec.identity, source.roles[name.role], source.resolution.id)}
        atomic_json(generation, generations[name], mode=0o600)
        runtime_config.prepare_unit_paths(host, source.roles[name.role], spec, source.resolution, views=views,
                                          socket_account=(entry["allocations"]["uid"], entry["allocations"]["gid"]))
        content = services.render_unit(source, name, entry, checksum, views=views,
                                       secret_paths=source_launch["secret_paths"].get(name.record_key, {}),
                                       dependency_units=tuple(inventory.units[value] for value in inventory.dependencies(name)),
                                       memory=memory)
        provision._owned_write(host, host.paths.p("/etc/systemd/system/" + inventory.units[name]), content)
    http = inventory.identity("http")
    spec = inventory.specs[http]
    generation = services.UnitGeneration(spec.identity, generations[http]["resolution_id"], checksum, canonical_digest(record_document(spec)))
    template = (Path(tools_dir) / "server/templates/admission.service").read_text()
    boot_unit, opener = services.admission_units(spec.identity.instance_id)
    for unit, phase, description, after, dependency, remain in (
            (boot_unit, "boot", "Foundry feature boot closure", "network-online.target ufw.service nginx.service",
             "Wants=nginx.service", "yes"),
            (opener, "open", "Open Foundry feature boot closure", " ".join((boot_unit, *inventory.units.values())),
             "Requires=" + boot_unit, "no")):
        content = template
        for key, value in {"MARKER": marker(entry), "DESCRIPTION": description, "AFTER": after,
                           "TIMEOUT": str(services.BOOT_TIMEOUT), "DEPENDENCY": dependency, "REMAIN": remain, "COMMAND": generation.command(phase)}.items():
            content = content.replace("@" + key + "@", value)
        provision._owned_write(host, host.paths.p("/etc/systemd/system/" + unit), content)
    host.run(["systemctl", "daemon-reload"])
    host.run(["systemctl", "enable", boot_unit, opener])


def stop_units(host, inventory, names=None):
    names = set(inventory.units) if names is None else set(names)
    for name in inventory.stop_order(names):
        unit = inventory.units[name]
        # StopUnit fails for a candidate that has never been installed. Query
        # that case explicitly; never interpret a failed stop as proof of exit.
        if services.unit_state(host, unit)["LoadState"] == "not-found":
            try:
                services.stopped_unit(host, unit)
            except (DeployError, OSError):
                pass  # A removed unit file does not imply the service has exited.
            else:
                continue
        host.run(["systemctl", "stop", unit], timeout=100)
        services.stopped_unit(host, unit)


def start_units(host, entry, inventory, names, deadline, *, running=()):
    """Takeover/lifecycle interface: start an explicit enabled graph without enabling it.

    The last level shares one readiness and stability window with the whole running set, which
    must hold together before public opening. Every earlier level is proved before the next starts.
    """
    names, running = set(names), set(running)
    enabled = services.enabled_units(host, inventory.units)
    require(names <= set(enabled), "service_enablement", "Cannot start a deliberately disabled role.")
    inventory.start_order(enabled)
    if names:
        prepare_shared_directories(host, entry, inventory)
    prerequisites = inventory.prerequisites(names) - names
    require(not prerequisites or services.wait_ready_set(host, inventory, prerequisites, deadline, retained=True),
            "service_prerequisite", "A retained prerequisite is unavailable.")
    def start(level, until):
        selected = tuple(name for name in level if name in names)
        if not selected:
            return
        try:
            host.run(["systemctl", "start", "--no-block", *(inventory.units[name] for name in selected)],
                     timeout=max(.001, until - time.monotonic()))
        except DeployError:
            for name in selected:
                _require_namespace_ready(host, inventory.units[name])
            raise
    waiting = set(names)
    def await_ready(level, until):
        selected = tuple(name for name in level if name in names)
        waiting.difference_update(selected)
        watched = selected if waiting else running.union(selected)
        if selected and not services.wait_ready_set(host, inventory, watched, until, starting=selected):
            # systemd 255 can report a skipped ExecCondition as a successful start.
            for name in selected:
                _require_namespace_ready(host, inventory.units[name])
            return False
        return True
    inventory.start_in_order(enabled, deadline, start, await_ready)
    require(names or not running or services.wait_ready_set(host, inventory, running, deadline),
            "readiness_failed", "The selected running set did not remain ready before public opening.")


def _require_namespace_ready(host, unit):
    observed = host.run(["systemctl", "show", unit, "--property=ExecMainStatus,ExecCondition,ExecStartPre", "--no-pager"],
                        check=False, timeout=5)
    if observed.returncode == 0 and re.search(r"(?m)^ExecMainStatus=226$|status=226(?:/NAMESPACE)?(?:[ ;}]|$)", observed.stdout):
        raise DeployError("service_namespace", "Unit namespace setup failed (226/NAMESPACE). "
                          "Run the deploy action again to prepare host paths, or use reboot recovery.")


def ready(host, entry, inventory, name, deadline):
    return services.wait_ready(host, inventory, name, deadline)


def current_executor(host):
    invocation = os.environ.get("INVOCATION_ID", "")
    stat = host.paths.p(f"/proc/{os.getpid()}/stat").read_text().rsplit(") ", 1)[1].split()
    return ProcessIdentity.parse({"pid": os.getpid(), "start_ticks": int(stat[19]), "invocation_id": invocation})



def configuration_hold_running(host, entry):
    path = admission.AdmissionStore(host, entry["profile"]["instance_id"]).durable / "configuration-hold.json"
    if not path.exists():
        return None
    held = admission.read_owned(host, path, lambda value: value)
    require(held["private_revision"] == entry["configuration_revision"],
            "configuration_reconciliation", "Configuration hold revision differs.")
    return set(unit_selection_identities(entry["profile"]["instance_id"], held["running_roles"]))


def unstarted_units(host, entry, store, inventory):
    """Units that should run although boot started nothing, for example because an operation was unresolved.

    A deliberate stop disables its units and a pause holds them, so none of these was stopped on purpose.
    """
    if store.admitted_since_boot():
        return set()
    return set(services.enabled_units(host, inventory.units)) - feature_maintenance.active_holds(host, entry, inventory)


def held_running(host, entry, store, selection, previous):
    """Units that are stopped although they should run, for the next operation to start, or None when systemd shows what runs."""
    attempt = store._operations().get(selection.admission.operation_id, {})
    if (operations.cleanup_reconciled(attempt) or attempt.get("outcome") == "failed"
            and dns.rejected_operation(host, entry, selection.admission.operation_id)):
        # A configuration hold can still name an earlier revision here.
        return set(unit_selection_identities(store.instance_id, attempt["running_roles"]))
    held = configuration_hold_running(host, entry)
    return held if held is not None else unstarted_units(host, entry, store, previous) or None


def units_in_state(host, inventory, *states):
    import release
    return {name for name, unit in inventory.units.items() if release.service(host, unit)["ActiveState"] in states}


def transition_enablement(host, entry, inventory, *, restoring=False, serving=frozenset()):
    """Select what the next release enables and runs. Units in serving are meant to run, also when they ended by themselves."""
    import release
    if "deployment_selection" not in entry:
        return tuple(inventory.units), tuple(inventory.units), {}
    store, selection, previous, _ = load(host, entry)
    enabled = set(services.enabled_units(host, previous.units))
    from copy_enablement import removed_enablement
    removed = removed_enablement(host, entry)
    desired = {name for name in inventory.units if name in enabled or name not in previous.units and
               (removed.get(name, False) if restoring or name in removed else True)}
    held = held_running(host, entry, store, selection, previous)
    # A failed or restarting unit is meant to run; a deliberately stopped one is inactive and stays so.
    running = {name for name in desired if name not in previous.units or
               (name in held if held is not None else name in serving or
                release.service(host, previous.units[name])["ActiveState"] in ("active", "activating", "failed"))}
    while any(inventory.prerequisites({name}) - desired for name in desired):
        desired = {name for name in desired if inventory.prerequisites({name}) <= desired}
    running &= desired
    while any(inventory.prerequisites({name}) - running for name in running):
        running = {name for name in running if inventory.prerequisites({name}) <= running}
    inventory.start_order(desired)
    inventory.start_order(running)
    return tuple(sorted(desired)), tuple(sorted(running)), {name: name in enabled for name in previous.units if name not in inventory.units}



def remove_copy_runtime(host, identity):
    """Drop proven-stopped invocation views, never the copy's persistent state."""
    root = admission.protected_path(host, host.paths.p("/run/foundry/services/" + identity.instance_id), "directory")
    if not root.exists():
        return
    resolutions = [path for path in root.iterdir() if path.name not in ("shared", "sockets")]
    require(len(resolutions) <= 256, "service_history", "Runtime resolution history exceeds its bound.")
    for resolution in resolutions:
        identifier = contract_uuid(resolution.name)
        admission.protected_path(host, resolution, "directory")
        base = admission.protected_path(host, host.paths.p(services.runtime_base(identity, identifier)), "directory")
        if base.exists():
            shutil.rmtree(base)


def named_selection(host, entry, inventory, selection, action, request):
    import release
    selected = inventory.select(request.get("role", "all"), ordinal=request.get("copy"))
    enabled = set(services.enabled_units(host, inventory.units))
    holds = feature_maintenance.active_holds(host, entry, inventory)
    deadline = time.monotonic() + release.READINESS_SECONDS
    prerequisites = inventory.prerequisites(selected) - set(selected) if action == "restart" else set()
    states = {identity: services.RoleState(identity in enabled,
        release.service(host, unit)["ActiveState"] == "active", identity in holds,
        selection.admission.disposition is not AdmissionDisposition.COMMITTED, False)
        for identity, unit in inventory.units.items()}
    observed = {identity for identity in prerequisites if states[identity].enabled and states[identity].running}
    release.settle_restarts(host, [inventory.units[identity] for identity in sorted(observed)])
    if observed and services.wait_ready_set(host, inventory, observed, deadline, retained=True):
        states = {identity: replace(state, ready=identity in observed) for identity, state in states.items()}
    return set(inventory.named_operation(action, selected, states))


def discards_shared_directories(previous, inventory, names):
    return (previous.deployment.release != inventory.deployment.release and set(previous.units) <= names
            or previous.topology.shared_directories != inventory.topology.shared_directories)


def select_deployment(entry, inventory, selected):
    """Name one selection in the registry entry; the caller journals it."""
    http = next(e for e in inventory.resolution.endpoints if e.role == "http" and e.listener == "http")
    entry["deployment_selection"] = record_document(selected)
    entry["topology"] = {**inventory.topology.projection(), "sha256": inventory.topology.sha256}
    entry["profile"] = inventory.profile.projection()
    entry["allocations"]["http_port"] = http.port


def extend_redis_grants(host, registry, entry, state, inventory):
    """Admit the keys and channels of a release, after any grant change an earlier attempt left pending."""
    import release
    release.resume_redis_transition(host, registry, entry, state)
    release.widen_redis_grants(host, registry, entry, inventory, state)


def publish_configuration(host, registry, entry, state, attempt, intent, revision):
    """Publish one reviewed configuration revision. An interrupted publication continues when repeated."""
    from contracts import reserve_runtime_storage, select_runtime_storage
    def read_value(value):
        return runtime_config._read_value_file(host, entry, value)
    if entry["configuration_revision"] != revision:
        _, values = runtime_config.read_configuration_revision(host, entry, intent)
        reserve_runtime_storage(registry, entry, values, read_value)
        host.journal(registry, entry)
        runtime_config.publish_configuration_revision(host, registry, entry, intent)
    attempt["configuration_applied" if attempt["action"] == "config" else "private_configuration_applied"] = True
    state["configuration_revision"] = entry["configuration_revision"]
    select_runtime_storage(registry, entry, runtime_config.validate_runtime_environment(host, entry), read_value)


def remove_units(host, entry, previous, inventory, enablement, evidence, operation):
    """Drop the units a release no longer has, once their exit and closure are proven. Repeatable."""
    names = set(previous.units) - set(inventory.units)
    for name in previous.stop_order(names):
        unit = previous.units[name]
        require(name in evidence.units, "admission_closed_required", "Removed copy lacks complete closure evidence.")
        record_removed_copy_enablement(host, entry, name, enablement[name])
        observed = services.stopped_unit(host, unit)
        if observed["ActiveState"] == "failed":
            atomic_json(operations.directory(host, operation) / ("removed-unit-" + name.record_key + ".json"), observed, mode=0o600)
            host.run(["systemctl", "reset-failed", unit], timeout=5)
            require(services.stopped_unit(host, unit)["ActiveState"] == "inactive",
                    "feature_stop_unverified", "Removed unit retains failed state after reset.")
        path = admission.protected_path(host, host.paths.p("/etc/systemd/system/" + unit), "file")
        if path.exists():
            require(marker(entry) in path.read_text(), "unit_ownership", "Removed unit differs from its owned instance.")
            host.run(["systemctl", "disable", unit])
            path.unlink()
        remove_copy_runtime(host, name)
    if names:
        host.run(["systemctl", "daemon-reload"])


def apply_enablement(host, inventory, enabled):
    if enabled:
        host.run(["systemctl", "enable", *(inventory.units[name] for name in enabled)])
    for name in set(inventory.units) - set(enabled):
        host.run(["systemctl", "disable", inventory.units[name]])


def complete_transition(host, registry, entry, state, request, previous, affected, evidence):
    """Publish what an interrupted operation had reviewed but not published yet, once its closure is proven.

    Every step can be repeated. Nothing starts, and no migration, seeder or other application command runs.
    """
    import release
    import shared_directories
    store, selected, inventory, launch = load(host, entry)
    attempt = state["last_attempt"]
    instance = inventory.profile.instance_id
    review = (admission.read_owned(host, operations.directory(host, attempt["operation_id"]) / "release-plan.json", lambda v: v)["public"]
              if attempt["action"] in ("deploy", "rollback") else {})
    if discards_shared_directories(previous, inventory, affected):
        shared_directories.discard(host, previous.topology, instance, entry["allocations"]["uid"], entry["allocations"]["gid"])
    if attempt["action"] == "stop" and "role" not in attempt:
        selected = replace(selected, enabled_roles=())
        store._write(store.durable / "selection.json", selected)
    select_deployment(entry, inventory, selected)
    if attempt.get("redis_inventory") is not None and attempt["phase"] in ("validation", "redis"):
        extend_redis_grants(host, registry, entry, state, attempt["redis_inventory"])
    configuration = request.get("configuration_intent") or review.get("configuration_intent_id")
    if configuration:
        publish_configuration(host, registry, entry, state, attempt, configuration, inventory.resolution.private_revision)
    host.journal(registry, entry)
    remove_units(host, entry, previous, inventory,
                 {unit_selection_identities(instance, (name,))[0]: enabled
                  for name, enabled in review.get("removed_enablement", {}).items()}, evidence, attempt["operation_id"])
    install_units(host, registry, entry, inventory, launch, Path(__file__).resolve().parents[1])
    if admission.completed_release(attempt):
        record_selection(host, entry, state, inventory.deployment.release)
    release.switch_to(host, entry, inventory.deployment.release)
    apply_enablement(host, inventory, unit_selection_identities(instance, selected.enabled_roles))


def transition(host, registry, entry, inventory, state, attempt, *, stop_only=False,
               names=None, configuration=None, launch=None, review=None, maintenance_request=None, migrating=False, serving=frozenset()):
    """Stop, publish and start the units of one operation. A failure before AdmissionStore.begin leaves everything running.

    serving names the units that ran, or waited for their restart, before a long step of this operation. No unit can start by
    itself during an operation, so this one starts them again when they ended meanwhile. A retained unit is not started here.
    When one ended meanwhile, the operation is refused before anything stops.
    """
    import release
    from upgrades import selection_minimum_generation
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    old = entry.get("deployment_selection", {}).get("selected_resolution_id", inventory.resolution.id)
    _, selection, previous, _ = load(host, entry) if "deployment_selection" in entry else (store, None, inventory, None)
    named = names is not None and attempt["action"] in ("stop", "restart") and "role" in attempt
    names = set(names) if names is not None else set(previous.units) | set(inventory.units)
    discard_shared = discards_shared_directories(previous, inventory, names)
    require(not discard_shared or not previous.topology.shared_directories or set(previous.units) <= names,
            "shared_directory_transition", "Changing shared caches requires a full instance transition.")
    retained = set(inventory.units) - names
    if review is not None:
        enabled, running, removed = transition_enablement(host, entry, inventory, restoring=review["restoring"], serving=serving)
        require(list(unit_selection_names(enabled)) == review["enabled_roles"] and list(unit_selection_names(running)) == review["running_roles"],
                "stale_plan", "Enablement or running selection changed after review.")
    else:
        enabled = services.enabled_units(host, previous.units) if "deployment_selection" in entry else tuple(inventory.units)
        if attempt["action"] == "restart" and not named and maintenance_request is None:
            enabled = tuple(inventory.units)
        running, removed = set(enabled), {}
        if named or attempt["action"] == "config" or maintenance_request:
            held = held_running(host, entry, store, selection, previous)
            if held is not None:
                running = held & set(enabled)
            else:
                running = {name for name in enabled if release.service(host, previous.units[name])["ActiveState"] == "active"}
    if named:
        if stop_only:
            enabled, running = set(enabled) - names, set(running) - names
        else:
            enabled, running = set(enabled) | names, set(running) | names
        enabled = tuple(identity for identity in inventory.units if identity in enabled)
    inventory.start_order(enabled)
    holds, running, maintenance_intent = feature_maintenance.selection(
        host, entry, inventory, enabled, running, maintenance_request["action"] if maintenance_request else None,
        allow_start=not (maintenance_request and maintenance_request.get("maintenance_no_start")),
        names=names if review is None else None)
    maintenance_intent["operation_id"] = attempt["operation_id"]
    running = set(running)
    if review is not None:
        require(sorted(unit_selection_names(holds)) == review["maintenance_holds"]
                and sorted(unit_selection_names(running)) == review["maintenance_running_roles"],
                "stale_plan", "Maintenance holds or restored running roles changed after review.")
    inventory.start_order(running)
    if review is not None:
        # This operation neither starts nor stops a retained unit, so each one has to be as the review saw it.
        require(all(name in names or release.service(host, unit)["ActiveState"] == ("active" if name in running else "inactive")
                    for name, unit in previous.units.items()),
                "stale_plan", "A role that this release does not change started or ended after the review.")
    attempt["running_roles"] = sorted(unit_selection_names(running))
    # Only a deploy can start a release whose migrations and seeding are not complete.
    unfinished = attempt["action"] == "config" and inventory.deployment.release in unfinished_releases(host, entry)
    starts = not (stop_only or unfinished)
    starting = running & names if starts else set()
    # Every start bound is checked before the first state write and stop: a refusal later would leave the site down.
    store.require_start_capacity(inventory, starting)
    if starts:
        check_programs(host, inventory, starting, running & retained)
    if launch is not None:
        check_installation(host, entry, previous, inventory, launch, starting, retained, keep_shared=not discard_shared)
    host.save_state(entry, state)
    selected = DeploymentSelection(inventory.profile.instance_id, selection_minimum_generation(), tuple(sorted(FEATURE_CAPABILITIES)),
                 inventory.resolution.id, None if old == inventory.resolution.id else old,
                 AdmissionRecord(inventory.profile.instance_id, inventory.resolution.id, inventory.resolution.deployment_sha256,
                                 inventory.resolution.private_revision, attempt["operation_id"], AdmissionDisposition.PENDING),
                 unit_selection_names(enabled), tuple(sorted(unit_selection_names(holds))))
    request = transition_request(entry, inventory, attempt["operation_id"], names=names, previous=previous)
    if retained:
        release.settle_restarts(host, [inventory.units[name] for name in sorted(retained & running)])
        store.retain_units(previous, inventory, retained, attempt["operation_id"])
    operations.bind_transition(host, entry, inventory, request)
    store.record_operation(attempt)
    # Intent precedes the shared command, marker publication and every stop.
    atomic_json(operations.directory(host, attempt["operation_id"]) / "maintenance-intent.json", maintenance_intent, mode=0o600)
    maintenance_result = feature_maintenance.shared_change(host, entry, maintenance_request) if maintenance_request else {}
    if maintenance_intent["holds"]:
        atomic_json(store.durable / "maintenance.json", maintenance_intent, mode=0o600)
    feature_maintenance.publish_markers(host, inventory, holds)
    store.begin(selected, inventory.resolution)
    store._write(store.durable / "transition.json", request)
    units = {**previous.units, **inventory.units}
    feature_network.withdraw(host, entry, request, inventory.resolution, units)
    stop_units(host, previous, names & previous.units.keys())
    if discard_shared:
        import shared_directories
        shared_directories.discard(host, previous.topology, inventory.profile.instance_id,
                                   entry["allocations"]["uid"], entry["allocations"]["gid"])
    # A stop of every unit starts and opens nothing, so an old nginx session cannot hold it up.
    evidence = feature_network.close(host, entry, request, inventory.resolution, units, cleanup=stop_only and not retained)
    store.record_boot_closure(evidence)
    store._write(store.durable / "transition.json", replace(request, closure_id=evidence.id))
    atomic_json(operations.directory(host, attempt["operation_id"]) / "validated.json", {"operation_id": attempt["operation_id"]}, mode=0o600)
    retained_holds = unit_selection_identities(inventory.profile.instance_id, maintenance_intent["holds"])
    feature_maintenance.clear_markers(host, inventory, retained_holds)
    feature_maintenance.clear_markers(host, previous, retained_holds)
    select_deployment(entry, inventory, selected)
    if attempt.get("redis_inventory") is not None:
        release.phase(host, entry, state, "redis")
        store.record_operation(attempt)
        extend_redis_grants(host, registry, entry, state, attempt["redis_inventory"])
    if configuration is not None:
        release.phase(host, entry, state, "configuration")
        store.record_operation(attempt)
        publish_configuration(host, registry, entry, state, attempt, configuration, inventory.resolution.private_revision)
    host.journal(registry, entry)
    remove_units(host, entry, previous, inventory, removed, evidence, attempt["operation_id"])
    if launch is not None:
        install_units(host, registry, entry, inventory, launch, Path(__file__).resolve().parents[1])
    path = release.release_path(host, entry, inventory.deployment.release)
    env = runtime_config.effective_environment_path(host, entry, inventory.resolution)
    if attempt["action"] == "deploy":
        if migrating:
            release.phase(host, entry, state, "migration")
            store.record_operation(attempt)
            release.migrate(host, entry, path, env_file=env)
        release.phase(host, entry, state, "seed")
        store.record_operation(attempt)
        release.app(host, entry, path, "db:seed", env_file=env, extra=("--database", "primary"), timeout=900)
    release.phase(host, entry, state, "switch")
    store.record_operation(attempt)
    if admission.completed_release(attempt):
        record_selection(host, entry, state, inventory.deployment.release)
    release.switch_to(host, entry, inventory.deployment.release)
    if configuration is not None:
        release.phase(host, entry, state, "backup")
        store.record_operation(attempt)
        with release.backup_records(host, entry, state):
            release.backup.archive_keys(host, entry)
    if stop_only:
        stopped = names if named else set(inventory.units)
        host.run(["systemctl", "disable", *(inventory.units[name] for name in inventory.units if name in stopped)])
        enabled = tuple(name for name in enabled if name not in stopped)
        selected = replace(selected, enabled_roles=unit_selection_names(enabled))
        store._write(store.durable / "selection.json", selected)
    else:
        apply_enablement(host, inventory, enabled)
        attempt.update(phase="health")
        host.save_state(entry, state)
        store.record_operation(attempt)
        require(not unfinished, "release_unfinished", "The settings are stored, and nothing was started: the deploy of release "
                f"{inventory.deployment.release} ended before its migrations and seeding were complete. "
                "Deploy it again, deploy a corrected release, or roll back.")
        if starting:
            permit = ValidationPermit(str(uuid.uuid4()), attempt["operation_id"], admission.boot_id(host), inventory.resolution.id,
                                      evidence.id, current_executor(host), tuple(inventory.specs[name].identity for name in sorted(starting)))
            store.issue_permit(permit, evidence)
            atomic_write(store.runtime / "active-permit", permit.id, mode=0o600)
            # A unit at its systemd start limit refuses to start until it is reset.
            # A unit systemd has not loaded makes this exit nonzero, which is harmless.
            host.run(["systemctl", "reset-failed", *(inventory.units[name] for name in inventory.units if name in starting)],
                     check=False, timeout=5)
        deadline = time.monotonic() + release.READINESS_SECONDS
        start_units(host, entry, inventory, starting, deadline, running=running)
        proved_at = time.monotonic()
        if review is not None:
            dns.apply(host, entry, review.get("managed_dns", []), attempt["operation_id"], track_public_admission=True)
        if running:
            feature_network.open_public(host, entry, inventory.resolution, evidence, proved_at=proved_at)
    missing_enablement = review is not None and any(
        copy["evidence"] == "missing" for copy in review.get("restored_copies", ()))
    state["status"] = "degraded" if missing_enablement else "stopped" if not enabled else (
        "healthy" if running | holds == set(inventory.units) else "degraded")
    if attempt.get("redis_inventory") is not None:
        release.queue_redis_narrowing(state, attempt["redis_inventory"])
    atomic_json(store.durable / "maintenance.json", maintenance_intent, mode=0o600)
    release.finish(host, entry, state, "succeeded")
    store.record_operation(state["last_attempt"])
    store.commit()
    active_permit = store.runtime / "active-permit"
    if active_permit.exists():
        store.revoke_permit(contract_uuid(active_permit.read_text()))
        active_permit.unlink()
    if configuration is not None or review is not None:
        (store.durable / "configuration-hold.json").unlink(missing_ok=True)
    entry["deployment_selection"] = record_document(store._selection()[0])
    enablement = store.durable / "enablement.json"
    if not enablement.exists():
        atomic_json(enablement, {"schema": 1, "authority": "systemd", "state": "complete"}, mode=0o600)
    host.journal(registry, entry)
    if attempt.get("redis_inventory") is not None:
        release.narrow_redis_grants(host, registry, entry, attempt["redis_inventory"], state)
    if review is not None:
        dns.commit_public_admission(host, entry, attempt["operation_id"])
    return maintenance_result


def boot(host, invocation):
    """Hold off new admits from the first selection read through closure and preparation."""
    import listeners
    instance = invocation.unit.instance_id
    deadline = time.monotonic() + services.BOOT_TIMEOUT
    store = admission.AdmissionStore(host, instance)
    with host.lock("host"), host.lock(instance), store._lock():
        try:
            entry = host.read_registry()["instances"][instance]
            selected, resolution = store._selection()
            inventory, launch = load_resolution(host, entry, resolution.id)
            http = inventory.identity("http")
            origins = store.origins(resolution)
            require(inventory.resolution == resolution and inventory.profile.instance_id == instance
                    and invocation.unit == http and invocation.boot_id == admission.boot_id(host)
                    and invocation.unit_spec_sha256 == canonical_digest(record_document(inventory.specs[http]))
                    and (invocation.resolution_id == resolution.id or store.retained_origin(invocation, resolution)),
                    "feature_runtime_selection", "Coordinator pin differs from the selected HTTP origin.")
            services.require_boot_nginx(host, deadline)
            previous = (listeners._feature_inventory(host, entry, selected.previous_resolution_id)
                        if selected.previous_resolution_id else None)
            proof = listeners.BootExit(store, invocation, previous,
                                       (entry["allocations"]["uid"], entry["allocations"]["gid"]), deadline)
            proof.check(host, inventory)
        except (OSError, ValueError, KeyError, TypeError, IndexError) as error:
            raise DeployError("boot_observation_unavailable", "Cannot establish quiescent boot authority.") from error
        request = HostTransition(selected.admission.operation_id, inventory.profile.instance_id, resolution.id, resolution.id,
                                 resolution.private_revision, tuple(s.identity for s in inventory.specs.values()),
                                 canonical_digest(record_document(inventory.deployment)), None)
        store.invalidate_boot_closure_locked()
        evidence = feature_network.close(host, entry, request, resolution, inventory.units, boot_proof=proof)
        prepare_shared_directories(host, entry, inventory)
        for name, source, _, views in unit_sources(host, entry, inventory, launch, origins):
            runtime_config.prepare_unit_paths(host, source.roles[name.role], inventory.specs[name], source.resolution, views=views,
                                              socket_account=(entry["allocations"]["uid"], entry["allocations"]["gid"]))
        proof.check(host, inventory)
        store._record_boot_closure_locked(evidence)


def open_boot(host, entry, inventory):
    from contracts import ClosureEvidence
    import release
    deadline = time.monotonic() + services.BOOT_TIMEOUT
    with host.lock("host"), host.lock(inventory.profile.instance_id):
        store = admission.AdmissionStore(host, inventory.profile.instance_id)
        services.require_boot_nginx(host, deadline)
        selection, resolution = store._selection()
        require(selection.admission.disposition is AdmissionDisposition.COMMITTED,
                "admission_pending", "The last operation of this instance did not complete, so boot starts nothing.")
        store.require_cleanup_clear()
        store._completed(selection)
        enabled = tuple(sorted(set(services.enabled_units(host, inventory.units)) - set(unit_selection_identities(inventory.profile.instance_id, selection.maintenance_holds))))
        inventory.start_order(enabled)
        if not enabled:
            return
        evidence = admission.read_owned(host, store.runtime / "boot.json", ClosureEvidence.parse)
        deadline = time.monotonic() + release.READINESS_SECONDS
        require(services.wait_ready_set(host, inventory, enabled, deadline),
                "readiness_failed", "The complete enabled set did not remain ready before boot opening.")
        feature_network.open_public(host, entry, resolution, evidence, proved_at=time.monotonic())


def configuration_request(host, project, profile, changes, *, outer_operation_id=None):
    import backup
    import release
    with host.lock("host"), host.lock(profile["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        require("deployment_selection" in entry, "no_release", "This feature instance has no active release to configure. "
                "The settings of its first release come from bootstrap. For one that bootstrap did not get, deploy a first release "
                "that starts without it, then use ACTION=config.")
        runtime_config.validate_configuration_inputs(host, entry, changes)
        compact_history(host, entry, (contract_uuid(outer_operation_id),) if outer_operation_id else ())
        release.require_idle(host.load_state(entry))
        store, _, inventory, _ = load(host, entry)
        store.require_cleanup_clear()
        operation = str(uuid.uuid4())
        with ExitStack() as staging:
            identifier = runtime_config.stage_configuration_revision(host, entry, changes, inventory.topology,
                                                                     inventory.profile, staging)
            record, values = runtime_config.read_configuration_revision(host, entry, identifier)
            selected = runtime_config.validate_runtime_environment(host, entry)
            if (record["paths"] == runtime_config.service_secret_snapshot(host, entry) and values == selected
                    and not (store.durable / "configuration-hold.json").exists()):
                return {"ok": True, "unchanged": True, "configuration_revision": entry["configuration_revision"]}
            if any(key.startswith(release.STORAGE_CONFIGURATION) for key in record["application_keys"]):
                backup.refuse_shared_access(host, registry, entry, selected, values)
            store.require_launch_slot(entry)
            request, owner, receipt = _prepare_request(host, registry, entry, "config-set", project, profile,
                                                     operation, before_request_write=staging.pop_all, configuration_intent=identifier)
    return operations.launch(host, request, owner) if owner else receipt


def configuration_candidate(host, registry, entry, state, request):
    import release
    from contracts import check_runtime_storage
    store, selection, previous, prior_launch = load(host, entry)
    # After an operation or a boot that did not complete there is no unit to keep: every one takes the new configuration.
    whole = not store.boot_closed() or held_running(host, entry, store, selection, previous) is not None
    record, values = runtime_config.read_configuration_revision(host, entry, request["configuration_intent"])
    manifest = state["current"]
    path = release.verified_release(host, entry, manifest, reviewed=True)
    declaration = release.runtime_declaration(prior_launch["declaration"])
    paths = runtime_config.unit_secret_paths(host, entry, previous.topology, paths=record["paths"], profile=previous.profile)
    affected = {name for name in previous.units if paths.get(name, {}) != prior_launch["secret_paths"].get(name.record_key, {})}
    if record["application_keys"] or whole:
        affected.update(previous.units)
    require(affected, "invalid_configuration", "Configuration intent has no changed effective inputs.")
    check_runtime_storage(registry, entry, values, lambda value: runtime_config._read_value_file(host, entry, value))
    inventory, paths = resolve(host, entry, manifest, declaration, path, prior_launch["artifact_roots"], request["operation_id"],
        private_paths=record["paths"], values=values, revision=record["revision"], previous=previous, affected=affected,
        profile=previous.profile.projection())
    launch = save_launch(host, entry, inventory, declaration, prior_launch["artifact_roots"], paths)
    affected = {name for name in inventory.units if inventory.specs[name] != previous.specs[name]
                or next(e.sha256 for e in inventory.resolution.environments if e.role == name.role) !=
                   next(e.sha256 for e in previous.resolution.environments if e.role == name.role)}
    if whole:
        affected = set(inventory.units)
    answers = start_check.feature(host, entry, path, inventory, launch, affected & set(services.enabled_units(host, previous.units)))
    env = runtime_config.effective_environment_path(host, entry, inventory.resolution, candidate=True)
    release.app(host, entry, path, "config:check", env_file=env)
    if record["application_keys"]:
        release.require_configuration_keys(host, entry, path, env, record["application_keys"])
    if any(key.startswith(release.STORAGE_CONFIGURATION) for key in record["application_keys"]):
        release.probe_storage(host, entry, path, env)
    redis_inventory = release.release_redis_inventory(host, entry, path, env_file=env)
    attempt = release.begin(host, entry, state, "config", manifest["version"], metadata={
        "operation_id": request["operation_id"], "configuration_revision": record["revision"],
        "configuration_sha256": record["sha256"], "previous_configuration_sha256": record["previous_sha256"]})
    attempt["redis_inventory"] = redis_inventory
    return inventory, launch, affected, attempt, answers


def prepare_release(host, entry, request, manifest, declaration, topology, profile_record):
    import release
    archive = Path(request["archive"])
    stage_root = operations.staging(host, entry, request["operation_id"])
    admission.protected_directory(host, stage_root, 0o700)
    staging = stage_root / "release"
    budget = artifacts.ExpansionBudget()

    def check_manifest(extracted):
        require(canonical_digest(extracted) == canonical_digest(manifest),
                "release_identity", "Extracted release differs from the inspected archive.")

    release.unpack_archive(host, archive, staging, entry, request["archive_sha256"],
                           expansion_budget=budget, manifest_check=check_manifest, reviewed=True)
    feature_maintenance.stopped_roles(topology)
    require(release.legacy_profile(profile_record.projection()) == release.legacy_profile(entry["profile"]),
            "release_identity", "Reviewed releases cannot change the instance host or infrastructure profile.")
    release.persist_declaration(host, entry, manifest, topology.projection(), profile_record.projection(), request["archive_sha256"])
    plan = packages.inspect(host, feature_network.package_topology(topology), profile_record)
    require(not plan["missing"], "capability_unavailable", "Activation cannot install newly required packages; prepare a replacement host with the required topology before deployment.")
    prepared = artifacts.verify_release_tree(declaration, staging, budget,
                 artifact_staging=stage_root / "artifacts", outer_charged=True)
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    history_path = store.durable / "artifact-history.json"
    history = tuple(artifacts.ArtifactReference(**item) for item in read_json(history_path)) if history_path.exists() else ()
    refs = artifacts.references(declaration)
    artifacts.validate_history(refs, history)
    admission.protected_directory(host, history_path.parent, 0o700)
    atomic_json(history_path, [asdict(ref) for ref in sorted(set(history) | set(refs))], mode=0o600)
    roots = {}
    for prepared_artifact in prepared:
        artifact = prepared_artifact.artifact
        abi = None
        if artifact.bundles:
            consumers = [role for role in topology.roles if isinstance(role, ExecutableRole) and
                         any(m.artifact == prepared_artifact.payload.artifact for _, m in role.common.artifact_mounts)]
            versions = {packages.executable_evidence(host, role.executable)["version"] for role in consumers
                        if isinstance(role.executable, PackageExecutable)}
            require(len(versions) == 1 and len(consumers) == sum(isinstance(r.executable, PackageExecutable) for r in consumers),
                    "capability_unavailable", "Service bundle ABI lacks matching package-version evidence; use a package executable with verified version evidence.")
            abi = next(iter(versions))
        tree = artifacts.publish(host, entry["name"], prepared_artifact, history=history, observed_service_abi=abi)
        reference = next(ref for ref in refs if ref.artifact == prepared_artifact.payload.artifact)
        for bundle_name, _ in artifact.bundles:
            artifacts.bundle_export(reference, artifact, tree, bundle_name, prepared_artifact.payload.members,
                                    observed_service_abi=abi, uid=os.geteuid())
        roots[prepared_artifact.payload.artifact] = (absolute(host, tree), prepared_artifact.payload.sha256)
    release_path = release.release_path(host, entry, manifest["version"])
    if release_path.exists():
        release.verified_release(host, entry, manifest, reviewed=True)
    else:
        os.rename(staging, release_path)
        fd = os.open(release_path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
    return release_path, roots


def previous_release(host, entry, state, version):
    """The rollback default of a new release: the one that the last successful operation left live."""
    current, previous = state["current"], state["previous"]
    if (current or {}).get("version") == version:
        return previous
    successful = next((item["release"] for item in reversed(state["history"]) if item["outcome"] == "succeeded"), None)
    if (successful is not None and successful == (previous or {}).get("version")
            or (current or {}).get("version") in unfinished_releases(host, entry)):
        current = previous  # The current release never completed an operation.
    return None if (current or {}).get("version") == version else current


def execute(host, request, *, pin=None):
    """Run inside the owned operation unit, after the SSH observer has handed off."""
    from upgrades import helper_bundle_retention_notice
    import release
    action = request["action"]
    check_operation(action)
    project, profile = request["project"], request["profile"]
    operations.verify_executor(host, request, pin)
    with host.lock("host"), host.lock(profile["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        require(is_feature(entry),
                "capability_unavailable", "Feature execution requires a feature instance.")
        state = host.load_state(entry)
        store = admission.AdmissionStore(host, profile["instance_id"])
        store.require_cleanup_clear(request["operation_id"])
        release.require_idle(state)
        operations.follow_state(store, state)
        inventory, attempt, names, review, answers, migrating, serving = None, None, None, None, {}, False, set()
        prior_status, prior_current, prior_previous = state["status"], state["current"], state["previous"]
        try:
            if action in ("down", "up"):
                inventory, launch, names = feature_maintenance.candidate(host, entry, state, request)
                attempt = release.begin(host, entry, state, "restart", inventory.deployment.release,
                    metadata={"operation_id": request["operation_id"], "maintenance_action": action})
                if not names:
                    # No held copies: HTTP and every continuing unit retain admission.
                    store = admission.AdmissionStore(host, profile["instance_id"])
                    maintenance_result = feature_maintenance.shared_change(host, entry, request)
                    held = feature_maintenance.active_holds(host, entry, inventory)
                    enabled = tuple(name for name in services.enabled_units(host, inventory.units) if name not in held)
                    if enabled:
                        release.settle_restarts(host, [inventory.units[name] for name in enabled])
                        require(services.wait_ready_set(host, inventory, enabled, time.monotonic() + release.READINESS_SECONDS),
                                "readiness_failed", "Maintenance changed but the running graph did not become ready.")
                    # No unit changed, so the instance keeps the status it had before this attempt.
                    state["status"] = prior_status
                    release.finish(host, entry, state, "succeeded")
                    store.record_operation(state["last_attempt"])
                    return {"ok": True, "maintenance": {"down": action == "down"},
                            **({"bypass_path": maintenance_result["bypass_path"]}
                               if "bypass_path" in maintenance_result else {})}
            elif action == "config-set":
                inventory, launch, names, attempt, answers = configuration_candidate(host, registry, entry, state, request)
            elif action not in ("activate", "rollback"):
                store, selected, previous, prior_launch = load(host, entry)
                inventory, launch = previous, None
                if request.get("role", "all") != "all" or request.get("copy") is not None:
                    names = named_selection(host, entry, previous, selected, action, request)
                if names is not None or action == "restart":
                    inventory, launch = renew(host, entry, state, previous, prior_launch, request["operation_id"], names=names)
                    # Binding consumers cannot be restarted outside the reviewed named scope.
                    require(names is None or changed_units(previous, inventory) <= names,
                            "service_dependents", "Include affected binding consumers; use plain restart/stop.")
                attempt = release.begin(host, entry, state, "restart" if action == "restart" else "stop", inventory.deployment.release,
                                        metadata={"operation_id": request["operation_id"], **({"role": request["role"],
                                                  **({"copy": request["copy"]} if request.get("copy") is not None else {})} if names is not None else {})})
            else:
                import feature_plan
                manifest, inventory, launch, configuration, review = feature_plan.reviewed(host, registry, entry, request, pin=pin)
                names = set(unit_selection_identities(inventory.profile.instance_id, review["unit_changes"]))
                request = {**request, "configuration_intent": configuration}
                release_path = release.release_path(host, entry, manifest["version"])
                env = runtime_config.effective_environment_path(host, entry, inventory.resolution, candidate=True)
                release.native_runtime(host, entry)
                release.protect_maps(host, entry, release_path)
                # As the standard deploy: after config:check, only when the release changes, before anything switches; rollback never probes.
                if (action == "activate" and not review["restoring"] and entry.get("storage_bindings")
                        and manifest["version"] != release.current_version(host, entry)):
                    release.probe_storage(host, entry, release_path, env)
                patterns = release.release_redis_inventory(host, entry, release_path, env_file=env)
                if "deployment_selection" not in entry and prior_current is None:
                    atomic_json(operations.directory(host, request["operation_id"]) / "initial-validation.json",
                                {"status": prior_status, "current": prior_current, "previous": prior_previous,
                                 "configuration_revision": entry["configuration_revision"]}, mode=0o600)
                attempt = release.begin(host, entry, state, "rollback" if review["restoring"] else "deploy", manifest["version"], metadata={"operation_id": request["operation_id"]})
            store = admission.AdmissionStore(host, profile["instance_id"])
            store.record_operation(attempt)
            if action == "activate" and not review["restoring"]:
                migrating = release.migration_status(host, entry, release_path, env_file=env)
                # Without a selection there is no earlier release, and so no data to protect.
                if migrating and "deployment_selection" in entry:
                    # The site stays open for the whole recovery point: a failure or an interruption here stops nothing.
                    active = load(host, entry)[2]
                    serving = units_in_state(host, active, "active", "activating")
                    release.phase(host, entry, state, "backup")
                    store.record_operation(attempt)
                    attempt["backup"] = release.backup_database(host, entry, state, attempt["operation_id"])
                    release.phase(host, entry, state, "validation")
            if action in ("activate", "rollback"):
                attempt["redis_inventory"] = patterns
                state["previous"] = previous_release(host, entry, state, manifest["version"])
                state["current"] = manifest
            maintenance_result = transition(host, registry, entry, inventory, state, attempt, stop_only=action == "stop", names=names,
                       configuration=request.get("configuration_intent"), launch=launch, review=review,
                       maintenance_request=request if action in ("down", "up") else None, migrating=migrating, serving=serving)
        except (DeployError, OSError) as error:
            if attempt is None:
                raise
            store = admission.AdmissionStore(host, profile["instance_id"])
            if not store.begun(request["operation_id"]):
                state.update(status=prior_status, current=prior_current, previous=prior_previous)
                release.finish(host, entry, state, "failed", "feature_validation_failed")
                store.record_operation(state["last_attempt"])
                ended = serving and serving - units_in_state(host, active, "active")
                if ended:
                    state["status"] = observed_status(host, entry)
                    host.save_state(entry, state)
                if isinstance(error, DeployError) and (ended or attempt["phase"] == "backup"):
                    detail = error.detail
                    if attempt["phase"] == "backup":
                        detail += " The recovery point before the migrations is not complete."
                    detail += " Nothing was stopped or switched."
                    if ended:
                        detail += (f" But {', '.join(sorted(unit_selection_names(ended)))} ended meanwhile, and no role can start "
                                   "during a deploy. Run ACTION=restart first.")
                    raise DeployError(error.code, detail + " Correct the cause and deploy again.") from None
                raise
            applied = attempt["action"] == "config" and attempt.get("configuration_applied") is True
            if applied:
                atomic_json(store.durable / "configuration-hold.json", {"operation_id": attempt["operation_id"],
                    "private_revision": entry["configuration_revision"], "running_roles": attempt["running_roles"]}, mode=0o600)
            maintenance_failed = action in ("down", "up")
            state["status"] = "failed" if applied or maintenance_failed else "unknown"
            release.finish(host, entry, state, "failed_applied" if applied else "failed" if maintenance_failed else "needs_reconciliation",
                           "release_unfinished" if applied and getattr(error, "code", None) == "release_unfinished" else
                           "configuration_readiness" if applied else "maintenance_readiness" if maintenance_failed else "feature_transition_pending")
            store.record_operation(state["last_attempt"])
            # Cleanup must still prove exit and closure before corrective configuration.
            raise
        return {"ok": True, "instance": entry["name"], "version": inventory.deployment.release,
                **({"maintenance": {"down": action == "down"},
                    **({"bypass_path": maintenance_result["bypass_path"]}
                       if "bypass_path" in maintenance_result else {})} if action in ("down", "up") else {}),
                "status": state["status"], "profile_update": entry["profile"],
                **start_check.report(answers),
                "retention": helper_bundle_retention_notice()}


def refuse_replayed_operation(host, entry, operation_id):
    """A retired outcome or foreign trail cannot authorize a new request."""
    import release
    trail = operations.directory(host, operation_id)
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    require(not (store.retiring_trails / operation_id).exists(), "operation_identity", "This operation is retiring; use a new operation UUID.")
    if trail.exists():
        require(store.trail_instance(entry, operation_id, trail) in (None, store.instance_id),
                "operation_identity", "This operation UUID belongs to another instance; use a new operation UUID.")
    if (trail / "result.json").exists() or (not (trail / "request.json").exists()
            and release.operation_record_exists(host, entry, operation_id)):
        request = trail / "request.json"
        result = trail / "result.json"
        require(request.is_file() and result.is_file(), "operation_identity",
                "This operation UUID has no intact request and result; use a new operation UUID.")
        saved = admission.read_owned(host, request, lambda v: v)
        receipt = admission.read_owned(host, result, lambda v: v)
        require(isinstance(saved, dict) and saved.get("operation_id") == operation_id and isinstance(receipt, dict)
                and (receipt.get("ok") is True or (isinstance(receipt.get("error"), dict)
                     and isinstance(receipt["error"].get("code"), str) and isinstance(receipt["error"].get("detail"), str))),
                "operation_identity", "Completed operation receipt is incomplete; use a new operation UUID.")
        owner_path = trail / "owner.json"
        if owner_path.exists():
            owner = admission.read_owned(host, owner_path, lambda v: v)
            require(owner.get("request_sha256") == canonical_digest(saved), "operation_identity",
                    "Completed operation request differs from its owner; use a new operation UUID.")
        complete_path = trail / "complete.json"
        if complete_path.exists():
            complete = admission.read_owned(host, complete_path, lambda v: v)
            require(complete.get("result_sha256") == canonical_digest(receipt), "operation_identity",
                    "Completed operation result differs from its receipt; use a new operation UUID.")



def request_operation(host, action, project, profile, *, operation_id=None, outer_operation_id=None, **arguments):
    from host import validate_history_inputs
    check_operation(action)
    operation_id = contract_uuid(operation_id or str(uuid.uuid4()))
    with host.lock("host"):
        registry, entry = host.require_identity(project, profile)
        validate_history_inputs(host, entry["name"], archive=arguments.get("archive"))
        pins = {operation_id}
        if outer_operation_id:
            pins.add(contract_uuid(outer_operation_id))
        compact_history(host, entry, pins)
        request, owner, receipt = _prepare_request(host, registry, entry, action, project, profile, operation_id, **arguments)
    if not owner:
        return receipt
    receipt = operations.launch(host, request, owner)
    if action == "activate" and receipt.get("ok") is True:
        # Only the caller annotates a fresh response. Replay returns the stored receipt.
        response = receipt
        try:
            from boot_admission import deploy_response
            response = deploy_response(host, profile["instance_id"], receipt)
        except Exception:
            pass
        try:
            import release
            retained = release.prune(host, entry, None, request=request, owner=owner, receipt=receipt)
            incomplete = "retention_incomplete" in retained.get("warnings", ())
            response = {**response, "release_retention": retained["release_retention"]}
        except Exception:
            incomplete = True
            response = {**response, "release_retention": dict(removed=0, remaining_removable=None, detached=0,
                                                                inventory_incomplete=True, reason="collector_error")}
        if incomplete and "retention_incomplete" not in response.get("warnings", ()):
            response = {**response, "warnings": [*response.get("warnings", ()), "retention_incomplete"]}
        try:
            warnings = _after_receipt(host, project, receipt["profile_update"])
        except Exception:
            warnings = []  # The report shows a missing backup and a deferred certificate check.
        if warnings:
            response = {**response, "warnings": [*response.get("warnings", ()), *warnings]}
        return response
    return receipt


def _after_receipt(host, project, profile):
    """Run the steps of an activation that can take long. An operation that ends without its
    receipt is cleaned up, which stops every service, also of a release that is already public."""
    import certificates
    import release
    with host.lock("host"), host.lock(profile["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        try:
            # It changes the registry a review is bound to.
            certificates.retry_deferred(host, registry, entry)
        except (DeployError, OSError):
            pass
        return release.backup.initial_backup(host, entry) or release.backup.archive_migrated_release(host, entry)


def require_admissible(host, entry, store, action, *, partial=False):
    """Refuse an operation that the state of the instance does not allow. This changes nothing."""
    store.require_cleanup_clear()
    if action not in ("activate", "rollback"):
        # A first deploy that failed early leaves a selection which was never registered or installed.
        require("deployment_selection" in entry, "no_release", "This feature instance has no active release. Deploy one first.")
        state = host.load_state(entry)
        # A configuration change can store what the next deploy needs, but it stops every role that still runs.
        require(action == "config-set" and state["status"] != "degraded"
                or (state["current"] or {}).get("version") not in unfinished_releases(host, entry), "release_unfinished",
                "The deploy of the current release ended before its migrations and seeding were complete, so it cannot run. "
                "Deploy it again, deploy a corrected release, or roll back.")
    if action not in ("activate", "rollback", "stop"):
        require(not any(item.get("public_admission") == dns.PublicAdmission.FAILED.value
                        for item in dns.load(host, entry)["operations"].values()),
                "dns_review_required", "Rejected or unfinished DNS admission requires a newly reviewed release or rollback before admission.")
    require(action not in ("restart", "down", "up") or not (store.durable / "configuration-hold.json").exists(),
            "configuration_held", "The published configuration is held; submit corrective config or a reviewed release transition.")
    # Maintenance changes the shared pause first, so it refuses before that.
    require(action not in ("down", "up") or store.maintainable(), "admission_pending",
            "The last release or restart of this instance did not complete, so maintenance cannot change. "
            "Run a plain ACTION=restart, a deploy or a rollback first.")
    # A change of some units keeps the others running, and proves them.
    require(not (partial or action in ("down", "up")) or not unstarted_units(host, entry, store, load(host, entry)[2]),
            "admission_pending", "No role of this instance is running, so one role or the maintenance state cannot change alone. "
            "Run a plain ACTION=restart, a deploy or a rollback first.")
    require(not partial or store.boot_closed(), "admission_pending",
            "The last boot did not prepare this instance, so one role cannot change alone. First run a deploy or a rollback, which keep "
            "what is stopped or paused, a plain ACTION=stop, after which ACTION=up starts nothing, or a plain ACTION=restart, which "
            "starts every role that no pause holds.")


def refusal(host, entry, store, action):
    """Return why the operation cannot run now, or None when it can, or when another one comes first."""
    try:
        require_admissible(host, entry, store, action)
    except DeployError as error:
        return error if error.code != "operation_cleanup_pending" else None


def _prepare_request(host, registry, entry, action, project, profile, operation_id, *, before_request_write=None, **arguments):
    """Publish the request and reserve its cleanup owner under the caller-held host lock."""
    directory = operations.directory(host, operation_id)
    request = {"schema": 1, "action": action, "operation_id": operation_id, "project": project, "profile": profile, **arguments}
    refuse_replayed_operation(host, entry, operation_id)
    path = directory / "request.json"
    if path.exists():
        previous_request = read_json(path)
        if (directory / "result.json").exists():
            import release
            require(release.legacy_profile(previous_request["profile"]) == release.legacy_profile(profile),
                    "operation_identity", "Operation profile identity changed.")
            request["profile"] = previous_request["profile"]
        require(previous_request == request, "operation_identity", "Operation UUID belongs to another request.")
        if (directory / "result.json").exists():
            admission.AdmissionStore(host, profile["instance_id"]).require_cleanup_clear()
            receipt = read_json(directory / "result.json")
            if "error" in receipt:
                raise DeployError(receipt["error"]["code"], receipt["error"]["detail"])
            return request, None, receipt
        raise DeployError("capability_unavailable", "This operation was submitted before and recorded no result, so its UUID cannot "
                          "run again. Inspect ACTION=status. When no operation is running, run ACTION=reconcile, then use a new operation UUID.")
    store = admission.AdmissionStore(host, profile["instance_id"])
    partial = (action in ("restart", "stop") and
               (arguments.get("role", "all") != "all" or arguments.get("copy") is not None))
    require_admissible(host, entry, store, action, partial=partial)
    if partial or action == "restart" or action in ("down", "up") and feature_maintenance.affected_units(host, entry, load(host, entry)[2]):
        store.require_launch_slot(entry)
    if action in ("activate", "rollback"):
        import release
        state = host.load_state(entry)
        release.require_idle(state)
        import feature_plan
        feature_plan.reviewed(host, registry, entry, request)
    owner = operations.prepare(host, registry, entry, request, before_request_write=before_request_write)
    return request, owner, None


def prepare_recovery(host, registry, entry, journal, snapshot, archive, checksum, tools_dir):
    from feature_recovery import prepare
    return prepare(host, registry, entry, journal, snapshot, archive, checksum, tools_dir)


def activate_recovery(host, registry, entry, journal):
    from feature_recovery import activate
    return activate(host, registry, entry, journal)


def recovery_ready(host, entry, journal):
    from feature_recovery import ready
    return ready(host, entry, journal)
