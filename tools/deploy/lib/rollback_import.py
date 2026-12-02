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


def verify_peer_tree(tree, members, uid):
    # rglob in the ordinary verifier can skip unreadable directories. Require a
    # complete walk of the declared names before relying on that verifier.
    names = {Path(member.path) for member in members}
    expected = names | {parent for name in names for parent in name.parents if parent != Path(".")}
    for child in artifacts.tree_members(tree):
        require(child.relative_to(tree) in expected, "artifact_inventory", "Published artifact tree differs from its inventory.")
    artifacts.verify_tree(tree, members, uid=uid)


def published_peer(host, entry, ref, payload):
    target = artifacts.published_path(host, entry["name"], ref)
    admission.protected_path(host, target, "directory")
    artifacts.publication_ancestors(host, host.paths.opt(entry["name"]) / "artifacts", target, create=False, historical=True)
    present = admission._mode(target) is not None
    if present:
        verify_peer_tree(target, payload.members, artifacts.publication_uid(host))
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
        verify_peer_tree(item.tree, item.payload.members, uid)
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


def payload_missing(host, entry, target) -> bool | None:
    """True for positive absence, False for present payloads, None for incomplete inspection."""
    try:
        path = release.release_path(host, entry, target)
        if admission._mode(path) is None:
            return True
        manifest = read_json(path / "manifest.json")
        if not isinstance(manifest, dict):
            return None
        if manifest.get("schema") == 1:
            return False
        if manifest.get("schema") != 2:
            return None
        declaration = ReleaseDeclaration.parse(manifest.get("deployment"))
        refs = artifacts.references(declaration)
    except (DeployError, OSError):
        return None
    inspection_failed = False
    for ref in refs:
        try:
            if admission._mode(artifacts.published_path(host, entry["name"], ref)) is None:
                return True
        except (DeployError, OSError):
            inspection_failed = True
    return None if inspection_failed else False


def review_if_missing(host, entry, target, expected_current):
    """Only an absent payload can turn an ordinary review into an archive invitation."""
    if payload_missing(host, entry, target):
        import feature_maintenance
        require(release.current_version(host, entry) == expected_current, "stale_current",
                "The current release changed since rollback review.")
        require(feature_maintenance.pending_reconciliation(host, entry, allow_start=True) is None,
                "maintenance_changed", "Run ACTION=status to reconcile maintenance, then review rollback again.")
        verify_payload(host, entry, target)


def verify_live_release(host, entry, path, manifest, declaration):
    release.validate_manifest(manifest, entry, reviewed=True)
    require(admission.read_owned(host, path / "manifest.json", lambda value: value) == manifest,
            "release_conflict", "Published release manifest differs from the archived manifest.")
    release.verify_release_modes(host, path, manifest)
    artifacts.verify_release_members(declaration, path, exact=True, uid=artifacts.publication_uid(host))


def verify_peers(host, entry, declaration):
    missing = False
    for reference, payload in zip(artifacts.references(declaration), declaration.artifacts):
        try:
            tree, present = published_peer(host, entry, reference, payload)
            if not present:
                missing = True
                continue
            # A restore may have stopped immediately after renaming this leaf.
            admission._fsync_directory(tree.parent)
        except OSError:
            raise DeployError("rollback_artifacts_required",
                "Target artifact tree cannot be inspected. Have the administrator check access before retrying.") from None
        except DeployError:
            raise DeployError("rollback_artifacts_required", "The existing target artifact tree failed verification. "
                "Have the administrator restore the verified published tree before retrying.") from None
    return missing


def verify_payload(host, entry, target):
    import release_publication
    path = admission.protected_path(host, release.release_path(host, entry, target), "directory")
    if admission._mode(path) is None:
        require(admission._mode(path.parent) is not None, "rollback_release_directory",
                "The managed releases directory is missing. Inspect the host before retrying.")
        release.verify_rollback_parents(host, path)
        release_publication.prove_absent_release(host, entry, target)
        raise DeployError("rollback_payload_absent", "Published rollback target is absent. "
                          "Use current workstation tools to supply its release archive.")
    manifest = admission.read_owned(host, path / "manifest.json", lambda v: v)
    require(isinstance(manifest, dict) and manifest.get("version") == target,
            "release_conflict", "Target directory and manifest version differ.")
    require(manifest.get("schema") == 2, "invalid_request", "Restore requires a published schema-2 release.")
    recorded = release.indexed_declaration(host, entry, target)
    require(recorded["manifest_sha256"] == canonical_digest(manifest), "release_conflict",
            "Target declaration differs from its retained manifest.")
    release.verify_rollback_parents(host, path)
    release_publication.validate_existing(host, entry, target, recorded["manifest_sha256"])
    declaration = ReleaseDeclaration.parse(manifest["deployment"])
    verify_live_release(host, entry, path, manifest, declaration)
    missing = verify_peers(host, entry, declaration)
    # Like each surviving leaf, the release may be visible just after an interrupted rename.
    admission._fsync_directory(path.parent)
    release_publication.record(host, entry, manifest, best_effort=not missing)
    require(not missing, "rollback_payload_absent",
            "Published rollback artifact is absent. Use current workstation tools to supply its release archive.")
    return declaration


def restore(host, project, profile, request):
    operation = contract_uuid(request.get("operation_id"))
    target, expected = request.get("target"), request.get("expected_current")
    require(release.valid_version(target) and release.valid_version(expected),
            "invalid_request", "Restore requires a target and expected current release.")
    archive = request.get("archive")
    checksum = request.get("archive_sha256")
    if archive is not None or checksum is not None:
        require(isinstance(archive, str) and archive and checksum is not None, "invalid_request",
                "Supply both the restore archive and its checksum.")
        checksum = contract_digest(checksum)
        archive = Path(archive)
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
            declaration = verify_payload(host, entry, target)
        except DeployError as error:
            if archive is None or error.code != "rollback_payload_absent":
                raise
        else:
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
    release.verify_rollback_parents(host, live)
    present = admission._mode(live) is not None
    if present:
        verify_live_release(host, entry, live, manifest, declaration)
    peers = _peers(host, entry, declaration, prepared)
    require(canonical_digest(read_json(staging / "manifest.json")) == saved["manifest_sha256"],
            "release_identity", "Staged manifest differs from the published rollback target.")
    if not present:
        require(_mount(staging) == _mount(live.parent), "artifact_filesystem", "Release staging and publication must share a mount.")
        release.verify_release_modes(host, staging, manifest)
        _sync_tree(staging)
    base = host.paths.opt(entry["name"]) / "artifacts"
    for peer in peers:
        if not peer.present:
            artifacts.publication_ancestors(host, base, peer.target, create=True, historical=True)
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
