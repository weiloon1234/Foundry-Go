"""Feature release retention after a fresh, durably completed activation."""
from contextlib import ExitStack, contextmanager
from dataclasses import dataclass, field
from enum import Enum
import os
from pathlib import Path
import re
import stat
import time
import uuid

import admission
import feature_lifecycle
import operations
import payload_inventory as payload
import release
import services
from contracts import (ClosureEvidence, DeployError, Deployment, HelperInvocation, MAX_JSON, RuntimeResolution,
                       SERVICE_ROLES,
                       UnitIdentity, ValidationPermit, canonical_digest, contract_uuid, identity, is_feature,
                       open_directory, record_document, require, unit_name, valid_uuid)
from host import CommandTimeout, ObservationBudget, OperationTimeout, wall_clock_budget
from topology import parse_profile, parse_topology

PASS_SECONDS = 15
SCAN_SECONDS = 10
MAX_JOBS = 4
NO_INVOCATION = "0" * 32
SETTLED_FIELDS = "Id,LoadState,ActiveState,SubState,MainPID,ControlPID,Job,ControlGroup"
INVOCATION_FIELDS = SETTLED_FIELDS + ",InvocationID"
SETTLED_STATES = {
    "workload": {("active", "running"): "origin", ("inactive", "dead"): "stopped", ("failed", "*"): "stopped"},
    "boot": {("active", "exited"): "stopped", ("inactive", "dead"): "stopped", ("failed", "*"): "stopped"},
    "open": {("inactive", "dead"): "stopped", ("failed", "*"): "stopped"},
}


class Reason(str, Enum):
    LOCK_BUSY = "lock_busy"
    LOCK_UNAVAILABLE = "lock_unavailable"
    OWNER_CHANGED = "owner_changed"
    TOOLS_CHANGED = "tools_changed"
    OPERATION_PENDING = "operation_pending"
    COMPLETION_UNPROVED = "completion_unproved"
    RECOVERY_PENDING = "recovery_pending"
    RELEASE_INVENTORY = "release_inventory"
    SELECTION_UNREADABLE = "selection_unreadable"
    LAUNCH_UNREADABLE = "launch_unreadable"
    COORDINATOR_UNSETTLED = "coordinator_unsettled"
    UNIT_ROWS_UNREADABLE = "unit_rows_unreadable"
    UNIT_UNSETTLED = "unit_unsettled"
    STOP_UNPROVED = "stop_unproved"
    UNIT_ORIGIN_UNPROVED = "unit_origin_unproved"
    GENERATION_UNREADABLE = "generation_unreadable"
    RETAINED_UNREADABLE = "retained_unreadable"
    BOOT_UNREADABLE = "boot_unreadable"
    REVIEW_UNRESOLVED = "review_unresolved"
    PERMIT_UNPROVED = "permit_unproved"
    MOUNT_TABLE = "mount_table"
    MANIFEST_UNPROVED = "manifest_unproved"
    MAPS_INVENTORY = "maps_inventory"
    DECLARATION_UNPROVED = "declaration_unproved"
    DETACH_PARENT = "detach_parent"
    DETACHED_INVENTORY = "detached_inventory"
    BUDGET_EXPIRED = "budget_expired"
    INVENTORY_LIMIT = "inventory_limit"
    DETACH_FAILED = "detach_failed"
    REMOVAL_FAILED = "removal_failed"
    COLLECTOR_ERROR = "collector_error"


@dataclass
class Result:
    removed: int = 0
    remaining_removable: int | None = None
    detached: int = 0
    reason: Reason | None = None
    maps_reached: bool = False
    maps_removed: int | None = 0

    def incomplete(self, reason):
        if self.reason is None:
            self.reason = reason

    def block(self):
        block = dict(removed=self.removed, remaining_removable=self.remaining_removable, detached=self.detached,
                     inventory_incomplete=self.reason is not None)
        if self.reason is not None:
            block["reason"] = self.reason.value
        if self.maps_reached:
            block["maps_removed"] = self.maps_removed
        return block


class Refusal(Exception):
    def __init__(self, reason):
        super().__init__(reason.value)
        self.reason = reason


@contextmanager
def evidence(reason):
    try:
        yield
    except (Refusal, OperationTimeout, payload.InventoryLimit):
        raise
    except Exception as error:
        raise Refusal(reason) from error


def proved(condition):
    require(condition, "retention_evidence", "Release retention requires complete owned evidence.")


