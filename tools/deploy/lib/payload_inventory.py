"""Bounded observations of published names and their declared sizes. No retirement authority."""
from contextlib import nullcontext
from dataclasses import asdict, dataclass
import os
from pathlib import Path
import stat
import time

import admission
from artifacts import ArtifactReference
from contracts import (ArtifactPayload, DeployError, MAX_JSON, PayloadMember, contract_digest, contract_name,
                       contract_path, parse_json, valid_uuid)
from host import OperationTimeout, operation_trails, wall_clock_budget
import release
import release_publication

ENTRY_ENVELOPE = 4096
BYTE_ENVELOPE = 256 * 1024 * 1024
# A busy host can have many large manifests. Bound the whole observation as well as each individual read.
METADATA_BUDGET = 8 * MAX_JSON


@dataclass
class Stock:
    observed: int = 0
    metadata_eligible: int = 0
    unknown: int = 0
    oversized_count: int = 0
    oversized_declared_bytes: int = 0
    size_incomplete: bool = False
    inventory_incomplete: bool = False

    def block(self):
        return dict(asdict(self), used=self.observed, reclaimable=0, detached=0, bound=None)

    def measure(self, count, size):
        if size is None:
            self.size_incomplete = True
        if count > ENTRY_ENVELOPE or (size is not None and size > BYTE_ENVELOPE):
            self.oversized_count += 1
            self.oversized_declared_bytes += size or 0
            return True
        return False


class Incomplete(ValueError):
    pass


class Observation:
    def __init__(self, host, deadline):
        self.host = host
        self.deadline = time.monotonic() + admission.PASS_SECONDS if deadline is None else deadline
        self.names = admission.MAX_ENTRIES
        self.bytes = METADATA_BUDGET

    def checkpoint(self):
        if time.monotonic() >= self.deadline:
            raise Incomplete

    def directories(self, directory, stock):
        try:
            self.checkpoint()
            admission.protected_path(self.host, directory, "directory")
            with os.scandir(directory) as entries:
                for entry in entries:
                    self.checkpoint()
                    if self.names <= 0:
                        raise Incomplete
                    self.names -= 1
                    if entry.is_dir(follow_symlinks=False):
                        yield Path(entry.path)
                    elif entry.is_symlink():
                        stock.inventory_incomplete = True
        except FileNotFoundError:
            return
        except OperationTimeout:
            raise
        except (OSError, DeployError, Incomplete):
            stock.inventory_incomplete = True

    def read(self, path, *, private=False):
        self.checkpoint()
        admission.protected_path(self.host, path, "file")
        info = path.stat()
        if (info.st_nlink != 1 or private and stat.S_IMODE(info.st_mode) != 0o600
                or info.st_size > MAX_JSON):
            raise ValueError("Invalid metadata file")
        if info.st_size > self.bytes:
            raise Incomplete
        self.bytes -= info.st_size
        with path.open("rb") as stream:
            data = stream.read(info.st_size + 1)
        if len(data) != info.st_size:
            raise ValueError("Metadata size changed during observation")
        return parse_json(data)


def member_count(names):
    directories = set()
    for name in names:
        parent = Path(contract_path(name)).parent
        while parent != Path(".") and parent not in directories:
            directories.add(parent)
            parent = parent.parent
    return len(names) + len(directories)


def release_metadata(scan, entry, path):
    manifest = scan.read(path / "manifest.json")
    if (manifest["version"], manifest["project_id"], manifest["instance_id"]) != (
            path.name, entry["project_id"], entry["profile"]["instance_id"]):
        raise Incomplete
    names = manifest["files"]
    if not isinstance(names, dict):
        raise Incomplete
    count = member_count(names) + 1  # The release root also contains manifest.json.
    if manifest["schema"] == 1:
        return count, None, {}, False
    declaration = manifest["deployment"]
    if manifest["schema"] != 2 or declaration["schema"] != 2:
        raise Incomplete
    members = [PayloadMember.parse(row) for row in declaration["inventory"]]
    if len(members) != len(names) or {m.path: m.sha256 for m in members} != names:
        raise Incomplete
    leaves = {}
    platforms = declaration["topology"].get("artifacts", {})
    for row in declaration["artifacts"]:
        payload = ArtifactPayload.parse(row)
        ref = ArtifactReference(payload.artifact, platforms[payload.artifact]["version"], payload.platform, payload.sha256)
        key = ref.relative_path()
        if key in leaves or names.get(payload.path) != ref.sha256:
            raise Incomplete
        leaves[key] = member_count([m.path for m in payload.members]), sum(m.size for m in payload.members)
    witnessed = False
    try:
        index = scan.read(release.declaration_index(scan.host, entry, manifest), private=True)
        if isinstance(index, dict):
            expected = release_publication.document(entry, path.name, contract_digest(index.get("manifest_sha256")))
            proof = scan.read(release_publication.path(scan.host, entry, path.name), private=True)
            witnessed = release_publication.matches(proof, expected)
    except (OperationTimeout, Incomplete):
        raise
    except (OSError, DeployError, ValueError):
        # The manifest still supplies sizes and leaf references without a witness.
        pass
    return count, sum(m.size for m in members), leaves, witnessed


