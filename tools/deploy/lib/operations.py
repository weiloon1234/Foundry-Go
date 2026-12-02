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


def unfinished_preparation(host, entry, request):
    """A matching reservation can complete the writes that precede the cleanup-owner handoff."""
    import release
    operation = request["operation_id"]
    try:
        path = release._operation_path(host, entry, operation, existing=True)
    except FileNotFoundError:
        return False
    record = admission.read_owned(host, path, lambda v: v)
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    root = directory(host, operation)
    require(record.get("outcome") == "prepared" and record.get("operation_id") == operation
            and record.get("request_sha256") == canonical_digest(request)
            and request["profile"]["instance_id"] == store.instance_id
            and all(admission._mode(root / name) is None for name in ("result.json", "complete.json"))
            and admission._mode(store.durable / "cleanup" / (operation + ".json")) is None,
            "operation_identity", "Inspect the receipt for this reserved operation; use a new operation UUID for a different request.")
    if admission._mode(root / "request.json") is not None:
        require(admission.read_owned(host, root / "request.json", lambda v: v) == request,
                "operation_identity", "The published executor request differs from its reservation.")
    return True


def prepare(host, registry, entry, request):
    import release
    import upgrades
    bundle = host.paths.p(registry["tools"]["active_path"])
    upgrades._installed(host, registry["tools"])
    root = directory(host, request["operation_id"])
    owner = {"schema": 1, "operation_id": request["operation_id"], "instance_id": entry["profile"]["instance_id"],
             "bundle_sha256": registry["tools"]["bundle_sha256"], "request_sha256": canonical_digest(request)}
    resume = unfinished_preparation(host, entry, request)
    if admission._mode(root / "owner.json") is not None:
        require(admission.read_owned(host, root / "owner.json", lambda v: v) == owner,
                "operation_identity", "The executor owner differs from this request.")
    store = admission.AdmissionStore(host, owner["instance_id"])
    store.require_owner_slot(owner["operation_id"])
    store.require_journal_slot(owner["operation_id"])
    if not resume:
        release.record_preparation(host, entry, request, owner["request_sha256"])
    install_runtime(host, bundle)
    admission.protected_directory(host, root, 0o700)
    atomic_json(root / "owner.json", owner, mode=0o600)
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


def _failure_code(host, trail):
    path = trail / "result.json"
    if admission._mode(path) is None:
        return None
    result = admission.read_owned(host, path, lambda v: v)
    require(isinstance(result, dict), "operation_identity", "Invalid operation result.")
    if result.get("ok") is True:
        return None
    error = result.get("error")
    require(isinstance(error, dict) and isinstance(error.get("code"), str), "operation_identity", "Missing operation error code.")
    return error["code"]


def preserve_retired_identity(host, entry, identifier, *, trail=None, attempt=None):
    """Freeze any pre-reservation operation before deleting its last local evidence."""
    import release
    if release.operation_record_exists(host, entry, identifier):
        return
    if attempt and attempt.get("finished_at"):
        release._save_operation(host, entry, attempt)
        return
    if trail is not None and admission._mode(trail / "request.json") is not None:
        request = admission.read_owned(host, trail / "request.json", lambda v: v)
        require(isinstance(request, dict) and isinstance(request.get("profile"), dict) and request.get("operation_id") == identifier
                and request["profile"].get("instance_id") == entry["profile"]["instance_id"],
                "operation_identity", "Retiring request belongs to another operation.")
        code = _failure_code(host, trail)
        if code is not None:
            release.record_preparation(host, entry, request, canonical_digest(request), error=code)
            return
    # An old interrupted retirement may have removed both the request and the
    # result. Local ownership is sufficient to reserve the ID, not to infer success.
    release._save_operation(host, entry, {"operation_id": identifier, "outcome": "prepared"})


def cleanup_reconciled(attempt):
    return (attempt.get("outcome") == "failed"
            and attempt.get("error") == "operation_cleanup_reconciled")