def registered_entry(host, request, owner):
    with evidence(Reason.OWNER_CHANGED):
        registry = host.read_registry()
        profile = request["profile"]
        entry = registry["instances"][profile["instance_id"]]
        registered = entry["profile"]
        expected = identity(request["project"], profile)
        proved(is_feature(entry) and registered["instance_id"] == profile["instance_id"]
               and registry["host_id"] == profile["host"]["host_id"]
               and release.legacy_profile(registered) == release.legacy_profile(profile)
               and all(entry[key] == value for key, value in expected.items() if key != "allocations")
               and all(entry["allocations"][key] == value for key, value in expected["allocations"].items()))
    with evidence(Reason.TOOLS_CHANGED):
        tools = registry["tools"]
        proved(not tools["upgrade_operation"] and tools["bundle_sha256"] == owner["bundle_sha256"]
               and Path(__file__).resolve().parents[1] == host.paths.p(tools["active_path"]))
    return entry


def unit_observations(host, names, properties, deadline):
    timeout = deadline - time.monotonic()
    if timeout <= 0:
        raise OperationTimeout("Release retention observation expired")
    response = host.run(["systemctl", "show", "--all", "--property=" + properties, "--no-pager", *names],
                        timeout=timeout, check=False)
    proved(response.returncode == 0 and len(response.stdout) <= MAX_JSON)
    fields = set(properties.split(","))
    rows = {}
    for block in response.stdout.strip("\n").split("\n\n"):
        row = {}
        for line in block.splitlines():
            key, sep, value = line.partition("=")
            proved(sep and key in fields and key not in row)
            row[key] = value
        proved(row.keys() == fields and row["Id"] in names and row["Id"] not in rows
               and row["LoadState"] in ("loaded", "not-found")
               and all(re.fullmatch(r"[0-9]+", row[key]) for key in ("MainPID", "ControlPID")))
        rows[row["Id"]] = row
    proved(rows.keys() == set(names))
    return rows


def require_settled(host, row, kind):
    allowed = SETTLED_STATES[kind]
    state = (row["ActiveState"], row["SubState"])
    rule = allowed.get(state, allowed.get((row["ActiveState"], "*")))
    proved(rule is not None and row["SubState"] and row["Job"] in ("", "0")
           and (row["LoadState"] == "loaded" or kind == "workload" and state == ("inactive", "dead")))
    group = row["ControlGroup"]
    if rule == "origin":
        proved(row["ControlPID"] == "0")
        proved(not group or group.startswith("/") and group != "/" and ".." not in group.split("/"))
        return True

    with evidence(Reason.STOP_UNPROVED):
        # The allowlist has already classified the boot oneshot's active/exited state as stopped.
        stopped = {**row, "ActiveState": "inactive"} if row["ActiveState"] == "active" else row
        services._empty_processes(host, stopped)
        if group:
            # cgroup v2 reports live processes across the whole subtree.
            events = admission.protected_path(host, host.paths.p("/sys/fs/cgroup" + group) / "cgroup.events", "file")
            with events.open("rb") as stream:
                data = stream.read(4097)
            proved(len(data) <= 4096 and data.endswith(b"\n"))
            fields = {}
            for line in data.split(b"\n")[:-1]:
                match = re.fullmatch(rb"([a-z_][a-z0-9_]*) ([0-9]+)", line)
                proved(match is not None and match[1] not in fields)
                fields[match[1]] = match[2]
            proved(fields.get(b"populated") == b"0" and fields.get(b"frozen", b"0") in (b"0", b"1"))
    return False


