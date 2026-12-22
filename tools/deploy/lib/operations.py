"""Pinned operation execution and independent systemd ExecStopPost cleanup."""
import os
from pathlib import Path
import re

import admission
from contracts import (AdmissionDisposition, Deployment, DeployError, HostTransition, RuntimeResolution,
                       atomic_json, canonical_digest, contract_uuid, record_document, require)
from host import Host
import services
import operation_lock
from topology import parse_profile, parse_topology


def root(host):
    """Host-wide: every feature instance of the host keeps its operation trails here."""
    from host import operation_trails
    return operation_trails(host)


def directory(host, operation):
    return root(host) / contract_uuid(operation)


def staging(host, entry, operation):
    # Same filesystem as releases for atomic publication; never in release inventory.
    from host import HistoryPaths
    return HistoryPaths(host, entry["name"]).staging / contract_uuid(operation)


def check_runtime(host, tools_dir):
    destination = host.paths.p(services.RUNTIME_ENTRY)
    source = Path(tools_dir) / "server/runtime_v1.py"
    admission.protected_path(host, destination, "file")
    if destination.exists():
        require(destination.read_bytes() == source.read_bytes(),
                "runtime_mismatch", "Installed runtime-v1 differs from the selected tool bundle.")
    return destination, source.read_bytes()


def install_runtime(host, tools_dir):
    destination, content = check_runtime(host, tools_dir)
    host.owned_write(destination, content, mode=0o755)


def command(action, operation, bundle):
    return ["/usr/bin/python3", "-I", services.RUNTIME_ENTRY, action, operation, bundle]


def prepare(host, registry, entry, request, *, before_request_write=None):
    import upgrades
    bundle = host.paths.p(registry["tools"]["active_path"])
    upgrades._installed(host, registry["tools"])
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    store.require_owner_slot(request["operation_id"])
    store.require_journal_slot(request["operation_id"])
    install_runtime(host, bundle)
    root = directory(host, request["operation_id"])
    admission.protected_directory(host, root, 0o700)
    owner = {"schema": 1, "operation_id": request["operation_id"], "instance_id": entry["profile"]["instance_id"],
             "bundle_sha256": registry["tools"]["bundle_sha256"], "request_sha256": canonical_digest(request)}
    atomic_json(root / "owner.json", owner, mode=0o600)
    if before_request_write is not None:
        before_request_write()
    atomic_json(root / "request.json", request, mode=0o600)
    store.cleanup_status(owner["operation_id"], "0" * 32, "reserved")
    return owner


def verify_executor(host, request, pin):
    require(isinstance(pin, dict) and pin["operation_id"] == request["operation_id"] and
            pin["instance_id"] == request["profile"]["instance_id"] and
            pin["request_sha256"] == canonical_digest(request) and pin["boot_id"] == admission.boot_id(host) and
            pin["invocation_id"] == os.environ.get("INVOCATION_ID"),
            "capability_unavailable", "Feature activation requires its invocation-pinned independent cleanup owner.")
    unit = "foundry-operation-" + request["operation_id"] + ".service"
    observed = host.run(["systemctl", "show", unit, "--property=ExecStart,ExecStopPost,Type,KillMode,Restart,Transient,DropInPaths", "--no-pager"])
    values = dict(line.split("=", 1) for line in observed.stdout.splitlines() if "=" in line)
    for directive, action in (("ExecStart", "operation"), ("ExecStopPost", "operation-cleanup")):
        argv = re.findall(r"argv\[\]=(.*?) ;", values.get(directive, ""))
        require(argv == [" ".join(command(action, pin["operation_id"], pin["bundle_sha256"]))],
                "capability_unavailable", "The loaded operation unit lacks its exact pinned cleanup owner.")
    require(all(values.get(k) == v for k, v in {"Type": "exec", "KillMode": "control-group", "Restart": "no",
            "Transient": "yes", "DropInPaths": ""}.items()), "operation_owner", "Operation unit policy differs from its installed owner.")


def bind_transition(host, entry, inventory, transition):
    value = {"schema": 1, "transition": record_document(transition), "deployment": record_document(inventory.deployment),
             "resolution": record_document(inventory.resolution), "topology": inventory.topology.projection(),
             "profile": inventory.profile.projection()}
    path = directory(host, transition.operation_id) / "transition.json"
    admission.protected_directory(host, path.parent, 0o700)
    if path.exists():
        require(admission.read_owned(host, path, lambda v: v) == value,
                "operation_owner", "Immutable cleanup scope differs from this transition.")
    else:
        atomic_json(path, value, mode=0o600)


