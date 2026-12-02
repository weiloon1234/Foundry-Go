"""Public observations of per-instance boot admission. Nothing here authorizes a start."""
import os
import re
import time

import admission
from contracts import (DeployError, atomic_json, canonical_digest, contract_uuid, now, record_document, require, valid_error_code,
                       valid_timestamp, valid_uuid)
from host import OperationTimeout
from services import admission_units


def failure_path(host, entry, phase):
    require(phase in ("boot", "open"), "invalid_contract", "Unknown boot admission phase.")
    return host.paths.instance_state(entry["name"]) / (phase + "-last-failure.json")


def record_failure(host, phase, pin, started, code):
    instance = contract_uuid(pin["unit"]["instance_id"])
    entry = host.read_registry()["instances"][instance]
    boot_unit, opener = admission_units(instance)
    expected = boot_unit if phase == "boot" else opener
    groups = host.paths.p("/proc/self/cgroup").read_text().splitlines()
    boot = admission.boot_id(host)
    require(pin["boot_id"] == boot and valid_error_code(code) and
            any(line.split(":", 2)[-1].endswith("/" + expected) for line in groups),
            "feature_runtime_identity", "Failure must come from its own boot unit.")
    store = admission.AdmissionStore(host, instance)
    with store._lock(phase + "-last-failure"):
        # /run resets at boot. Order by invocation start, even when two fail in one UTC second.
        order = [pin["process"]["start_ticks"], started]
        watermark = admission.protected_path(host, store.runtime / (phase + "-last-start.json"), "file")
        if watermark.exists() and admission.read_owned(host, watermark, lambda value: value) >= order:
            return
        path = admission.protected_path(host, failure_path(host, entry, phase), "file")
        admission.protected_directory(host, path.parent)
        atomic_json(watermark, order, mode=0o600)
        atomic_json(path, {"error_code": code, "failed_at": now(), "boot_id": boot})
    refresh_projection(host, entry)


def _failure(value):
    require(isinstance(value, dict) and value.keys() == {"error_code", "failed_at", "boot_id"}
            and valid_error_code(value["error_code"]) and valid_timestamp(value["failed_at"])
            and valid_uuid(value["boot_id"]), "invalid_contract", "Invalid boot admission failure.")
    return value


def _closure(state, evidence=None):
    return {"state": state, "recorded_boot_id": evidence.boot_id if evidence else None,
            "observed_at": evidence.observed_at if evidence else None}


def _private_closure(store, entry=None):
    try:
        evidence = store.boot_closure()
    except DeployError as error:
        return _closure("missing" if error.code == "admission_missing" else "invalid"), None
    key = None
    try:
        selection, resolution = store._selection()
        key = [resolution.id, selection.admission.operation_id]
        if entry and key != _selection_key(entry):
            return _closure("unknown", evidence), key
        specs = store._deployment(resolution).units
        retained = store._retained_records(resolution) if any(s.identity not in evidence.units for s in specs) else {}
        boot = admission.boot_id(store.host)
        for spec in specs:
            origin = retained.get(spec.identity)
            continuation = None
            if origin is not None:
                contract_uuid(origin["resolution_id"])
                continuation = store.retained_closure(origin, canonical_digest(record_document(spec)))
            store.require_boot_scope(evidence, boot, resolution, spec.identity, continuation)
    except (PermissionError, OperationTimeout):
        raise
    except DeployError as error:
        return _closure("stale" if error.code == "admission_boot_required" else "unknown", evidence), key
    except (OSError, KeyError, ValueError, TypeError):
        return _closure("unknown", evidence), key
    return _closure("current", evidence), key


def _selection_key(entry):
    selected = entry["deployment_selection"]
    return [selected["selected_resolution_id"], selected["admission"]["operation_id"]]


def _projection(store):
    return store.host.paths.p("/run/foundry/boot-admission") / (store.instance_id + ".json")


def invalidate_projection(store):
    """Drop the public summary before the private writer changes authority."""
    try:
        admission.protected_path(store.host, _projection(store), "file").unlink(missing_ok=True)
    except (OSError, DeployError):
        # Even if unlink fails, replacing/removing boot.json invalidates its inode witness.
        pass


def publish_projection(store):
    """Under the selection lock, bind the safe summary to this exact private file."""
    try:
        summary, key = _private_closure(store)
        path = admission.protected_path(store.host, _projection(store), "file")
        admission.protected_directory(store.host, path.parent)
        # A stat-only hard link to the 0600 inode detects replacement even by an
        # older pinned helper. No private bytes are copied or made readable.
        witness = admission.protected_path(store.host, path.with_suffix(".inode"), "file")
        private = admission.protected_path(store.host, store.runtime / "boot.json", "file")
        witness.unlink(missing_ok=True)
        if key is None:
            entry = store.host.read_registry()["instances"][store.instance_id]
            key = _selection_key(entry)
        if summary["state"] == "missing":
            # A new or replaced boot.json changes this parent, including for old helpers.
            directory = store.runtime.stat()
            atomic_json(path, {"selection": key, "closure": summary, "inode": directory.st_ino,
                               "modified": directory.st_mtime_ns})
            return
        if private.stat().st_mode & 0o077:
            return
        os.link(private, witness)
        info = witness.stat()
        atomic_json(path, {"selection": key, "closure": summary, "inode": info.st_ino,
                           "modified": info.st_mtime_ns, "directory_inode": store.runtime.stat().st_ino})
    except Exception:
        # The private closure was published. A missing/mismatched witness yields unknown.
        pass


