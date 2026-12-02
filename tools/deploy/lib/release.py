"""Verified SSH release activation, instance-scoped operations and recovery.

Shared service provisioning stays in its owning modules. Releases reconcile
instance Redis grants through redis_acl and request recovery points/key archives from backup.
Configuration and key rotation share the same candidate validation and selection.
"""
from __future__ import annotations

import copy
from contextlib import contextmanager
from dataclasses import dataclass
from enum import IntEnum
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import pwd
import re
import shutil
import signal
import stat
import sys
import tarfile
import tempfile
import time
import tomllib
import unicodedata
import urllib.request
import uuid

from contracts import (ATTEMPT_HISTORY, DeployError, HOST_PATHS, LAYOUT_VERSION, MAX_JSON, ROLLBACK_ACCESS_WARNING, SCHEMA, VERSION_PATTERN,
                       check_path, digest, dump_env, is_feature, now,
                       parse_env, parse_json, read_json, require, valid_timestamp, valid_uuid, instance_paths,
                       reserve_runtime_storage, select_runtime_storage)
from runtime_config import (ENCRYPTION_KEYS, MAX_CONFIGURATION_CHANGES, PIPELINE_KEYS, pipeline_keys, validate_runtime_environment,
                            candidate_values, rotation_changes, validate_configuration_changes, _read_value_file)
from topology import instance_units, selected_units
from contracts import unit_selection_identities, unit_selection_names
from contracts import UnitIdentity
from host import CommandTimeout, OperationTimeout, wall_clock_budget
from redis_acl import (granted_redis_patterns, granted_redis_channels, reconcile_redis_grants,
                       redis_grant_patterns, redis_channel_patterns)
import backup
import maintenance

MAX_ARCHIVE_BYTES = 2 * 1024**3
MAX_EXPANDED_BYTES = 8 * 1024**3
MAX_FILES = 100000


def valid_version(value):
    return isinstance(value, str) and VERSION_PATTERN.fullmatch(value) is not None


def validate_manifest(manifest, entry, *, reviewed=False):
    require(isinstance(manifest, dict), "invalid_release", "Release manifest must be an object.")
    feature = manifest.get("schema") == 2
    require(reviewed or feature == (entry["profile"].get("schema") == 3), "capability_unavailable",
            "The release manifest schema does not match the instance profile schema.")
    declaration = None
    if feature:
        from contracts import ReleaseDeclaration
        declaration = ReleaseDeclaration.parse(manifest.get("deployment"))
        require((reviewed or json.loads(declaration.profile_json) == entry["profile"]) and
                (reviewed or "topology" not in entry or declaration.topology_sha256 == entry["topology"]["sha256"]),
                "release_identity", "Feature release declarations differ from the registered profile/topology.")
    expected = {"schema": 2 if feature else SCHEMA, "layout_version": LAYOUT_VERSION, "project_id": entry["project_id"],
                "instance_id": entry["profile"]["instance_id"], "instance": entry["name"], "environment": entry["environment"],
                "architecture": entry["profile"]["architecture"], "native_imaging": entry["profile"].get("native_imaging", False)}
    require(all(type(manifest.get(k)) is type(v) and manifest.get(k) == v for k, v in expected.items()), "release_identity", "Release identity, architecture or runtime requirements do not match this instance.")
    require(valid_version(manifest.get("version")) and manifest.get("tree_state") in ("clean", "dirty", "unknown")
            and valid_timestamp(manifest.get("built_at")), "invalid_release", "Invalid release version or provenance.")
    require(manifest.get("commit") is None or isinstance(manifest.get("commit"), str) and re.fullmatch(r"[a-f0-9]{7,64}", manifest["commit"]), "invalid_release", "Invalid source revision.")
    if entry["profile"]["runtime_environment"] == "production" or entry["environment"] == "production":
        require(manifest.get("tree_state") == "clean" and manifest.get("commit") is not None
                and manifest.get("source_kind") == "git_archive"
                and isinstance(manifest.get("source_sha256"), str)
                and re.fullmatch(r"[a-f0-9]{64}", manifest["source_sha256"]),
                "production_source", "Production requires a clean committed HEAD archive and source provenance.")
    if not reviewed and "topology_sha256" in manifest and "topology" in entry:
        require(manifest["topology_sha256"] == entry["topology"]["sha256"], "release_topology",
                "Release topology differs from the bootstrapped role declaration.")
    files = manifest.get("files")
    require(isinstance(files, dict) and 1 <= len(files) <= MAX_FILES, "invalid_release", "Invalid release file inventory.")
    declared_paths = {m.path for m in declaration.inventory} if feature else set()
    for path, checksum in files.items():
        require(safe_member(path) == path and (allowed_file(path) or path in declared_paths) and isinstance(checksum, str)
                and re.fullmatch(r"[a-f0-9]{64}", checksum), "invalid_release", "Invalid release file path or checksum.")
    require({"artisan", "config/deploy.toml"}.issubset(files)
            and any(p.startswith("public/") for p in files)
            and any(p.startswith("private-source-maps/" + manifest["version"] + "/") for p in files),
            "invalid_release", "Release lacks its binary, configuration, portal assets or private source maps.")
    if feature:
        require(files == {m.path: m.sha256 for m in declaration.inventory},
                "release_inventory", "Feature inventory differs from the frozen release declaration.")
    return manifest




@dataclass(frozen=True)
class LegacyDeclaration:
    topology_json: str
    profile_json: str
    topology_sha256: str
    inventory: tuple = ()
    artifacts: tuple = ()
    application_executables: tuple = ()

    def projection(self):
        return {"schema": 1, "topology": json.loads(self.topology_json), "profile": json.loads(self.profile_json)}


def runtime_declaration(value):
    from contracts import ReleaseDeclaration, contract_object
    from topology import parse_profile, parse_topology
    if value.get("schema") == 2:
        return ReleaseDeclaration.parse(value)
    contract_object(value, ("schema", "topology", "profile"))
    topology = parse_topology(value["topology"])
    require(value["schema"] == topology.schema == 1, "invalid_contract", "Invalid legacy runtime declaration.")
    profile = parse_profile(value["profile"], topology)
    return LegacyDeclaration(topology.canonical_json, profile.canonical_json, topology.sha256)

def legacy_profile(profile):
    from contracts import PROFILE_SCHEMA
    return {**{key: value for key, value in profile.items() if key not in ("placement", "listeners", "schema")}, "schema": PROFILE_SCHEMA}


def declaration_index(host, entry, manifest):
    return host.paths.instance_state(entry["name"]) / "release-declarations" / "releases" / (manifest["version"] + ".json")


def persist_declaration(host, entry, manifest, topology, profile, archive_sha256=None):
    """The release owner keeps declarations independently of mutable registration."""
    from admission import protected_directory, read_owned
    from contracts import atomic_json, canonical_digest, contract_digest
    from topology import parse_profile, parse_topology
    topology = parse_topology(topology, registered="sha256" in topology)
    profile = parse_profile(profile, topology)
    require(topology.sha256 == manifest.get("topology_sha256", topology.sha256) and
            (archive_sha256 is not None or "topology_sha256" in manifest), "release_topology",
            "The target declaration must match the target archive's topology_sha256.")
    root = host.paths.instance_state(entry["name"]) / "release-declarations"
    manifest_sha256 = canonical_digest(manifest)
    archive_key = contract_digest(archive_sha256) if archive_sha256 is not None else "manifest-" + manifest_sha256
    path = root / archive_key / (topology.sha256 + ".json")
    value = {"schema": 1, "archive_sha256": archive_sha256, "manifest_sha256": manifest_sha256,
             "topology_sha256": topology.sha256, "topology": topology.projection(), "profile": profile.projection()}
    protected_directory(host, path.parent, 0o700)
    if path.exists():
        require(read_owned(host, path, lambda v: v) == value, "release_conflict", "Persisted release declaration differs.")
    else:
        atomic_json(path, value, mode=0o600)
    index = declaration_index(host, entry, manifest)
    protected_directory(host, index.parent, 0o700)
    if index.exists():
        previous = read_owned(host, index, lambda v: v)
        previous_path = root / previous["archive_key"] / (previous["topology_sha256"] + ".json")
        saved = read_owned(host, previous_path, lambda v: v)
        require(saved["topology"] == value["topology"] and saved["profile"] == value["profile"]
                and previous["manifest_sha256"] == manifest_sha256 and previous["topology_sha256"] == topology.sha256,
                "release_conflict", "Release identity already belongs to different bytes or topology.")
    atomic_json(index, {"archive_key": archive_key, "manifest_sha256": manifest_sha256,
                        "topology_sha256": topology.sha256}, mode=0o600)
    return value


def target_declaration(host, entry, manifest, *, historical=False):
    """Resolve retained targets only from their persisted declarations."""
    from contracts import canonical_digest
    value = indexed_declaration(host, entry, manifest["version"], historical=historical)
    require(value["manifest_sha256"] == canonical_digest(manifest)
            and value["topology_sha256"] == manifest.get("topology_sha256", value["topology_sha256"]),
            "release_conflict", "Target declaration differs from its retained manifest.")
    return value


def indexed_declaration(host, entry, version, *, historical=True):
    from admission import protected_path, read_owned
    from contracts import contract_digest
    if historical:
        require(valid_version(version), "invalid_release", "Invalid release version.")
    index = declaration_index(host, entry, {"version": version})
    if historical:
        protected_path(host, index, "file")
    require(index.exists(), "rollback_declaration_missing",
            "This retained release has no persisted declaration and cannot be rolled back to. Deploy a current release instead.")
    record = read_owned(host, index, lambda v: v)
    checksum = record["archive_key"]
    contract_digest(checksum.removeprefix("manifest-"))
    topology_digest = contract_digest(record["topology_sha256"])
    value = read_owned(host, index.parent.parent / checksum / (topology_digest + ".json"), lambda v: v)
    require(value["manifest_sha256"] == record["manifest_sha256"], "release_conflict",
            "Target declaration differs from its version index." if historical else "Target declaration differs from its retained manifest.")
    if not historical:
        return value
    from topology import parse_profile, parse_topology
    manifest_digest = contract_digest(record["manifest_sha256"])
    topology = parse_topology(value["topology"])
    profile = parse_profile(value["profile"], topology)
    require(value["schema"] == 1 and value["manifest_sha256"] == manifest_digest
            and value["topology_sha256"] == topology.sha256 == topology_digest
            and checksum == (value["archive_sha256"] or "manifest-" + manifest_digest)
            and profile.instance_id == entry["profile"]["instance_id"]
            and legacy_profile(value["profile"]) == legacy_profile(entry["profile"]),
            "release_conflict", "Indexed release declaration differs from the target identity.")
    return value


def safe_member(name):
    path = PurePosixPath(name)
    require(not path.is_absolute() and ".." not in path.parts and "\\" not in name
            and not any(ord(c) < 32 for c in name), "unsafe_archive", "Archive contains an unsafe path.")
    return str(path)


def allowed_file(name):
    return name in ("artisan", "config/deploy.toml") or name.startswith(("public/", "private-source-maps/"))


def write_runtime_descriptor(host, entry, release_path):
    name = entry["name"]
    paths = instance_paths(name)
    host.owned_write(release_path / "config/deploy-runtime.json",
                     json.dumps({"schema": 1, "instance": name, "user": name,
                                 "env_file": paths["configuration"] + "/app.env",
                                 "work_dir": paths["data"]}, sort_keys=True) + "\n", mode=0o644)


