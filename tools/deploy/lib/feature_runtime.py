"""Pinned feature-unit phases. Only runtime-v1 calls this installed module."""
import atexit
import os
from pathlib import Path
import pwd
import sys
import time

import admission
from contracts import (Deployment, DeployError, HelperInvocation, RuntimeResolution, canonical_digest,
                       check_path, digest, record_document, require, valid_error_code)
from host import Host
import role_accounts
import runtime_config
import services
from topology import ExecutableRole, has_own_account, parse_profile, parse_topology


def selected(host, pin, launch, *, require_selection=True):
    invocation = HelperInvocation.parse(pin)
    deployment = Deployment.parse(launch["deployment"])
    resolution = RuntimeResolution.parse(launch["resolution"])
    topology = parse_topology(launch["topology"])
    profile = parse_profile(launch["profile"], topology)
    registry = host.read_registry()
    entry = registry["instances"][invocation.unit.instance_id]
    inventory = services.UnitInventory(entry["name"], topology, profile, deployment, resolution)
    spec = inventory.specs[invocation.unit]
    selected_profile = entry["profile"] == profile.projection()
    if not selected_profile and require_selection:
        store = admission.AdmissionStore(host, invocation.unit.instance_id)
        _, current = store._selection()
        selected_profile = store.retained_origin(invocation, current) is not None
    require(canonical_digest(record_document(spec)) == invocation.unit_spec_sha256 and
            resolution.id == invocation.resolution_id and (selected_profile or not require_selection),
            "feature_runtime_selection", "Pinned unit differs from its immutable launch record.")
    return invocation, entry, inventory, spec


def run(action, pin, launch):
    try:
        return _run(action, pin, launch)
    except DeployError as error:
        code = error.code if valid_error_code(error.code) else "invalid_error_code"
        phase = action if action in ("admit", "prepare", "dispatch", "running", "cleanup", "boot", "open") else "unknown"
        sys.stderr.write(f"feature_runtime_refused: {phase}: {code}\n")
        if phase in ("boot", "open"):
            _record_refusal(phase, pin, code)
        return 1
    except Exception:
        if action in ("boot", "open"):
            # runtime-v1 owns the generic stderr line and exit status.
            try:
                atexit.register(_record_refusal, action, pin, "feature_runtime_failed")
            except Exception:
                pass
        raise


def _record_refusal(action, pin, code):
    try:
        sys.stderr.flush()
        if os.geteuid() == 0:
            from boot_admission import record_failure
            record_failure(Host(), action, pin["unit"]["instance_id"], pin["boot_id"], code)
    except Exception:
        pass


def _dispatch(host, invocation):
    """Start the program from the record that root prepared for this start. A separate account can read no other one."""
    path = host.paths.p(services.runtime_base(invocation.unit, invocation.resolution_id)) / "invocations" / invocation.process.invocation_id
    prepared = admission.read_owned(host, path / "dispatch.json", lambda value: value)
    require(prepared["invocation"] == record_document(invocation),
            "feature_runtime_preparation", "Workload has no matching prepared invocation.")
    _in_unit(host, prepared["unit"])
    require(os.geteuid() != 0 and pwd.getpwuid(os.geteuid()).pw_name == prepared["account"],
            "feature_runtime_account", "Workload dispatch requires the account of its role.")
    executable = prepared["argv"][0]
    require(digest(check_path(host.paths.p(executable), "file")) == prepared["executable_sha256"],
            "service_executable", "Selected executable fingerprint has drifted.")
    os.chdir(prepared["directory"])
    os.execve(executable, prepared["argv"], prepared["environment"])


def _in_unit(host, unit):
    groups = host.paths.p("/proc/self/cgroup").read_text().splitlines()
    require(any(line.split(":", 2)[-1].endswith("/" + unit) for line in groups),
            "feature_runtime_identity", "Runtime helper is outside the declared systemd unit.")


