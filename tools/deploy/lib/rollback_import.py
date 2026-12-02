"""Verify every peer before publishing a historical release under the two deployment locks."""
from dataclasses import dataclass
import os
from pathlib import Path
import sys

import admission
import artifacts
import feature_lifecycle as lifecycle
import operations
import release
from contracts import DeployError, ReleaseDeclaration, canonical_digest, contract_digest, contract_uuid, is_feature, read_json, require
from topology import parse_profile, parse_topology


@dataclass(frozen=True)
class Peer:
    prepared: artifacts.PreparedArtifact
    target: Path
    present: bool


def verify_peer_access(host, entry, root, members, *, destination_parent=None, warn_unavailable=None):
    directories = {p.as_posix() for member in members for p in Path(member.path).parents}
    access = [(name, os.R_OK | os.X_OK) for name in directories]
    access.extend((member.path, os.R_OK | (os.X_OK if member.kind == "application" else 0)) for member in members)
    release.check_rollback_access(host, entry, root, access, destination_parent=destination_parent, warn_unavailable=warn_unavailable)


def published_peer(host, entry, ref, payload, *, warn_unavailable=None):
    target = artifacts.published_path(host, entry["name"], ref)
    admission.protected_path(host, target, "directory")
    artifacts.publication_ancestors(host, host.paths.opt(entry["name"]) / "artifacts", target, create=False, historical=True)
    present = admission._mode(target) is not None
    if present:
        artifacts.verify_tree(target, payload.members, uid=artifacts.publication_uid(host), exact=True)
        verify_peer_access(host, entry, target, payload.members, warn_unavailable=warn_unavailable)
    return target, present


def _mount(path):
    if sys.platform != "linux":
        return path.stat().st_dev
    # A bind mount can have the same device number but forbid a cross-mount rename.
    fd = os.open(path, os.O_PATH | os.O_NOFOLLOW)
    try:
        with open(f"/proc/self/fdinfo/{fd}", encoding="ascii") as stream:
            for line in stream:
                if line.startswith("mnt_id:"):
                    return int(line.split()[1])
    finally:
        os.close(fd)
    raise DeployError("artifact_filesystem", "Cannot establish the publication mount.")


def _historical_references(host, entry, declaration):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    refs = artifacts.references(declaration)
    if refs:
        history = admission.read_owned(host, store.durable / "artifact-history.json",
                                       lambda rows: tuple(artifacts.ArtifactReference(**row) for row in rows))
        artifacts.validate_history(refs, history)
        require(set(refs) <= set(history), "artifact_version", "Published artifact pin history is incomplete.")
    return refs


def _peers(host, entry, declaration, prepared):
    refs = _historical_references(host, entry, declaration)
    topology = parse_topology(declaration.topology_json)
    peers = []
    for item, ref in zip(prepared, refs, strict=True):
        uid = artifacts.publication_uid(host)
        target, present = published_peer(host, entry, ref, item.payload)
        if not present:
            parent = target.parent
            while admission._mode(parent) is None:
                parent = parent.parent
            require(_mount(parent) == _mount(item.tree),
                    "artifact_filesystem", "Artifact staging and publication must share a mount.")
        abi = lifecycle.artifact_abi(host, topology, item)
        artifacts.validate_abi(item.artifact, abi)
        artifacts.verify_tree(item.tree, item.payload.members, uid=uid, exact=True)
        for bundle, _ in item.artifact.bundles:
            artifacts.export_directory(ref, item.artifact, target if present else item.tree, bundle)
        peers.append(Peer(item, target, present))
    return peers


def _sync_tree(root):
    """Persist the extracted contents, then directory entries from leaves to root."""
    def failed(error):
        raise error
    for _, _, files, parent in os.fwalk(root, topdown=False, onerror=failed):
        for name in files:
            fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=parent)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
        os.fsync(parent)


