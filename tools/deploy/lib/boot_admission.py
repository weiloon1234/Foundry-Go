"""Root-only diagnostics for per-instance boot admission."""
import json
import os
import re
import sys
import tempfile
import time

if __name__ == "__main__":
    # The oneshot starts the pinned writer with Python isolated mode.
    sys.path.insert(0, os.path.dirname(__file__))

import admission
from contracts import (DeployError, canonical_digest, contract_uuid, instance_paths, now, record_document,
                       require, valid_error_code, valid_timestamp, valid_uuid)
from host import OperationTimeout, wall_clock_budget
from services import admission_units


def failure_path(host, entry, phase):
    require(phase in ("boot", "open"), "invalid_contract", "Unknown boot admission phase.")
    return host.paths.p(instance_paths(entry["name"])["private"]) / (phase + "-last-failure.json")


def record_failure(host, phase, instance, expected_boot, code):
    instance = contract_uuid(instance)
    entry = host.read_registry()["instances"][instance]
    path = admission.protected_path(host, failure_path(host, entry, phase), "file")
    boot_unit, opener = admission_units(instance)
    expected = boot_unit if phase == "boot" else opener
    boot = admission.boot_id(host)
    groups = host.paths.p("/proc/self/cgroup").read_text().splitlines()
    require(entry["profile"]["instance_id"] == instance and expected_boot == boot and valid_error_code(code) and
            any(line.split(":", 2)[-1].endswith("/" + expected) for line in groups),
            "feature_runtime_identity", "Failure must come from its own boot unit.")
    # Only provisioning creates this private directory.
    if path.parent.is_dir():
        record = {"instance_id": instance, "error_code": code, "failed_at": now(), "boot_id": boot}
        fd, temp = tempfile.mkstemp(dir=path.parent, prefix="." + path.name + ".")
        try:
            with os.fdopen(fd, "w") as stream:
                os.fchmod(stream.fileno(), 0o600)
                json.dump(record, stream)
            os.replace(temp, path)
        finally:
            if os.path.exists(temp):
                os.unlink(temp)


def _failure(value, instance):
    require(isinstance(value, dict) and value.keys() == {"instance_id", "error_code", "failed_at", "boot_id"}
            and valid_error_code(value["error_code"]) and valid_timestamp(value["failed_at"])
            and valid_uuid(value["boot_id"]), "invalid_contract", "Invalid boot admission failure.")
    if value["instance_id"] == instance:
        return {key: value[key] for key in ("error_code", "failed_at", "boot_id")}
    return None


def _closure(store, entry):
    summary = {"state": "unknown", "recorded_boot_id": None, "observed_at": None}
    try:
        evidence = store.boot_closure()
        summary.update(recorded_boot_id=evidence.boot_id, observed_at=evidence.observed_at)
        selection, resolution = store._selection()
        selected = entry["deployment_selection"]
        if (resolution.id, selection.admission.operation_id) != (selected["selected_resolution_id"], selected["admission"]["operation_id"]):
            return summary
        specs = store._deployment(resolution).units
        retained = store._retained_records(resolution) if any(s.identity not in evidence.units for s in specs) else {}
        boot = admission.boot_id(store.host)
        for spec in specs:
            origin = retained.get(spec.identity)
            continuation = None
            if spec.identity not in evidence.units and origin is not None:
                # A pending transition's continuation is specific to an admitted invocation.
                if selection.admission.disposition is not admission.AdmissionDisposition.COMMITTED:
                    return summary
                contract_uuid(origin["resolution_id"])
                continuation = store.retained_closure(origin, canonical_digest(record_document(spec)))
            store.require_boot_scope(evidence, boot, resolution, spec.identity, continuation)
        summary["state"] = "current"
    except OperationTimeout:
        raise
    except DeployError as error:
        if summary["recorded_boot_id"] is None:
            if error.code == "admission_missing":
                summary["state"] = "missing"
            elif error.code in ("invalid_contract", "invalid_json", "unsafe_path", "admission_ownership", "unsupported_schema"):
                summary["state"] = "invalid"
        elif error.code == "admission_boot_required":
            summary["state"] = "stale"
    except (OSError, KeyError, TypeError, ValueError):
        pass
    return summary


def _units(host, instance, deadline, *, allow_partial):
    from report import probe, remaining
    names = dict(zip(admission_units(instance), ("boot", "open")))
    fields = "Id,LoadState,ActiveState,Result,InvocationID,ExecMainStartTimestampMonotonic"
    response = probe(host, ["systemctl", "show", *names, "--all", "--no-pager", "--property=" + fields],
                     deadline, [], None, check=False)
    remaining(deadline)
    units = {}
    if response is not None and (response.returncode == 0 or allow_partial) and len(response.stdout) <= 4096:
        for block in response.stdout.strip().split("\n\n"):
            row = dict(line.split("=", 1) for line in block.splitlines() if "=" in line)
            phase = names.get(row.get("Id"))
            if phase and row.get("LoadState") == "loaded":
                units[phase] = row
    return units


def _failed(units):
    return [code for phase, code in (("boot", "boot_coordinator_failed"), ("open", "boot_opener_failed"))
            if units.get(phase, {}).get("ActiveState") == "failed"]


def observe(host, entry, deadline):
    from report import remaining
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    units = _units(host, store.instance_id, deadline, allow_partial=True)
    codes = _failed(units)
    result = {}
    for phase in ("boot", "open"):
        row = units.get(phase, {})
        fields = {}
        for key, prop, pattern in (("active_state", "ActiveState", r"[a-z][a-z-]{0,31}"),
                                   ("result", "Result", r"[a-z][a-z0-9-]{0,63}"),
                                   ("invocation_id", "InvocationID", r"(?:[a-f0-9]{32})?"),
                                   ("exec_main_start_timestamp_monotonic", "ExecMainStartTimestampMonotonic", r"[0-9]{1,20}")):
            value = row.get(prop)
            fields[key] = value if value is not None and re.fullmatch(pattern, value) else None
        remaining(deadline)
        try:
            fields["last_failure"] = admission.read_owned(
                host, failure_path(host, entry, phase), lambda value: _failure(value, store.instance_id))
        except OperationTimeout:
            raise
        except (OSError, DeployError):
            fields["last_failure"] = None
        result[phase] = fields
    remaining(deadline)
    result["closure"] = _closure(store, entry)
    remaining(deadline)
    start = result["boot"]["exec_main_start_timestamp_monotonic"]
    if start and int(start) > 0 and result["closure"]["state"] in ("missing", "stale"):
        codes.append("boot_closure_" + result["closure"]["state"])
    return result, codes


def deploy_response(host, instance, receipt):
    from report import CHECK_TIMEOUT
    with wall_clock_budget(CHECK_TIMEOUT):
        units = _units(host, instance, time.monotonic() + CHECK_TIMEOUT, allow_partial=False)
        failed = _failed(units)
    if failed:
        problems = [*receipt.get("problems", []), *({"code": code, "instance_id": instance} for code in failed)]
        return {**receipt, "status": "degraded", "problems": problems}
    return receipt


if __name__ == "__main__":
    try:
        if os.geteuid() == 0 and len(sys.argv) == 5:
            from host import Host
            record_failure(Host(), *sys.argv[1:])
    except Exception:
        pass