def _launch_record(host, pin, launch):
    """runtime-v1 gives a role with a separate account its descriptor. What root does needs the launch record itself."""
    if "topology" in launch:
        return launch
    invocation = HelperInvocation.parse(pin)
    entry = host.read_registry()["instances"][invocation.unit.instance_id]
    return admission.read_owned(host, host.paths.opt(entry["name"]) / "runtime" / invocation.resolution_id / "launch.json", lambda value: value)


def _run(action, pin, launch):
    host = Host()
    if action == "dispatch":
        return _dispatch(host, HelperInvocation.parse(pin))
    try:
        launch = _launch_record(host, pin, launch)
        invocation, entry, inventory, spec = selected(host, pin, launch, require_selection=action != "cleanup")
        boot_unit, opener = services.admission_units(spec.identity.instance_id)
        _in_unit(host, {"boot": boot_unit, "open": opener}.get(action, inventory.units[spec.identity]))
    except (OSError, ValueError, KeyError, IndexError, TypeError) as error:
        if action != "boot":
            raise
        raise DeployError("boot_observation_unavailable", "Cannot verify the coordinator invocation.") from error
    if action == "boot":
        from feature_lifecycle import boot
        require(os.geteuid() == 0 and invocation.process.pid == os.getpid()
                and invocation.process.invocation_id == os.environ.get("INVOCATION_ID"),
                "feature_runtime_identity", "Boot requires its own root coordinator invocation.")
        boot(host, invocation)
        return 0
    role = inventory.roles[spec.identity.role]
    paths = services.ServicePaths.for_unit(spec.identity, invocation.resolution_id, role)
    view = host.paths.p(paths.base) / "invocations" / invocation.process.invocation_id
    dispatch = view / "dispatch.json"
    require(os.geteuid() == 0, "root_required", "Owned runtime preparation requires root.")
    if action == "cleanup":
        # Preview deliberately retains invocation evidence and all referenced bundles.
        return 0
    if action == "open":
        from feature_lifecycle import open_boot, load
        store, _, current, _ = load(host, entry)
        require(current.specs[spec.identity] == spec and
                (invocation.resolution_id == current.resolution.id or
                 store.retained_origin(invocation, current.resolution) is not None),
                "feature_runtime_selection", "Coordinator generation differs from the selected role origin.")
        open_boot(host, entry, current)
        return 0
    import recovery_rehearsal
    import network_confinement
    if recovery_rehearsal.active(entry) and isinstance(role, ExecutableRole):
        require(role.recovery_rehearsal_safe, "recovery_dependency",
                f"Unsafe role {spec.identity.role} cannot run in a recovery rehearsal.")
    if role.common.confinement == "loopback" or (recovery_rehearsal.active(entry) and isinstance(role, ExecutableRole)):
        network_confinement.isolation(host, inventory, spec.identity)
    store = admission.AdmissionStore(host, spec.identity.instance_id)
    selection, current_resolution = store._selection()
    permit_id = None
    if selection.admission.disposition.value == "pending" and store.retained_invocation(invocation, current_resolution) is None:
        permit_path = admission.protected_path(host, store.runtime / "active-permit", "file")
        require(permit_path.exists(), "admission_denied", "Pending starts require an explicit validation allowance.")
        permit_id = permit_path.read_text()
    if action == "admit":
        store.admit(invocation, permit_id=permit_id)
        return 0
    if action == "running":
        from contracts import ProcessIdentity
        from release import service, _matches_executable
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            observed = service(host, inventory.units[spec.identity], timeout=min(5, deadline - time.monotonic()))
            if (observed["ActiveState"] in ("active", "activating") and
                    _matches_executable({**observed, "ActiveState": "active"}, host.paths.p(spec.executable))):
                process = ProcessIdentity(int(observed["MainPID"]), int(observed["process"]["start"]),
                                          invocation.process.invocation_id)
                # execve switches /proc/<pid>/exe before it builds the new stack, so the
                # environment (and INVOCATION_ID) can briefly read as empty. Prove identity
                # by the deadline instead of failing on that transient observation.
                if admission.executor_alive(host, process):
                    store.bind_workload(invocation, process, permit_id=permit_id)
                    return 0
            time.sleep(.05)
        require(False, "feature_runtime_identity", "Selected workload did not prove its systemd invocation identity.")
    require(action == "prepare", "feature_runtime_action", "Unsupported runtime action.")
    roots = {key: tuple(value) for key, value in launch["artifact_roots"].items()}
    from contracts import ReleaseDeclaration
    from release import runtime_declaration
    declaration = runtime_declaration(launch["declaration"])
    views = services.bundle_views(role, paths, topology=inventory.topology,
                                  architecture=inventory.profile.architecture, artifact_roots=roots, payloads=declaration.artifacts)
    release = host.paths.opt(entry["name"]) / "releases" / inventory.deployment.release
    for binding in spec.bindings.copies:
        for copy in binding.copies:
            if copy.secret_file:
                runtime_config._read_value_file(host, entry, copy.secret_file)
    if isinstance(role, ExecutableRole):
        for path in launch["secret_paths"].get(spec.identity.record_key, {}).values():
            runtime_config._read_value_file(host, entry, path)
        uid, gid = role_accounts.ids(host, entry, spec.identity, role)
        runtime_config.prepare_service(host, store, invocation, role, spec, release, declaration.inventory,
                                       views=views, secret_paths=launch["secret_paths"].get(spec.identity.record_key, {}),
                                       uid=uid, gid=gid, permit_id=permit_id, entry=entry)
    with store.preparation(invocation, permit_id=permit_id):
        import shared_directories
        shared_directories.verify(host, inventory.topology, spec.identity.instance_id, spec.identity.role,
                                  entry["allocations"]["uid"], entry["allocations"]["gid"])
        import unix_sockets
        unix_sockets.prepare(host, role, spec.identity, entry["allocations"]["uid"], entry["allocations"]["gid"],
                             remove_stale=not dispatch.exists())
        runtime_config.effective_environment_path(host, entry, inventory.resolution, spec.identity.role)
        admission.protected_directory(host, view)
        require(digest(check_path(host.paths.p(spec.executable), "file")) == spec.executable_sha256,
                "service_executable", "Selected executable fingerprint has drifted.")
        environment = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
                       "INVOCATION_ID": invocation.process.invocation_id,
                       "WEB__PUBLIC_DIR": str(release / "public"),
                       "FOUNDRY_DEPLOY_RUNTIME_FILE": launch["descriptors"][spec.identity.record_key]}
        from rehearsal_storage import environment as rehearsal_environment
        environment.update(rehearsal_environment(entry))
        if isinstance(role, ExecutableRole):
            secrets = launch["secret_paths"].get(spec.identity.record_key, {})
            for key, value in role.environment:
                require(key not in environment and not key.startswith("FOUNDRY_"),
                        "service_environment", "Custom environment cannot override framework runtime identity.")
                environment[key] = services.resolve_argument(value, role, spec, inventory.resolution, paths, views, secrets)
            environment.update({key: services.secret_file(role, paths, secrets, key) for key, _ in role.secret_files})
            environment.update(services.config_environment(role, paths))
        elif "GOMEMLIMIT" in os.environ:
            # The unit of the HTTP role sets it, and the workload sees only this closed environment.
            environment["GOMEMLIMIT"] = os.environ["GOMEMLIMIT"]
        from contracts import atomic_json
        atomic_json(dispatch, {"invocation": record_document(invocation), "unit": inventory.units[spec.identity],
                               "account": role_accounts.account_name(entry["name"], spec.identity, role),
                               "directory": paths.state + "/data" if has_own_account(role) else entry["allocations"]["paths"]["data"],
                               "argv": [spec.executable, *spec.arguments], "executable_sha256": spec.executable_sha256,
                               "environment": environment}, mode=0o644)
    return 0