def completion(host, entry, pin):
    """Require all durable completion owners, not just a success return value."""
    import feature_lifecycle
    root = directory(host, pin["operation_id"])
    if not (root / "complete.json").exists():
        return False
    receipt = admission.read_owned(host, root / "complete.json", lambda v: v)
    result = admission.read_owned(host, root / "result.json", lambda v: v)
    store, selected, _, _ = feature_lifecycle.load(host, entry)
    state = host.load_state(entry)
    attempt = state.get("last_attempt") or {}
    no_graph_change = (attempt.get("maintenance_action") in ("down", "up")
                       and not (root / "transition.json").exists())
    return (receipt == {"schema": 1, "operation_id": pin["operation_id"], "invocation_id": pin["invocation_id"],
                        "result_sha256": canonical_digest(result)} and result.get("ok") is True and
            selected.admission.disposition is AdmissionDisposition.COMMITTED and
            (selected.admission.operation_id == pin["operation_id"] or no_graph_change) and
            entry.get("deployment_selection") == record_document(selected) and
            attempt.get("operation_id") == pin["operation_id"] and attempt.get("outcome") == "succeeded" and
            store._operations()[pin["operation_id"]]["outcome"] == "succeeded")


def clean_staging(host, entry, operation):
    admission.remove_tree(admission.protected_path(host, staging(host, entry, operation), "directory"))


def cleanup_reconciled(attempt):
    return (attempt.get("outcome") == "failed"
            and attempt.get("error") == "operation_cleanup_reconciled")


def follow_state(store, state):
    """Give the journal each result that only the instance state has: a crash can come between the two writes.

    A record without a result refuses every later operation, a deploy only after it stopped the instance.
    """
    if not (store.durable / "operations").exists():
        return
    ended = {attempt["operation_id"]: attempt for attempt in state["history"] if attempt.get("operation_id")}
    for operation, record in store._operations().items():
        if (record["outcome"] not in admission.TERMINAL_OUTCOMES
                and ended.get(operation, record)["outcome"] in admission.TERMINAL_OUTCOMES):
            store.record_operation(ended[operation])


def follow_selection(host, registry, entry, store, operation):
    """A registry entry that already names this operation follows its selection: a crash can come between the two writes."""
    registered, selected = entry.get("deployment_selection"), record_document(store._selection()[0])
    if registered and registered["admission"]["operation_id"] == operation and registered != selected:
        entry["deployment_selection"] = selected
        host.journal(registry, entry)