class ReaderRoots:
    def __init__(self, scan, entry, store, result, canonical_names):
        self.scan = scan
        self.host = scan.host
        self.entry = entry
        self.store = store
        self.result = result
        self.versions = set()
        self.launches = {}
        self.spec_digests = {}
        self.application = entry["allocations"]["paths"]["application"]
        self.releases_prefix = self.application + "/releases/"
        self.canonical_names = canonical_names

    def keep_launch(self, inventory, launch):
        proved(inventory.profile.instance_id == self.store.instance_id
               and release.legacy_profile(inventory.profile.projection()) == release.legacy_profile(self.entry["profile"]))
        self.versions.add(inventory.deployment.release)
        # Current paths resolve to the separately pinned current selection. Traverse decoded
        # strings so argv, environment declarations and bindings have the same path rules.
        pending = [launch]
        while pending:
            self.scan.checkpoint()
            value = pending.pop()
            if isinstance(value, dict):
                keys = sorted(value, reverse=True)
                pending.extend(keys)
                pending.extend(value[key] for key in keys)
            elif isinstance(value, list):
                pending.extend(value)
            elif isinstance(value, str) and self.releases_prefix in value:
                for name in sorted(self.canonical_names - self.versions):
                    self.scan.checkpoint()
                    if self.releases_prefix + name in value:
                        self.versions.add(name)

    def launch(self, identifier):
        if identifier not in self.launches:
            with evidence(Reason.LAUNCH_UNREADABLE):
                inventory, document = feature_lifecycle.load_resolution(self.host, self.entry, identifier)
                self.scan.checkpoint()
                proved(inventory.resolution.id == identifier)
                self.keep_launch(inventory, document)
                self.launches[identifier] = inventory
        return self.launches[identifier]

    def spec(self, resolution, unit, checksum):
        key = (resolution, unit)
        if key not in self.spec_digests:
            inventory = self.launch(resolution)
            self.spec_digests[key] = canonical_digest(record_document(inventory.specs[unit]))
        proved(self.spec_digests[key] == checksum)

    def selection(self, request, owner, receipt, journal, cleanup):
        with evidence(Reason.OWNER_CHANGED):
            identifier = request["operation_id"]
            root = operations.directory(self.host, identifier)
            read = self.scan.read
            saved = read(root / "request.json", private=True)
            owned = read(root / "owner.json", private=True)
            proved(saved == request and type(saved["schema"]) is int and request["schema"] == 1
                   and request["action"] == "activate" and type(owned["schema"]) is int and owned == owner == {
                       "schema": 1, "operation_id": identifier, "instance_id": self.store.instance_id,
                       "bundle_sha256": owner["bundle_sha256"], "request_sha256": canonical_digest(saved)})
        with evidence(Reason.OPERATION_PENDING):
            proof = cleanup[identifier]
            proved(proof["status"] == "complete" and proof["invocation_id"] != NO_INVOCATION
                   and all(row["status"] == "complete" for row in cleanup.values())
                   and all(row["outcome"] in admission.TERMINAL_OUTCOMES for row in journal.values()))
        with evidence(Reason.COMPLETION_UNPROVED):
            result = read(root / "result.json", private=True)
            proved(result == receipt and operations.completion(self.host, self.entry, proof))
            self.scan.checkpoint()
        with evidence(Reason.SELECTION_UNREADABLE):
            selection, resolution = self.store._selection()
            self.scan.checkpoint()
            state = self.host.load_state(self.entry)
            self.scan.checkpoint()
            current = release.current_version(self.host, self.entry)
            self.scan.checkpoint()
            inventory = self.launch(resolution.id)
            proved(inventory.resolution == resolution and state["current"]["version"] == current
                   == inventory.deployment.release == result["version"] == state["last_attempt"]["release"]
                   == journal[identifier]["release"]
                   and all(state["last_attempt"][field] == journal[identifier][field] for field in ("id", "action"))
                   and result["instance"] == self.entry["name"] and result["profile_update"] == self.entry["profile"])
            self.versions.add(current)
            previous = state["previous"]
            if previous is not None:
                self.versions.add(previous["version"])
            # The state and resolution can retain different previous releases.
            prior = self.launch(selection.previous_resolution_id) if selection.previous_resolution_id else None
        # The verified last-attempt release is the current release too.
        return inventory, prior, current, previous["version"] if previous is not None else None

    def retained(self, inventory):
        records = self.store._retained_records(inventory.resolution)
        self.scan.checkpoint()
        for unit, row in sorted(records.items()):
            self.scan.checkpoint()
            checksum = row["unit_spec_sha256"]
            self.spec(inventory.resolution.id, unit, checksum)
            self.spec(row["resolution_id"], unit, checksum)
            evidence = ClosureEvidence.parse(row["closure"])
            proved(unit in evidence.units)
            if row["invocation"] is not None:
                invocation = HelperInvocation.parse(row["invocation"])
                proved(invocation.unit == unit and invocation.resolution_id == row["resolution_id"]
                       and invocation.unit_spec_sha256 == checksum)
        return records

    def boot(self, inventory, origins, boot):
        raw = self.scan.optional(self.store.runtime / "boot.json")
        if raw is not None:
            evidence = ClosureEvidence.parse(raw)
            proved(all(unit.instance_id == self.store.instance_id for unit in evidence.units))
            if evidence.boot_id == boot:
                for unit, spec in sorted(inventory.specs.items()):
                    self.scan.checkpoint()
                    origin = origins.get(unit)
                    retained = self.store.retained_closure(origin, canonical_digest(record_document(spec))) if origin else None
                    self.store.require_boot_scope(evidence, boot, inventory.resolution, unit, retained)

    def reviews(self, journal, cleanup, recovered_operation):
        for version, document, resolutions in payload.review_targets(
                self.scan, self.entry, self.store, journal, cleanup, recovered_operation=recovered_operation):
            if version is not None:
                self.versions.add(version)
            if document is not None:
                topology = parse_topology(document["topology"])
                embedded = services.UnitInventory(self.entry["name"], topology, parse_profile(document["profile"], topology),
                                                  Deployment.parse(document["deployment"]), RuntimeResolution.parse(document["resolution"]))
                proved(version is None or version == embedded.deployment.release)
                self.keep_launch(embedded, document)
            for identifier in resolutions:
                self.launch(identifier)

    def generations(self):
        disk, loaded = services.unit_generations(self.host, self.entry, checkpoint=self.scan.checkpoint)
        self.scan.checkpoint()
        records = {}
        units = set()
        references = set(disk.values()) | set(loaded.values())
        for ref in sorted(references, key=lambda ref: (ref.unit, ref.resolution, ref.bundle, ref.spec)):
            self.scan.checkpoint()
            self.spec(ref.resolution, ref.unit, ref.spec)
            if ref.filename not in records:
                path = self.store.durable / "generations" / ref.filename
                records[ref.filename] = self.scan.read(path, private=True)
            record = records[ref.filename]
            unit, resolution = UnitIdentity.parse(record["unit"]), contract_uuid(record["resolution_id"])
            proved(unit == ref.unit and record["launch_file"] in self.start_records(unit, resolution))
            self.spec(resolution, unit, ref.spec)
            units.add(unit)
        return units

    def start_records(self, unit, resolution):
        """A role with a separate account starts from its descriptor (services.start_record)."""
        return tuple(f"{self.application}/runtime/{resolution}/{name}.json" for name in ("launch", unit.record_key))

    def invocations(self, units, boot):
        pins = self.host.paths.p(admission.RUNTIME_PINS) / self.store.instance_id
        receipts = self.store.runtime / "admitted"
        views = self.host.paths.p("/run/foundry/services") / self.store.instance_id
        unit_roots = [pins, receipts]
        for path in self.scan.entries(views):
            if valid_uuid(path.name):
                unit_roots.append(path)
        for directory in unit_roots:
            for path in self.scan.entries(directory):
                units.add(UnitIdentity.from_record_key(self.store.instance_id, path.name))
                proved(stat.S_ISDIR(admission._mode(path) or 0))
        coordinators, _, prefix = services._generation_names(self.entry)
        names = {unit: (unit_name(self.entry["name"], unit.role) if unit.role in SERVICE_ROLES
                        else f"{prefix}{unit.role}@{unit.ordinal}.service") for unit in sorted(units)}
        queried = sorted(set(names.values()) | coordinators.keys())
        observed = {}
        for start in range(0, len(queried), 64):
            with evidence(Reason.UNIT_ROWS_UNREADABLE):
                observed.update(unit_observations(self.host, queried[start:start + 64], INVOCATION_FIELDS, self.scan.deadline))
            self.scan.checkpoint()
        running = {}
        for name, row in sorted(observed.items()):
            with evidence(Reason.COORDINATOR_UNSETTLED if name in coordinators else Reason.UNIT_UNSETTLED):
                needs_origin = require_settled(self.host, row, coordinators.get(name, "workload"))
            self.scan.checkpoint()
            invocation = row["InvocationID"]
            if invocation in ("", NO_INVOCATION):
                proved(not needs_origin)
            else:
                proved(re.fullmatch(r"[a-f0-9]{32}", invocation))
                if needs_origin:
                    running[name] = invocation
        for unit, name in names.items():
            self.unit_invocations(unit, pins / unit.record_key, receipts / unit.record_key, running.get(name), boot)

    def unit_invocations(self, unit, pins, receipts, running, boot):
        def pin(value):
            record = HelperInvocation.parse(value["helper"])
            proved(value["launch_file"] in self.start_records(record.unit, record.resolution_id))
            return record

        records, views, current = {}, {}, set()
        for directory, parser in ((pins, pin), (receipts, HelperInvocation.parse)):
            for path in self.scan.entries(directory):
                if admission.RECEIPT_ENTRY.fullmatch(path.name):
                    record = self.store._record(path, parser, unit, path.stem)
                    self.scan.checkpoint()
                    if record is not None:
                        try:
                            alive = record.boot_id == boot and admission.executor_alive(self.host, record.process, strict=True)
                        except (OSError, DeployError):
                            alive = True
                            self.result.incomplete(Reason.UNIT_ORIGIN_UNPROVED)
                        self.scan.checkpoint()
                        records.setdefault(path.stem, []).append((record, alive))
        bases = self.store._view_bases(unit)
        self.scan.checkpoint()
        for resolution, base in sorted(bases):
            self.scan.checkpoint()
            link = base / "current"
            mode = admission._mode(link)
            if mode is not None:
                proved(stat.S_ISLNK(mode))
                match = admission.CURRENT_VIEW.fullmatch(os.readlink(link))
                proved(match is not None)
                current.add((match[1], resolution))
            for path in self.scan.entries(base / "invocations"):
                match = admission.VIEW_ENTRY.fullmatch(path.name)
                if match and admission._mode(path) is not None:
                    proved(stat.S_ISDIR(admission._mode(path) or 0))
                    views.setdefault(match[2], set()).add(resolution)
        proved(running is None or running in records or running in views)
        current_invocations = {invocation for invocation, _ in current}
        for invocation, resolution in sorted(current):
            views.setdefault(invocation, set()).add(resolution)
        for identifier in sorted(records.keys() | views.keys()):
            self.scan.checkpoint()
            copies = records.get(identifier, ())
            resolutions = views.get(identifier, set())
            scopes = {(r.boot_id, r.resolution_id, r.unit_spec_sha256) for r, _ in copies}
            active = identifier == running
            live = active or any(alive for _, alive in copies)
            conflict = len(scopes) > 1 or bool(copies and resolutions - {r.resolution_id for r, _ in copies})
            if active:
                proved(not conflict and len(resolutions) <= 1 and all(r.boot_id == boot for r, _ in copies))
            if conflict:
                self.result.incomplete(Reason.UNIT_ORIGIN_UNPROVED)
            if live or conflict or identifier in current_invocations:
                for record, _ in copies:
                    self.spec(record.resolution_id, unit, record.unit_spec_sha256)
            if live or conflict or not copies or identifier in current_invocations:
                for resolution in sorted(resolutions):
                    inventory = self.launch(resolution)
                    if active:
                        proved(unit in inventory.specs)

    def permits(self, journal, boot):
        active_path = admission.protected_path(self.host, self.store.runtime / "active-permit", "file")
        active = None
        if admission._mode(active_path) is not None:
            with active_path.open() as stream:
                active = contract_uuid(stream.read(37))
        found = False
        directories = self.store._permit_directories()
        self.scan.checkpoint()
        for path in sorted(directories):
            self.scan.checkpoint()
            admission.protected_path(self.host, path, "directory")
            permit_raw = self.scan.optional(path / "permit.json")
            closure_raw = self.scan.optional(path / "closure.json")
            closure = ClosureEvidence.parse(closure_raw) if closure_raw is not None else None
            if permit_raw is None:
                proved(path.name != active)
                continue
            permit = ValidationPermit.parse(permit_raw)
            proved(permit.id == path.name and closure is not None
                   and all(unit.instance_id == self.store.instance_id for unit in permit.units))
            found |= path.name == active
            if path.name == active or permit.boot_id == boot and admission.executor_alive(self.host, permit.executor, strict=True):
                permit.require_closure(closure, self.launch(permit.resolution_id).resolution)
            else:
                proved(permit.operation_id not in journal or journal[permit.operation_id]["outcome"] in admission.TERMINAL_OUTCOMES)
            self.scan.checkpoint()
        proved(active is None or found)


