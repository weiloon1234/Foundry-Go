"""Bounded observations of published names and their declared sizes. No retirement authority."""
import os
from pathlib import Path
import re
import stat
import time

import admission
from artifacts import ArtifactReference
from contracts import (ArtifactPayload, DeployError, HostTransition, MAX_JSON, PayloadMember,
                       contract_digest, contract_name, contract_path, parse_json, require, valid_uuid)
from host import OperationTimeout, operation_trails
import release
from topology import parse_profile, parse_topology

ENTRY_ENVELOPE = 4096
BYTE_ENVELOPE = 256 * 1024 * 1024
# A busy host can have many large manifests. Bound the whole observation as well as each individual read.
METADATA_BUDGET = 8 * MAX_JSON
DETACHED_NAME = re.compile(r"(.+)\.[a-f0-9]{32}")
METADATA_ERRORS = (OSError, DeployError, ValueError, KeyError, TypeError, AttributeError)


def measure(stock, count, size):
    if size is None:
        stock.size_incomplete = True
    if count > ENTRY_ENVELOPE or (size is not None and size > BYTE_ENVELOPE):
        stock.oversized_count += 1
        stock.oversized_declared_bytes += size or 0
        return True
    return False


class Incomplete(ValueError):
    pass


class InventoryLimit(Incomplete):
    pass


class Observation:
    def __init__(self, host, deadline):
        self.host = host
        self.deadline = deadline
        self.names = admission.MAX_ENTRIES
        self.bytes = METADATA_BUDGET

    def checkpoint(self):
        if time.monotonic() >= self.deadline:
            raise OperationTimeout("payload inventory deadline expired")

    def entries(self, directory):
        self.checkpoint()
        for path in admission.reference_entries(self.host, directory):
            self.checkpoint()
            if self.names <= 0:
                raise InventoryLimit
            self.names -= 1
            yield path

    def directories(self, directory, stock):
        try:
            for path in self.entries(directory):
                mode = admission._mode(path) or 0
                if stat.S_ISDIR(mode):
                    yield path
                elif stat.S_ISLNK(mode):
                    stock.inventory_incomplete = True
        except FileNotFoundError:
            return
        except Incomplete:
            stock.inventory_incomplete = True

    def read(self, path, *, private=False):
        self.checkpoint()
        admission.protected_path(self.host, path, "file")
        info = path.stat()
        if (info.st_nlink != 1 or private and stat.S_IMODE(info.st_mode) != 0o600
                or info.st_size > MAX_JSON):
            raise ValueError("Invalid metadata file")
        if info.st_size > self.bytes:
            raise InventoryLimit
        self.bytes -= info.st_size
        with path.open("rb") as stream:
            data = stream.read(info.st_size + 1)
        if len(data) != info.st_size:
            raise ValueError("Metadata size changed during observation")
        value = parse_json(data)
        self.checkpoint()
        return value

    def optional(self, path, *, private=True):
        mode = admission._mode(path)
        self.checkpoint()
        if mode is None:
            return None
        value = self.read(path, private=private)
        if not isinstance(value, dict):
            raise Incomplete
        return value


def detach_parent(host, entry):
    path = admission.protected_path(host, host.paths.opt(entry["name"]) / "releases-removing", "directory")
    mode = admission._mode(path)
    require(mode is None or stat.S_IMODE(mode) == 0o700, "admission_obstructed",
            "Release removal directory must be root-owned with mode 0700.")
    return path


def count_detached(scan, directory, stock):
    """Count by name and lstat only, preserving the lower bound on interruption."""
    complete = True
    try:
        for path in scan.entries(directory):
            match = DETACHED_NAME.fullmatch(path.name)
            if match is None or not release.valid_version(match[1]):
                continue
            mode = admission._mode(path)
            if stat.S_ISDIR(mode or 0):
                stock.detached += 1
            else:
                complete = False
    except METADATA_ERRORS:
        return False
    return complete


def member_count(names):
    directories = set()
    for name in names:
        parent = Path(contract_path(name)).parent
        while parent != Path(".") and parent not in directories:
            directories.add(parent)
            parent = parent.parent
    return len(names) + len(directories)