def settle(host, registry, entry, request, invocation, *, strict=False):
    """Stop and close what an ended operation left behind, and record its cleanup owner.

    Returns "complete" when the operation needs nothing more, "closed" when its closure is proven but its result
    is not, and "pending" when closure could not be proven. With strict=True that last case raises its cause.
    """
    import dns
    import feature_lifecycle
    import feature_maintenance
    import feature_network
    import release
    operation = contract_uuid(request["operation_id"])
    root = directory(host, operation)
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    try:
        complete = completion(host, entry, {"operation_id": operation, "invocation_id": invocation})
    except (DeployError, OSError, KeyError):
        complete = False
    if complete:
        clean_staging(host, entry, operation)
        store.cleanup_status(operation, invocation, "complete")
        return "complete"
    # This survives another cleanup crash and denies validation as well as
    # ordinary starts, even if the executor had just committed admission.
    store.cleanup_status(operation, invocation, "pending")
    state = host.load_state(entry)
    attempt = state.get("last_attempt") or {}
    own = attempt.get("operation_id") == operation
    begun = store.begun(operation)
    if own and attempt["outcome"] in admission.TERMINAL_OUTCOMES:
        store.record_operation(attempt)  # The executor can have died between the state and the journal.
    if not begun and (not own or attempt.get("outcome") == "failed"):
        store.cleanup_status(operation, invocation, "complete")
        return "complete"
    # These two end by themselves once closure is proven: a corrective configuration or another down/up follows.
    applied = own and (attempt.get("outcome") == "failed_applied" or
                       attempt.get("outcome") == "failed" and attempt.get("maintenance_action") in ("down", "up"))
    if own and not applied and not cleanup_reconciled(attempt):
        state["status"] = "unknown"
        release.finish(host, entry, state, "needs_reconciliation", "operation_cleanup_pending")
        store.record_operation(state["last_attempt"])
    if not begun:
        # Admission never moved, so nothing was stopped or published. Reconciliation only corrects the records.
        store.cleanup_status(operation, invocation, "closed")
        return "closed"
    value = admission.read_owned(host, root / "transition.json", lambda v: v)
    transition = HostTransition.parse(value["transition"])
    topology = parse_topology(value["topology"])
    inventory = services.UnitInventory(entry["name"], topology, parse_profile(value["profile"], topology),
                                       Deployment.parse(value["deployment"]), RuntimeResolution.parse(value["resolution"]))
    affected = set(transition.affected_units)
    require(transition.operation_id == operation and transition.instance_id == store.instance_id and
            transition.candidate_resolution_id == inventory.resolution.id and
            all(unit.instance_id == store.instance_id for unit in transition.affected_units),
            "operation_cleanup", "Cleanup workload scope differs from its pinned transition.")
    store.reopen(operation, inventory.resolution)
    old = (inventory if transition.old_resolution_id == inventory.resolution.id
           else feature_lifecycle.load_resolution(host, entry, transition.old_resolution_id)[0])
    feature_maintenance.restore_failed_holds(host, inventory, old, operation)
    follow_selection(host, registry, entry, store, operation)
    units = {**old.units, **inventory.units}
    require(affected <= units.keys(), "operation_cleanup", "Unknown affected cleanup unit.")
    causes = []
    try:
        feature_network.withdraw(host, entry, transition, inventory.resolution, units, cleanup=True)
    except Exception:
        pass  # Still stop every workload; only the final close can prove closure.
    order = tuple(dict.fromkeys((*inventory.stop_order(affected & inventory.units.keys()),
                                *old.stop_order(affected & old.units.keys()))))
    for name in order:
        try:
            feature_lifecycle.stop_units(host, inventory if name in inventory.units else old, (name,))
        except Exception as error:
            causes.append(error)
    try:
        evidence = feature_network.close(host, entry, transition, inventory.resolution, units, cleanup=True)
        atomic_json(root / "cleanup-closure.json", record_document(evidence), mode=0o600)
    except Exception as error:
        causes.append(error)
    if causes:
        if strict:
            raise causes[0]
        return "pending"
    store.record_boot_closure(evidence)
    ended = applied
    if applied and attempt["phase"] != "health":
        # The next command starts from this selection, so its registry entry and its unit files belong in place.
        # A corrective command publishes its own, so a step that fails again must not hold it back.
        try:
            feature_lifecycle.complete_transition(host, registry, entry, state, request, old, affected, evidence)
        except (DeployError, OSError):
            if strict:
                raise
        host.save_state(entry, state)
    if (own and request["action"] in ("activate", "rollback") and dns.rejected_operation(host, entry, operation)):
        state["status"] = "failed"
        release.finish(host, entry, state, "failed", "dns_provider_rejected")
        store.record_operation(state["last_attempt"])
        entry["deployment_selection"] = record_document(store._selection()[0])
        host.journal(registry, entry)
        ended = True
    initial = root / "initial-validation.json"
    if (initial.exists() and not (root / "validated.json").exists()
            and "deployment_selection" not in entry and release.current_version(host, entry) is None):
        before = admission.read_owned(host, initial, lambda v: v)
        require(before["current"] is None and before["configuration_revision"] == entry["configuration_revision"],
                "operation_cleanup", "Initial validation changed persistent configuration.")
        state.update({key: before[key] for key in ("status", "current", "previous")})
        release.finish(host, entry, state, "failed", "feature_validation_failed")
        store.record_operation(state["last_attempt"])
        ended = True
    # Closed workloads do not reconcile an interrupted deploy. An explicit
    # reconcile completes what it had not published, without starting it.
    store.cleanup_status(operation, invocation, "complete" if ended else "closed")
    return "complete" if ended else "closed"


def cleanup(host, request, pin):
    import release
    with operation_lock.acquire(host, request, cleanup=True), host.lock(pin["instance_id"]):
        registry = host.read_registry()
        entry = registry["instances"][pin["instance_id"]]
        require(release.legacy_profile(entry["profile"]) == release.legacy_profile(request["profile"]),
                "operation_identity", "Operation infrastructure identity changed.")
        registry, entry = host.require_identity(request["project"], entry["profile"])
        return 1 if settle(host, registry, entry, request, pin["invocation_id"]) == "pending" else 0