def _mount_point(line):
    proved(re.search(rb"[\x00-\x1f\x7f]", line) is None)
    left, separator, _ = line.partition(b" - ")
    fields = left.split(maxsplit=5)
    proved(separator and len(fields) == 6 and fields[0].isdigit() and fields[1].isdigit()
           and re.fullmatch(rb"[0-9]+:[0-9]+", fields[2]))

    def decode(match):
        proved(match[1] is not None)
        return bytes((int(match[1], 8),))

    # show_mountinfo escapes only space, tab, newline and backslash in field 5.
    point = re.sub(rb"\\(040|011|012|134)|\\", decode, fields[4])
    proved(point.startswith(b"/") and b"\x00" not in point)
    proved(point == b"/" or all(part not in (b"", b".", b"..") for part in point[1:].split(b"/")))
    return Path(os.fsdecode(point))


def mounted_paths(scan):
    path = scan.host.paths.p("/proc/self/mountinfo")
    with path.open("rb") as stream:
        data = stream.read(MAX_JSON + 1)
    proved(data.endswith(b"\n") and len(data) <= MAX_JSON)
    mounts = set()
    for line in data.split(b"\n")[:-1]:
        scan.checkpoint()
        mounts.add(_mount_point(line))
    return mounts


def file_identity(info):
    return (info.st_dev, info.st_ino)


