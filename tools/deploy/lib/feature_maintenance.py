"""Persistent per-copy holds; application pause and systemd enablement are distinct."""
import os
import uuid

import admission
from contracts import unit_selection_names, unit_selection_identities
from contracts import HOST_PATHS, DeployError, atomic_json, atomic_write, require
from topology import EndpointBinding


def marker_path(unit):
    leaf = unit.role + "-1" if unit.ordinal == 1 else unit.record_key
    return f"{HOST_PATHS['state']}/admission/{unit.instance_id}/maintenance/{leaf}.hold"


def stopped_roles(topology):
    if topology.schema == 1:
        return set()  # Legacy workers/schedulers retain their application pause contract.
    roles = {role.common.name: role for role in topology.roles}
    stopped = {name for name, role in roles.items() if role.common.maintenance == "stop"}
    require("http" not in stopped, "maintenance_graph",
            'Role http must remain running; declare maintenance: "continue" for http.')
    for name, role in roles.items():
        if name in stopped:
            continue
        for binding_name, binding in role.common.bindings:
            if isinstance(binding, EndpointBinding):
                require(binding.role not in stopped, "maintenance_graph",
                        f'Role {name} continues but endpoint binding {binding_name} targets stopped role {binding.role}; '
                        f'declare {binding.role} maintenance: "continue", or remove binding {binding_name} from {name}.')
        for provider in role.common.requires:
            require(provider not in stopped, "maintenance_graph",
                    f'Role {name} continues but requires stopped role {provider}; '
                    f'declare {provider} maintenance: "continue", or remove that requires prerequisite from {name}.')
    return stopped


def record(host, entry):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    path = store.durable / "maintenance.json"
    return admission.read_owned(host, path, lambda value: value) if path.exists() else None


def active_holds(host, entry, inventory):
    saved = record(host, entry)
    held = set(unit_selection_identities(inventory.profile.instance_id, saved["holds"])) if saved else set()
    held.update(unit_selection_identities(inventory.profile.instance_id,
                entry.get("deployment_selection", {}).get("maintenance_holds", ())))
    held.update(name for name, spec in inventory.specs.items()
                if admission.protected_path(host, host.paths.p(marker_path(spec.identity)), "file").exists())
    return held


def live(host, entry):
    import maintenance
    import release
    version = release.current_version(host, entry)
    return maintenance.status(host, entry, release.release_path(host, entry, version)) if version else None


def affected_units(host, entry, inventory):
    stopped = set(inventory.select(roles=tuple(stopped_roles(inventory.topology) & inventory.roles.keys())))
    saved = record(host, entry)
    if saved:
        stopped.update(set(unit_selection_identities(inventory.profile.instance_id, saved["holds"])) & inventory.units.keys())
    return stopped


def candidate(host, entry, state, request):
    import feature_lifecycle as lifecycle
    import services
    store, _, previous, launch = lifecycle.load(host, entry)
    affected = affected_units(host, entry, previous)
    if not affected:
        return previous, launch, affected
    if not store.boot_closed() or set(services.enabled_units(host, previous.units)) <= affected:
        affected = set(previous.units)  # No other unit can run, so there is none to keep.
    return *lifecycle.renew(host, entry, state, previous, launch, request["operation_id"], names=affected), affected


def selection(host, entry, inventory, enabled, running, action, *, allow_start=True, names=None):
    """Compute intent without changing shared pause, markers, or processes.

    An operation on some units, unless it is a pause or a resume, leaves the holds of the others as they are.
    These can still differ from what the application wants, and the next operation has to see that.
    """
    saved = record(host, entry)
    observed = live(host, entry)
    prior_holds = active_holds(host, entry, inventory)
    if action in ("down", "up"):
        down = action == "down"
    else:
        down = observed["down"] if observed is not None else bool(prior_holds)
    holds = set(inventory.select(roles=tuple(stopped_roles(inventory.topology) & inventory.roles.keys()))) if down else set()
    if names is not None and action not in ("down", "up"):
        applied, _ = admission.AdmissionStore(host, inventory.profile.instance_id)._selection()
        holds = holds & names | set(unit_selection_identities(inventory.profile.instance_id, applied.maintenance_holds)) & (
            inventory.units.keys() - names)
    if not allow_start or observed is None and action not in ("down", "up"):
        # Preserve even removed copies in the private journal until shared state
        # is observed. The selected graph carries only its declared holds.
        holds |= prior_holds
    prior_running = set(unit_selection_identities(inventory.profile.instance_id, saved["running"])) if saved and saved["holds"] else set(running)
    if down and saved and saved["holds"]:
        prior_running |= set(enabled) - set(unit_selection_identities(inventory.profile.instance_id, saved["enabled"]))
    if action == "up":
        # A deliberate disable always wins over the remembered pre-down selection.
        running = (set(running) | prior_running) & set(enabled) & inventory.units.keys()
    elif observed is not None or action == "down":
        running = set(running) | ((prior_holds - holds) & prior_running & set(enabled) & inventory.units.keys())
    running = set(running) - holds
    while any(not inventory.prerequisites({name}) <= running for name in running):
        running = {name for name in running if inventory.prerequisites({name}) <= running}
    if down:
        # An up application keeps no hold merely because the copy was not running; it stays stopped.
        holds |= (prior_holds & set(enabled) & inventory.units.keys()) - running
    value = {"operation_id": None, "holds": sorted(unit_selection_names(holds)), "enabled": sorted(unit_selection_names(enabled)),
             "running": sorted(unit_selection_names(prior_running | (set(running) if down else set()))),
             "restore_holds": sorted(unit_selection_names(prior_holds - holds))}
    return holds & inventory.units.keys(), running, value