def reconcile(host, registry, entry):
    """Release one operation that ended without proving its result, under host and instance locks.

    It proves that the operation ended and that its units are stopped and closed, then publishes what the
    operation had not published yet. It starts nothing and never changes application data. Every step can be
    repeated: the last write releases the instance.
    """
    import feature_lifecycle
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    state = host.load_state(entry)
    follow_state(store, state)
    unresolved = store.unresolved_cleanup()
    require(len(unresolved) <= 1, "operation_cleanup_pending", "More than one operation is unresolved. Have the administrator inspect "
            "ACTION=status and ACTION=report.")
    if not unresolved:
        attempt = state.get("last_attempt") or {}
        require(cleanup_reconciled(attempt), "operation_reconcile_unavailable",
                "No operation of this instance waits for ACTION=reconcile. Inspect ACTION=status.")
        return _reconcile_closed(host, registry, entry, store, state, contract_uuid(attempt.get("operation_id")), None)
    operation = unresolved[0]["operation_id"]
    request = admission.read_owned(host, directory(host, operation) / "request.json", lambda v: v)
    require(request["action"] != "recover-activate", "operation_reconcile_unavailable",
            "ACTION=reconcile does not release a host recovery. Inspect ACTION=status and ACTION=report.")
    # Include the independent cleanup process and queued jobs, not just MainPIDs.
    services.stopped_unit(host, "foundry-operation-" + operation + ".service")
    outcome = unresolved[0]["status"]
    if outcome != "closed":
        outcome = settle(host, registry, entry, request, unresolved[0]["invocation_id"], strict=True)
        state = host.load_state(entry)
    if outcome == "complete" or not store.begun(operation):
        return _reconcile_unchanged(host, entry, store, state, operation, unresolved[0]["invocation_id"])
    return _reconcile_closed(host, registry, entry, store, state, operation, request)


def _reconcile_unchanged(host, entry, store, state, operation, invocation):
    """The operation ended by itself, or before it stopped or published anything: only the records need correction."""
    import feature_lifecycle
    import release
    from contracts import read_json
    live = release.current_version(host, entry)
    if (state["current"] or {}).get("version") != live:
        if (state["previous"] or {}).get("version") == live:
            state.update(current=state["previous"], previous=None)
        else:
            state["current"] = read_json(release.release_path(host, entry, live) / "manifest.json")
    state["status"] = feature_lifecycle.observed_status(host, entry)
    attempt = state.get("last_attempt") or {}
    if attempt.get("operation_id") == operation and attempt["outcome"] == "needs_reconciliation":
        release.finish(host, entry, state, "failed", "feature_validation_failed")
        store.record_operation(state["last_attempt"])
    else:
        host.save_state(entry, state)
    store.cleanup_status(operation, invocation, "complete")
    return {"ok": True, "status": state["status"], "cleanup_reconciled": True, "unchanged": False,
            "release_unfinished": live in feature_lifecycle.unfinished_releases(host, entry),
            "operation_id": operation, "version": live, "profile_update": entry["profile"]}