@dataclass
class MapEvidence:
    entry: dict
    current: str | None = None
    previous: str | None = None
    canonical: dict[Path, bool] = field(default_factory=dict)
    mounts: set[Path] = field(default_factory=set)
    manifests: dict[Path, dict | None] = field(default_factory=dict)

    def manifest(self, scan, path):
        with evidence(Reason.MANIFEST_UNPROVED):
            if path not in self.manifests:
                self.manifests[path] = None
                self.manifests[path] = payload.release_manifest(scan, self.entry, path)
            manifest = self.manifests[path]
            proved(manifest is not None)
            return manifest


def canonical_releases(scan, entry, maps):
    parent = admission.protected_path(scan.host, scan.host.paths.opt(entry["name"]) / "releases", "directory")
    canonical = []
    for path, info in payload.version_entries(scan, parent):
        maps.canonical[path] = stat.S_ISDIR(info.st_mode)
        if maps.canonical[path]:
            canonical.append((path, file_identity(info)))
    return sorted(canonical, reverse=True)


def eligible(scan, entry, canonical, versions, result, maps):
    with evidence(Reason.MOUNT_TABLE):
        maps.mounts = mounted_paths(scan)
    window = entry["profile"]["retention"]["server_releases"]
    jobs = []
    for path, observed in reversed(canonical[window:]):
        scan.checkpoint()
        if path.name in versions or any(mount.is_relative_to(path) for mount in maps.mounts):
            continue
        try:
            manifest = maps.manifest(scan, path)
            with evidence(Reason.DECLARATION_UNPROVED):
                payload.attest_declaration(scan, entry, manifest)
        except Refusal as refusal:
            result.incomplete(refusal.reason)
            continue
        jobs.append((path, observed))
    return jobs