def _public_closure(store, entry):
    path = _projection(store)
    try:
        record = admission.read_owned(store.host, path, lambda v: v)
        summary = record["closure"]
        if record["selection"] != _selection_key(entry):
            return _closure("unknown")
        missing = summary["state"] == "missing"
        if missing:
            witness = admission.protected_path(store.host, store.runtime, "directory").stat()
        else:
            witness = admission.protected_path(store.host, path.with_suffix(".inode"), "file").stat()
            if witness.st_nlink != 2 or store.runtime.stat().st_ino != record.get("directory_inode"):
                return _closure("unknown")
        if witness.st_ino != record["inode"] or witness.st_mtime_ns != record["modified"]:
            return _closure("unknown")
        if missing or summary["state"] in ("invalid", "unknown"):
            return _closure(summary["state"])
        require(summary["state"] in ("current", "stale") and valid_uuid(summary["recorded_boot_id"])
                and valid_timestamp(summary["observed_at"]), "invalid_contract", "Invalid closure summary.")
        state = summary["state"] if summary["recorded_boot_id"] == admission.boot_id(store.host) else "stale"
        return {"state": state, "recorded_boot_id": summary["recorded_boot_id"], "observed_at": summary["observed_at"]}
    except DeployError as error:
        return _closure("unknown" if error.code == "admission_missing" else "invalid")


def closure(store, entry):
    try:
        try:
            return _private_closure(store, entry)[0]
        except PermissionError:
            return _public_closure(store, entry)
    except OperationTimeout:
        raise
    except Exception:
        return _closure("unknown")


def refresh_projection(host, entry):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    try:
        with store._lock():
            publish_projection(store)
    except (OSError, DeployError):
        pass


def _units(host, entry, deadline):
    from report import probe
    boot, opener = admission_units(entry["profile"]["instance_id"])
    names = {boot: "boot", opener: "open"}
    fields = "Id,LoadState,ActiveState,Result,ExecMainStartTimestampMonotonic"
    response = probe(host, ["systemctl", "show", *names, "--all", "--no-pager", "--property=" + fields],
                     deadline, [], None, check=False)
    units = {}
    if response is not None and len(response.stdout) <= 4096:
        for block in response.stdout.strip().split("\n\n"):
            row = dict(line.split("=", 1) for line in block.splitlines() if "=" in line)
            phase = names.get(row.get("Id"))
            if phase and row.get("LoadState") == "loaded":
                units[phase] = row
    return units


def observe(host, entry, deadline=None, *, history=True):
    from report import REPORT_BUDGET, remaining
    if deadline is None:
        deadline = time.monotonic() + REPORT_BUDGET
    findings = set()
    result = {phase: dict.fromkeys(("active_state", "result", "last_failure")) for phase in ("boot", "open")}
    result["closure"] = _closure("unknown")
    try:
        units = _units(host, entry, deadline)
        for phase, failed in (("boot", "boot_coordinator_failed"), ("open", "boot_opener_failed")):
            row = units.get(phase, {})
            active, outcome = row.get("ActiveState", ""), row.get("Result", "")
            if re.fullmatch(r"[a-z][a-z-]{0,31}", active):
                result[phase]["active_state"] = active
            if re.fullmatch(r"[a-z][a-z0-9-]{0,63}", outcome):
                result[phase]["result"] = outcome
            if not result[phase]["active_state"] or not result[phase]["result"]:
                findings.add("boot_admission_unavailable")
            if active == "failed":
                findings.add(failed)
        for phase in (("boot", "open") if history else ()):
            remaining(deadline)
            try:
                result[phase]["last_failure"] = admission.read_owned(host, failure_path(host, entry, phase), _failure)
            except OperationTimeout:
                raise
            except DeployError as error:
                if error.code != "admission_missing":
                    findings.add("boot_admission_unavailable")
            except OSError:
                findings.add("boot_admission_unavailable")
        remaining(deadline)
        store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
        result["closure"] = closure(store, entry)
        state = result["closure"]["state"]
        if state in ("unknown", "invalid"):
            findings.add("boot_admission_unavailable")
        elif state in ("missing", "stale"):
            boot = units.get("boot", {})
            if boot.get("ActiveState") in ("active", "failed") or re.fullmatch(
                    r"[1-9][0-9]{0,19}", boot.get("ExecMainStartTimestampMonotonic", "")):
                findings.add("boot_closure_" + state)
    except (OperationTimeout, OSError, DeployError, KeyError, ValueError, TypeError):
        findings.add("boot_admission_unavailable")
    return result, sorted(findings)


def deploy_health(host, entry, status):
    """The transition still owns cleanup. Inspect closure and the manager only."""
    try:
        _, codes = observe(host, entry, history=False)
    except Exception:
        codes = ["boot_admission_unavailable"]
    if any(code != "boot_admission_unavailable" for code in codes):
        status = "degraded"
    elif codes and status != "degraded":
        status = "unknown"
    return status, [{"code": code, "instance_id": entry["profile"]["instance_id"]} for code in codes]