def reconcile_closed(host, entry):
    """Release only a proven closed health failure, under host and instance locks."""
    import feature_lifecycle
    import feature_network
    import release
    from contracts import ClosureEvidence, ClosureStage, unit_selection_identities
    state = host.load_state(entry)
    attempt = state.get("last_attempt") or {}
    recovered = cleanup_reconciled(attempt)
    require((recovered or attempt.get("outcome") == "needs_reconciliation"
             and attempt.get("error") == "operation_cleanup_pending")
            and attempt.get("phase") == "health" and attempt.get("action") in ("deploy", "rollback", "restart")
            and "maintenance_action" not in attempt and "recovery_mode" not in attempt,
            "operation_reconcile_unavailable", "Only closed feature health failures can be reconciled to stopped; inspect status/report.")
    operation = contract_uuid(attempt.get("operation_id"))
    root = directory(host, operation)
    store, selected, inventory, _ = feature_lifecycle.load(host, entry)
    cleanup = store.cleanup_records()
    owner = cleanup.get(operation)
    require(owner is not None and (owner["status"] == "closed" or recovered and owner["status"] == "complete")
            and all(value["status"] == "complete" for key, value in cleanup.items() if key != operation),
            "operation_cleanup_pending", "Cleanup must be closed, with no other unresolved cleanup owner.")
    attempts = store._operations()
    recorded = attempts.get(operation, {})
    require(all(recorded.get(key) == attempt.get(key) for key in
                ("id", "operation_id", "action", "release", "phase", "running_roles"))
            and (cleanup_reconciled(recorded) or (recorded.get("outcome"), recorded.get("error")) ==
                 ("needs_reconciliation", "operation_cleanup_pending"))
            and all(value["outcome"] in admission.TERMINAL_OUTCOMES for key, value in attempts.items() if key != operation),
            "operation_cleanup_evidence", "Operation journals do not identify one closed health failure.")
    import dns
    require(not any({"pending", "conflict"}.intersection(item["results"].values())
                    or item.get("public_admission") == dns.PublicAdmission.PENDING.value
                    for item in dns.load(host, entry)["operations"].values()),
            "dns_reconciliation", "Resolve uncertain DNS writes or public admission before cleanup reconciliation.")
    value = admission.read_owned(host, root / "transition.json", lambda v: v)
    transition = HostTransition.parse(value["transition"])
    evidence = admission.read_owned(host, root / "cleanup-closure.json", ClosureEvidence.parse)
    old = feature_lifecycle.load_resolution(host, entry, transition.old_resolution_id)[0]
    units = {**old.units, **inventory.units}
    require(selected.admission.disposition is AdmissionDisposition.PENDING
            and selected.admission.operation_id == operation
            and entry.get("deployment_selection") == record_document(selected)
            and transition.operation_id == operation and transition.instance_id == store.instance_id
            and transition.candidate_resolution_id == inventory.resolution.id
            and value["deployment"] == record_document(inventory.deployment)
            and value["resolution"] == record_document(inventory.resolution)
            and value["topology"] == inventory.topology.projection() and value["profile"] == inventory.profile.projection()
            and set(transition.affected_units) == set(units)
            and evidence.stage is ClosureStage.APPLICATION_CLOSED and evidence.operation_id == operation
            and evidence.old_resolution_id == transition.old_resolution_id
            and evidence.candidate_resolution_id == transition.candidate_resolution_id
            and set(evidence.units) == set(units) and set(inventory.resolution.endpoints) <= set(evidence.endpoints)
            and attempt["release"] == inventory.deployment.release == release.current_version(host, entry)
            and (state.get("current") or {}).get("version") == attempt["release"]
            and inventory.resolution.private_revision == entry["configuration_revision"]
            and "running_roles" in attempt and (not recovered or state["status"] == "stopped")
            and set(unit_selection_identities(store.instance_id, attempt["running_roles"])) <= inventory.units.keys(),
            "operation_cleanup_evidence", "Reconciliation requires matching full-instance selection, release and complete closure evidence.")
    # Include the independent cleanup process and queued jobs, not just MainPIDs.
    services.stopped_unit(host, "foundry-operation-" + operation + ".service")
    for unit in units.values():
        services.stopped_unit(host, unit)
    # Reobserve through the network owner; old receipt hashes alone cannot prove
    # that no socket/route has appeared since cleanup (or across a reboot).
    closure = feature_network.close(host, entry, transition, inventory.resolution, units)
    store.record_boot_closure(closure)
    active = admission.protected_path(host, store.runtime / "active-permit", "file")
    if active.exists():
        store.revoke_permit(contract_uuid(active.read_text()))
        active.unlink()
    unchanged = recovered and owner["status"] == "complete"
    state["status"] = "stopped"
    if not recovered:
        release.finish(host, entry, state, "failed", "operation_cleanup_reconciled")
    store.record_operation(state["last_attempt"])
    # Admission stays pending: completion is closure, never deployment success.
    # Last write releases the blocker; every earlier crash is safely repeatable.
    store.cleanup_status(operation, owner["invocation_id"], "complete")
    return {"ok": True, "status": "stopped", "cleanup_reconciled": True, "unchanged": unchanged,
            "operation_id": operation, "version": inventory.deployment.release}