def scan_pass(host, request, owner, receipt, scan, result, deadline):
    import recover
    entry = registered_entry(host, request, owner)
    scan.checkpoint()
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    with evidence(Reason.OPERATION_PENDING):
        journal = store._operations()
        scan.checkpoint()
        cleanup = store.cleanup_records()
        scan.checkpoint()
    with evidence(Reason.RECOVERY_PENDING):
        replacement_path = admission.protected_path(host, host.paths.p(recover.JOURNAL), "file")
        replacement_present = admission._mode(replacement_path) is not None
        replacement = recover._load(host)
        scan.checkpoint()
        proved((replacement is None and not replacement_present)
               or isinstance(replacement, dict) and replacement["phase"] == "complete")
        recovered_operation = contract_uuid(replacement["intent"]["operation_id"]) if replacement else None
    with evidence(Reason.RELEASE_INVENTORY):
        maps = MapEvidence(entry)
        canonical = canonical_releases(scan, entry, maps)
    roots = ReaderRoots(scan, entry, store, result, {path.name for path, _ in canonical})
    inventory, prior, maps.current, maps.previous = roots.selection(request, owner, receipt, journal, cleanup)
    names = services.admission_units(store.instance_id)
    with evidence(Reason.COORDINATOR_UNSETTLED):
        for name, row in sorted(unit_observations(host, names, SETTLED_FIELDS, deadline).items()):
            require_settled(host, row, "boot" if name == names[0] else "open")
            scan.checkpoint()
    with evidence(Reason.DETACH_PARENT):
        parent = payload.detach_parent(host, entry)
    with evidence(Reason.BOOT_UNREADABLE):
        boot = admission.boot_id(host)
        scan.checkpoint()
    with evidence(Reason.GENERATION_UNREADABLE):
        units = roots.generations() | inventory.units.keys()
    with evidence(Reason.RETAINED_UNREADABLE):
        if prior is not None:
            units.update(prior.units)
            roots.retained(prior)
        origins = roots.retained(inventory)
    with evidence(Reason.BOOT_UNREADABLE):
        roots.boot(inventory, origins, boot)
    with evidence(Reason.REVIEW_UNRESOLVED):
        roots.reviews(journal, cleanup, recovered_operation)
    with evidence(Reason.UNIT_ORIGIN_UNPROVED):
        roots.invocations(units, boot)
    with evidence(Reason.PERMIT_UNPROVED):
        roots.permits(journal, boot)
    return parent, eligible(scan, entry, canonical, roots.versions, result, maps), maps