def release_manifest(scan, entry, path):
    manifest = release.validate_manifest(scan.read(path / "manifest.json"), entry, reviewed=True)
    require(manifest["version"] == path.name, "release_identity", "Release manifest and directory name differ.")
    return manifest


def attest_declaration(scan, entry, manifest):
    # The review reader checks the manifest digest against both records. Inspect
    # the index separately for the collector's stricter archive and topology check.
    index = scan.read(release.declaration_index(scan.host, entry, manifest), private=True)
    backing = release.target_declaration(scan.host, entry, manifest)
    scan.checkpoint()
    topology = parse_topology(backing["topology"])
    profile = parse_profile(backing["profile"], topology)
    topology_digest = index["topology_sha256"]
    archive = backing["archive_sha256"]
    require(type(backing["schema"]) is int and backing["schema"] == 1
            and backing["manifest_sha256"] == index["manifest_sha256"]
            and topology.sha256 == backing["topology_sha256"] == topology_digest
            and backing["topology"] == topology.projection() and backing["profile"] == profile.projection()
            and (manifest["schema"] != 2 or manifest["deployment"]["topology_sha256"] == topology_digest)
            and index["archive_key"] == (archive if archive is not None else "manifest-" + index["manifest_sha256"]),
            "release_conflict", "Declaration evidence differs from its index.")
    require(release.legacy_profile(backing["profile"]) == release.legacy_profile(entry["profile"]),
            "release_identity", "Target profile belongs to different host infrastructure.")
    scan.checkpoint()


def version_entries(scan, directory):
    for path in scan.entries(directory):
        if release.valid_version(path.name):
            yield path, path.lstat()


def release_metadata(manifest):
    names = manifest["files"]
    if not isinstance(names, dict):
        raise Incomplete
    count = member_count(names) + 1  # The release root also contains manifest.json.
    if manifest["schema"] == 1:
        return count, None, {}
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
    return count, sum(m.size for m in members), leaves