def restore_failed_holds(host, inventory, previous, operation):
    """Independent cleanup retains released holds if startup never completed."""
    from dataclasses import replace
    import operations
    path = operations.directory(host, operation) / "maintenance-intent.json"
    if not path.exists():
        return
    intent = admission.read_owned(host, path, lambda value: value)
    released = set(unit_selection_identities(inventory.profile.instance_id, intent.get("restore_holds", ())))
    if not released:
        return
    holds = set(unit_selection_identities(inventory.profile.instance_id, intent["holds"])) | released
    publish_markers(host, previous, holds)
    publish_markers(host, inventory, holds)
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    atomic_json(store.durable / "maintenance.json", {**intent, "holds": sorted(unit_selection_names(holds))}, mode=0o600)
    selected, resolution = store._selection()
    selected = replace(selected, maintenance_holds=tuple(sorted(unit_selection_names(holds & inventory.units.keys()))))
    store._write(store.durable / "selection.json", selected)


def publish_markers(host, inventory, holds):
    for name, spec in inventory.specs.items():
        if name in holds:
            path = host.paths.p(marker_path(spec.identity))
            admission.protected_directory(host, path.parent, 0o700)
            atomic_write(path, "maintenance\n", mode=0o600)


def clear_markers(host, inventory, holds):
    # Called only inside the owner, after pending admission and proven closure.
    for name, spec in inventory.specs.items():
        path = admission.protected_path(host, host.paths.p(marker_path(spec.identity)), "file")
        if name not in holds and path.exists():
            path.unlink()
            fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)


def shared_change(host, entry, request):
    import maintenance
    import release
    action = request["action"]
    if request.get("maintenance_reconcile"):
        observed = live(host, entry)
        require(observed is not None and observed["down"] == (action == "down"),
                "maintenance_changed", "The shared maintenance record changed; retry reconciliation.")
        return observed
    path = release.release_path(host, entry, release.current_version(host, entry))
    return maintenance.run(host, entry, path, action, maintenance.arguments(action, request.get("maintenance", {})))


def maintainable(store):
    """Whether a down or up can run. After a failed operation a repair or a release comes first."""
    return not (store.durable / "configuration-hold.json").exists() and store.maintainable()


def required_action(host, entry, store, observed, *, allow_start=True):
    """Return the down or up with which the units follow the observed application, or None when they do."""
    import feature_lifecycle as lifecycle
    if observed is None:
        return None  # Unavailable shared state never clears a hold.
    if not allow_start and not observed["down"]:
        return None  # A drill/inspection/stop cannot restore workloads as a side effect.
    saved = record(host, entry)
    _, selected, inventory, _ = lifecycle.load(host, entry)
    if lifecycle.unstarted_units(host, entry, store, inventory):
        return None  # Nothing runs that a pause could hold; the next operation on the whole instance follows the application.
    expected = set(inventory.select(roles=tuple(stopped_roles(inventory.topology) & inventory.roles.keys()))) if observed["down"] else set()
    recorded, applied = (set(unit_selection_identities(inventory.profile.instance_id, names)) & inventory.units.keys()
                         for names in (saved["holds"] if saved else (), selected.maintenance_holds))
    if not allow_start:
        expected |= recorded
    # A pause records its holds before it stops anything. Only the selection shows that it went on.
    return None if recorded == expected == applied else "down" if observed["down"] else "up"


def reconcile(host, project, profile, *, allow_start=True, outer_operation_id=None):
    """Observe first; the owned executor rechecks before any marker or stop.

    Return the refusal when the instance cannot follow its application and nothing has changed.
    """
    import feature_lifecycle as lifecycle
    import operations
    with host.lock("host"), host.lock(profile["instance_id"]):
        _, entry = host.require_identity(project, profile)
        if "deployment_selection" not in entry:
            return None
        store = admission.AdmissionStore(host, profile["instance_id"])
        if not maintainable(store):
            return None  # The next operation on the whole instance recomputes the holds. `unfollowed` tells status about it.
        action = required_action(host, entry, store, live(host, entry), allow_start=allow_start)
    if action is None:
        return None
    operation = str(uuid.uuid4())
    try:
        lifecycle.request_operation(host, action, project, profile, operation_id=operation, outer_operation_id=outer_operation_id,
                                    maintenance_reconcile=True, **({"maintenance_no_start": True} if not allow_start else {}))
    except DeployError as error:
        # ACTION=reconcile comes first. A change refuses by itself then, and an observation still has to answer.
        if error.code == "operation_cleanup_pending":
            return None
        if (operations.directory(host, operation) / "maintenance-intent.json").exists():
            raise
        return error  # A repair or a deploy comes first, and these have to work.
    return None


def unfollowed(host, entry, observed, units, refusal):
    """Return why running units contradict the application, as status has just observed both, or None.

    After a failed operation `reconcile` returns no refusal, because the application can take long to answer then.
    This holds no lock and submits nothing: another command can have repaired the instance since the observation.
    """
    import feature_lifecycle as lifecycle
    if observed is None:
        return refusal
    action = "down" if observed["down"] else "up"
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    try:
        if refusal is None and (maintainable(store) or required_action(host, entry, store, observed) is None):
            return None
        held = affected_units(host, entry, lifecycle.load(host, entry)[2])
        reason = refusal or lifecycle.refusal(host, entry, store, action)
    except (DeployError, OSError):
        return refusal  # A failed operation can leave nothing to compare.
    # What systemd did not answer can be the contradiction, so it does not hide one.
    running = {name for name, unit in units.items() if unit["ActiveState"] in ("active", "activating")}
    possible = running | {name for name, unit in units.items() if unit["ActiveState"] == "unknown"}
    if action == "down":
        contradicts = possible & held
    else:
        contradicts = possible and any(units[name].get("enabled") is not False for name in units.keys() & held - running)
    return reason if contradicts else None