def _detach(host, source, parent, observed, result, jobs, deadline):
    target = parent / (source.name + "." + uuid.uuid4().hex)
    try:
        source = admission.protected_path(host, source, "directory")
        parent = admission.protected_directory(host, parent, 0o700)
        proved(admission._mode(target) is None and parent.stat().st_dev == observed[0])
        info = source.lstat()
        proved(stat.S_ISDIR(info.st_mode) and file_identity(info) == observed)
        if time.monotonic() >= deadline:
            raise OperationTimeout("Release retention rename deadline expired")
        source.rename(target)
        admission._fsync_directory(parent)
        admission._fsync_directory(source.parent)
        jobs.append((target, observed))
    except payload.METADATA_ERRORS as error:
        result.incomplete(Reason.BUDGET_EXPIRED if isinstance(error, OperationTimeout) else Reason.DETACH_FAILED)
        try:
            canonical = source.lstat()
        except FileNotFoundError:
            try:
                info = target.lstat()
                proved(stat.S_ISDIR(info.st_mode) and file_identity(info) == observed)
            except payload.METADATA_ERRORS:
                result.remaining_removable = None
                return
        except OSError:
            result.remaining_removable = None
            return
        else:
            if not stat.S_ISDIR(canonical.st_mode) or file_identity(canonical) != observed:
                result.remaining_removable = None
            return
    if result.remaining_removable is not None:
        result.remaining_removable -= 1
    result.detached += 1


def unlink_contents(directory, device):
    with os.scandir(directory) as entries:
        for entry in entries:
            info = entry.stat(follow_symlinks=False)
            if not stat.S_ISDIR(info.st_mode):
                os.unlink(entry.name, dir_fd=directory)
                continue
            with open_directory(entry.name, dir_fd=directory) as child:
                opened = os.fstat(child)
                proved(opened.st_dev == device and file_identity(opened) == file_identity(info))
                unlink_contents(child, device)
                proved(file_identity(os.stat(entry.name, dir_fd=directory, follow_symlinks=False)) == file_identity(opened))
                os.rmdir(entry.name, dir_fd=directory)


def delete_detached(path, observed, result):
    with open_directory(path.parent) as parent, open_directory(path.name, dir_fd=parent) as directory:
        proved(file_identity(os.fstat(directory)) == observed)
        unlink_contents(directory, observed[0])
        proved(file_identity(os.stat(path.name, dir_fd=parent, follow_symlinks=False)) == observed)
        os.rmdir(path.name, dir_fd=parent)
        result.detached -= 1
        os.fsync(parent)
        result.removed += 1


def copied_map_keys(scan, destination):
    """Stream the service-owned directory without following links in the listing."""
    keys = set()
    with ExitStack() as stack:
        scan.checkpoint()
        try:
            root = stack.enter_context(open_directory(destination))
        except FileNotFoundError:
            return keys
        with os.scandir(root) as entries:
            for index, entry in enumerate(entries):
                scan.checkpoint()
                proved(index < admission.MAX_ENTRIES)
                if release.valid_version(entry.name) and stat.S_ISDIR(entry.stat(follow_symlinks=False).st_mode):
                    keys.add(entry.name)
    return keys


def collect_maps(scan, maps, jobs, result):
    host = scan.host
    name = maps.entry["name"]
    destination = host.paths.data(name) / "private-source-maps"
    releases = host.paths.opt(name) / "releases"
    with evidence(Reason.RELEASE_INVENTORY):
        proved(maps.current is not None and maps.canonical.get(releases / maps.current)
               and all(maps.canonical.values()) and stat.S_ISDIR(admission._mode(releases) or 0))
        if maps.previous is not None:
            previous = releases / maps.previous
            proved(previous in maps.canonical or admission._mode(previous) is None)
    with evidence(Reason.MAPS_INVENTORY):
        proved(destination not in maps.mounts)
        keys = copied_map_keys(scan, destination)
    detached = {path.name.rsplit(".", 1)[0] for path, _ in jobs}
    remaining = sorted(path for path in maps.canonical if path.name not in detached)
    keys.difference_update(path.name for path in remaining)
    scan.checkpoint()
    if not keys:
        return
    depth = len(destination.parts)
    for mount in maps.mounts:
        scan.checkpoint()
        if mount.is_relative_to(destination):
            keys.discard(mount.parts[depth])
    if not keys:
        return
    for path in remaining:
        scan.checkpoint()
        for member in maps.manifest(scan, path)["files"]:
            scan.checkpoint()
            namespace, separator, rest = member.partition("/")
            if separator and namespace == "private-source-maps":
                key, separator, filename = rest.partition("/")
                if separator and filename:
                    keys.discard(key)
    if not keys:
        return
    selected = sorted(keys)[:release.MAP_PRUNE_LIMIT]
    with evidence(Reason.RELEASE_INVENTORY):
        confirmation = payload.Observation(host, scan.deadline)
        try:
            confirmed = {path for path, _ in payload.version_entries(confirmation, releases)}
            confirmation.checkpoint()
        except (payload.InventoryLimit, OperationTimeout) as error:
            raise Refusal(Reason.RELEASE_INVENTORY) from error
        proved(confirmed == set(remaining))
    with evidence(Reason.REMOVAL_FAILED):
        descriptor = host.host_lock_fd
        proved(descriptor is not None)
        command = release.map_command(host, name, "prune-runtime-maps", str(destination), "--only", *selected)
        env = {release.MAP_PRUNE_LOCK_ENV: str(descriptor), release.MAP_PRUNE_DEADLINE_ENV: str(scan.deadline)}
        timeout = scan.deadline - time.monotonic()
        if timeout <= 0:
            raise OperationTimeout("Source-map pruning deadline expired.")
        result.maps_removed = None
        try:
            child = host.run(command, env=env, timeout=timeout, pass_fds=(descriptor,), check=False)
        except CommandTimeout as error:
            raise OperationTimeout("Source-map pruning deadline expired.") from error
        if child.returncode == release.MAP_PRUNE_TIMEOUT:
            raise OperationTimeout("Source-map pruning deadline expired.")
        proved(child.returncode == 0 and re.fullmatch(r"[0-9]\n", child.stdout)
               and int(child.stdout) <= len(selected))
        result.maps_removed = int(child.stdout)