def cleanup(host, request, pin):
    import feature_lifecycle
    import feature_network
    import release
    operation = pin["operation_id"]
    with operation_lock.acquire(host, request, cleanup=True), host.lock(pin["instance_id"]):
        registry = host.read_registry()
        entry = registry["instances"][pin["instance_id"]]
        require(release.legacy_profile(entry["profile"]) == release.legacy_profile(request["profile"]),
                "operation_identity", "Operation infrastructure identity changed.")
        registry, entry = host.require_identity(request["project"], entry["profile"])
        store = admission.AdmissionStore(host, pin["instance_id"])
        try:
            complete = completion(host, entry, pin)
        except (DeployError, OSError, KeyError):
            complete = False
        if complete:
            clean_staging(host, entry, operation)
            store.cleanup_status(operation, pin["invocation_id"], "complete")
            return 0
        # This survives another cleanup crash and denies validation as well as
        # ordinary starts, even if the executor had just committed admission.
        store.cleanup_status(operation, pin["invocation_id"], "pending")
        state = host.load_state(entry)
        attempt = state.get("last_attempt") or {}
        applied = attempt.get("operation_id") == operation and (
            attempt.get("outcome") == "failed_applied" or
            attempt.get("outcome") == "failed" and attempt.get("maintenance_action") in ("down", "up"))
        context = directory(host, operation) / "transition.json"
        if not context.exists() and (attempt.get("operation_id") != operation or attempt.get("outcome") == "failed"):
            if attempt.get("operation_id") == operation:
                release._save_operation(host, entry, attempt)
            else:
                code = _failure_code(host, context.parent) or "feature_operation_interrupted"
                release.record_preparation(host, entry, request, pin["request_sha256"], error=code)
            store.cleanup_status(operation, pin["invocation_id"], "complete")
            return 0
        if attempt.get("operation_id") == operation and not applied:
            state["status"] = "unknown"
            release.finish(host, entry, state, "needs_reconciliation", "operation_cleanup_pending")
            store.record_operation(state["last_attempt"])
        context = directory(host, operation) / "transition.json"
        if not context.exists():
            # Transition intent always precedes runtime effects. Keep staging and
            # the unresolved owner until an explicit reconciliation can release it.
            store.cleanup_status(operation, pin["invocation_id"], "closed")
            return 0
        value = admission.read_owned(host, context, lambda v: v)
        transition = HostTransition.parse(value["transition"])
        topology = parse_topology(value["topology"])
        inventory = services.UnitInventory(entry["name"], topology, parse_profile(value["profile"], topology),
                                           Deployment.parse(value["deployment"]), RuntimeResolution.parse(value["resolution"]))
        affected = set(transition.affected_units)
        require(transition.operation_id == operation and transition.instance_id == pin["instance_id"] and
                transition.candidate_resolution_id == inventory.resolution.id and
                all(unit.instance_id == pin["instance_id"] for unit in transition.affected_units),
                "operation_cleanup", "Cleanup workload scope differs from its pinned transition.")
        from feature_lifecycle import load_resolution
        old = inventory if transition.old_resolution_id == inventory.resolution.id else load_resolution(host, entry, transition.old_resolution_id)[0]
        import feature_maintenance
        if feature_maintenance.restore_failed_holds(host, entry, inventory, old, operation):
            host.journal(registry, entry)
        units = {**old.units, **inventory.units}
        require(affected <= units.keys(), "operation_cleanup", "Unknown affected cleanup unit.")
        try:
            feature_network.withdraw(host, entry, transition, inventory.resolution, units)
        except Exception:
            pass  # Still stop every workload; only the final close can prove closure.
        stopped = True
        order = tuple(dict.fromkeys((*inventory.stop_order(affected & inventory.units.keys()),
                                    *old.stop_order(affected & old.units.keys()))))
        for name in order:
            try:
                feature_lifecycle.stop_units(host, inventory if name in inventory.units else old, (name,))
            except Exception:
                stopped = False
        try:
            evidence = feature_network.close(host, entry, transition, inventory.resolution, units)
            closed = True
            atomic_json(directory(host, operation) / "cleanup-closure.json", record_document(evidence), mode=0o600)
        except Exception:
            closed = False
        if stopped and closed:
            store.record_boot_closure(evidence)
            root = directory(host, operation)
            initial = root / "initial-validation.json"
            reconciled = applied
            import dns
            if (attempt.get("operation_id") == operation and request["action"] in ("activate", "rollback")
                    and dns.rejected_operation(host, entry, operation)):
                state["status"] = "failed"
                release.finish(host, entry, state, "failed", "dns_provider_rejected")
                store.record_operation(state["last_attempt"])
                entry["deployment_selection"] = record_document(store._selection()[0])
                host.journal(registry, entry)
                reconciled = True
            if (initial.exists() and not (root / "validated.json").exists()
                    and "deployment_selection" not in entry and release.current_version(host, entry) is None):
                before = admission.read_owned(host, initial, lambda v: v)
                require(before["current"] is None and before["configuration_revision"] == entry["configuration_revision"],
                        "operation_cleanup", "Initial validation changed persistent configuration.")
                state.update({key: before[key] for key in ("status", "current", "previous")})
                release.finish(host, entry, state, "failed", "feature_validation_failed")
                store.record_operation(state["last_attempt"])
                reconciled = True
            store.cleanup_status(operation, pin["invocation_id"], "complete" if reconciled else "closed")
    # Closed workloads do not reconcile an interrupted deploy. An explicit
    # reconcile can release a proven closed health failure without starting it.
        return 0 if stopped and closed else 1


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
        # A different instance may already have reused this host-wide UUID.
        same_owner = admission.read_owned(host, root / "owner.json", lambda value: value) == owner
    except (DeployError, FileNotFoundError) as error:
        if isinstance(error, DeployError) and error.code != "admission_missing":
            raise
        same_owner = False
    if not same_owner:
        import release
        entry = host.read_registry()["instances"][store.instance_id]
        attempt = release.operation_outcome(host, entry, operation_id, canonical_digest(request))
        if attempt["outcome"] != "succeeded":
            raise DeployError(attempt["error"] or "feature_operation_failed",
                              "The permanent operation outcome is " + attempt["outcome"] + ".") from None
        return {"ok": True, "operation_id": operation_id, "outcome": attempt["outcome"], "version": attempt["release"]}
    if "error" in receipt:
        raise DeployError(receipt["error"]["code"], receipt["error"]["detail"])
    store.require_cleanup_clear()
    require(result.returncode == 0, "feature_operation_failed", "Operation exit differs from its receipt; inspect the journal.")
    return receipt