def review_targets(scan, entry, store, journal, cleanup, *, recovered_operation=None):
    """Yield attributable versions, embedded launches, and resolution IDs from live trails."""
    from feature_lifecycle import refuse_replayed_operation
    for trail in scan.entries(operation_trails(scan.host)):
        if not valid_uuid(trail.name):
            continue
        admission.protected_path(scan.host, trail, "directory")
        def optional(name):
            return scan.optional(trail / (name + ".json"))

        identifier = trail.name
        claim = store.trail_instance(entry, identifier, trail)
        scan.checkpoint()
        if claim is not None and claim != store.instance_id:
            continue
        request, owner = optional("request"), optional("owner")
        attempt, cleaned = journal.get(identifier), cleanup.get(identifier)
        if request is not None:
            require(type(request["schema"]) is int and request["schema"] == 1
                    and request["operation_id"] == identifier and request["profile"]["instance_id"] == store.instance_id
                    and request["action"] in ("activate", "rollback", "restart", "stop", "config-set", "down", "up", "recover-activate")
                    and owner is not None and cleaned is not None,
                    "admission_journal", "An operation trail has unresolved request or cleanup ownership.")
        if request is not None and owner is not None and attempt and cleaned:
            result = optional("result")
            if (type(owner.get("schema")) is int and owner["schema"] == 1 and owner.get("operation_id") == identifier
                    and owner.get("instance_id") == store.instance_id and contract_digest(owner["bundle_sha256"])
                    and cleaned["status"] == "complete" and cleaned["invocation_id"] != "0" * 32
                    and result is not None):
                complete = optional("complete")
                success = (attempt["outcome"] == "succeeded" and result.get("ok") is True
                           and result.get("version") == attempt["release"] and complete is not None
                           and type(complete.get("schema")) is int and complete["schema"] == 1
                           and complete.get("operation_id") == identifier
                           and complete.get("invocation_id") == cleaned["invocation_id"])
                failure = (attempt["outcome"] in admission.TERMINAL_OUTCOMES - {"succeeded"}
                           and result.get("ok") is not True and result.get("error", {}).get("code") and complete is None)
                if success or failure:
                    try:
                        refuse_replayed_operation(scan.host, entry, identifier)
                    except DeployError:
                        pass  # The trail still pins its attributable targets.
                    else:
                        scan.checkpoint()
                        continue
                    scan.checkpoint()
        prepared, review, transition, recovery = (optional(name) for name in
                                                 ("prepared-release", "release-plan", "transition", "recovery"))
        if transition is not None:
            scope = HostTransition.parse(transition["transition"])
            if claim is None and scope.instance_id != store.instance_id:
                continue
            require(scope.operation_id == identifier and scope.instance_id == store.instance_id,
                    "admission_journal", "Release trail and transition ownership differ.")
            require(transition["resolution"]["id"] == scope.candidate_resolution_id,
                    "admission_journal", "Transition launch differs from its candidate resolution.")
            yield None, transition, (scope.old_resolution_id, scope.candidate_resolution_id)
        if recovery is not None and identifier != recovered_operation:
            raise Incomplete
        if prepared is not None:
            manifest = release.validate_manifest(prepared["manifest"], entry, reviewed=True)
            yield manifest["version"], None, ()
        if review is not None:
            manifest = release.validate_manifest(review["manifest"], entry, reviewed=True)
            launch, evidence = review["launch"], review["public"]
            require(evidence["release"] == manifest["version"] and evidence["operation_id"] == identifier
                    and evidence["candidate_resolution"] == launch["resolution"]["id"],
                    "admission_journal", "Review launch differs from its cached release evidence.")
            yield manifest["version"], launch, ()
        if request is not None and request["action"] == "rollback":
            require(release.valid_version(request["target"]), "admission_journal", "Invalid rollback trail target.")
            yield request["target"], None, ()
        if (owner is not None and request is None or request is not None and request["action"] == "activate"
                and review is None and transition is None):
            raise Incomplete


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


def observe(host, entry, state, releases, trees, *, deadline):
    window = entry["profile"]["retention"]["server_releases"]
    scan = Observation(host, deadline)
    base = host.paths.opt(entry["name"])
    versions = []
    window_proved = True
    try:
        for path, info in version_entries(scan, base / "releases"):
            if stat.S_ISDIR(info.st_mode):
                versions.append(path)
            else:
                releases.inventory_incomplete = True
    except OperationTimeout:
        raise
    except METADATA_ERRORS:
        releases.inventory_incomplete = True
        window_proved = False
    versions.sort(reverse=True)
    releases.observed = len(versions)
    protected = {p.name for p in versions[:window]} if window_proved else set()
    leaves = {}
    for path in versions:
        try:
            manifest = release_manifest(scan, entry, path)
            count, size, references = release_metadata(manifest)
            measure(releases, count, size)
            for key, leaf_size in references.items():
                if key in leaves and leaves[key] != leaf_size:
                    leaves[key] = None
                else:
                    leaves[key] = leaf_size
        except OperationTimeout:
            raise
        except METADATA_ERRORS:
            releases.inventory_incomplete = releases.size_incomplete = True
            releases.unknown += 1
            continue
        if window_proved and path.name not in protected:
            try:
                attest_declaration(scan, entry, manifest)
                releases.metadata_eligible += 1
            except OperationTimeout:
                raise
            except Exception:
                releases.inventory_incomplete = True
                releases.unknown += 1
    try:
        if not count_detached(Observation(host, deadline), detach_parent(host, entry), releases):
            releases.inventory_incomplete = True
    except OperationTimeout:
        raise
    except METADATA_ERRORS:
        releases.inventory_incomplete = True

    for key in tuple_leaves(scan, base / "artifacts", trees):
        trees.observed += 1
        leaf_size = leaves.get(key)
        if leaf_size is None:
            trees.unknown += 1
            trees.size_incomplete = True
        else:
            measure(trees, *leaf_size)
    trees.inventory_incomplete |= releases.inventory_incomplete