def _reconcile_closed(host, registry, entry, store, state, operation, request):
    """Prove one closed operation again, complete its publication and record how it ended."""
    import dns
    import feature_lifecycle
    import feature_network
    import release
    from contracts import ClosureEvidence, ClosureStage, UnitIdentity, unit_selection_identities
    attempt = state.get("last_attempt") or {}
    recovered = cleanup_reconciled(attempt)
    root = directory(host, operation)
    value = admission.read_owned(host, root / "transition.json", lambda v: v)
    # The cleanup of older tools left an operation that failed after its commit committed.
    store.reopen(operation, RuntimeResolution.parse(value["resolution"]))
    follow_selection(host, registry, entry, store, operation)
    _, selected, inventory, _ = feature_lifecycle.load(host, entry)
    owner = store.cleanup_records().get(operation)
    attempts = store._operations()
    recorded = attempts.get(operation, {})
    require(owner is not None and (owner["status"] == "closed" or recovered and owner["status"] == "complete")
            and (recovered or attempt.get("outcome") == "needs_reconciliation" and attempt.get("error") == "operation_cleanup_pending")
            and all(recorded.get(key) == attempt.get(key) for key in
                    ("id", "operation_id", "action", "release", "phase", "running_roles", "maintenance_action", "recovery_mode"))
            and (cleanup_reconciled(recorded) or (recorded.get("outcome"), recorded.get("error")) ==
                 ("needs_reconciliation", "operation_cleanup_pending"))
            and "recovery_mode" not in attempt
            and all(value["outcome"] in admission.TERMINAL_OUTCOMES for key, value in attempts.items() if key != operation),
            "operation_cleanup_evidence", "Operation journals do not identify one closed operation.")
    managed = dns.load(host, entry)
    for previous, item in managed["operations"].items():
        # Reads the provider only: a write whose acknowledgment was lost can be visible by now.
        if "pending" in item["results"].values():
            dns.reconcile(host, entry, managed, previous)
    require(not any({"pending", "conflict"}.intersection(item["results"].values()) for item in managed["operations"].values()),
            "dns_reconciliation", "Resolve uncertain DNS writes before cleanup reconciliation.")
    transition = HostTransition.parse(value["transition"])
    evidence = admission.read_owned(host, root / "cleanup-closure.json", ClosureEvidence.parse)
    old = feature_lifecycle.load_resolution(host, entry, transition.old_resolution_id)[0]
    units = {**old.units, **inventory.units}
    # A named operation, or a release that only changes copies, leaves the other units running.
    affected = set(transition.affected_units)
    status = "degraded" if units.keys() - affected else "stopped"
    registered = entry.get("deployment_selection")
    live = release.current_version(host, entry)
    # Everything is published before the start phase. An operation that ended earlier, or a reconciliation
    # that was interrupted, can still have the registry, the live link and the configuration of the old release.
    published = attempt["phase"] == "health" or owner["status"] == "complete"
    first = transition.old_resolution_id == inventory.resolution.id
    require(selected.admission.disposition is AdmissionDisposition.PENDING
            and selected.admission.operation_id == operation
            and transition.operation_id == operation and transition.instance_id == store.instance_id
            and transition.candidate_resolution_id == inventory.resolution.id
            and value["deployment"] == record_document(inventory.deployment)
            and value["resolution"] == record_document(inventory.resolution)
            and value["topology"] == inventory.topology.projection() and value["profile"] == inventory.profile.projection()
            and affected and affected <= units.keys()
            and evidence.stage is ClosureStage.APPLICATION_CLOSED and evidence.operation_id == operation
            and evidence.old_resolution_id == transition.old_resolution_id
            and evidence.candidate_resolution_id == transition.candidate_resolution_id
            and set(evidence.units) == affected
            and {e for e in inventory.resolution.endpoints
                 if UnitIdentity(store.instance_id, e.role, e.ordinal) in affected} <= set(evidence.endpoints)
            and attempt["release"] == inventory.deployment.release == (state.get("current") or {}).get("version")
            and (registered == record_document(selected) or not published and (registered is None and first or registered is not None
                 and registered["selected_resolution_id"] in (transition.old_resolution_id, inventory.resolution.id)))
            and (live == attempt["release"] or not published and (live == old.deployment.release or live is None and first))
            and entry["configuration_revision"] in ((inventory.resolution.private_revision,) if published else
                                                    (transition.current_private_revision, inventory.resolution.private_revision))
            and "running_roles" in attempt and (not recovered or state["status"] == status)
            and set(unit_selection_identities(store.instance_id, attempt["running_roles"])) <= inventory.units.keys(),
            "operation_cleanup_evidence", "Reconciliation requires matching selection, release and complete closure evidence.")
    services.stopped_unit(host, "foundry-operation-" + operation + ".service")
    for name in affected:
        services.stopped_unit(host, units[name])
    # Reobserve through the network owner; old receipt hashes alone cannot prove
    # that no socket/route has appeared since cleanup (or across a reboot).
    closure = feature_network.close(host, entry, transition, inventory.resolution, units, cleanup=True)
    store.record_boot_closure(closure)
    active = admission.protected_path(host, store.runtime / "active-permit", "file")
    if active.exists():
        store.revoke_permit(contract_uuid(active.read_text()))
        active.unlink()
    unchanged = recovered and owner["status"] == "complete"
    # Closure is proven, so an unfinished public admission ends here instead of blocking
    # every later reviewed activation or rollback.
    dns.abandon_public_admission(host, entry, operation)
    if not published:
        feature_lifecycle.complete_transition(host, registry, entry, state, request, old, affected, closure)
    # This attempt records what has to run again, so the hold of an earlier configuration has no further use.
    (store.durable / "configuration-hold.json").unlink(missing_ok=True)
    if attempt["action"] == "deploy" and not admission.completed_release(attempt):
        feature_lifecycle.record_unfinished_release(host, entry, state, attempt["release"])
    state["status"] = status
    if not recovered:
        release.finish(host, entry, state, "failed", "operation_cleanup_reconciled")
    store.record_operation(state["last_attempt"])
    # Admission stays pending: completion is closure, never deployment success.
    # Last write releases the blocker; every earlier crash is safely repeatable.
    store.cleanup_status(operation, owner["invocation_id"], "complete")
    return {"ok": True, "status": status, "cleanup_reconciled": True, "unchanged": unchanged,
            "release_unfinished": inventory.deployment.release in feature_lifecycle.unfinished_releases(host, entry),
            "operation_id": operation, "version": inventory.deployment.release, "profile_update": entry["profile"]}


