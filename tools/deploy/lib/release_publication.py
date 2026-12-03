"""Publication evidence under the host and instance locks.

A visible record follows a synced release name. The base publisher syncs the
release parent on fresh publication. Every issue or repair requires the on-disk
manifest digest to match the reviewed digest. Reuse also requires exact inventory
verification and a release-parent sync. A matching protected record needs no repair. Before
each installation we sync the parent of published/. The rename makes the
single-link record visible, even if the final directory sync fails.
"""
from itertools import chain
import json
import os
from pathlib import Path
import stat
from tempfile import mkstemp

import admission
import artifacts
import release
from contracts import DeployError, canonical_digest, read_json, require
from host import OperationTimeout


def path(host, entry, version):
    require(release.valid_version(version), "invalid_release", "Invalid release version.")
    return release.declaration_index(host, entry, {"version": version}).parent.parent / "published" / (version + ".json")


def document(entry, version, manifest_sha256):
    return {"schema": 1, "host_id": entry["profile"]["host"]["host_id"], "instance_id": entry["profile"]["instance_id"],
            "version": version, "release_schema": 2, "manifest_sha256": manifest_sha256}


def matches(value, expected):
    # JSON booleans and floats compare equal to integer schema versions in Python.
    return (isinstance(value, dict) and value.keys() == expected.keys()
            and all(type(value[key]) is type(field) and value[key] == field for key, field in expected.items()))


def _existing(host, record, expected):
    try:
        admission.protected_path(host, record, "file")
        info = record.lstat()
        return (stat.S_IMODE(info.st_mode) == 0o600 and info.st_nlink == 1
                and matches(read_json(record), expected))
    except (FileNotFoundError, DeployError, PermissionError):
        return False


def _tree_members(root):
    """Visit members without following links or suppressing a directory read error."""
    pending = [root]
    while pending:
        directory = pending.pop()
        with os.scandir(directory) as entries:
            for entry in entries:
                path = Path(entry.path)
                yield path
                if entry.is_dir(follow_symlinks=False):
                    pending.append(path)


def _verify_reused(host, root, staging, manifest):
    """The publisher has already verified the staged inventory and the live file hashes under both locks."""
    uid = artifacts.publication_uid(host)
    files = {Path("manifest.json"), *(Path(name) for name in manifest["files"])}
    directories = {parent for name in files for parent in name.parents}
    seen = set()
    for member in chain((root,), _tree_members(root)):
        name = member.relative_to(root)
        info = member.lstat()
        directory = name in directories
        require((directory or name in files) and (stat.S_ISDIR if directory else stat.S_ISREG)(info.st_mode)
                and (directory or info.st_nlink == 1) and info.st_uid == uid,
                "release_conflict", "Release inventory or ownership differs from publication.")
        # The verified staging tree carries the publisher's exact modes. Selection
        # can grant the instance group read/traverse access to private source maps.
        mode = stat.S_IMODE((staging / name).lstat().st_mode)
        private = name.parts[:1] == ("private-source-maps",)
        allowed = (mode, mode | (0o050 if directory else 0o040)) if private else (mode,)
        require(stat.S_IMODE(info.st_mode) in allowed, "release_conflict", "Release permissions differ from publication.")
        seen.add(name)
    require(seen == files | directories, "release_conflict", "Release inventory is incomplete.")


def _write_record(record_path, value):
    data = json.dumps(value, sort_keys=True, separators=(",", ":"), allow_nan=False).encode()
    fd, temporary = mkstemp(prefix=".publication-", dir=record_path.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            os.fchmod(stream.fileno(), 0o600)
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, record_path)
        temporary = None
    finally:
        if temporary is not None:
            try:
                os.unlink(temporary)
            except OperationTimeout:
                raise
            except OSError:
                pass
    admission._fsync_directory(record_path.parent)


def record(host, entry, manifest, release_path, *, reused, staging):
    """Both locks are held. A fresh rename has already been synced by the publisher."""
    record_path = path(host, entry, manifest["version"])
    expected = document(entry, manifest["version"], canonical_digest(manifest))
    if _existing(host, record_path, expected):
        return
    live_digest = admission.read_owned(host, release_path / "manifest.json", canonical_digest)
    require(live_digest == expected["manifest_sha256"], "release_conflict",
            "Live manifest digest differs from the reviewed manifest.")
    if reused:
        _verify_reused(host, release_path, staging, manifest)
        admission._fsync_directory(release_path.parent)

    admission.protected_directory(host, record_path.parent, 0o700)
    admission._fsync_directory(record_path.parent.parent)
    _write_record(record_path, expected)
