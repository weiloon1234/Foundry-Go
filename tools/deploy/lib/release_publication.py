"""Post-publication evidence owned by the feature release publisher."""
import os
import stat
import sys

import admission
import artifacts
import operations
import release
from contracts import (DeployError, PUBLICATION_WARNING as WARNING, ReleaseDeclaration, atomic_json, canonical_digest,
                       require)


def path(host, entry, version):
    require(release.valid_version(version), "invalid_release", "Invalid release version.")
    return release.declaration_index(host, entry, {"version": version}).parent.parent / "published" / (version + ".json")


def document(entry, version, manifest_sha256):
    return {"schema": 1, "host_id": entry["profile"]["host"]["host_id"], "instance_id": entry["profile"]["instance_id"],
            "version": version, "release_schema": 2, "manifest_sha256": manifest_sha256}


def _existing(host, record, expected):
    admission.protected_path(host, record, "file")
    mode = admission._mode(record)
    if mode is None:
        return False
    require(stat.S_IMODE(mode) == 0o600 and record.stat().st_nlink == 1 and
            canonical_digest(admission.read_owned(host, record, lambda v: v)) == canonical_digest(expected),
            "release_conflict", "Release publication evidence conflicts with the target.")
    return True


def validate_existing(host, entry, version, manifest_sha256):
    record_path = path(host, entry, version)
    return _existing(host, record_path, document(entry, version, manifest_sha256))


def _sync_evidence(record):
    fd = os.open(record, os.O_RDONLY | os.O_NOFOLLOW)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)
    admission._fsync_directory(record.parent)
    admission._fsync_directory(record.parent.parent)


def record(host, entry, manifest, *, best_effort=False, reused_at=None):
    """Both locks are held. A fresh rename has already been synced by the publisher."""
    record_path = path(host, entry, manifest["version"])
    expected = document(entry, manifest["version"], canonical_digest(manifest))
    verified = reused_at is None
    try:
        exists = _existing(host, record_path, expected)
        if reused_at is not None:
            if not exists:
                # Ordinary reuse has already passed its original declared-file checks.
                try:
                    release.verify_release_modes(host, reused_at, manifest)
                    artifacts.verify_release_members(ReleaseDeclaration.parse(manifest["deployment"]), reused_at,
                                                     exact=True, uid=artifacts.publication_uid(host))
                except DeployError:
                    print(WARNING, file=sys.stderr)
                    return False
            # On reuse this sync establishes proof. A failure cannot invalidate the ordinary review.
            admission._fsync_directory(reused_at.parent)
            verified = True
        if not exists:
            admission.protected_directory(host, record_path.parent, 0o700)
            atomic_json(record_path, expected, mode=0o600)
        _sync_evidence(record_path)
    except OSError:
        if not best_effort:
            raise
        print(WARNING, file=sys.stderr)
    return verified


def expected_roots(host, entry, declaration):
    from feature_lifecycle import absolute
    return {ref.artifact: [absolute(host, artifacts.published_path(host, entry["name"], ref)), ref.sha256]
            for ref in artifacts.references(declaration)}


def _prepared_manifest(host, entry, version, saved):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    candidates = store._listed(operations.root(host))
    require(not isinstance(candidates, admission.PartialListing), "release_history",
            "Cannot establish historical release publication from an incomplete operation inventory.")
    matched = None
    for trail in candidates:
        if store._identifier(trail.name, "") is None:
            continue
        prepared = trail / "prepared-release.json"
        admission.protected_path(host, prepared, "file")
        if admission._mode(prepared) is None:
            continue
        value = admission.read_owned(host, prepared, lambda v: v)
        if value.get("publication_verified", True) is not True:
            continue
        manifest = value.get("manifest") or {}
        if (value.get("archive_sha256") != saved["archive_sha256"] and
                (manifest.get("version"), manifest.get("instance_id")) != (version, store.instance_id)):
            continue
        require(store.trail_instance(entry, trail.name, trail) == store.instance_id
                and manifest.get("version") == version and manifest.get("schema") == 2
                and canonical_digest(manifest) == saved["manifest_sha256"]
                and value.get("archive_sha256") == saved["archive_sha256"],
                "release_conflict", "Prepared release evidence differs from the indexed release.")
        release.validate_manifest(manifest, entry, reviewed=True)
        declaration = ReleaseDeclaration.parse(manifest["deployment"])
        host_id = entry["profile"]["host"]["host_id"]
        parsed_profile = manifest["deployment"]["profile"]
        for name, lookup in (("release-plan.json", lambda v: v["launch"]["profile"]),
                             ("request.json", lambda v: v["profile"])):
            claim = trail / name
            if admission._mode(claim) is not None:
                parsed_profile = admission.read_owned(host, claim, lookup)
                require(parsed_profile["host"]["host_id"] == host_id
                        and parsed_profile["instance_id"] == store.instance_id,
                        "release_conflict", "Prepared review belongs to another host or instance.")
        require(parsed_profile["host"]["host_id"] == host_id and parsed_profile["instance_id"] == store.instance_id,
                "release_conflict", "Prepared publication has no attributable host profile.")
        require(value.get("roots") == expected_roots(host, entry, declaration)
                and release.target_declaration(host, entry, manifest) == saved,
                "release_conflict", "Prepared release roots or declaration differ from the target.")
        matched = manifest
    return matched


def prove_absent_release(host, entry, version):
    saved = release.indexed_declaration(host, entry, version)
    record_path = path(host, entry, version)
    if validate_existing(host, entry, version, saved["manifest_sha256"]):
        _sync_evidence(record_path)
        return saved
    require(saved["topology"]["schema"] == 2 and saved["archive_sha256"],
            "rollback_publication_unproved", "Historical release publication is unproved.")
    manifest = _prepared_manifest(host, entry, version, saved)
    require(manifest is not None, "rollback_publication_unproved", "Historical release publication is unproved.")
    record(host, entry, manifest)
    return saved