def run(action, pin):
    import feature_lifecycle
    host = Host()
    root = directory(host, pin["operation_id"])
    request = admission.read_owned(host, root / "request.json", lambda v: v)
    require(canonical_digest(request) == pin["request_sha256"], "operation_owner", "Pinned request has changed.")
    with host.command_journal(root / (action + "-commands.json")):
        if action == "operation-cleanup":
            return cleanup(host, request, pin)
        verify_executor(host, request, pin)
        store = admission.AdmissionStore(host, pin["instance_id"])
        store.require_cleanup_clear(pin["operation_id"])
        store.cleanup_status(pin["operation_id"], pin["invocation_id"], "armed")
        try:
            if request["action"] == "recover-activate":
                import feature_recovery
                result = feature_recovery.execute(host, request, pin)
            else:
                result = feature_lifecycle.execute(host, request, pin=pin)
        except (DeployError, OSError) as error:
            result = {"error": {"code": error.code if isinstance(error, DeployError) else "filesystem_failed",
                                "detail": error.detail if isinstance(error, DeployError) else "Inspect the owned operation journal."}}
        atomic_json(root / "result.json", result, mode=0o600)
        if result.get("ok") is True:
            atomic_json(root / "complete.json", {"schema": 1, "operation_id": pin["operation_id"],
                        "invocation_id": pin["invocation_id"], "result_sha256": canonical_digest(result)}, mode=0o600)
        return 0 if result.get("ok") is True else 1


def launch(host, request, owner):
    operation_id = request["operation_id"]
    root = directory(host, operation_id)
    store = admission.AdmissionStore(host, request["profile"]["instance_id"])
    unit = "foundry-operation-" + operation_id
    cleanup = services.command_line(command("operation-cleanup", operation_id, owner["bundle_sha256"]))
    from rehearsal_storage import environment as rehearsal_environment
    rehearsal = ["--setenv=" + key + "=" + value for key, value in rehearsal_environment({"profile": request["profile"]}).items()]
    result = host.run(["systemd-run", "--quiet", "--wait", "--collect", "--unit", unit,
              "--property=Type=exec", "--property=Restart=no", "--property=KillMode=control-group",
              "--property=TimeoutStopSec=3600", "--property=RuntimeMaxSec=1800", "--property=ExecStopPost=" + cleanup,
              *rehearsal, *command("operation", operation_id, owner["bundle_sha256"])], timeout=5400, check=False)
    try:
        receipt = admission.read_owned(host, root / "result.json", lambda value: value)
    finally:
        # A different instance may already have reused this host-wide UUID.
        try:
            same_owner = admission.read_owned(host, root / "owner.json", lambda value: value) == owner
        except (DeployError, FileNotFoundError) as error:
            if isinstance(error, DeployError) and error.code != "admission_missing":
                raise
            same_owner = False
        require(same_owner, "operation_identity", "The live receipt for this operation is no longer available. "
                "Use ACTION=status to see the current state and recent attempts.")
    if "error" in receipt:
        detail = receipt["error"]["detail"]
        cleanup_status = store.cleanup_records().get(operation_id, {}).get("status", "complete")
        if cleanup_status != "complete" and request["action"] == "recover-activate":
            detail += " The recovered instance starts nothing. Inspect ACTION=status and ACTION=report."
        elif cleanup_status != "complete":
            phase = store._operations().get(operation_id, {}).get("phase", "unknown")
            detail += (f" The operation failed in phase {phase} and stopped its services. " if cleanup_status == "closed" else
                       f" The operation failed in phase {phase}, and cleanup did not prove that its services are stopped and closed to the network. ")
            detail += ("The instance refuses other operations until ACTION=reconcile releases it. Inspect ACTION=status and ACTION=logs, "
                       "then run ACTION=reconcile: it starts nothing and leaves application data as it is.")
        raise DeployError(receipt["error"]["code"], detail)
    store.require_cleanup_clear()
    require(result.returncode == 0, "feature_operation_failed", "Operation exit differs from its receipt; inspect the journal.")
    return receipt
