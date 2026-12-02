"""Feature start authority. Enablement and network exposure have separate owners.

Unresolved independent operation cleanup denies validation and ordinary starts.
Feature helper bundles remain retained until selective lifetime integration.
No start helper acquires the host lock. Writers take the short instance lock;
readers hold it shared, then serialize claims with a short per-unit lock.
"""
from contextlib import contextmanager
from dataclasses import dataclass, replace
import errno
import fcntl
import os
import re
import shutil
import stat
import sys
from pathlib import Path
import time

from contracts import (AdmissionDisposition, ClosureEvidence, ClosureStage, DeployError,
                       DeploymentSelection, HelperInvocation, RuntimeResolution,
                       ValidationPermit, atomic_json, atomic_write, check_path,
                       contract_uuid, read_json, record_document, require, validate_attempt)

VALIDATION_PHASES = frozenset({"health"})
TERMINAL_OUTCOMES = frozenset({"succeeded", "failed", "failed_applied", "reconciled"})
MAX_PERMITS = 128
MAX_ADMITTED_INVOCATIONS = 64
MAX_BASES_REAPED = 64
MAX_ENTRIES = 4096
# server/runtime_v1.py spells the same path: the trampoline imports nothing before pinning.
# A unit test keeps the two equal.
RUNTIME_PINS = "/run/foundry/runtime-pins"
RECEIPT_ENTRY = re.compile(r"[a-f0-9]{32}\.json")
VIEW_ENTRY = re.compile(r"(\.reaping-)?([a-f0-9]{32})")
CURRENT_VIEW = re.compile(r"invocations/([a-f0-9]{32})")


def protected_path(host, path, kind):
    """Control ancestry is never writable by the service account."""
    path = check_path(path, kind)
    for parent in [path, *path.parents]:
        if parent == host.paths.root:
            break
        if parent.exists():
            info = parent.stat()
            require(not info.st_mode & 0o022 and
                    (info.st_uid == 0 or host.paths.root != Path("/")),
                    "admission_ownership", "Admission evidence must be owned and protected.")
    return path


def read_owned(host, path, parser):
    path = protected_path(host, path, "file")
    require(path.exists(), "admission_missing", "Required admission evidence is missing.")
    return parser(read_json(path))