def restore(host, project, profile, request):
    from feature_plan import retained_release
    operation = contract_uuid(request.get("operation_id"))
    target, expected = request.get("target"), request.get("expected_current")
    require(release.valid_version(target) and release.valid_version(expected) and isinstance(request.get("archive"), str)
            and request["archive"], "invalid_request", "Restore requires an archive, target and expected current release.")
    checksum = contract_digest(request.get("archive_sha256"))
    archive = Path(request["archive"])
    with host.lock("host"), host.lock(profile["instance_id"]):
        _, entry = host.require_identity(project, profile)
        require(is_feature(entry), "invalid_request", "Restore requires a feature-managed instance.")
        require(release.current_version(host, entry) == expected, "stale_current", "The current release changed before restore.")
        release.require_idle(host.load_state(entry))
        store = admission.AdmissionStore(host, profile["instance_id"])
        store.require_cleanup_clear()
        trail = operations.directory(host, operation)
        stage = operations.staging(host, entry, operation)
        lifecycle.refuse_replayed_operation(host, entry, operation)
        require(admission._mode(trail) is None and admission._mode(stage) is None,
                "operation_identity", "Use a fresh restore operation UUID.")
        try:
            manifest, declaration, live, _, _ = retained_release(host, entry, target, restore=True)
        except DeployError as error:
            if error.code != "rollback_payload_absent":
                raise
        else:
            require(manifest["schema"] == 2, "invalid_request", "Restore requires a published schema-2 release.")
            artifacts.verify_release_members(declaration, live, exact=True, uid=artifacts.publication_uid(host))
            _historical_references(host, entry, declaration)
            return {"ok": True}  # A concurrent restore already published every object.
        lifecycle.compact_history(host, entry, {operation})
        saved = release.indexed_declaration(host, entry, target)
        admission.protected_directory(host, stage, 0o700)
        admission.protected_directory(host, trail, 0o700)
        _publish_missing(host, entry, stage, target, archive, checksum, saved)
        return {"ok": True}


def _publish_missing(host, entry, stage, target, archive, checksum, saved):
    historical = (target, saved["manifest_sha256"])
    with release.historical_upload(archive, checksum) as snapshot:
        manifest = release.unpack_archive(host, archive, None, entry, checksum, reviewed=True,
                                          historical=historical, snapshot=snapshot)
        require(manifest["topology_sha256"] == saved["topology_sha256"], "release_conflict",
                "The archived topology differs from the historical declaration.")
        declaration = ReleaseDeclaration.parse(manifest["deployment"])
        topology = parse_topology(saved["topology"])
        lifecycle.require_import_packages(host, topology, parse_profile(saved["profile"], topology))
        staging = stage / "release"
        budget = artifacts.ExpansionBudget()
        release.unpack_archive(host, archive, staging, entry, checksum, expansion_budget=budget, reviewed=True,
                               historical=historical, snapshot=snapshot)
    prepared = artifacts.verify_release_tree(declaration, staging, budget, artifact_staging=stage / "artifacts", outer_charged=True, exact=True)
    live = admission.protected_path(host, release.release_path(host, entry, target), "directory")
    present = admission._mode(live) is not None
    if present:
        release.verified_release(host, entry, manifest, reviewed=True, protected=True)
        artifacts.verify_release_members(declaration, live, exact=True, uid=artifacts.publication_uid(host))
        release.verify_rollback_access(host, entry, live, manifest)
    peers = _peers(host, entry, declaration, prepared)
    require(canonical_digest(read_json(staging / "manifest.json")) == saved["manifest_sha256"],
            "release_identity", "Staged manifest differs from the published rollback target.")
    if not present:
        require(_mount(staging) == _mount(live.parent), "artifact_filesystem", "Release staging and publication must share a mount.")
        release.verify_rollback_access(host, entry, staging, manifest, destination_parent=live.parent)
        _sync_tree(staging)
    base = host.paths.opt(entry["name"]) / "artifacts"
    for peer in peers:
        if not peer.present:
            artifacts.publication_ancestors(host, base, peer.target, create=True, historical=True)
            verify_peer_access(host, entry, peer.prepared.tree, peer.prepared.payload.members,
                               destination_parent=peer.target.parent)
    for peer in peers:
        if not peer.present:
            # Extraction seals the tree. Persist that verified mode and its contents
            # before the first instant at which the public name can be observed.
            _sync_tree(peer.prepared.tree)
            os.rename(peer.prepared.tree, peer.target)
        admission._fsync_directory(peer.target.parent)
    if not present:
        os.rename(staging, live)
    admission._fsync_directory(live.parent)