@contextmanager
def historical_upload(archive, checksum):
    """Use the same private bytes for the transport identity and both tar passes."""
    archive = check_path(archive, "file")
    error = "Upload is incomplete or differs from its expected checksum."
    require(isinstance(checksum, str) and re.fullmatch(r"[a-f0-9]{64}", checksum), "archive_checksum", error)
    digest_bytes = hashlib.sha256()
    fd = os.open(archive, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source, tempfile.TemporaryFile() as frozen:
        info = os.fstat(source.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_size <= MAX_ARCHIVE_BYTES, "archive_checksum", error)
        size = 0
        while chunk := source.read(1024 * 1024):
            size += len(chunk)
            require(size <= MAX_ARCHIVE_BYTES, "archive_checksum", error)
            digest_bytes.update(chunk)
            frozen.write(chunk)
        require(digest_bytes.hexdigest() == checksum, "archive_checksum", error)
        frozen.seek(0)
        yield frozen


def release_member_mode(name, *, directory=False, feature=False):
    if directory:
        return 0o700 if name == "private-source-maps" or name.startswith("private-source-maps/") else 0o755
    if name == "artisan" or feature and name.startswith("deploy/bin/"):
        return 0o755
    return 0o600 if name.startswith("private-source-maps/") else 0o644


def verify_release_modes(host, root, manifest):
    """Check publisher ownership and modes. Return the paths the instance must access."""
    from artifacts import publication_uid
    uid = publication_uid(host)
    files = {"manifest.json", *manifest["files"]}
    directories = {parent.as_posix() for name in files for parent in PurePosixPath(name).parents}
    access = []
    for directory, names in ((True, directories), (False, files)):
        for name in names:
            info = (root / name).lstat()
            mode = release_member_mode(name, directory=directory, feature=True)
            # protect_maps grants the instance group access when a release is selected.
            private = name.split("/", 1)[0] == "private-source-maps"
            allowed = (mode, mode | (0o050 if directory else 0o040)) if private else (mode,)
            if manifest["schema"] == 2:
                require(info.st_uid == uid and stat.S_IMODE(info.st_mode) in allowed
                        and (stat.S_ISDIR if directory else stat.S_ISREG)(info.st_mode),
                        "release_conflict", "Rollback target has unexpected ownership or release permissions.")
            # Fresh private maps are root-only until protect_maps. Group-readable
            # maps from a prior selection must also be accessible to this instance.
            if not private or stat.S_IMODE(info.st_mode) != mode:
                access.append((name, os.R_OK | (os.X_OK if mode & 0o100 else 0)))
    return access


def _rollback_identity(entry):
    account = pwd.getpwnam(entry["name"])
    uid, gid = account.pw_uid, account.pw_gid
    require(uid > 0 and gid > 0 and (uid, gid) == (entry["allocations"]["uid"], entry["allocations"]["gid"]),
            "rollback_access_unavailable", "Cannot verify the rollback instance account identity.")
    return uid, gid, os.getgrouplist(account.pw_name, gid)


class _RollbackAccess(IntEnum):
    ALLOWED = 0
    UNREACHABLE = 1
    DIRECTORY = 2
    EXECUTABLE = 3
    DATA = 4
    UNAVAILABLE = 5


def _rollback_access(root, access, directory_fd):
    for name, mask in access:
        path = root / name if directory_fd is None else name
        try:
            info = os.stat(path, dir_fd=directory_fd)
        except (PermissionError, FileNotFoundError, NotADirectoryError):
            return _RollbackAccess.UNREACHABLE
        if not os.access(path, mask, dir_fd=directory_fd, effective_ids=True):
            if stat.S_ISDIR(info.st_mode):
                return _RollbackAccess.DIRECTORY
            return _RollbackAccess.EXECUTABLE if mask & os.X_OK else _RollbackAccess.DATA
    return _RollbackAccess.ALLOWED


# One local filesystem observation, including NSS lookup, has this wall-clock budget.
ROLLBACK_ACCESS_SECONDS = 5


def _observe_instance_access(entry, root, access, destination_parent):
    uid, gid, groups = _rollback_identity(entry)
    directory_fd = None
    try:
        if destination_parent is not None:
            # Open private staging before dropping credentials. The instance must
            # still traverse the public destination by its absolute pathname.
            directory_fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            access = [*access, (str(destination_parent), os.X_OK)]
        if (os.geteuid(), os.getegid(), set(os.getgroups())) != (uid, gid, set(groups)):
            os.setgroups(groups)
            os.setgid(gid)
            os.setuid(uid)
        return _rollback_access(root, access, directory_fd)
    finally:
        if directory_fd is not None:
            os.close(directory_fd)


def _fork_rollback_observer(observe):
    # The manager's deadline or KeyboardInterrupt must not land between fork
    # and ownership of the child, or interrupt the final kill/wait pair.
    guarded = {signal.SIGALRM, signal.SIGINT}
    status = None
    previous = signal.pthread_sigmask(signal.SIG_BLOCK, guarded)
    try:
        pid = os.fork()
        if pid == 0:
            outcome = _RollbackAccess.UNAVAILABLE
            try:
                signal.signal(signal.SIGALRM, signal.SIG_DFL)
                signal.setitimer(signal.ITIMER_REAL, ROLLBACK_ACCESS_SECONDS)
                signal.pthread_sigmask(signal.SIG_SETMASK, previous - {signal.SIGALRM})
                # Includes stdin/out/err, both deployment locks and any journal.
                # List actual fds: an inherited fd may exceed today's soft limit.
                for name in os.listdir("/proc/self/fd" if sys.platform == "linux" else "/dev/fd"):
                    fd = int(name)
                    os.closerange(fd, fd + 1)
                outcome = _RollbackAccess(observe())
            finally:
                os._exit(outcome)

        try:
            # Honor a pending manager deadline on the next poll. Deliver the
            # signal to its Python handler only after the child is reaped.
            interruptible = guarded - previous
            deadline = time.monotonic() + ROLLBACK_ACCESS_SECONDS
            while True:
                waited, result = os.waitpid(pid, os.WNOHANG)
                if waited:
                    status = result
                    break
                remaining = deadline - time.monotonic()
                if remaining <= 0 or signal.sigpending() & interruptible:
                    break
                time.sleep(min(0.01, remaining))
        finally:
            if status is None:
                # Only signal our own unreaped child. It may already have
                # finished between the final poll and this cleanup.
                waited, result = os.waitpid(pid, os.WNOHANG)
                if not waited:
                    try:
                        os.kill(pid, signal.SIGKILL)
                    finally:
                        _, result = os.waitpid(pid, 0)
                status = result
    finally:
        try:
            signal.pthread_sigmask(signal.SIG_SETMASK, previous)
        except OperationTimeout:
            # The parent's alarm may arrive after waitpid established a result.
            # In particular a completed denial must still refuse withdrawal.
            if status is None or not os.WIFEXITED(status):
                raise
    return os.WEXITSTATUS(status) if os.WIFEXITED(status) else _RollbackAccess.UNAVAILABLE


class RollbackAccessWarning:
    """At most one fixed stderr line per retained review or confirmation."""
    def __init__(self):
        self.shown = False

    def __call__(self):
        if not self.shown:
            self.shown = True
            try:
                print(ROLLBACK_ACCESS_WARNING, file=sys.stderr, flush=True)
            except OSError:
                pass  # The operator may have disconnected from the executor.


def check_rollback_access(host, entry, root, access, *, destination_parent=None, warn_unavailable=None):
    try:
        outcome = _fork_rollback_observer(lambda: _observe_instance_access(entry, root, access, destination_parent))
    except Exception:
        # An observer setup or wait failure establishes no permission denial.
        outcome = _RollbackAccess.UNAVAILABLE
    if outcome == _RollbackAccess.ALLOWED:
        return
    denial = {
        _RollbackAccess.UNREACHABLE: "The instance account cannot reach a required rollback member.",
        _RollbackAccess.DIRECTORY: "The instance account lacks required access to a rollback directory.",
        _RollbackAccess.EXECUTABLE: "The instance account lacks read or execute access to a rollback executable.",
        _RollbackAccess.DATA: "The instance account cannot read a required rollback data file.",
    }.get(outcome)
    if denial:
        raise DeployError("release_conflict", denial)
    if warn_unavailable is None:
        raise DeployError("rollback_access_unavailable", "The restore account-access check could not be performed.")
    warn_unavailable()


def verify_rollback_access(host, entry, root, manifest, *, destination_parent=None, warn_unavailable=None):
    access = verify_release_modes(host, root, manifest)
    check_rollback_access(host, entry, root, access, destination_parent=destination_parent, warn_unavailable=warn_unavailable)


def unpack_archive(host, archive, destination, entry, checksum, *, expansion_budget=None, manifest_check=None, reviewed=False, historical=None, snapshot=None):
    """Inspect every header before writing; no links, devices or extraction API."""
    if historical is not None or snapshot is not None:
        require(historical is not None and reviewed and is_feature(entry), "invalid_rollback",
                "Historical archives require feature rollback review.")
    if historical is not None and snapshot is None:
        with historical_upload(archive, checksum) as frozen:
            return unpack_archive(host, archive, destination, entry, checksum, expansion_budget=expansion_budget,
                                  manifest_check=manifest_check, reviewed=reviewed, historical=historical, snapshot=frozen)
    if snapshot is None:
        check_path(archive, "file")
        require(archive.stat().st_size <= MAX_ARCHIVE_BYTES and isinstance(checksum, str)
                and re.fullmatch(r"[a-f0-9]{64}", checksum) and digest(archive) == checksum,
                "archive_checksum", "Upload is incomplete or differs from its expected checksum.")
    else:
        snapshot.seek(0)
    if destination is not None:
        check_path(destination, "directory")
        require(not destination.exists(), "release_conflict", "Release staging path already exists.")
    feature = historical is not None or entry.get("topology", {}).get("schema") == 2
    if feature:
        from artifacts import ExpansionBudget
        expansion_budget = expansion_budget or ExpansionBudget()
        expansion_budget.retain_archive(archive.stat().st_size if snapshot is None else os.fstat(snapshot.fileno()).st_size)
    try:
        with tarfile.open(archive if snapshot is None else None, "r:gz", fileobj=snapshot) as bundle:
            members, names, total = [], set(), 0
            manifest = None
            for item in bundle:
                require(len(members) < MAX_FILES * 2, "unsafe_archive", "Archive has too many members.")
                name = safe_member(item.name)
                require(name not in names and (item.isfile() or item.isdir()), "unsafe_archive", "Archive has duplicate paths or unsupported entry types.")
                names.add(name)
                if feature and name != ".":
                    expansion_budget.charge(name, item.size if item.isfile() else 0, directory=item.isdir())
                total += item.size
                require(total <= MAX_EXPANDED_BYTES, "unsafe_archive", "Archive expands beyond its size limit.")
                if item.isfile():
                    require(feature or name == "manifest.json" or allowed_file(name), "unsafe_archive", "Release contains unexpected files.")
                    if name == "manifest.json":
                        require(item.size <= 4 * 1024 * 1024, "invalid_release", "Manifest exceeds size limit.")
                        manifest = parse_json(bundle.extractfile(item).read())
                else:
                    require(feature or name in (".", "config", "public", "private-source-maps") or name.startswith(("public/", "private-source-maps/")), "unsafe_archive", "Unexpected release directory.")
                members.append((item, name))
            manifest = validate_manifest(manifest, entry, reviewed=reviewed)
            if historical is not None:
                from contracts import canonical_digest
                require(manifest["schema"] == 2 and (manifest["version"], canonical_digest(manifest)) == historical,
                        "release_identity", "Uploaded manifest differs from the published rollback target.")
            actual = {name for item, name in members if item.isfile() and name != "manifest.json"}
            require(actual == set(manifest["files"]), "release_inventory", "Archive files differ from the manifest.")
            if feature:
                require(manifest["schema"] == 2 and all(name == "." or any(file.startswith(name + "/") for file in actual)
                        for item, name in members if item.isdir()), "release_inventory", "Feature archive has undeclared directories.")
            from rehearsal_storage import reject_marker
            config_member = bundle.getmember("config/deploy.toml")
            require(config_member.size <= 4 * 1024 * 1024, "invalid_release", "Deployment configuration exceeds its bound.")
            try:
                reject_marker(tomllib.loads(bundle.extractfile(config_member).read().decode()))
            except (ValueError, UnicodeError):
                raise DeployError("invalid_release", "Deployment configuration is invalid TOML.") from None
            if manifest_check is not None:
                manifest_check(manifest)
            if destination is None:
                return manifest
            # Explicit modes: the service account executes the release, and a
            # hardened root umask must not make it root-only.
            destination.mkdir(mode=0o755, parents=True)
            destination.chmod(0o755)
            for item, name in members:
                if not item.isfile():
                    continue
                target = destination / name
                check_path(target, "file")
                for parent in reversed(Path(name).parents[:-1]):
                    directory = destination / parent
                    # Source maps stay private from the first write, including failed extraction.
                    mode = release_member_mode(parent.parts[0], directory=True)
                    directory.mkdir(mode=0o700, exist_ok=True)
                    directory.chmod(mode)
                with bundle.extractfile(item) as source, target.open("xb") as output:
                    shutil.copyfileobj(source, output, length=1024 * 1024)
                target.chmod(release_member_mode(name, feature=feature))
                if name != "manifest.json":
                    require(digest(target) == manifest["files"][name], "release_checksum", "A release file differs from its manifest checksum.")
            if not feature:
                write_runtime_descriptor(host, entry, destination)
            return manifest
    except (tarfile.TarError, OSError, EOFError):
        raise DeployError("invalid_archive", "Cannot read the release archive safely.") from None


def release_path(host, entry, version):
    require(valid_version(version), "invalid_release", "Invalid release version.")
    return check_path(host.paths.opt(entry["name"]) / "releases" / version, "directory")


def verified_release(host, entry, manifest, *, reviewed=False, protected=False):
    validate_manifest(manifest, entry, reviewed=reviewed)
    path = release_path(host, entry, manifest["version"])
    if protected:
        from admission import protected_path
        for member in manifest["files"]:
            protected_path(host, path / member, "file")
    require(read_json(path / "manifest.json") == manifest
            and all(digest(check_path(path / name, "file")) == checksum for name, checksum in manifest["files"].items()),
            "release_conflict", "Immutable release contents differ from their recorded checksums.")
    return path


def current_release_link(host, entry):
    """Return the current release symlink path probed by host reports and migrate-status."""
    return host.paths.opt(entry["name"]) / "current"


def current_version(host, entry):
    opt = check_path(host.paths.opt(entry["name"]), "directory")
    link = current_release_link(host, entry)
    if not link.exists() and not link.is_symlink():
        return None
    require(link.is_symlink(), "current_conflict", "Current release must be an owned release symlink.")
    target = os.readlink(link)
    require(target.startswith("releases/") and valid_version(target.removeprefix("releases/")), "current_conflict", "Current link points outside this instance's releases.")
    require(release_path(host, entry, target[9:]).is_dir(), "current_missing", "Current release directory is missing.")
    return target[9:]


def switch_to(host, entry, version):
    release_path(host, entry, version)
    current_version(host, entry)  # refuse a foreign/non-symlink current
    opt = host.paths.opt(entry["name"])
    temporary = opt / (".current-" + uuid.uuid4().hex)
    try:
        temporary.symlink_to("releases/" + version)
        os.replace(temporary, opt / "current")
        fd = os.open(opt, os.O_RDONLY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
    finally:
        if temporary.is_symlink():
            temporary.unlink()


def app(host, entry, release, command, env_file=None, extra=(), timeout=90, check=True, errors=None):
    from rehearsal_storage import environment as rehearsal_environment
    environment = {"WEB__PUBLIC_DIR": str(release / "public"), **rehearsal_environment(entry)}
    if entry.get("topology", {}).get("schema") == 2 or "deployment_selection" in entry:
        from feature_lifecycle import load
        from runtime_config import console_binding_descriptor, effective_environment_path
        if env_file is None:
            _, _, inventory, _ = load(host, entry)
            env_file = effective_environment_path(host, entry, inventory.resolution)
        relative = Path(env_file).relative_to(host.paths.instance_config(entry["name"]))
        require(len(relative.parts) == 4 and relative.parts[0] == "runtime" and relative.parts[2:] == ("http", "app.env"),
                "runtime_resolution", "Console calls require the selected HTTP environment.")
        descriptor = console_binding_descriptor(host, entry, relative.parts[1])
        environment["FOUNDRY_DEPLOY_RUNTIME_FILE"] = str(descriptor)
    config = env_file or host.paths.instance_config(entry["name"]) / "app.env"
    check_path(config, "file")
    run_kwargs = {"env": environment, "timeout": timeout, "check": check,
                  "cwd": check_path(host.paths.data(entry["name"]), "directory")}
    if errors is not None:
        run_kwargs["errors"] = errors
    return host.run(["runuser", "-u", entry["name"], "--", str(release / "artisan"), command,
                     "--config", str(release / "config/deploy.toml"), "--env-file", str(config), *extra],
                    **run_kwargs)


STORAGE_CONFIGURATION = ("APP__SERVICES__STORAGE__", "APP__SERVICES__CREDENTIALS")


def probe_storage(host, entry, release, env_file=None):
    """Prove every configured disk accepts a write, read and delete before it goes live."""
    result = app(host, entry, release, "deploy:storage-probe", env_file, timeout=300, check=False)
    if result.returncode == 2:
        raise DeployError("storage_probe_unavailable",
                          "Register deploy:storage-probe as the deployment guide shows and rebuild the release.")
    code, detail = "storage_probe_invalid", "Storage probe returned no valid report; no settings or release were switched. Run artisan deploy:storage-probe on the host to see why."
    try:
        report = parse_json(result.stdout)
    except (DeployError, TypeError):
        raise DeployError(code, detail) from None
    require(isinstance(report, dict) and set(report) == {"schema", "disks"}
            and type(report["schema"]) is int and report["schema"] == 1
            and isinstance(report["disks"], list) and len(report["disks"]) <= 64, code, detail)
    names, failures = set(), []
    for disk in report["disks"]:
        require(isinstance(disk, dict) and {"disk", "outcome"} <= set(disk)
                and set(disk) <= {"disk", "outcome", "stage", "code", "leftover_key"}, code, detail)
        name = disk["disk"]
        require(isinstance(name, str) and re.fullmatch(r"[a-z0-9][a-z0-9_.-]{0,127}", name) is not None
                and name not in names and disk["outcome"] in ("ok", "failed"), code, detail)
        names.add(name)
        if disk["outcome"] == "ok":
            require(set(disk) == {"disk", "outcome"}, code, detail)
            continue
        require(isinstance(disk.get("stage"), str) and disk["stage"] in ("write", "read", "delete")
                and isinstance(disk.get("code"), str)
                and re.fullmatch(r"storage_[a-z][a-z0-9_]{0,63}", disk["code"]) is not None, code, detail)
        leftover = disk.get("leftover_key")
        require("leftover_key" not in disk or (isinstance(leftover, str)
                and re.fullmatch(r"foundry-deploy-probe/[a-f0-9]{32}", leftover) is not None), code, detail)
        failure = f"{name}: stage {disk['stage']}, code {disk['code']}; check that disk's bucket and credentials"
        if leftover:
            failure += f"; leftover_key {leftover}"
        failures.append(failure)
    if failures:
        raise DeployError("storage_probe_failed", "Storage probe failed: " + "; ".join(failures) + ".")
    require(result.returncode == 0, code, detail)


def release_redis_inventory(host, entry, release, env_file=None):
    """One candidate invocation supplies both exact key and channel inventories."""
    inventory = parse_json(app(host, entry, release, "redis:keys", env_file).stdout)
    return {"patterns": redis_grant_patterns(entry, inventory),
            "channels": redis_channel_patterns(entry, inventory)}


def _redis_transition(host, registry, entry, inventory, state=None):
    if state is not None:
        state["last_attempt"].update(redis_target=inventory, redis_pending=True)
        host.save_state(entry, state)
    reconcile_redis_grants(host, registry, entry, inventory["patterns"], channels=inventory["channels"])
    if state is not None:
        state["last_attempt"]["redis_pending"] = False
        host.save_state(entry, state)


def resume_redis_transition(host, registry, entry, state):
    attempt = state.get("last_attempt") or {}
    if attempt.get("redis_pending"):
        _redis_transition(host, registry, entry, attempt["redis_target"], state)


def widen_redis_grants(host, registry, entry, inventory, state=None):
    target = {"patterns": sorted(set(granted_redis_patterns(entry)) | set(inventory["patterns"])),
              "channels": sorted(set(granted_redis_channels(entry)) | set(inventory["channels"]))}
    _redis_transition(host, registry, entry, target, state)


def narrow_redis_grants(host, registry, entry, inventory, state=None):
    try:
        _redis_transition(host, registry, entry, inventory, state)
        return []
    except (DeployError, OSError, KeyError, TypeError, ValueError):
        return ["redis_grants_not_narrowed"]


def queue_redis_narrowing(state, inventory):
    state["last_attempt"].update(redis_target=copy.deepcopy(inventory), redis_pending=True)


def cleanup_configuration_candidate(host, entry, state):
    attempt = state.get("last_attempt") or {}
    if attempt.get("action") != "config":
        return False
    candidate = check_path(host.paths.instance_config(entry["name"]) / "app.env.next", "file")
    if not candidate.exists():
        return False
    require(digest(candidate) == attempt["configuration_sha256"], "configuration_reconciliation",
            "Configuration candidate differs from its recorded intent.")
    candidate.unlink()
    directory = os.open(candidate.parent, os.O_RDONLY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)
    return True


def ensure_key_archive(host, entry, state):
    obligation = state.get("key_archive") or {}
    if not obligation.get("pending"):
        return False
    revision = obligation["configuration_revision"]
    attempt = read_configuration_intent(host, entry, obligation["attempt_id"], revision)
    selected = digest(host.paths.instance_config(entry["name"]) / "app.env")
    if selected == attempt["previous_configuration_sha256"] and entry["configuration_revision"] < revision:
        state.pop("key_archive")  # The candidate was never selected.
        host.save_state(entry, state)
        return True
    require(selected == attempt["configuration_sha256"] and entry["configuration_revision"] == revision,
            "configuration_reconciliation", "Key archival requires the recorded configuration revision.")
    try:
        backup.archive_keys(host, entry)
    finally:
        state["backup"] = copy.deepcopy(host.load_state(entry).get("backup", entry.get("backup", {})))
    obligation.update(pending=False, archived_at=now())
    host.save_state(entry, state)
    return True


def record_background_recovery(host, entry, state):
    prior = {}
    selected = state["last_attempt"].get("roles")
    if selected is None:
        selected = enabled_roles(host, entry)
    else:
        selected = unit_selection_identities(entry["profile"]["instance_id"], selected)
    for role, unit in selected_units(entry, roles=selected).items():
        if role.role == "http":
            continue
        observed = service(host, unit)["ActiveState"]
        require(observed in ("active", "inactive", "failed"), "service_inspection",
                "Background role state is not stable; retry after it settles.")
        prior[role.role] = observed
    state["last_attempt"].update(prior_background=prior, role_recovery_pending=True)
    host.save_state(entry, state)


def resume_background_recovery(host, entry, state):
    attempt = state.get("last_attempt") or {}
    if not attempt.get("role_recovery_pending"):
        return False
    ensure_key_archive(host, entry, state)
    units = instance_units(entry)
    for name, prior in attempt["prior_background"].items():
        role = UnitIdentity(entry["profile"]["instance_id"], name, 1)
        if prior == "active":
            host.run(["systemctl", "start", units[role]], timeout=60)
            require(service(host, units[role])["ActiveState"] == "active", "role_recovery",
                    "A previously running background role has not recovered.")
    attempt["role_recovery_pending"] = False
    host.save_state(entry, state)
    return True


def resume_terminal_obligations(host, registry, entry, state):
    require_idle(state)
    attempt = state.get("last_attempt") or {}
    if attempt.get("rotation_operation_id"):
        save_rotation_outcome(host, entry, attempt)
    changed = cleanup_configuration_candidate(host, entry, state)
    changed = ensure_key_archive(host, entry, state) or changed
    changed = resume_background_recovery(host, entry, state) or changed
    pending = bool(attempt.get("redis_pending"))
    resume_redis_transition(host, registry, entry, state)
    return changed or pending


MIGRATION_STATUS_TIMEOUT = 90
MIGRATION_REPORT_TIMEOUT = 5.0
MIGRATION_OUTPUT_BYTES = 8 * 1024
MIGRATION_MAX_PROBLEMS = 64
MIGRATION_PROBLEM_BYTES = 1024
MIGRATION_FAILURE_REASONS = frozenset({
    "missing_release",
    "missing_environment",
    "command_failed",
    "timeout",
    "command_unavailable",
    "invalid_output",
    "reconciliation_required",
})


def _sanitize_control_chars(text):
    cleaned = []
    for ch in text:
        category = unicodedata.category(ch)
        if category == "Cs":
            cleaned.append("\ufffd")
        elif ch in ("\n", "\t") or category != "Cc":
            cleaned.append(ch)
    return "".join(cleaned)


def _bounded_tail(data, limit=MIGRATION_OUTPUT_BYTES):
    if data is None:
        return ""
    if isinstance(data, (bytes, bytearray)):
        text = bytes(data).decode("utf-8", errors="replace")
    else:
        text = str(data)
    cleaned = _sanitize_control_chars(text)
    encoded = cleaned.encode("utf-8", errors="replace")
    if len(encoded) <= limit:
        return cleaned
    tail = encoded[-limit:]
    start = 0
    while start < len(tail) and (tail[start] & 0xC0) == 0x80:
        start += 1
    return tail[start:].decode("utf-8", errors="replace")


def _bounded_head(text, limit=MIGRATION_PROBLEM_BYTES):
    cleaned = _sanitize_control_chars(text)
    encoded = cleaned.encode("utf-8", errors="replace")
    if len(encoded) <= limit:
        return cleaned
    head = encoded[:limit]
    while head:
        try:
            return head.decode("utf-8")
        except UnicodeDecodeError:
            head = head[:-1]
    return ""


def _sanitize_json_value(value):
    if isinstance(value, str):
        return _sanitize_control_chars(value)
    if isinstance(value, list):
        return [_sanitize_json_value(item) for item in value]
    if isinstance(value, dict):
        return {_sanitize_control_chars(str(k)): _sanitize_json_value(v) for k, v in value.items()}
    return value


def _bound_problem_entry(item, limit=MIGRATION_PROBLEM_BYTES):
    sanitized = _sanitize_json_value(item)
    encoded = json.dumps(sanitized, separators=(",", ":"), sort_keys=True).encode("utf-8", errors="replace")
    if len(encoded) <= limit:
        return sanitized
    text = sanitized if isinstance(sanitized, str) else encoded.decode("utf-8", errors="replace")
    bounded = _bounded_head(text, limit)
    while bounded and len(json.dumps(bounded, separators=(",", ":")).encode("utf-8", errors="replace")) > limit:
        bounded = bounded[:-1]
    return bounded


def _project_conflicting_migration(item):
    if isinstance(item, dict):
        selected = {key: item[key] for key in ("key", "origin", "id", "version", "name", "state") if key in item}
        if selected:
            return selected
    return item


def _extract_target_problems(targets):
    projected = []
    remaining = MIGRATION_MAX_PROBLEMS
    for target in targets[:MIGRATION_MAX_PROBLEMS]:
        if not isinstance(target, dict):
            continue
        schema = target.get("schema")
        schema_name = schema if isinstance(schema, str) and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,62}", schema) else None
        raw_problems = target.get("problems")
        entries = []
        if isinstance(raw_problems, list):
            for item in raw_problems:
                if remaining <= 0:
                    break
                entries.append(_bound_problem_entry(item))
                remaining -= 1
        raw_migrations = target.get("migrations")
        conflicting = []
        if isinstance(raw_migrations, list):
            for migration in raw_migrations:
                if isinstance(migration, dict) and migration.get("state") in ("pending", "applied"):
                    continue
                if remaining <= 0:
                    break
                conflicting.append(_bound_problem_entry(_project_conflicting_migration(migration)))
                remaining -= 1
        projected.append({"schema": schema_name, "problems": entries, "migrations": conflicting})
    return projected


def _check_migration_json_limit(response):
    require(len(json.dumps(response, separators=(",", ":")).encode("utf-8", errors="replace")) + 1 <= MAX_JSON,
            "migration_status_too_large", "Migration status response exceeds the JSON size limit.")


def _validate_migration_document(stdout, *, collect_failure=False):
    """Single owner of migrate:status output validation.

    Preserves the strict per-target validation order and DeployError codes.
    """
    try:
        report = parse_json(stdout)
    except (DeployError, TypeError) as error:
        if not isinstance(error, DeployError):
            error = DeployError("migration_status", "Migration status output is invalid.")
        if collect_failure:
            return None, "invalid_output", error, None
        raise error from None
    if not (isinstance(report, dict) and isinstance(report.get("targets"), list) and report["targets"]):
        error = DeployError("migration_status", "Migration status did not return declared database targets.")
        if collect_failure:
            return None, "invalid_output", error, None
        raise error
    pending, targets = False, []
    for target in report["targets"]:
        if not (isinstance(target, dict) and isinstance(target.get("migrations"), list) and not target.get("problems")):
            error = DeployError(
                "migration_reconciliation",
                "Migration history needs reconciliation; inspect artisan migrate:status on the host.")
            if not collect_failure:
                raise error
            structural_invalid = (
                not isinstance(target, dict)
                or not isinstance(target.get("migrations"), list)
                or (target.get("problems") is not None and not isinstance(target.get("problems"), list))
            )
            reason = "invalid_output" if structural_invalid else "reconciliation_required"
            return None, reason, error, None if structural_invalid else report["targets"]
        applied_count, pending_count = 0, 0
        for migration in target["migrations"]:
            if not (isinstance(migration, dict) and migration.get("state") in ("pending", "applied")):
                error = DeployError(
                    "migration_reconciliation",
                    "Migration history is incomplete or changed; administrator reconciliation required.")
                if not collect_failure:
                    raise error
                return None, "reconciliation_required", error, report["targets"]
            if migration["state"] == "pending":
                pending = True
                pending_count += 1
            else:
                applied_count += 1
        disabled = target.get("disabled_pending", [])
        if not isinstance(disabled, list):
            error = DeployError("migration_status", "Disabled migration status is invalid.")
            if collect_failure:
                return None, "invalid_output", error, None
            raise error
        rows = []
        for item in disabled:
            if not (isinstance(item, dict) and item.get("state") == "pending_feature_disabled"
                    and isinstance(item.get("key"), dict)
                    and all(isinstance(item["key"].get(key), str) and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", item["key"][key])
                            for key in ("origin", "id"))):
                error = DeployError("migration_status", "Disabled migration status is invalid.")
                if collect_failure:
                    return None, "invalid_output", error, None
                raise error
            rows.append({"key": {key: item["key"][key] for key in ("origin", "id")}, "state": item["state"]})
        schema = target.get("schema")
        if not (isinstance(schema, str) and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,62}", schema)):
            error = DeployError("migration_status", "Migration target schema is invalid.")
            if collect_failure:
                return None, "invalid_output", error, None
            raise error
        targets.append({"schema": schema, "applied": applied_count, "pending": pending_count, "disabled_pending": rows})
    status = {"pending": pending, "targets": targets}
    if collect_failure:
        return status, None, None, None
    return status


def migration_report(host, entry, release, env_file=None, timeout=MIGRATION_STATUS_TIMEOUT):
    stdout = app(host, entry, release, "migrate:status", env_file=env_file,
                 extra=("--database", "primary"), timeout=timeout).stdout
    status = _validate_migration_document(stdout)
    return {
        "pending": status["pending"],
        "targets": [{"schema": target["schema"], "disabled_pending": target["disabled_pending"]}
                    for target in status["targets"]],
    }


def migration_status(host, entry, release, env_file=None):
    return migration_report(host, entry, release, env_file)["pending"]


def _elapsed_seconds(started):
    return round(max(0.0, time.monotonic() - started), 3)


def _migration_failure(entry, version, reason, error, started, *, extra=None):
    response = {
        "instance": entry["name"],
        "live_version": version,
        "available": False,
        "reason": reason,
        "code": error.code,
        "detail": error.detail,
        "seconds": _elapsed_seconds(started),
        "report_limit_seconds": MIGRATION_REPORT_TIMEOUT,
    }
    if extra:
        response.update(extra)
    _check_migration_json_limit(response)
    return response


def diagnose_migrations(host, entry, timeout=MIGRATION_STATUS_TIMEOUT):
    """Run the report's migrate:status probe with a fixed timeout and return bounded diagnostics."""
    started = time.monotonic()
    version = None
    try:
        version = current_version(host, entry)
        require(version is not None, "no_release", "No release has been deployed.")
        release_link = current_release_link(host, entry)
    except DeployError as error:
        return _migration_failure(entry, version, "missing_release", error, started)
    except OSError:
        return _migration_failure(
            entry, version, "missing_release",
            DeployError("current_missing", "Current release directory cannot be inspected."), started)

    try:
        if not is_feature(entry):
            config = check_path(host.paths.instance_config(entry["name"]) / "app.env", "file")
            require(config.is_file(), "environment_missing", "The instance environment file is missing.")
        result = app(host, entry, release_link, "migrate:status", env_file=None,
                     extra=("--database", "primary"), timeout=timeout, check=False, errors="replace")
    except CommandTimeout as error:
        return _migration_failure(entry, version, "timeout", error, started)
    except OperationTimeout:
        return _migration_failure(
            entry, version, "timeout",
            CommandTimeout("command_unavailable", "Required host command failed to start or exceeded its deadline."), started)
    except DeployError as error:
        reason = "command_unavailable" if error.code == "command_unavailable" else "missing_environment"
        return _migration_failure(entry, version, reason, error, started)
    except OSError:
        return _migration_failure(
            entry, version, "command_unavailable",
            DeployError("command_unavailable", "Required host command failed to start or exceeded its deadline."), started)

    if result.returncode != 0:
        command = Path(result.args[0]).name if getattr(result, "args", None) else "artisan"
        error = DeployError("command_failed", f"Host operation failed ({command}); inspect it privately on the host.")
        return _migration_failure(
            entry, version, "command_failed", error, started,
            extra={
                "exit_code": result.returncode,
                "stderr": _bounded_tail(result.stderr),
                "stdout": _bounded_tail(result.stdout),
            })

    status, reason, error, raw_targets = _validate_migration_document(result.stdout, collect_failure=True)
    if reason is None:
        elapsed = _elapsed_seconds(started)
        response = {
            "instance": entry["name"],
            "live_version": version,
            "available": True,
            "pending": status["pending"],
            "targets": status["targets"],
            "seconds": elapsed,
            "report_limit_seconds": MIGRATION_REPORT_TIMEOUT,
        }
        if elapsed > MIGRATION_REPORT_TIMEOUT:
            response["exceeds_report_limit"] = True
        _check_migration_json_limit(response)
        return response

    extra = {
        "exit_code": result.returncode,
        "stderr": _bounded_tail(result.stderr),
    }
    if reason == "invalid_output":
        extra["stdout"] = _bounded_tail(result.stdout)
    elif reason == "reconciliation_required":
        extra["targets"] = _extract_target_problems(raw_targets or [])
    return _migration_failure(entry, version, reason, error, started, extra=extra)


def backup_database(host, entry, attempt_id):
    """Require a durable PITR recovery point before running migrations."""
    return backup.recovery_point(host, entry, attempt_id)


READINESS_SECONDS = 90
STABILITY_SECONDS = 5


def stop_background(host, entry, timeout=100, *, roles=None):
    units = selected_units(entry, roles=roles)
    background = [units[identity] for role in ("scheduler", "worker")
                  for identity in units if identity.role == role]
    if background:
        host.run(["systemctl", "stop", *background], timeout=timeout)


def _remaining(deadline, maximum=5):
    available = deadline - time.monotonic()
    if available <= 0:
        raise OperationTimeout("readiness budget exhausted")
    return min(maximum, available)


def worker_connection(host, entry, candidate, *, env_file=None):
    """Resolve an explicitly selected worker from its target release and private inputs."""
    configuration = host.paths.instance_config(entry["name"])
    values = parse_env(check_path(env_file if env_file is not None else configuration / "app.env", "file").read_text())
    key = "APP__WORKER__CONNECTION"
    if key + "_FILE" in values:
        from runtime_config import _read_value_file
        connection = _read_value_file(host, entry, values[key + "_FILE"])
    elif key in values:
        connection = values[key]
    else:
        with (candidate / "config/deploy.toml").open("rb") as source:
            settings = tomllib.load(source)
        connection = settings.get("app", {}).get("worker", {}).get("connection")
    require(isinstance(connection, str) and re.fullmatch(r"[a-z0-9][a-z0-9_.-]{0,127}", connection),
            "worker_configuration", "Declare app.worker.connection explicitly for the worker role.")
    return connection


def prepare_worker(host, entry, candidate=None):
    if not any(identity.role == "worker" for identity in instance_units(entry)):
        return
    if candidate is None:
        version = current_version(host, entry)
        require(version is not None, "worker_configuration", "A selected release is required for the worker.")
        candidate = release_path(host, entry, version)
    connection = worker_connection(host, entry, candidate)
    configuration = host.paths.instance_config(entry["name"])
    host.owned_write(configuration / "worker.env", dump_env({"FOUNDRY_WORKER_CONNECTION": connection}),
                     mode=0o640, group=entry["name"])


def enabled_roles(host, entry, timeout=5):
    """Read the systemd enablement that owns which declared roles should run."""
    from services import enabled_units
    return list(enabled_units(host, instance_units(entry), timeout))


def role_status(entry, roles, complete="healthy"):
    if not roles:
        return "stopped"
    return complete if set(roles) == set(instance_units(entry)) else "degraded"


def restart(host, entry, state=None, *, role="all", roles=None):
    """Explicit operator restarts enable; recorded role sets preserve enablement."""
    ensure_key_archive(host, entry, state if state is not None else host.load_state(entry))
    start_roles(host, entry, role=role, roles=roles, enable=roles is None)


def _prepare_units(host, units, deadline, enable):
    if enable:
        host.run(["systemctl", "enable", *units.values()], timeout=_remaining(deadline, 10))
    # systemd exits 1 for a unit it hasn't loaded, as on a first deploy.
    host.run(["systemctl", "reset-failed", *units.values()], timeout=_remaining(deadline, 10), check=False)


def start_roles(host, entry, *, http_only=False, role="all", roles=None, enable=True):
    """Start selected roles under one deadline, with HTTP ready before backgrounds."""
    units = selected_units(entry, role, roles=roles)
    http = UnitIdentity(entry["profile"]["instance_id"], "http", 1)
    if http_only:
        units = {http: units[http]}
    if not units:
        return
    if any(identity.role == "worker" for identity in units):
        prepare_worker(host, entry)
    if role != "all":
        try:
            with wall_clock_budget(READINESS_SECONDS):
                deadline = time.monotonic() + READINESS_SECONDS
                _prepare_units(host, units, deadline, enable)
                host.run(["systemctl", "restart", *units.values()], timeout=_remaining(deadline, 60))
                require(ready(host, entry, timeout=_remaining(deadline, READINESS_SECONDS), role=role),
                        "readiness_failed", "Selected role did not become ready within the activation deadline.")
        except OperationTimeout:
            raise DeployError("readiness_failed", "Selected role exhausted the activation deadline.") from None
        return
    stop_background(host, entry, roles=list(units))
    try:
        with wall_clock_budget(READINESS_SECONDS):
            deadline = time.monotonic() + READINESS_SECONDS
            _prepare_units(host, units, deadline, enable)
            if http in units:
                host.run(["systemctl", "restart", units[http]], timeout=_remaining(deadline, 60))
                require(ready(host, entry, timeout=_remaining(deadline, READINESS_SECONDS), include_background=False),
                        "readiness_failed", "HTTP did not become ready; selected background roles remain stopped.")
            for name in ("worker", "scheduler"):
                for identity in units:
                    if identity.role == name:
                        host.run(["systemctl", "start", units[identity]], timeout=_remaining(deadline, 60))
            require(ready(host, entry, timeout=_remaining(deadline, READINESS_SECONDS),
                          include_background=not http_only, roles=list(units)),
                    "readiness_failed", "Required roles did not become ready within the activation deadline.")
    except OperationTimeout:
        raise DeployError("readiness_failed", "Required roles exhausted the activation deadline.") from None


def stop(host, entry, *, role="all", roles=None, disable=False):
    units = selected_units(entry, role, roles=roles)
    http = UnitIdentity(entry["profile"]["instance_id"], "http", 1)
    if not units:
        return
    if disable:
        host.run(["systemctl", "disable", *units.values()], timeout=60)
    if role != "all":
        host.run(["systemctl", "stop", *units.values()], timeout=100)
        return
    stop_background(host, entry, roles=list(units))
    if http in units:
        host.run(["systemctl", "stop", units[http]], timeout=60)


def _process(host, pid):
    """Read the kernel executable and reject a PID reused during inspection."""
    if not isinstance(pid, str) or not pid.isdigit() or int(pid) <= 0:
        return None
    proc = host.paths.p(f"/proc/{pid}")
    try:
        before = (proc / "stat").read_text().rsplit(") ", 1)[1].split()[19]
        exe = os.readlink(proc / "exe")
        info = (proc / "exe").stat()
        groups = (proc / "cgroup").read_text().splitlines()
        after = (proc / "stat").read_text().rsplit(") ", 1)[1].split()[19]
        if before != after or exe.endswith(" (deleted)") or not Path(exe).is_absolute():
            return None
        return {"exe": exe, "start": before, "device": info.st_dev, "inode": info.st_ino,
                "groups": [line.split(":", 2)[2] for line in groups]}
    except (OSError, IndexError, ValueError):
        return None


def service(host, unit, timeout=5):
    deadline = time.monotonic() + timeout
    result = None
    while True:
        command_timeout = timeout if result is None else deadline - time.monotonic()
        if result is not None and command_timeout <= 0:
            return result
        try:
            found = host.run(["systemctl", "show", unit,
                              "--property=LoadState,ActiveState,SubState,MainPID,NRestarts,ControlGroup,InvocationID,ExecMainStartTimestampMonotonic", "--no-pager"],
                             check=False, timeout=command_timeout)
        except DeployError as error:
            if result is not None and error.code == "command_unavailable":
                return result
            raise
        if found.returncode:
            raise DeployError("service_inspection", "Required service could not be inspected.")
        values = dict(line.split("=", 1) for line in found.stdout.splitlines() if "=" in line)
        result = {"unit": unit, **{key: values.get(key) for key in
                  ("LoadState", "ActiveState", "SubState", "MainPID", "NRestarts", "ControlGroup", "InvocationID", "ExecMainStartTimestampMonotonic")}}
        process = _process(host, result["MainPID"])
        result.update(exe=process["exe"] if process else None, process=process)
        pid = result["MainPID"]
        remaining = deadline - time.monotonic()
        if (process is not None or result["ActiveState"] not in ("active", "activating")
                or not isinstance(pid, str) or not pid.isdecimal() or int(pid) == 0 or remaining <= 0):
            return result
        # A missing /proc sample is not evidence of a different process. Reobserve
        # systemd too, so PID reuse or a real restart still reaches identity checks.
        time.sleep(min(.05, remaining))


def _matches_executable(observation, executable):
    process = observation.get("process")
    if not process or observation["LoadState"] != "loaded" or observation["ActiveState"] != "active":
        return False
    try:
        expected = executable.stat()
        return (process["exe"] == str(executable.resolve(strict=True))
                and (process["device"], process["inode"]) == (expected.st_dev, expected.st_ino)
                and observation["ControlGroup"] in process["groups"])
    except OSError:
        return False


def services(host, entry):
    result = {}
    selected = current_version(host, entry)
    executable = release_path(host, entry, selected) / "artisan" if selected else None
    inventory, held, enabled = None, set(), set()
    if "deployment_selection" in entry:
        from feature_lifecycle import load
        _, selection, inventory, _ = load(host, entry)
        held = set(unit_selection_identities(inventory.profile.instance_id, selection.maintenance_holds))
        enabled = set(enabled_roles(host, entry))
    for role, unit in instance_units(entry).items():
        if inventory is not None:
            executable = host.paths.p(inventory.specs[role].executable)
        try:
            observed = service(host, unit)
            if inventory is not None:
                observed["maintenance_held"] = role in held
                observed["enabled"] = role in enabled
            observed["executable_matches"] = bool(executable and _matches_executable(observed, executable))
            observed.pop("process", None)
            result[role] = observed
        except (DeployError, OSError):
            result[role] = {"unit": unit, "LoadState": None, "ActiveState": "unknown", "SubState": None,
                            "MainPID": None, "NRestarts": None, "exe": None, "executable_matches": False}
    return result


def readiness_body(body):
    return isinstance(body, dict) and set(body) == {"ready"} and body["ready"] is True


def liveness_body(body):
    return isinstance(body, dict) and set(body) == {"status"} and body["status"] == "ok"


def ready(host, entry, timeout=90, include_background=True, *, role="all", roles=None):
    try:
        with wall_clock_budget(timeout):
            return _ready(host, entry, time.monotonic() + timeout, include_background, role, roles)
    except (OperationTimeout, DeployError, OSError, ValueError):
        return False


def _ready(host, entry, deadline, include_background=True, role="all", roles=None):
    version = current_version(host, entry)
    if version is None:
        return False
    path = release_path(host, entry, version)
    verified_release(host, entry, read_json(path / "manifest.json"))
    units = selected_units(entry, role, roles=roles)
    http = UnitIdentity(entry["profile"]["instance_id"], "http", 1)
    if not units:
        return True
    if not include_background:
        units = {http: units[http]}
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    paused = (maintenance.status(host, entry, path) or {}).get("down") is True
    endpoint, accepts = ("/health/live", liveness_body) if paused else ("/health/ready", readiness_body)
    tokens, stable_since = None, None
    while time.monotonic() < deadline:
        live = {role: service(host, unit, timeout=_remaining(deadline)) for role, unit in units.items()}
        if any(item["ActiveState"] == "failed" or item["NRestarts"] != "0" for item in live.values()):
            return False
        healthy = all(_matches_executable(item, path / "artisan") for item in live.values())
        if healthy and http in units:
            try:
                try:
                    with opener.open(f"http://127.0.0.1:{entry['allocations']['http_port']}{endpoint}", timeout=_remaining(deadline, 3)) as response:
                        payload = response.read(4097)
                        body = parse_json(payload) if len(payload) <= 4096 else None
                        healthy = response.status == 200 and accepts(body)
                except urllib.error.HTTPError as error:
                    with error:
                        observed = maintenance.classify_readiness({"ready": False, "http_status": error.code}, {"down": paused})
                        healthy = observed.get("status") == "maintenance"
                listeners = host.run(["ss", "-Hltpn", f"sport = :{entry['allocations']['http_port']}"],
                                     check=False, timeout=_remaining(deadline))
                healthy = (healthy and listeners.returncode == 0
                           and any(f"pid={live[http]['MainPID']}," in line
                                   and f"127.0.0.1:{entry['allocations']['http_port']}" in line
                                   for line in listeners.stdout.splitlines()))
            except (OSError, ValueError):
                healthy = False
        observed = tuple((role, item["MainPID"], (item.get("process") or {}).get("start"), item["NRestarts"])
                         for role, item in live.items())
        if tokens is not None and observed != tokens:
            return False
        if healthy:
            if stable_since is None:
                tokens, stable_since = observed, time.monotonic()
            if time.monotonic() - stable_since >= STABILITY_SECONDS:
                return True
        else:
            stable_since = None
        time.sleep(_remaining(deadline, 0.1))
    return False


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def native_runtime(host, entry):
    if not entry["profile"].get("native_imaging", False):
        return
    code = "import ctypes,ctypes.util; v=ctypes.CDLL(ctypes.util.find_library('vips') or 'libvips.so.42'); print(str(v.vips_version(0))+'.'+str(v.vips_version(1)))"
    result = host.run(["python3", "-c", code], check=False)
    parts = result.stdout.strip().split(".")
    require(result.returncode == 0 and len(parts) == 2 and all(p.isdigit() for p in parts)
            and int(parts[0]) == 8 and int(parts[1]) >= 18, "native_runtime_missing", "Native imaging requires a compatible prebuilt libvips 8.18+ ABI 42 runtime; the server will not build it.")


def require_idle(state):
    previous = state.get("last_attempt")
    require(not previous or previous.get("outcome") not in ("running", "needs_reconciliation"), "reconciliation_required", "An operation was interrupted; inspect status and reconcile before retrying.")


def begin(host, entry, state, action, version, metadata=None, *, persist=True):
    require_idle(state)
    attempt = {"id": time.strftime("%Y%m%dT%H%M%SZ", time.gmtime()) + "-" + uuid.uuid4().hex[:12],
               "action": action, "release": version, "started_at": now(), "finished_at": None,
               "outcome": "running", "phase": "validation", "error": None}
    if metadata:
        attempt.update(metadata)
    previous = state.get("last_attempt") or {}
    if previous.get("redis_pending"):
        attempt.update(redis_pending=True, redis_target=copy.deepcopy(previous["redis_target"]))
    state["last_attempt"] = attempt
    state["status"] = "deploying"
    if persist:
        host.save_state(entry, state)
    return attempt


def phase(host, entry, state, name):
    state["last_attempt"]["phase"] = name
    host.save_state(entry, state)


def finish(host, entry, state, outcome, error=None):
    state["last_attempt"].update(outcome=outcome, finished_at=now(), error=error)
    state["history"] = [*state["history"], copy.deepcopy(state["last_attempt"])][-ATTEMPT_HISTORY:]
    host.save_state(entry, state)
    attempt = state["last_attempt"]
    if attempt.get("operation_id"):
        _save_operation(host, entry, attempt)
    if attempt.get("rotation_operation_id"):
        save_rotation_outcome(host, entry, attempt)


def configuration_intent_path(host, entry, attempt_id):
    require(valid_version(attempt_id), "configuration_reconciliation", "Invalid configuration intent identity.")
    parent = host.paths.p(instance_paths(entry["name"])["private"])
    host.check_control_directory(parent)
    return check_path(parent / ("configuration-" + attempt_id + ".json"), "file")


def persist_configuration_intents(host, entry, state):
    """Keep secret-derived configuration hashes outside public state."""
    for attempt in [state.get("last_attempt"), *state.get("history", [])]:
        if not attempt or attempt.get("action") != "config":
            continue
        require(not attempt.get("configuration_redacted"), "configuration_reconciliation",
                "Private configuration intent is required before writing operation state.")
        path = configuration_intent_path(host, entry, attempt["id"])
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        from contracts import atomic_json
        atomic_json(path, {key: attempt[key] for key in ("id", "configuration_revision", "configuration_sha256", "previous_configuration_sha256")}, mode=0o600)


def read_configuration_intent(host, entry, attempt_id, revision):
    path = configuration_intent_path(host, entry, attempt_id)
    require(path.exists() and path.stat().st_mode & 0o777 == 0o600
            and (host.paths.root != Path("/") or path.stat().st_uid == 0),
            "configuration_reconciliation", "Restore the private configuration intent before operating this instance.")
    intent = read_json(path)
    require(intent.get("id") == attempt_id and intent.get("configuration_revision") == revision,
            "configuration_reconciliation", "Private configuration intent identity differs.")
    return intent


def load_configuration_intents(host, entry, state):
    for attempt in [state.get("last_attempt"), *state.get("history", [])]:
        if not attempt or not attempt.get("configuration_redacted"):
            continue
        intent = read_configuration_intent(host, entry, attempt["id"], attempt["configuration_revision"])
        attempt.update({key: intent[key] for key in ("configuration_sha256", "previous_configuration_sha256")})
        attempt.pop("configuration_redacted")
    return state


def public_state(state):
    value = copy.deepcopy(state)
    for item in [value.get("last_attempt"), *value.get("history", [])]:
        if item:
            if item.get("action") == "config":
                item.pop("configuration_sha256", None)
                item.pop("previous_configuration_sha256", None)
                item["configuration_redacted"] = True
    return value


def _operation_path(host, entry, operation_id, *, existing=False):
    require(valid_uuid(operation_id), "invalid_operation", "An operation UUIDv4 is required.")
    parent = host.paths.p(instance_paths(entry["name"])["private"])
    host.check_control_directory(parent)
    path = check_path(parent / ("operation-" + operation_id + ".json"), "file")
    try:
        info = path.lstat()
    except FileNotFoundError:
        if existing:
            raise
        return path
    require(stat.S_ISREG(info.st_mode) and info.st_mode & 0o777 == 0o600
            and (info.st_uid == 0 or host.paths.root != Path("/")),
            "operation_ownership", "Operation receipts must be root-owned and private.")
    return path


def operation_record_exists(host, entry, operation_id):
    """Whether a finished operation has a private outcome record."""
    try:
        _operation_path(host, entry, operation_id, existing=True)
    except FileNotFoundError:
        return False
    return True


def _save_operation(host, entry, attempt):
    path = _operation_path(host, entry, attempt["operation_id"])
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    host.owned_write(path,
                     json.dumps(attempt, sort_keys=True) + "\n", mode=0o600)


def check_live_state(host, entry, state):
    current = current_version(host, entry)
    require(current == (state.get("current") or {}).get("version"), "state_drift", "Recorded state differs from the live release; reconcile before mutation.")


def restore_code(host, entry, state, current, previous, recovered_status, *, roles=None):
    """Restore verified code only; never reverse database work."""
    release = verified_release(host, entry, current)
    write_runtime_descriptor(host, entry, release)
    if roles is not None and state["last_attempt"]["action"] == "deploy":
        stop(host, entry, roles=[name for name in instance_units(entry) if name not in roles])
    if current_version(host, entry) != current["version"]:
        switch_to(host, entry, current["version"])
    state["current"], state["previous"] = current, previous
    restart(host, entry, state, roles=roles)
    state["status"] = role_status(entry, roles, recovered_status) if roles is not None else recovered_status


def service_script(host):
    # Recovery runs from a root-only staged bundle. The service account reads the installed copy of the same bundle.
    return str(host.paths.p(HOST_PATHS["current"]) / "lib/release.py")


def protect_maps(host, entry, release):
    source = release / "private-source-maps"
    host.run(["chown", "-R", "root:" + entry["name"], str(source)])
    for path in [source, *source.rglob("*")]:
        path.chmod(0o750 if path.is_dir() else 0o640)
    # The application can mutate its data directory. Never copy/chown there as
    # root: a concurrent symlink swap must not cross the service UID boundary.
    host.run(["runuser", "-u", entry["name"], "--", "python3", service_script(host),
              "copy-runtime-maps", str(source), str(host.paths.data(entry["name"]) / "private-source-maps")])


def copy_runtime_maps(source, destination):
    source = check_path(source, "directory")
    destination = check_path(destination, "directory")
    destination.mkdir(mode=0o700, exist_ok=True)
    destination.chmod(0o700)
    for maps in source.iterdir():
        target = check_path(destination / maps.name, "directory")
        if not target.exists():
            shutil.copytree(maps, target)
            for path in [target, *target.rglob("*")]:
                path.chmod(0o700 if path.is_dir() else 0o600)


def prune_runtime_maps(destination, protected):
    """Bound copied maps using release retention, always as the service account."""
    require(all(valid_version(version) for version in protected), "invalid_release", "Invalid retained source-map version.")
    destination = check_path(destination, "directory")
    if not destination.exists():
        return
    for path in destination.iterdir():
        if valid_version(path.name) and path.name not in protected and path.is_dir() and not path.is_symlink():
            shutil.rmtree(check_path(path, "directory"))


def prune(host, entry, state):
    from feature_lifecycle import refuse
    if is_feature(entry):
        refuse("release and artifact pruning")
    keep = entry["profile"]["retention"]
    protected = {(state.get(k) or {}).get("version") for k in ("current", "previous")}
    protected.add((state.get("last_attempt") or {}).get("release"))
    releases = host.paths.opt(entry["name"]) / "releases"
    candidates = sorted([p for p in releases.iterdir() if valid_version(p.name) and p.is_dir() and not p.is_symlink()], reverse=True)
    protected.update(p.name for p in candidates[:keep["server_releases"]])
    for path in candidates:
        if path.name not in protected:
            validate_manifest(read_json(path / "manifest.json"), entry)
            shutil.rmtree(check_path(path, "directory"))
    host.run(["runuser", "-u", entry["name"], "--", "python3", service_script(host),
              "prune-runtime-maps", str(host.paths.data(entry["name"]) / "private-source-maps"),
              *sorted(version for version in protected if version is not None)])
    for path in releases.glob(".stage-*"):
        if re.fullmatch(r"\.stage-[a-f0-9]{32}", path.name) and path.is_dir() and not path.is_symlink():
            shutil.rmtree(check_path(path, "directory"))


def publish_release(host, entry, staging, manifest):
    release = release_path(host, entry, manifest["version"])
    if release.exists():
        verified_release(host, entry, manifest)
        write_runtime_descriptor(host, entry, release)
    else:
        os.rename(staging, release)
    return release


def require_recovered_schema(host, entry, release):
    """The release's own status detects pending and unknown applied definitions."""
    try:
        require(not migration_status(host, entry, release), "recovery_schema_mismatch", "Pending migrations.")
    except DeployError:
        commit = entry.get("recovered_from", {}).get("release_commit")
        guidance = (f"Recover with the running release from commit {commit}." if commit else
                    "The running release commit is unknown in this archive; select the release that was running at the recovery target.")
        raise DeployError("recovery_schema_mismatch",
                          "Cannot prove an exact migration match with the restored database: pending, unknown applied, "
                          "changed or unreadable migration history is refused. Recovery runs no migrations or seeds. " + guidance) from None


def activate_recovered(host, registry, entry, archive, checksum, *, http_only=False):
    """Select recovered data's release without migrations, seeds or repository writes."""
    validate_runtime_environment(host, entry)
    staging = host.paths.opt(entry["name"]) / "releases" / (".stage-" + uuid.uuid4().hex)
    try:
        manifest = unpack_archive(host, Path(archive), staging, entry, checksum)
        release = publish_release(host, entry, staging, manifest)
        native_runtime(host, entry)
        protect_maps(host, entry, release)
        app(host, entry, release, "config:check")
        require_recovered_schema(host, entry, release)
        inventory = release_redis_inventory(host, entry, release)
        widen_redis_grants(host, registry, entry, inventory)
        state = host.load_state(entry)
        require_idle(state)
        if state['current'] is not None:
            # Recovery's journal binds one artifact across interrupted starts.
            require(state['current'] == manifest, 'recovery_release_changed',
                    'Recorded recovered release differs; resume with the approved archive.')
        state.update(current=manifest, previous=None, status="unknown")
        host.save_state(entry, state)
        switch_to(host, entry, manifest["version"])
        if not ready(host, entry, timeout=10, include_background=not http_only):
            start_roles(host, entry, http_only=http_only)
        state = host.load_state(entry)
        state['status'] = "healthy"
        host.save_state(entry, state)
        warnings = narrow_redis_grants(host, registry, entry, inventory)
        require(not warnings, "recovery_redis_pending", "Redis grant reconciliation must complete before recovery finishes.")
        return {"version": manifest["version"]}
    finally:
        if staging.exists():
            shutil.rmtree(staging)


def activate(host, project, profile, archive, checksum, operation_id=None):
    if profile.get("schema") == 3:
        from feature_lifecycle import request_operation
        return request_operation(host, "activate", project, profile, operation_id=operation_id,
                                 archive=str(archive), archive_sha256=checksum)
    require(operation_id is None or valid_uuid(operation_id), "invalid_operation", "Deployment operation ID must be a UUIDv4.")
    _, entry = host.require_identity(project, profile)
    require(entry["provisioning"]["state"] == "ready", "bootstrap_incomplete", "Bootstrap must finish before deployment.")
    # The host lock covers the shared Redis ACL file and registry grant record,
    # in bootstrap's host -> instance order.
    with host.lock("host"), host.lock(entry["profile"]["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        validate_runtime_environment(host, entry)
        state = host.load_state(entry)
        require_idle(state)
        check_live_state(host, entry, state)
        resume_terminal_obligations(host, registry, entry, state)
        import certificates
        certificates.retry_deferred(host, registry, entry)
        staging = host.paths.opt(entry["name"]) / "releases" / (".stage-" + uuid.uuid4().hex)
        try:
            manifest = unpack_archive(host, Path(archive), staging, entry, checksum)
            persist_declaration(host, entry, manifest, entry["topology"], entry["profile"], checksum)
            import upgrades
            pruned_tools = upgrades.prune_tools(host, registry["tools"]["bundle_sha256"])
            version = manifest["version"]
            prior_roles = enabled_roles(host, entry)
            if state["current"] and state["current"]["version"] == version:
                require(state["current"] == manifest, "release_conflict", "An existing release ID has different content.")
                if state["status"] in ("healthy", "rolled_back") and set(prior_roles) == set(instance_units(entry)):
                    release = verified_release(host, entry, state["current"])
                    write_runtime_descriptor(host, entry, release)
                    require(ready(host, entry, timeout=10), "readiness_failed", "Current release is no longer ready; inspect it before retrying.")
                    warnings = backup.initial_backup(host, entry)
                    return {"ok": True, "unchanged": True, "instance": entry["name"], "version": version,
                            **({"warnings": warnings} if warnings else {}),
                            **pruned_tools}
            release = publish_release(host, entry, staging, manifest)
            attempt = begin(host, entry, state, "deploy", version,
                            metadata={"recovery_operation_id": operation_id or str(uuid.uuid4()), "roles": list(unit_selection_names(prior_roles))})
            prior_current, prior_previous = state["current"], state["previous"]
            switched = False
            enabling_roles = False
            try:
                native_runtime(host, entry)
                protect_maps(host, entry, release)
                app(host, entry, release, "config:check")
                if entry.get("storage_bindings"):
                    probe_storage(host, entry, release)
                redis_patterns = release_redis_inventory(host, entry, release)
                attempt["redis_inventory"] = redis_patterns
                phase(host, entry, state, "redis")
                widen_redis_grants(host, registry, entry, redis_patterns, state)
                record_background_recovery(host, entry, state)
                stop_background(host, entry)
                if migration_status(host, entry, release):
                    phase(host, entry, state, "backup")
                    try:
                        attempt["backup"] = backup_database(host, entry, attempt["recovery_operation_id"])
                    finally:
                        state["backup"] = copy.deepcopy(host.load_state(entry).get("backup", entry.get("backup", {})))
                    attempt["role_recovery_pending"] = False
                    phase(host, entry, state, "migration")
                    app(host, entry, release, "migrate", extra=("--database", "primary"), timeout=900)
                attempt["role_recovery_pending"] = False
                phase(host, entry, state, "seed")
                app(host, entry, release, "db:seed", extra=("--database", "primary"), timeout=900)
                phase(host, entry, state, "switch")
                switch_to(host, entry, version)
                switched = True
                phase(host, entry, state, "health")
                restart(host, entry, state, roles=list(instance_units(entry)))
                enabling_roles = True
                host.run(["systemctl", "enable", *instance_units(entry).values()])
                if (state["current"] or {}).get("version") != version:
                    state["previous"] = state["current"]
                state["current"] = manifest
                state["status"] = "healthy"
                queue_redis_narrowing(state, redis_patterns)
                finish(host, entry, state, "succeeded")
            except (DeployError, OSError) as error:
                # An error during a migration may have committed work. It always
                # requires a fresh status inspection, never an automatic retry.
                failure_phase = state["last_attempt"]["phase"]
                code = error.code if isinstance(error, DeployError) else "filesystem_failed"
                if enabling_roles and set(prior_roles) != set(instance_units(entry)):
                    # Enable may have partially succeeded. Internal recovery cannot disable units.
                    if (state["current"] or {}).get("version") != version:
                        state["previous"] = state["current"]
                    state["current"] = manifest
                    state["status"] = "unknown"
                    finish(host, entry, state, "needs_reconciliation", "role_enablement_pending")
                    raise DeployError("role_enablement_pending", "The release passed readiness but role enablement or completion is uncertain; reconcile this deploy before another change.") from None
                state["status"] = role_status(entry, prior_roles, "failed") if prior_current else "failed"
                try:
                    if failure_phase in ("switch", "health"):
                        # Rename may succeed before fsync or recording its
                        # return fails. Inspect the actual link before recovery.
                        switched = current_version(host, entry) == version
                    if switched and prior_current:
                        restore_code(host, entry, state, prior_current, prior_previous, "rolled_back", roles=prior_roles)
                    elif switched:
                        stop(host, entry, roles=[name for name in instance_units(entry) if name not in prior_roles])
                        state["current"] = manifest  # first release has no previous code
                except (DeployError, OSError):
                    state["status"] = "unknown"
                    finish(host, entry, state, "needs_reconciliation", "code_recovery_failed")
                    raise DeployError("code_recovery_failed", "Code recovery could not be verified; inspect and reconcile the instance before retrying.") from None
                try:
                    resume_background_recovery(host, entry, state)
                except (DeployError, OSError):
                    pass  # The persisted obligation remains visible and retryable.
                finish(host, entry, state, "needs_reconciliation" if failure_phase in ("migration", "seed") else "failed", code)
                try:
                    prune(host, entry, state)
                except (DeployError, OSError):
                    pass  # retained diagnostics are safer than masking failure
                # A probe report holds no secrets, and naming the bad disk is what the operator needs.
                raise DeployError(code, error.detail if code.startswith("storage_probe_") else
                                  "Deployment failed; status records the phase and recovery outcome. Inspect the instance before retrying.") from None
            result = {"ok": True, "instance": entry["name"], "version": version, **pruned_tools}
            warnings = narrow_redis_grants(host, registry, entry, redis_patterns, state)
            try:
                prune(host, entry, state)
            except (DeployError, OSError):
                warnings.append("retention_incomplete")
            warnings.extend(backup.initial_backup(host, entry))
            if warnings:
                result["warnings"] = warnings
            return result
        finally:
            if staging.exists():
                shutil.rmtree(staging)



def legacy_rollback_plan(host, project, profile, target, expected_current, operation_id):
    from contracts import atomic_json, canonical_digest, contract_uuid
    from admission import protected_directory
    contract_uuid(operation_id)
    with host.lock("host"), host.lock(profile["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        require(not is_feature(entry), "capability_unavailable", "The instance classification changed; review rollback again.")
        path = host.paths.instance_state(entry["name"]) / "rollback-plans" / (operation_id + ".json")
        if path.exists():
            from admission import read_owned
            saved = read_owned(host, path, lambda value: value)
            require(saved["target"] == target and saved["expected_current"] == expected_current,
                    "operation_conflict", "Rollback review identity changed.")
            return saved
        require_idle(host.load_state(entry))
        require(current_version(host, entry) == expected_current, "stale_current", "Refresh the current release before reviewing rollback.")
        manifest = read_json(release_path(host, entry, target) / "manifest.json")
        verified_release(host, entry, manifest)
        declaration = target_declaration(host, entry, manifest)
        require(declaration["topology"] == {key: value for key, value in entry["topology"].items() if key != "sha256"},
                "release_topology", "Legacy operation shape cannot change topology; use a capable feature transition.")
        value = {"ok": True, "operation_id": operation_id, "target": target, "expected_current": expected_current,
                 "host_revision": registry["revision"], "configuration_revision": entry["configuration_revision"],
                 "archive_sha256": declaration["archive_sha256"], "manifest_sha256": declaration["manifest_sha256"],
                 "topology_sha256": declaration["topology_sha256"],
                 "migrations": migration_report(host, entry, release_path(host, entry, target))}
        value["plan_token"] = canonical_digest(value)
        path = host.paths.instance_state(entry["name"]) / "rollback-plans" / (operation_id + ".json")
        protected_directory(host, path.parent, 0o700)
        require(not path.exists() or read_json(path) == value, "operation_conflict", "Rollback review identity changed.")
        atomic_json(path, value, mode=0o600)
        return value

def rollback(host, project, profile, target, expected_current, operation_id, plan_token=None):
    _, selected_entry = host.require_identity(project, profile)
    from feature_lifecycle import request_operation
    if is_feature(selected_entry):
        return request_operation(host, "rollback", project, profile, operation_id=operation_id,
                                 target=target, expected_current=expected_current, plan_token=plan_token)
    require(valid_version(target) and valid_version(expected_current) and valid_uuid(operation_id),
            "invalid_rollback", "Rollback requires explicit target, expected current and an operation UUIDv4.")
    _, entry = host.require_identity(project, profile)
    with host.lock("host"), host.lock(entry["profile"]["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        require(not is_feature(entry), "capability_unavailable", "The instance classification changed; review rollback again.")
        state = host.load_state(entry)
        target_manifest = read_json(release_path(host, entry, target) / "manifest.json")
        validate_manifest(target_manifest, entry)
        declaration = target_declaration(host, entry, target_manifest)
        require(declaration["topology"] == {key: value for key, value in entry["topology"].items() if key != "sha256"},
                "release_topology", "Target topology differs from the registered legacy operation shape.")
        receipt = _operation_path(host, entry, operation_id)
        recorded = next((item for item in [state.get("last_attempt"), *reversed(state["history"])]
                         if item and item.get("operation_id") == operation_id), None)
        durable = read_json(receipt) if receipt.exists() else None
        prior = recorded if recorded and recorded["outcome"] not in ("running", "needs_reconciliation") else durable or recorded
        if prior:
            require(prior.get("action") == "rollback" and prior.get("release") == target
                    and prior.get("expected_current") == expected_current,
                    "operation_conflict", "Operation ID already belongs to a different request.")
            if prior["outcome"] in ("succeeded", "reconciled"):
                resume_terminal_obligations(host, registry, entry, state)
                if durable != prior:
                    _save_operation(host, entry, prior)
                return {"ok": True, "unchanged": True, "version": target, "operation_id": operation_id}
            require(prior["outcome"] not in ("running", "needs_reconciliation"),
                    "reconciliation_required", "Reconcile the interrupted rollback before retrying.")
            raise DeployError(prior.get("error") or "rollback_failed", "This rollback completed unsuccessfully; use a new operation ID.")
        if plan_token is not None:
            from contracts import canonical_digest
            from admission import read_owned
            plan_path = host.paths.instance_state(entry["name"]) / "rollback-plans" / (operation_id + ".json")
            plan = read_owned(host, plan_path, lambda value: value)
            require(plan_token == plan["plan_token"] == canonical_digest({k: v for k, v in plan.items() if k != "plan_token"})
                    and plan["target"] == target and plan["expected_current"] == expected_current
                    and plan["host_revision"] == registry["revision"]
                    and plan["configuration_revision"] == entry["configuration_revision"], "stale_plan", "Rollback review is stale.")
        require_idle(state)
        check_live_state(host, entry, state)
        validate_runtime_environment(host, entry)
        require(current_version(host, entry) == expected_current, "stale_current", "Current release differs from the expected release; refresh status.")
        manifest = read_json(release_path(host, entry, target) / "manifest.json")
        release = verified_release(host, entry, manifest)
        write_runtime_descriptor(host, entry, release)
        roles = enabled_roles(host, entry)
        if target == expected_current:
            require(ready(host, entry, roles=roles), "rollback_readiness", "Selected target is not ready.")
        original_current, original_previous = state["current"], state["previous"]
        resume_terminal_obligations(host, registry, entry, state)
        app(host, entry, release, "config:check")
        attempt = begin(host, entry, state, "rollback", target,
                        metadata={"operation_id": operation_id, "expected_current": expected_current, "roles": list(unit_selection_names(roles))})
        _save_operation(host, entry, attempt)
        if target == expected_current:
            state["status"] = role_status(entry, roles)
            finish(host, entry, state, "succeeded")
            return {"ok": True, "unchanged": True, "version": target, "operation_id": operation_id}
        try:
            attempt["redis_inventory"] = release_redis_inventory(host, entry, release)
            phase(host, entry, state, "redis")
            widen_redis_grants(host, registry, entry, attempt["redis_inventory"], state)
            stop_background(host, entry, roles=roles)
            phase(host, entry, state, "switch")
            switch_to(host, entry, target)
            phase(host, entry, state, "health")
            restart(host, entry, state, roles=roles)
            state["current"], state["previous"] = manifest, original_current
            state["status"] = role_status(entry, roles, "rolled_back")
            queue_redis_narrowing(state, attempt["redis_inventory"])
            finish(host, entry, state, "succeeded")
        except (DeployError, OSError) as error:
            code = error.code if isinstance(error, DeployError) else "filesystem_failed"
            try:
                restore_code(host, entry, state, original_current, original_previous, "healthy", roles=roles)
            except (DeployError, OSError):
                state["status"] = "unknown"
                finish(host, entry, state, "needs_reconciliation", "code_recovery_failed")
                raise DeployError("code_recovery_failed", "Rollback recovery failed; reconcile before retrying.") from None
            finish(host, entry, state, "failed", code)
            raise DeployError(code, "Rollback failed; status records the original code's recovery outcome.") from None
        result = {"ok": True, "version": target, "operation_id": operation_id}
        warnings = narrow_redis_grants(host, registry, entry, attempt["redis_inventory"], state)
        if warnings:
            result["warnings"] = warnings
        return result


def reconcile(host, project, profile):
    if profile.get("schema") == 3:
        from feature_lifecycle import reconcile as reconcile_feature
        return reconcile_feature(host, project, profile)
    _, entry = host.require_identity(project, profile)
    with host.lock("host"), host.lock(entry["profile"]["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        state = host.load_state(entry)
        attempt = state.get("last_attempt")
        require(attempt is not None, "no_attempt", "There is no operation to reconcile.")
        if attempt["outcome"] not in ("running", "needs_reconciliation"):
            pending = resume_terminal_obligations(host, registry, entry, state)
            return {"ok": True, "unchanged": not pending, "status": state["status"],
                    "version": (state.get("current") or {}).get("version")}
        validate_runtime_environment(host, entry)
        candidate = None
        if attempt.get("release"):
            candidate = release_path(host, entry, attempt["release"])
            candidate = verified_release(host, entry, read_json(candidate / "manifest.json"))
        active = current_version(host, entry)
        manifest = read_json(release_path(host, entry, active) / "manifest.json") if active else None
        if manifest:
            verified_release(host, entry, manifest)
        else:
            require(not state.get("current"), "state_drift", "A recorded live release is missing.")
        if candidate and attempt["action"] == "deploy" and attempt["phase"] in ("migration", "seed", "switch", "health"):
            require(not migration_status(host, entry, candidate), "migration_reconciliation",
                    "Pending migrations remain; reconcile their outcome before starting roles.")
        if attempt["action"] == "stop" or (attempt["action"] == "restart" and attempt.get("role", "all") != "all"):
            role = attempt.get("role", "all")
            selected_units(entry, role)
            try:
                if attempt["action"] == "stop":
                    stop(host, entry, role=role, disable=True)
                    state["status"] = "stopped" if role == "all" else "degraded"
                else:
                    restart(host, entry, state, role=role)
                    state["status"] = "degraded"
            except (DeployError, OSError) as error:
                state["status"] = "degraded"
                finish(host, entry, state, "failed" if attempt["action"] == "restart" else "needs_reconciliation",
                       error.code if isinstance(error, DeployError) else "filesystem_failed")
                raise DeployError("reconciliation_health", "Selected role operation failed; inspect the recorded outcome before retrying.") from None
            finish(host, entry, state, "reconciled")
            return {"ok": True, "status": state["status"], "version": active}
        if attempt["action"] == "deploy" and attempt["phase"] in ("validation", "redis", "backup"):
            resume_background_recovery(host, entry, state)
            resume_redis_transition(host, registry, entry, state)
            state["status"] = role_status(entry, unit_selection_identities(entry["profile"]["instance_id"], attempt["roles"]), "failed") if active and "roles" in attempt else "failed"
            finish(host, entry, state, "failed", "deployment_not_applied")
            return {"ok": True, "status": state["status"], "version": active, "outcome": "failed"}
        applied = False
        if attempt["action"] == "config":
            path = host.paths.instance_config(entry["name"]) / "app.env"
            revision = attempt["configuration_revision"]
            current_hash = digest(path)
            applied = current_hash == attempt["configuration_sha256"]
            unchanged = current_hash == attempt["previous_configuration_sha256"]
            require(applied or unchanged, "configuration_reconciliation", "Configuration outcome is ambiguous; inspect private configuration.")
            require(entry["configuration_revision"] in (revision - 1, revision), "configuration_reconciliation", "Configuration revision changed unexpectedly.")
            if applied:
                entry["configuration_revision"] = revision
            select_runtime_storage(registry, entry, validate_runtime_environment(host, entry),
                                   lambda value: _read_value_file(host, entry, value))
            state["configuration_revision"] = entry["configuration_revision"]
            attempt["configuration_applied"] = applied
            host.journal(registry, entry)
            cleanup_configuration_candidate(host, entry, state)
        try:
            ensure_key_archive(host, entry, state)
            resume_redis_transition(host, registry, entry, state)
            inventory = attempt.get("redis_inventory")
            if inventory:
                widen_redis_grants(host, registry, entry, inventory, state)
            if active:
                # Always restart interrupted transitions: neither a matching link
                # nor a healthy listener proves the executable/config was selected.
                deploy_reached_target = (attempt["action"] == "deploy"
                                         and attempt["phase"] in ("switch", "health")
                                         and active == attempt["release"])
                roles = (list(unit_selection_identities(entry["profile"]["instance_id"], attempt["roles"]))
                         if attempt["action"] in ("config", "rollback") and "roles" in attempt else None)
                if attempt["action"] == "deploy":
                    roles = (list(instance_units(entry)) if deploy_reached_target else
                             list(unit_selection_identities(entry["profile"]["instance_id"], attempt["roles"])) if "roles" in attempt else list(instance_units(entry)))
                restart(host, entry, state, roles=roles)
                if deploy_reached_target:
                    host.run(["systemctl", "enable", *instance_units(entry).values()])
                if (state.get("current") or {}).get("version") != active:
                    state["previous"], state["current"] = state["current"], manifest
                state["status"] = role_status(entry, roles) if roles is not None else "healthy"
            else:
                state["status"] = "failed" if attempt["action"] == "deploy" else "never_deployed"
        except (DeployError, OSError) as error:
            retained = (list(unit_selection_identities(entry["profile"]["instance_id"], attempt["roles"]))
                        if attempt["action"] in ("config", "rollback") and "roles" in attempt else None)
            state["status"] = role_status(entry, retained, "failed") if retained is not None else "failed"
            outcome = ("failed_applied" if attempt["action"] == "config" and applied else
                       "failed" if attempt["action"] == "restart" else "needs_reconciliation")
            finish(host, entry, state, outcome, error.code if isinstance(error, DeployError) else "filesystem_failed")
            raise DeployError("reconciliation_health", "Recovery could not establish healthy roles; inspect the recorded outcome.") from None
        rollback_applied = attempt["action"] != "rollback" or active == attempt["release"]
        if active:
            inventory = release_redis_inventory(host, entry, release_path(host, entry, active))
            queue_redis_narrowing(state, inventory)
        finish(host, entry, state, "reconciled" if rollback_applied else "failed",
               None if rollback_applied else "rollback_not_applied")
        result = {"ok": True, "status": state["status"], "version": active,
                  "outcome": "reconciled" if rollback_applied else "failed"}
        if active:
            warnings = narrow_redis_grants(host, registry, entry, inventory, state)
            if warnings:
                result["warnings"] = warnings
        return result


def require_configuration_keys(host, entry, release, env_file, keys):
    # The pinned loader ignores unrelated environment variables. Inspect the
    # validated candidate's own generated schema instead of maintaining a list.
    entries = parse_json(app(host, entry, release, "config:inspect", env_file).stdout)
    code, detail = "configuration_metadata", "Candidate configuration metadata is invalid; no settings were changed."
    require(isinstance(entries, list) and 0 < len(entries) <= 10000, code, detail)
    names = set()
    for item in entries:
        require(isinstance(item, dict) and set(item) == {"Name", "Source", "Secret"}
                and isinstance(item["Name"], str) and len(item["Name"]) <= 256
                and re.fullmatch(r"[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*", item["Name"]) is not None
                and isinstance(item["Source"], str) and 0 < len(item["Source"]) <= 1024
                and not any(ord(char) < 32 for char in item["Source"])
                and type(item["Secret"]) is bool, code, detail)
        name = item["Name"].replace(".", "__").upper()
        require(name not in names, code, detail)
        names.add(name)
    require(all(key.removesuffix("_FILE") in names for key in keys), "unknown_configuration", "The candidate does not declare this configuration key; no settings were changed.")


def config_set(host, project, profile, changes, *, outer_operation_id=None):
    _, selected_entry = host.require_identity(project, profile)
    if is_feature(selected_entry):
        from feature_lifecycle import configuration_request
        return configuration_request(host, project, profile, changes, outer_operation_id=outer_operation_id)
    _, entry = host.require_identity(project, profile)
    validate_configuration_changes(changes, entry)
    with host.lock("host"), host.lock(entry["profile"]["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        return _config_set(host, registry, entry, changes)


def save_rotation_outcome(host, entry, attempt):
    receipt = read_json(_operation_path(host, entry, attempt["rotation_operation_id"]))
    if receipt["outcome"] != "prepared":
        return receipt
    if attempt["outcome"] in ("running", "needs_reconciliation"):
        return receipt
    receipt["outcome"] = attempt["outcome"]
    receipt["error"] = attempt.get("error")
    if attempt["outcome"] == "reconciled" and not attempt.get("configuration_applied"):
        receipt.update(outcome="failed", error="rotation_not_applied")
    _save_operation(host, entry, receipt)
    return receipt


def rotation_result(receipt):
    if receipt["outcome"] not in ("succeeded", "reconciled"):
        raise DeployError(receipt.get("error") or "rotation_failed",
                          "This key rotation completed unsuccessfully; inspect status before a new operation.")
    return copy.deepcopy(receipt["result"])


def keys_rotate(host, project, profile, operation_id, encryption=None):
    if profile.get("schema") == 3:
        from feature_lifecycle import refuse
        refuse("key rotation")
    require(valid_uuid(operation_id), "invalid_operation", "Key rotation requires a stable operation UUIDv4.")
    _, entry = host.require_identity(project, profile)
    with host.lock("host"), host.lock(entry["profile"]["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        state = host.load_state(entry)
        path = _operation_path(host, entry, operation_id)
        if path.exists():
            receipt = read_json(path)
            require(receipt.get("action") == "keys-rotate" and
                    (encryption is None or encryption == {"key_id": receipt["changes"][ENCRYPTION_KEYS[0]],
                                                         "key": receipt["changes"][ENCRYPTION_KEYS[1]]}),
                    "operation_conflict", "Operation ID already belongs to a different request.")
            attempt = next((item for item in [state.get("last_attempt"), *reversed(state["history"])]
                            if item and item.get("rotation_operation_id") == operation_id), None)
            if attempt:
                receipt = save_rotation_outcome(host, entry, attempt)
            if receipt["outcome"] != "prepared":
                if receipt["outcome"] in ("succeeded", "reconciled"):
                    resume_terminal_obligations(host, registry, entry, state)
                return rotation_result(receipt)
            require(attempt is None, "reconciliation_required", "Reconcile the interrupted key rotation before retrying.")
            require(digest(host.paths.instance_config(entry["name"]) / "app.env") == receipt["previous_configuration_sha256"]
                    and entry["configuration_revision"] + 1 == receipt["result"]["configuration_revision"],
                    "operation_conflict", "Configuration changed since this rotation was prepared.")
        else:
            resume_terminal_obligations(host, registry, entry, state)
            changes = rotation_changes(host, entry, validate_runtime_environment(host, entry), encryption)
            receipt = {"operation_id": operation_id, "action": "keys-rotate", "outcome": "prepared",
                       "changes": changes,
                       "previous_configuration_sha256": digest(host.paths.instance_config(entry["name"]) / "app.env"),
                       "result": {"ok": True, "operation_id": operation_id,
                                  "configuration_revision": entry["configuration_revision"] + 1}}
            _save_operation(host, entry, receipt)
        _config_set(host, registry, entry, receipt["changes"], rotation_operation_id=operation_id)
        return rotation_result(read_json(path))


def _config_set(host, registry, entry, changes, rotation_operation_id=None):
    state = host.load_state(entry)
    values = validate_runtime_environment(host, entry)
    require_idle(state)
    check_live_state(host, entry, state)
    resume_terminal_obligations(host, registry, entry, state)
    manifest = state.get("current")
    if manifest is None:
        version = (state.get("last_attempt") or {}).get("release")
        require(version is not None, "no_release", "Upload the first candidate before editing application configuration.")
        manifest = read_json(release_path(host, entry, version) / "manifest.json")
    live = verified_release(host, entry, manifest)
    path = host.paths.instance_config(entry["name"]) / "app.env"
    # Even an unchanged request must reject unknown keys and conflicting aliases.
    updated = candidate_values(host, entry, values, changes)
    candidate = check_path(path.with_name("app.env.next"), "file")
    require(not candidate.exists(), "configuration_reconciliation", "A previous configuration candidate remains; reconcile it before retrying.")
    payload = dump_env(updated)
    roles = enabled_roles(host, entry)
    prior_status = role_status(entry, roles, state["status"]) if state.get("current") else state["status"]
    roles_stopped = False
    attempt = begin(host, entry, state, "config", manifest["version"], metadata={
        "configuration_revision": entry["configuration_revision"] + 1,
        "configuration_sha256": hashlib.sha256(payload.encode()).hexdigest(),
        "previous_configuration_sha256": digest(path),
        "rotation_operation_id": rotation_operation_id, "roles": list(unit_selection_names(roles))})
    try:
        host.owned_write(candidate, payload, 0o640, group=entry["name"])
        app(host, entry, live, "config:check", candidate)
        require_configuration_keys(host, entry, live, candidate, list(changes))
        if updated == values:
            state["status"] = prior_status
            finish(host, entry, state, "succeeded")
            return {"ok": True, "unchanged": True, "configuration_revision": entry["configuration_revision"]}
        if any(key.startswith(STORAGE_CONFIGURATION) and updated.get(key) != values.get(key) for key in changes):
            probe_storage(host, entry, live, candidate)
        reserve_runtime_storage(registry, entry, updated, lambda value: _read_value_file(host, entry, value))
        host.journal(registry, entry)
        attempt["redis_inventory"] = release_redis_inventory(host, entry, live, candidate)
        phase(host, entry, state, "redis")
        widen_redis_grants(host, registry, entry, attempt["redis_inventory"], state)
        if state.get("current"):
            roles_stopped = True
            stop(host, entry, roles=roles)
        if any(key.startswith("APP__ENCRYPTION__") for key in changes):
            state["key_archive"] = {"configuration_revision": attempt["configuration_revision"],
                                    "attempt_id": attempt["id"], "pending": True}
        phase(host, entry, state, "configuration")
        os.replace(candidate, path)
        directory = os.open(path.parent, os.O_RDONLY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
        require(digest(path) == attempt["configuration_sha256"], "configuration_reconciliation",
                "Published configuration differs from the validated candidate.")
        select_runtime_storage(registry, entry, validate_runtime_environment(host, entry),
                               lambda value: _read_value_file(host, entry, value))
        entry["configuration_revision"] = attempt["configuration_revision"]
        entry["updated_at"] = registry["updated_at"] = now()
        host.journal(registry, entry)
        state["configuration_revision"] = entry["configuration_revision"]
        attempt["configuration_applied"] = True
        phase(host, entry, state, "health")
        ensure_key_archive(host, entry, state)
        if state.get("current"):
            restart(host, entry, state, roles=roles)
            state["status"] = role_status(entry, roles)
        else:
            state["status"] = "never_deployed"
        queue_redis_narrowing(state, attempt["redis_inventory"])
        finish(host, entry, state, "succeeded")
        result = {"ok": True, "configuration_revision": entry["configuration_revision"]}
        warnings = narrow_redis_grants(host, registry, entry, attempt["redis_inventory"], state)
        if warnings:
            result["warnings"] = warnings
        return result
    except (DeployError, OSError) as error:
        code = error.code if isinstance(error, DeployError) else "filesystem_failed"
        if attempt["outcome"] == "running":
            selected = digest(path)
            unchanged = selected == attempt["previous_configuration_sha256"]
            applied = selected == attempt["configuration_sha256"]
            attempt["configuration_applied"] = applied
            state["status"] = prior_status if unchanged else role_status(entry, roles, "failed")
            # Repair the receipt only for an exact known selection. A failed
            # registry write stays unresolved; an unhealthy applied revision does not.
            if applied or (unchanged and "pending_storage_bindings" in entry):
                if applied:
                    entry["configuration_revision"] = attempt["configuration_revision"]
                select_runtime_storage(registry, entry, validate_runtime_environment(host, entry),
                                       lambda value: _read_value_file(host, entry, value))
                host.journal(registry, entry)
                state["configuration_revision"] = entry["configuration_revision"]
            outcome = "failed_applied" if applied else "failed" if unchanged else "needs_reconciliation"
            if unchanged and roles_stopped:
                try:
                    restart(host, entry, state, roles=roles)
                    state["status"] = role_status(entry, roles)
                except (DeployError, OSError):
                    state["status"] = role_status(entry, roles, "failed")
                    outcome = "needs_reconciliation"
            finish(host, entry, state, outcome, "configuration_readiness" if applied else code)
            if applied:
                raise DeployError("configuration_readiness", "Configuration was applied but is unhealthy; a corrective revision is allowed.") from None
        raise
    finally:
        # Keep unresolved candidate bytes as reconciliation evidence.
        if attempt["outcome"] not in ("running", "needs_reconciliation"):
            cleanup_configuration_candidate(host, entry, state)


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "copy-runtime-maps":
        copy_runtime_maps(Path(sys.argv[2]), Path(sys.argv[3]))
    elif len(sys.argv) >= 3 and sys.argv[1] == "prune-runtime-maps":
        prune_runtime_maps(Path(sys.argv[2]), set(sys.argv[3:]))
    else:
        raise DeployError("invalid_operation", "Unknown release helper operation.")