def protected_directory(host, path, mode=0o755):
    """Persist every new ancestry link, not only the final file's parent."""
    path = protected_path(host, path, "directory")
    missing, parent = [], path
    while not parent.exists():
        missing.append(parent)
        parent = parent.parent
    for directory in reversed(missing):
        try:
            directory.mkdir(mode=0o700)
        except FileExistsError:
            protected_path(host, directory, "directory")
            continue
        fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            uid, gid = (0, 0) if host.paths.root == Path("/") else (os.geteuid(), os.getegid())
            os.fchown(fd, uid, gid)
            os.fchmod(fd, mode if directory == path else 0o755)
            os.fsync(fd)
        finally:
            os.close(fd)
        fd = os.open(directory.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
    return path


def boot_id(host):
    return contract_uuid(host.paths.p("/proc/sys/kernel/random/boot_id").read_text().strip())


def executor_alive(host, expected):
    """Reject reuse, zombies and a different systemd invocation; never format proc data."""
    root = host.paths.p("/proc") / str(expected.pid)
    try:
        before = (root / "stat").read_text()
        fields = before[before.rfind(")") + 2:].split()
        environment = (root / "environ").read_bytes()
        after = (root / "stat").read_text()
        after_fields = after[after.rfind(")") + 2:].split()
        return (fields[0] not in ("Z", "X") and after_fields[0] not in ("Z", "X") and
                int(fields[19]) == int(after_fields[19]) == expected.start_ticks and
                b"INVOCATION_ID=" + expected.invocation_id.encode() in environment.split(b"\0"))
    except (OSError, ValueError, IndexError):
        return False


def _fsync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def _entries(directory):
    """Bounded listing; a missing directory is empty."""
    if not directory.exists():
        return []
    result = []
    for path in directory.iterdir():
        result.append(path)
        require(len(result) <= MAX_ENTRIES, "admission_journal",
                "Start records exceed their inventory bound; a host boot clears them.")
    return sorted(result)


def _mode(path):
    """File mode of an entry listed a moment ago; None when a concurrent start already renamed or removed it."""
    try:
        return os.lstat(path).st_mode
    except FileNotFoundError:
        return None


def _warn(line):
    sys.stderr.write(line + "\n")


def views_removable():
    """A root removal must never follow a link planted in a service-owned directory."""
    return bool(getattr(shutil.rmtree, "avoids_symlink_attacks", False))


@dataclass(frozen=True)
class UnitRecords:
    """The one classification of a unit's start records, shared by reaper, preflight and use."""
    unit: object
    receipts: dict
    pins: dict
    views: dict
    currents: dict
    debris: tuple
    reapable: frozenset
    blocked: bool
    bases: tuple = ()
    named: frozenset = frozenset()

    def view_paths(self, identifier):
        return self.views.get(identifier, ())


class AdmissionStore:
    def __init__(self, host, instance_id):
        self.host = host
        self.instance_id = contract_uuid(instance_id)
        self.durable = host.paths.state / "admission" / self.instance_id
        self.runtime = host.paths.p("/run/foundry/admission") / self.instance_id

    @contextmanager
    def _lock(self, name="selection", *, shared=False):
        path = protected_path(self.host, self.runtime / (name + ".lock"), "file")
        protected_directory(self.host, path.parent, 0o700)
        fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        try:
            deadline = time.monotonic() + 10
            while True:
                try:
                    fcntl.flock(fd, (fcntl.LOCK_SH if shared else fcntl.LOCK_EX) | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    require(time.monotonic() < deadline, "admission_busy", "Start coordination is busy; retry after reconciliation.")
                    time.sleep(.01)
            yield
        finally:
            os.close(fd)

    def _write(self, path, record):
        protected_path(self.host, path, "file")
        protected_directory(self.host, path.parent, 0o700)
        atomic_json(path, record_document(record), mode=0o600)

    def record_operation(self, attempt):
        """Lifecycle journal handoff, retaining every unresolved operation."""
        validate_attempt(attempt)
        operation = contract_uuid(attempt.get("operation_id"))
        with self._lock():
            path = protected_path(self.host, self.durable / "operations" / (operation + ".json"), "file")
            protected_directory(self.host, path.parent, 0o700)
            atomic_json(path, attempt, mode=0o600)

    def _operations(self):
        directory = protected_path(self.host, self.durable / "operations", "directory")
        require(directory.exists(), "admission_journal", "Admission requires operation evidence.")
        paths = list(directory.iterdir())
        require(len(paths) <= 1024, "admission_journal",
                f"The instance has used its lifetime bound of 1024 operation records ({len(paths)} exist); nothing was stopped. "
                "Only the framework maintainer can clear them.")
        result = {}
        for path in paths:
            require(path.suffix == ".json", "admission_journal", "Unknown operation evidence.")
            operation = contract_uuid(path.stem)
            attempt = read_owned(self.host, path, validate_attempt)
            require(attempt.get("operation_id") == operation, "admission_journal", "Operation identity mismatch.")
            result[operation] = attempt
        return result

    def cleanup_status(self, operation, invocation, status):
        require(status in ("reserved", "armed", "pending", "closed", "complete") and
                isinstance(invocation, str) and re.fullmatch(r"[a-f0-9]{32}", invocation),
                "operation_cleanup", "Invalid cleanup owner state.")
        with self._lock():
            path = self.durable / "cleanup" / (contract_uuid(operation) + ".json")
            protected_directory(self.host, path.parent, 0o700)
            if path.exists():
                prior = read_owned(self.host, path, lambda v: v)
                require(prior["invocation_id"] == invocation or prior["status"] == "reserved" and prior["invocation_id"] == "0" * 32,
                        "operation_cleanup", "Cleanup invocation cannot change.")
            atomic_json(path, {"schema": 1, "operation_id": operation, "invocation_id": invocation, "status": status}, mode=0o600)

    def cleanup_records(self):
        directory = protected_path(self.host, self.durable / "cleanup", "directory")
        if not directory.exists():
            return {}
        paths = list(directory.iterdir())
        require(len(paths) <= 1024, "operation_cleanup",
                f"The instance has used its lifetime bound of 1024 cleanup owners ({len(paths)} exist); nothing was stopped. "
                "Only the framework maintainer can clear them.")
        records = {}
        for path in paths:
            value = read_owned(self.host, path, lambda v: v)
            require(path.name == contract_uuid(value["operation_id"]) + ".json" and value.get("schema") == 1 and
                    value.get("status") in ("reserved", "armed", "pending", "closed", "complete") and
                    isinstance(value.get("invocation_id"), str) and re.fullmatch(r"[a-f0-9]{32}", value["invocation_id"]),
                    "operation_cleanup", "Invalid cleanup evidence.")
            records[value["operation_id"]] = value
        return records

    def require_cleanup_clear(self, validation_operation=None):
        for value in self.cleanup_records().values():
            require(value["status"] == "complete" or
                    value["status"] in ("reserved", "armed") and value["operation_id"] == validation_operation,
                    "operation_cleanup_pending", "An independent cleanup owner remains unresolved; starts are blocked.")

    def _units(self, resolution):
        from contracts import Deployment, canonical_digest
        entry = self.host.read_registry()["instances"][self.instance_id]
        path = self.host.paths.opt(entry["name"]) / "runtime" / resolution.id / "launch.json"
        launch = read_owned(self.host, path, lambda value: value)
        deployment = Deployment.parse(launch["deployment"])
        require(deployment.instance_id == self.instance_id
                and canonical_digest(record_document(deployment)) == resolution.deployment_sha256,
                "admission_selection", "Deployment differs from the selected runtime resolution.")
        return {spec.identity for spec in deployment.units}

    def _matching(self, selection, resolution):
        from contracts import unit_selection_identities
        a = selection.admission
        units = self._units(resolution)
        require(selection.instance_id == self.instance_id and a.resolution_id == resolution.id
                and a.deployment_sha256 == resolution.deployment_sha256
                and a.private_revision == resolution.private_revision
                and set(unit_selection_identities(self.instance_id, selection.enabled_roles)) <= units
                and set(unit_selection_identities(self.instance_id, selection.maintenance_holds)) <= units,
                "admission_selection", "Admission does not match the selected runtime resolution.")

    def begin(self, selection, resolution):
        """Call after recording intent, before any stop/migration/selection effect."""
        selection = DeploymentSelection.parse(record_document(selection))
        resolution = RuntimeResolution.parse(record_document(resolution))
        self._matching(selection, resolution)
        require(selection.admission.disposition is AdmissionDisposition.PENDING,
                "admission_pending_required", "Transitions must revoke committed admission first.")
        with self._lock():
            operations = self._operations()
            require(selection.admission.operation_id in operations and
                    operations[selection.admission.operation_id]["outcome"] == "running",
                    "admission_journal", "Pending admission requires durable running intent.")
            # Any crash between these writes fails closed through the journal or mismatch.
            self._write(self.durable / "selection.json", selection)
            self._write(self.durable / "resolution.json", resolution)

    def record_boot_closure(self, evidence):
        evidence = ClosureEvidence.parse(record_document(evidence))
        require(evidence.boot_id == boot_id(self.host) and
                evidence.stage is ClosureStage.APPLICATION_CLOSED and
                all(u.instance_id == self.instance_id for u in evidence.units),
                "admission_closed_required", "Boot preparation requires complete current-boot closure.")
        with self._lock():
            self._write(self.runtime / "boot.json", evidence)

    def retain_units(self, old, candidate, names, operation_id):
        """Freeze unchanged per-role origins before selecting a partial transition."""
        from contracts import canonical_digest
        from contracts import unit_selection_names
        selected, resolution = self._selection()
        attempts = self._operations()
        previous = self._retained_records(resolution)
        attempt = attempts.get(selected.admission.operation_id, {})
        retry_maintenance = (selected.admission.disposition is AdmissionDisposition.PENDING
                             and attempt.get("outcome") == "failed"
                             and attempt.get("maintenance_action") in ("down", "up")
                             and set(names) <= previous.keys())
        require(resolution == old.resolution and
                (selected.admission.disposition is AdmissionDisposition.COMMITTED or retry_maintenance),
                "admission_retained", "Only committed units or unchanged origins of cleaned maintenance can be retained.")
        self.require_cleanup_clear(operation_id)
        require((attempt.get("outcome") in ("succeeded", "reconciled") or retry_maintenance)
                and all(key == operation_id or value["outcome"] in TERMINAL_OUTCOMES
                        for key, value in attempts.items()), "admission_journal", "Retained selection has unresolved operations.")
        closure = read_owned(self.host, self.runtime / "boot.json", ClosureEvidence.parse)
        result = {}
        for name in sorted(names):
            require(old.specs[name] == candidate.specs[name]
                    and tuple(e for e in old.resolution.endpoints if e.role == name.role and e.ordinal == name.ordinal) ==
                        tuple(e for e in candidate.resolution.endpoints if e.role == name.role and e.ordinal == name.ordinal)
                    and tuple(e.sha256 for e in old.resolution.environments if e.role == name.role) ==
                        tuple(e.sha256 for e in candidate.resolution.environments if e.role == name.role),
                    "admission_retained", "Retained effective inputs changed.")
            prior = previous.get(name)
            require(old.specs[name].identity in closure.units or prior is not None,
                    "admission_retained", "Retained closure evidence is missing.")
            evidence = closure if old.specs[name].identity in closure.units else ClosureEvidence.parse(prior["closure"])
            require(evidence.boot_id == boot_id(self.host) and evidence.stage is ClosureStage.APPLICATION_CLOSED,
                    "admission_retained", "Retained units need current-boot closure.")
            from release import service
            observed = service(self.host, old.units[name])
            invocation = None
            if observed["ActiveState"] == "active":
                invocation_id = observed.get("InvocationID", "")
                receipt = self.runtime / "admitted" / name.record_key / (invocation_id + ".json")
                current = read_owned(self.host, receipt, HelperInvocation.parse)
                require(current.unit == old.specs[name].identity
                        and current.unit_spec_sha256 == canonical_digest(record_document(old.specs[name]))
                        and str(current.process.pid) == observed["MainPID"] and executor_alive(self.host, current.process),
                        "admission_retained", "Retained workload has no matching live admitted invocation.")
                invocation = record_document(current)
            result[name] = {"resolution_id": prior["resolution_id"] if prior else resolution.id,
                            "invocation": invocation,
                            "unit_spec_sha256": canonical_digest(record_document(old.specs[name])),
                            "closure": record_document(evidence)}
        path = self.durable / "retained" / (candidate.resolution.id + ".json")
        protected_directory(self.host, path.parent, 0o700)
        require(not path.exists(), "admission_retained", "Retained origins are immutable.")
        atomic_json(path, {"deployment_sha256": candidate.resolution.deployment_sha256, "roles": dict(zip(unit_selection_names(result), result.values()))}, mode=0o600)

    def _retained_records(self, resolution):
        path = protected_path(self.host, self.durable / "retained" / (resolution.id + ".json"), "file")
        if not path.exists():
            return {}
        record = read_owned(self.host, path, lambda value: value)
        from contracts import unit_selection_identities
        require(record.get("deployment_sha256") == resolution.deployment_sha256
                and isinstance(record.get("roles"), dict) and set(unit_selection_identities(self.instance_id, record["roles"])) <= self._units(resolution),
                "admission_retained", "Retained origins differ from the selected deployment.")
        return dict(zip(unit_selection_identities(self.instance_id, record["roles"]), record["roles"].values()))

    def retained_origin(self, invocation, resolution):
        record = self._retained_records(resolution).get(invocation.unit)
        if (record is None or record["resolution_id"] != invocation.resolution_id
                or record["unit_spec_sha256"] != invocation.unit_spec_sha256):
            return None
        return ClosureEvidence.parse(record["closure"])

    def retained_invocation(self, invocation, resolution):
        """Pending continuity belongs to one existing workload, never to a role name."""
        record = self._retained_records(resolution).get(invocation.unit)
        if record is None or record.get("invocation") != record_document(invocation):
            return None
        receipt = self._receipt(invocation)
        if (not receipt.exists() or read_owned(self.host, receipt, HelperInvocation.parse) != invocation
                or not executor_alive(self.host, invocation.process)):
            return None
        return self.retained_origin(invocation, resolution)

    def issue_permit(self, permit, evidence):
        permit = ValidationPermit.parse(record_document(permit))
        evidence = ClosureEvidence.parse(record_document(evidence))
        with self._lock():
            selection, resolution = self._selection()
            permit.require_closure(evidence, resolution)
            self._validation(selection, permit)
            require(all(u.instance_id == self.instance_id for u in permit.units),
                    "admission_selection", "Permit belongs to another instance.")
            # Permit identity is create-only: reissuing it must never replenish claims.
            directory = protected_path(self.host, self.runtime / "permits" / permit.id, "directory")
            require(not directory.exists(), "admission_permit_exists", "Validation permit already exists.")
            self._reap_permits(self._operations())
            require(len(self._permit_directories()) < MAX_PERMITS, "admission_retained",
                    f"The instance holds {MAX_PERMITS} validation permits (bound {MAX_PERMITS}) of unfinished operations. "
                    "Run ACTION=reconcile for the unfinished operation, or reboot the host.")
            protected_directory(self.host, directory, 0o700)
            self._write(directory / "closure.json", evidence)
            self._write(directory / "permit.json", permit)

    def revoke_permit(self, permit_id):
        """Retain claims/identity so revocation can never replenish an allowance."""
        with self._lock():
            path = protected_path(self.host, self.runtime / "permits" / contract_uuid(permit_id) / "permit.json", "file")
            if path.exists():
                path.unlink()
                _fsync_directory(path.parent)

    def _selection(self):
        selection = read_owned(self.host, self.durable / "selection.json", DeploymentSelection.parse)
        resolution = read_owned(self.host, self.durable / "resolution.json", RuntimeResolution.parse)
        self._matching(selection, resolution)
        return selection, resolution

    def commit(self):
        """Publish only after the lifecycle owner durably records successful completion."""
        with self._lock():
            selection, _ = self._selection()
            self._completed(selection)
            self._write(self.durable / "selection.json", replace(selection, admission=replace(
                selection.admission, disposition=AdmissionDisposition.COMMITTED)))

    def _completed(self, selection):
        operations = self._operations()
        selected = operations.get(selection.admission.operation_id)
        require(selected and selected["outcome"] in ("succeeded", "reconciled") and
                all(a["outcome"] in TERMINAL_OUTCOMES for a in operations.values()),
                "admission_journal", "Completion is unproven or a transition remains unresolved.")

    def _validation(self, selection, permit):
        operations = self._operations()
        attempt = operations.get(permit.operation_id)
        require(selection.admission.disposition is AdmissionDisposition.PENDING and
                selection.admission.operation_id == permit.operation_id and
                selection.selected_resolution_id == permit.resolution_id and
                permit.boot_id == boot_id(self.host) and executor_alive(self.host, permit.executor) and
                attempt and attempt["outcome"] == "running" and attempt["phase"] in VALIDATION_PHASES and
                all(key == permit.operation_id or a["outcome"] in TERMINAL_OUTCOMES
                    for key, a in operations.items()),
                "admission_permit_invalid", "Validation requires a live owner in the permitted journal phase.")

    def _authorize(self, invocation, permit_id):
        selection, resolution = self._selection()
        require(permit_id is not None or not (self.durable / "configuration-hold.json").exists(),
                "configuration_held", "Current private configuration is held pending a validated correction.")
        origin = self.retained_origin(invocation, resolution)
        retained = self.retained_invocation(invocation, resolution) if permit_id is None else None
        self.require_cleanup_clear(selection.admission.operation_id if permit_id is not None or retained is not None else None)
        unit = invocation.unit
        from contracts import unit_selection_identities
        from topology import instance_units
        from feature_maintenance import marker_path
        entry = self.host.read_registry()["instances"][self.instance_id]
        units = instance_units(entry)
        require(not self.host.paths.p(marker_path(unit)).exists(), "maintenance_held", "This copy is held for maintenance.")
        require(invocation.boot_id == boot_id(self.host) and unit.instance_id == self.instance_id and
                (invocation.resolution_id == resolution.id or origin is not None) and unit in units and unit.role in resolution.roles and
                unit not in unit_selection_identities(self.instance_id, selection.maintenance_holds),
                "admission_denied", "Start identity is stale, unselected or held.")
        evidence = read_owned(self.host, self.runtime / "boot.json", ClosureEvidence.parse)
        continuation = origin if selection.admission.disposition is AdmissionDisposition.COMMITTED else retained
        if unit not in evidence.units and continuation is not None:
            evidence = continuation
        require(evidence.boot_id == invocation.boot_id and evidence.stage is ClosureStage.APPLICATION_CLOSED and
                (evidence.candidate_resolution_id == resolution.id or evidence == continuation) and unit in evidence.units and
                {e for e in resolution.endpoints if e.role == unit.role and e.ordinal == unit.ordinal} <= set(evidence.endpoints),
                "admission_boot_required", "Scoped boot preparation is missing or stale.")
        if selection.admission.disposition is AdmissionDisposition.COMMITTED or retained is not None:
            from services import enabled_units
            require(permit_id is None and unit in enabled_units(self.host, {unit: units[unit]}),
                    "admission_denied", "Committed starts must be enabled.")
            if selection.admission.disposition is AdmissionDisposition.COMMITTED:
                self._completed(selection)
        else:
            directory = self.runtime / "permits" / contract_uuid(permit_id)
            permit = read_owned(self.host, directory / "permit.json", ValidationPermit.parse)
            closure = read_owned(self.host, directory / "closure.json", ClosureEvidence.parse)
            require(permit.id == permit_id and unit in permit.units, "admission_denied", "Unit has no validation allowance.")
            permit.require_closure(closure, resolution)
            self._validation(selection, permit)
        return resolution

    def admit(self, invocation, *, permit_id=None):
        invocation = HelperInvocation.parse(record_document(invocation))
        with self._lock(shared=True), self._lock("unit-" + invocation.unit.record_key):
            # Before _authorize on purpose: a refused start still frees what earlier starts left.
            # Removing a large view runs under the shared instance lock; an exclusive writer may report admission_busy meanwhile.
            self.reap_exited(invocation)
            resolution = self._authorize(invocation, permit_id)
            self.reap_bases(invocation, resolution)
            if permit_id is not None:
                claim = protected_path(self.host, self.runtime / "permits" / permit_id /
                                       (invocation.unit.record_key + ".claim"), "file")
                if claim.exists():
                    require(claim.read_text() == invocation.process.invocation_id,
                            "admission_allowance_used", "Validation allowance belongs to an earlier invocation.")
                else:
                    atomic_write(claim, invocation.process.invocation_id, mode=0o600)
            receipt = self._receipt(invocation)
            if receipt.exists():
                require(read_owned(self.host, receipt, HelperInvocation.parse) == invocation,
                        "admission_invocation", "Invocation identity cannot change between helper phases.")
            else:
                held = len(self._receipt_entries(invocation.unit))
                require(held < MAX_ADMITTED_INVOCATIONS, "admission_retained",
                        f"Unit {invocation.unit.record_key} holds {held} admission receipts (bound {MAX_ADMITTED_INVOCATIONS}) "
                        "of executors that cannot be proven exited. Reboot the host to clear them.")
                self._write(receipt, invocation)
            return resolution

    def _receipt(self, invocation):
        return self.runtime / "admitted" / invocation.unit.record_key / (invocation.process.invocation_id + ".json")

    def bind_workload(self, invocation, process, *, permit_id=None):
        """Transfer the admitted helper receipt to its observed systemd MainPID."""
        require(process.invocation_id == invocation.process.invocation_id,
                "admission_invocation", "Workload belongs to another service invocation.")
        with self.preparation(invocation, permit_id=permit_id):
            self._write(self._receipt(invocation), replace(invocation, process=process))

    @contextmanager
    def preparation(self, invocation, *, permit_id=None):
        """Recheck a granted invocation without claiming another start allowance."""
        invocation = HelperInvocation.parse(record_document(invocation))
        with self._lock(shared=True), self._lock("unit-" + invocation.unit.record_key):
            resolution = self._authorize(invocation, permit_id)
            require(read_owned(self.host, self._receipt(invocation), HelperInvocation.parse) == invocation,
                    "admission_invocation", "Preparation requires the admitted invocation.")
            if permit_id is not None:
                claim = protected_path(self.host, self.runtime / "permits" / permit_id /
                                       (invocation.unit.record_key + ".claim"), "file")
                require(claim.exists() and claim.read_text() == invocation.process.invocation_id,
                        "admission_allowance_used", "Preparation must use its already-claimed allowance.")
            yield resolution

    def _receipt_entries(self, unit):
        directory = protected_path(self.host, self.runtime / "admitted" / unit.record_key, "directory")
        return [path for path in _entries(directory) if RECEIPT_ENTRY.fullmatch(path.name)]

    def _refused(self, unit):
        raise DeployError("admission_journal", f"Admission evidence of unit {unit.record_key} is unreadable or foreign. "
                          "A host boot clears it.")

    def _record(self, path, parser, unit, identifier):
        """Parse one start record; None when it vanished, a refusal when it matches the grammar but is not ours."""
        try:
            if not stat.S_ISREG(os.lstat(path).st_mode):
                self._refused(unit)
        except FileNotFoundError:
            return None
        try:
            record = read_owned(self.host, path, parser)
        except FileNotFoundError:
            return None
        except (DeployError, KeyError, TypeError, ValueError) as error:
            if isinstance(error, DeployError) and error.code == "admission_missing" and not path.exists():
                return None
            self._refused(unit)
        if record.unit != unit or record.process.invocation_id != identifier:
            self._refused(unit)
        return record

    def _view_bases(self, unit):
        """Resolution bases as remove_copy_runtime enumerates them; other names are not views."""
        from services import ServicePaths
        root = protected_path(self.host, self.host.paths.p("/run/foundry/services/" + unit.instance_id), "directory")
        names = _entries(root)
        bases = []
        for path in names:
            try:
                identifier = contract_uuid(path.name)
            except DeployError:
                continue
            base = self.host.paths.p(ServicePaths.for_unit(unit, identifier).base)
            if base.exists():
                bases.append((identifier, protected_path(self.host, base, "directory")))
        return bases

    def _scan(self, unit, resolution_id, calling=None, *, tolerant=False):
        """Classify every start record of one unit: reapable, retained, debris or refused.

        An invocation is reapable when it is not the caller and its receipt (or, with no receipt, its pin)
        names an executor that is gone. Systemd never starts a unit while an invocation of it is alive, so at an
        `admit` no other live invocation of this unit exists under any resolution. The liveness read is a second
        barrier; it does not cover the window between `admit` and `bind_workload`, when the receipt still names
        the exited admit helper: only that systemd ordering covers it, and the acceptance loop is its proof.
        A view stays only while it is `current` in the base of `resolution_id`: a retained unit starts under its
        origin resolution, which is then the resolution of the start in question.
        A record of another boot names an executor that no longer exists, whatever its pid reads now.
        """
        boot = boot_id(self.host)
        receipts, debris = {}, []
        for path in _entries(protected_path(self.host, self.runtime / "admitted" / unit.record_key, "directory")):
            if RECEIPT_ENTRY.fullmatch(path.name):
                receipts[path.stem] = path
            else:
                mode = _mode(path)
                if mode is not None and not stat.S_ISDIR(mode):
                    debris.append(path)
        pins = {path.stem: path for path in _entries(protected_path(
                    self.host, self.host.paths.p(RUNTIME_PINS) / self.instance_id / unit.record_key, "directory"))
                if RECEIPT_ENTRY.fullmatch(path.name)}
        views, currents = {}, {}
        bases = self._view_bases(unit)
        for resolution, base in bases:
            link = base / "current"
            if link.is_symlink():
                target = CURRENT_VIEW.fullmatch(os.readlink(link))
                if target:
                    currents[resolution] = target.group(1)
            invocations = base / "invocations"
            for path in _entries(protected_path(self.host, invocations, "directory")):
                match = VIEW_ENTRY.fullmatch(path.name)
                mode = _mode(path) if match else None
                if mode is not None:
                    if not stat.S_ISDIR(mode):
                        if tolerant:
                            continue
                        self._refused(unit)
                    views.setdefault(match.group(2), []).append((resolution, path))
        removable = views_removable()
        reapable, blocked, named = set(), False, set()
        for identifier in sorted((set(receipts) | set(pins) | set(views)) - {calling}):
            try:
                record = None
                if identifier in receipts:
                    record = self._record(receipts[identifier], HelperInvocation.parse, unit, identifier)
                if record is None and identifier in pins:
                    record = self._record(pins[identifier], lambda value: HelperInvocation.parse(value["helper"]),
                                          unit, identifier)
            except DeployError as error:
                if not tolerant or error.code != "admission_journal":
                    raise
                continue
            mine = views.get(identifier, ())
            if record is None:
                # Without a receipt or pin only an unfinished removal of this reaper is provably ours.
                if mine and all(path.name.startswith(".reaping-") for _, path in mine):
                    reapable.add(identifier)
            elif (record.boot_id == boot and executor_alive(self.host, record.process)
                  or currents.get(resolution_id) == identifier):
                named.add(record.resolution_id)
                continue
            elif mine and not removable:
                blocked = True
                named.add(record.resolution_id)
            else:
                reapable.add(identifier)
        return UnitRecords(unit, receipts, pins, {k: tuple(v) for k, v in views.items()}, currents,
                           tuple(debris), frozenset(reapable), blocked, tuple(bases), frozenset(named))

    def reap_exited(self, invocation):
        """Remove the receipt, pin and view of every earlier invocation of this unit that has exited.

        Call under the unit lock. Order per invocation (every prefix is readable by every reader): rename
        the view to `.reaping-<id>`, remove it, unlink the receipt, unlink the pin.
        """
        calling = invocation.process.invocation_id
        try:
            records = self._scan(invocation.unit, invocation.resolution_id, calling)
            self._reap(records)
        except OSError:
            _warn("admission_reap_incomplete: earlier start records could not be removed; the start bound is checked against what remains")
            return ()
        if records.blocked:
            _warn("admission_views_kept: this Python cannot remove views safely; earlier invocation views are kept")
        return tuple(sorted(records.reapable))

    def _reap(self, records):
        for identifier in sorted(records.reapable):
            for _, view in sorted(records.view_paths(identifier), key=lambda item: not item[1].name.startswith(".reaping-")):
                pending = view if view.name.startswith(".reaping-") else view.with_name(".reaping-" + identifier)
                if pending is not view:
                    os.rename(view, pending)
                    _fsync_directory(view.parent)
                shutil.rmtree(pending)
                _fsync_directory(view.parent)
            for path in (records.receipts.get(identifier), records.pins.get(identifier)):
                if path is not None:
                    path.unlink(missing_ok=True)
                    _fsync_directory(path.parent)
        for path in records.debris:
            path.unlink(missing_ok=True)
        if records.debris:
            _fsync_directory(records.debris[0].parent)

    def _origin_resolutions(self, unit, resolution_id):
        """Resolutions the retained record of `resolution_id` names as origins of `unit`; none without a record."""
        from contracts import unit_selection_identities
        path = protected_path(self.host, self.durable / "retained" / (contract_uuid(resolution_id) + ".json"), "file")
        if not path.exists():
            return set()
        roles = read_owned(self.host, path, lambda value: value)["roles"]
        origins = dict(zip(unit_selection_identities(self.instance_id, roles), roles.values()))
        return {contract_uuid(origins[unit]["resolution_id"])} if unit in origins else set()

    def reap_bases(self, invocation, resolution):
        """Remove the `/run` base of every older resolution of this unit that nothing alive can name.

        Call under the unit lock after `_authorize`. A base stays when its resolution is the caller's, the
        selected one, an origin of the unit in the retained record of the selected or the previous resolution,
        names a record `_scan` kept, or holds a view of an invocation `_scan` kept. An unreadable or tampered
        retained record keeps every base. A reboot drops every base; `boot` and `install_units` recreate only
        the caller's, selected and origin bases. A partly removed base is read by `_scan` as it is and finished
        by the next admit. One base that cannot be removed does not stop the next: each candidate fails alone,
        and at most `MAX_BASES_REAPED` removals and twice as many candidates are handled per admit. A failure
        never fails the admit.
        """
        if not views_removable():
            return 0
        unit = invocation.unit
        removed = examined = failed = 0
        try:
            selection, _ = self._selection()
            records = self._scan(unit, invocation.resolution_id, invocation.process.invocation_id)
            keep = {invocation.resolution_id, resolution.id} | records.named | self._origin_resolutions(unit, resolution.id)
            if selection.previous_resolution_id is not None:
                keep |= self._origin_resolutions(unit, selection.previous_resolution_id)
            keep |= {viewed for identifier, views in records.views.items() if identifier not in records.reapable
                     for viewed, _ in views}
        except (DeployError, OSError, KeyError, TypeError, ValueError):
            _warn("admission_bases_kept: older resolution bases could not be removed; the start continues")
            return 0
        for candidate, base in records.bases:
            if candidate in keep:
                continue
            if removed == MAX_BASES_REAPED or examined == 2 * MAX_BASES_REAPED:
                break
            examined += 1
            directory = base.parent
            try:
                if not all(stat.S_ISDIR(info.st_mode) for info in (os.lstat(directory), os.lstat(base))):
                    continue
                try:
                    shutil.rmtree(base)
                except FileNotFoundError:
                    pass
                try:
                    _fsync_directory(directory)
                except FileNotFoundError:
                    continue
                removed += 1
                try:
                    os.rmdir(directory)
                except OSError as error:
                    if error.errno not in (errno.ENOTEMPTY, errno.EEXIST, errno.ENOENT):
                        raise
                else:
                    _fsync_directory(directory.parent)
            except FileNotFoundError:
                continue
            except OSError:
                failed += 1
        if failed:
            _warn("admission_bases_kept: older resolution bases could not be removed; the start continues")
        return removed

    def _permit_directories(self):
        directory = protected_path(self.host, self.runtime / "permits", "directory")
        result = []
        for path in _entries(directory):
            try:
                contract_uuid(path.name)
            except DeployError:
                continue
            result.append(path)
        return result

    def _permit_scan(self, operations):
        """Permit directories whose operation is terminal (or that hold no evidence) are reapable."""
        active = self.runtime / "active-permit"
        active = active.read_text() if active.exists() else None
        reapable, retained = [], []
        for path in self._permit_directories():
            mode = _mode(path)
            if mode is None:
                continue
            if path.name == active or not stat.S_ISDIR(mode):
                retained.append(path)
                continue
            operation = None
            for name, parser in (("permit.json", ValidationPermit.parse), ("closure.json", ClosureEvidence.parse)):
                if (path / name).exists():
                    try:
                        operation = read_owned(self.host, path / name, parser).operation_id
                    except (DeployError, KeyError, TypeError, ValueError):
                        pass
                    break
            else:
                reapable.append(path)
                continue
            if operation in operations and operations[operation]["outcome"] in TERMINAL_OUTCOMES:
                reapable.append(path)
            else:
                retained.append(path)
        return reapable, retained

    def _reap_permits(self, operations):
        """A terminal operation can never validate a permit again, so claims no longer matter."""
        try:
            for path in self._permit_scan(operations)[0]:
                (path / "permit.json").unlink(missing_ok=True)
                _fsync_directory(path)
                names = sorted(entry.name for entry in path.iterdir())
                for name in sorted(names, key=lambda item: item == "closure.json"):
                    (path / name).unlink()
                _fsync_directory(path)
                path.rmdir()
                _fsync_directory(path.parent)
        except OSError:
            _warn("admission_reap_incomplete: earlier permits could not be removed; the permit bound is checked against what remains")

    def require_start_capacity(self, inventory, starting, *, new_cleanup_owner=False):
        """Refuse before anything is stopped when a later start would meet a bound after reaping."""
        from runtime_config import MAX_SERVICE_VIEWS
        from topology import ExecutableRole
        if new_cleanup_owner:
            owners = self.cleanup_records()
            require(len(owners) < 1024, "operation_cleanup",
                    f"The instance has used its lifetime bound of 1024 cleanup owners ({len(owners)} exist); nothing was stopped. "
                    "Only the framework maintainer can clear them.")
        for unit in sorted(starting, key=lambda item: item.record_key):
            records = self._scan(unit, inventory.resolution.id)
            held = [path for identifier, path in records.receipts.items() if identifier not in records.reapable]
            require(len(held) < MAX_ADMITTED_INVOCATIONS, "admission_retained",
                    f"Unit {unit.record_key} holds {len(held)} admission receipts (bound {MAX_ADMITTED_INVOCATIONS}) "
                    "of executors that cannot be proven exited; nothing was stopped. Reboot the host to clear them.")
            if isinstance(inventory.roles[unit.role], ExecutableRole):
                views = [1 for identifier, items in records.views.items() if identifier not in records.reapable
                         for resolution, _ in items if resolution == inventory.resolution.id]
                require(len(views) < MAX_SERVICE_VIEWS, "service_preparation_retained",
                        f"Unit {unit.record_key} holds {len(views)} prepared views (bound {MAX_SERVICE_VIEWS}) "
                        "of executors that cannot be proven exited; nothing was stopped. Reboot the host to clear them.")
        if starting:
            operations = self._operations() if (self.durable / "operations").exists() else {}
            retained = self._permit_scan(operations)[1]
            require(len(retained) < MAX_PERMITS, "admission_retained",
                    f"The instance holds {len(retained)} validation permits (bound {MAX_PERMITS}) of unfinished operations; "
                    "nothing was stopped. Run ACTION=reconcile for the unfinished operation, or reboot the host.")


def _block(used, reclaimable, bound):
    return {"used": used, "reclaimable": reclaimable, "bound": bound}


def use(host, instance_id, inventory):
    """What each start bound holds, by the classifier the reaper and the preflight use."""
    from runtime_config import MAX_SERVICE_VIEWS
    store = AdmissionStore(host, instance_id)
    operations = store._operations() if (store.durable / "operations").exists() else {}
    units = {}
    for unit in sorted(inventory.units, key=lambda item: item.record_key):
        records = store._scan(unit, inventory.resolution.id, tolerant=True)
        used = [i for i in records.receipts if i not in records.reapable]
        retained, reclaimable = {}, 0
        for identifier, items in records.views.items():
            for resolution, _ in items:
                if identifier in records.reapable:
                    reclaimable += 1
                else:
                    retained[resolution] = retained.get(resolution, 0) + 1
        units[unit.record_key] = {
            "receipts": _block(len(used), len(records.receipts) - len(used), MAX_ADMITTED_INVOCATIONS),
            "views": _block(max(retained.values(), default=0), reclaimable, MAX_SERVICE_VIEWS)}
    reapable, retained = store._permit_scan(operations)
    count = lambda name: len(_entries(store.durable / name))
    return {"units": units, "permits": _block(len(retained), len(reapable), MAX_PERMITS),
            "operations": _block(count("operations"), 0, 1024), "cleanup_owners": _block(count("cleanup"), 0, 1024)}


def use_high(block):
    """Entries at three quarters of their bound; a healthy host holds one or two per unit."""
    named = [(f"{key} {name}", item) for key, unit in block["units"].items() for name, item in unit.items()]
    named += [(name.replace("_", " "), block[name]) for name in ("permits", "operations", "cleanup_owners")]
    return [f"{label}: {item['used']} of {item['bound']}" for label, item in named if item["used"] * 4 >= item["bound"] * 3]
