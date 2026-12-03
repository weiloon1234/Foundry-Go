"""A visible record always follows a synced release name: the publisher syncs the release's
parent on fresh publication, and record() syncs it after exact verification on reuse.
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
from contracts import canonical_digest, require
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
    admission.protected_path(host, record, "file")
    mode = admission._mode(record)
    if mode is None:
        return False
    require(stat.S_IMODE(mode) == 0o600 and record.stat().st_nlink == 1 and
            matches(admission.read_owned(host, record, lambda v: v), expected),
            "release_conflict", "Release publication evidence conflicts with the target.")
    return True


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


def record(host, entry, manifest, *, reused_at=None, staging=None):
    """Both locks are held. A fresh rename has already been synced by the publisher."""
    record_path = path(host, entry, manifest["version"])
    expected = document(entry, manifest["version"], canonical_digest(manifest))
    if _existing(host, record_path, expected):
        return
    if reused_at is not None:
        _verify_reused(host, reused_at, staging, manifest)
        admission._fsync_directory(reused_at.parent)

    admission.protected_directory(host, record_path.parent, 0o700)
    fd, temporary = mkstemp(prefix=".publication-", dir=record_path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            os.fchmod(stream.fileno(), 0o600)
            json.dump(expected, stream, sort_keys=True, indent=2, allow_nan=False)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        try:
            os.link(temporary, record_path)
        except FileExistsError:
            return
    finally:
        try:
            os.unlink(temporary)
        except OperationTimeout:
            raise
        except OSError:
            pass
    admission._fsync_directory(record_path.parent)