def review_targets(scan, entry, stock):
    targets = set()
    instance = entry["profile"]["instance_id"]
    for trail in scan.directories(operation_trails(scan.host), stock):
        if not valid_uuid(trail.name):
            continue
        if admission._mode(admission.protected_path(scan.host, trail / "result.json", "file")) is not None:
            continue
        for name in ("release-plan.json", "prepared-release.json"):
            try:
                value = scan.read(trail / name, private=True)
            except FileNotFoundError:
                continue
            if value["manifest"]["instance_id"] == instance:
                targets.add(value["manifest"]["version"])
    return targets


def tuple_leaves(scan, base, stock):
    for artifact in scan.directories(base, stock):
        try:
            contract_name(artifact.name)
        except DeployError:
            continue
        for version in scan.directories(artifact, stock):
            try:
                contract_path(version.name)
            except DeployError:
                continue
            for platform in scan.directories(version, stock):
                if platform.name not in ("linux-amd64", "linux-arm64"):
                    continue
                for leaf in scan.directories(platform, stock):
                    try:
                        contract_digest(leaf.name)
                    except DeployError:
                        continue
                    yield leaf.relative_to(base).as_posix()


def observe(host, entry, state, *, deadline=None):
    releases, trees = Stock(), Stock()
    window = entry["profile"]["retention"]["server_releases"]
    scan = Observation(host, deadline)
    base = host.paths.opt(entry["name"])
    versions = sorted((p for p in scan.directories(base / "releases", releases) if release.valid_version(p.name)),
                      reverse=True)
    releases.observed = len(versions)
    leaves = {}
    candidates = set()
    for path in versions:
        try:
            count, size, references, witnessed = release_metadata(scan, entry, path)
            oversized = releases.measure(count, size)
            if witnessed and not oversized:
                candidates.add(path.name)
            elif not witnessed:
                releases.unknown += 1
            for key, measure in references.items():
                if key in leaves and leaves[key] != measure:
                    leaves[key] = None
                else:
                    leaves[key] = measure
        except OperationTimeout:
            raise
        except (OSError, DeployError, ValueError, KeyError, TypeError, AttributeError):
            releases.inventory_incomplete = releases.size_incomplete = True
            releases.unknown += 1
    protected = set() if releases.inventory_incomplete else {p.name for p in versions[:window]}
    try:
        protected.update((state[key] or {}).get("version") for key in ("current", "previous"))
        protected.add((state["last_attempt"] or {}).get("release"))
        if candidates - protected:
            protected.update(review_targets(scan, entry, releases))
    except OperationTimeout:
        raise
    except (OSError, DeployError, ValueError, KeyError, TypeError, AttributeError):
        releases.inventory_incomplete = True
    if releases.inventory_incomplete:
        releases.unknown += len(candidates - protected)
    else:
        releases.metadata_eligible = len(candidates - protected)

    for key in tuple_leaves(scan, base / "artifacts", trees):
        trees.observed += 1
        measure = leaves.get(key)
        if measure is None:
            trees.unknown += 1
            trees.size_incomplete = True
        else:
            trees.measure(*measure)  # Every witnessed live release still retains its leaves.
    trees.inventory_incomplete |= releases.inventory_incomplete
    return {"server_releases": window, "releases": releases.block(), "artifact_trees": trees.block()}


def add(host, entry, state, result, *, deadline=None):
    # Keep a failed baseline admission observation unavailable on its existing terms.
    block = result.setdefault("admission_use", {})
    if block is None:
        return
    try:
        # Root report already owns its wall-clock timer. Status bounds its own metadata I/O.
        with wall_clock_budget(admission.PASS_SECONDS) if deadline is None else nullcontext():
            block.update(observe(host, entry, state, deadline=deadline))
        return
    except OperationTimeout:
        if deadline is not None:
            raise
    except Exception:
        pass
    partial = Stock(inventory_incomplete=True, size_incomplete=True)
    block.update(server_releases=entry["profile"]["retention"]["server_releases"],
                 releases=partial.block(), artifact_trees=partial.block())