def collect(host, request, owner, receipt):
    result = Result()
    jobs = []
    maps_reason = None
    deadline = time.monotonic() + PASS_SECONDS
    try:
        with ExitStack() as locks:
            with evidence(Reason.LOCK_UNAVAILABLE), wall_clock_budget(PASS_SECONDS):
                try:
                    locks.enter_context(host.lock("host", timeout=0))
                    locks.enter_context(host.lock(request["profile"]["instance_id"], timeout=0))
                except DeployError as error:
                    if error.code == "operation_locked":
                        raise Refusal(Reason.LOCK_BUSY) from error
                    raise
            scan_end = min(deadline, time.monotonic() + SCAN_SECONDS)
            # Host.run owns each inspection child through exit, with a timeout
            # clipped by this budget. Do not signal-interrupt child creation.
            with ObservationBudget(scan_end):
                scan = payload.Observation(host, scan_end)
                parent, candidates, maps = scan_pass(host, request, owner, receipt, scan, result, scan_end)
                scan.checkpoint()
            result.remaining_removable = len(candidates)
            # A full detach directory can make its count incomplete independently of
            # the canonical inventory. Reserve the main scan's names for reader roots.
            with evidence(Reason.DETACHED_INVENTORY), wall_clock_budget(max(.000001, deadline - time.monotonic())):
                if not payload.count_detached(payload.Observation(host, deadline), parent, result):
                    result.incomplete(Reason.DETACHED_INVENTORY)
            attempts = 0
            for path, observed in candidates[:MAX_JOBS]:
                if time.monotonic() >= deadline:
                    result.incomplete(Reason.BUDGET_EXPIRED)
                    break
                _detach(host, path, parent, observed, result, jobs, deadline)
                attempts += 1
            result.maps_reached = True
            if attempts == len(jobs):
                # Reuse the byte budget and cached evidence with the pass's remaining time.
                scan.deadline = deadline
                try:
                    with ObservationBudget(deadline):
                        collect_maps(scan, maps, jobs, result)
                except Refusal as refusal:
                    maps_reason = refusal.reason
                except OperationTimeout:
                    maps_reason = Reason.BUDGET_EXPIRED
                except payload.InventoryLimit:
                    maps_reason = Reason.INVENTORY_LIMIT
                except Exception:
                    maps_reason = Reason.COLLECTOR_ERROR
    except Refusal as refusal:
        result.incomplete(refusal.reason)
    except OperationTimeout:
        result.incomplete(Reason.BUDGET_EXPIRED)
    except payload.InventoryLimit:
        result.incomplete(Reason.INVENTORY_LIMIT)
    except Exception:
        result.incomplete(Reason.COLLECTOR_ERROR)
    for path, observed in jobs:
        try:
            delete_detached(path, observed, result)
        except Exception:
            result.incomplete(Reason.REMOVAL_FAILED)
    if maps_reason is not None:
        result.incomplete(maps_reason)
    response = {**receipt, "release_retention": result.block()}
    if result.reason is not None and "retention_incomplete" not in receipt.get("warnings", ()):
        response["warnings"] = [*receipt.get("warnings", ()), "retention_incomplete"]
    return response
