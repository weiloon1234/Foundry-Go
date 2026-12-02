"""Verify every peer before publishing a historical release under the two deployment locks."""
from dataclasses import dataclass
import os
from pathlib import Path

import admission
import artifacts
import feature_lifecycle as lifecycle
import operations
import release
import release_publication
import rollback_archive
from contracts import ReleaseDeclaration, atomic_json, canonical_digest, read_json, require
from topology import parse_profile, parse_topology


@dataclass(frozen=True)
class Peer:
    prepared: artifacts.PreparedArtifact
    reference: artifacts.ArtifactReference
    target: Path
    mode: int | None


def _peers(host, entry, declaration, prepared, progress):
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    refs = artifacts.references(declaration)
    if refs:
        history = admission.read_owned(host, store.durable / "artifact-history.json",
                                       lambda rows: tuple(artifacts.ArtifactReference(**row) for row in rows))
        artifacts.validate_history(refs, history)
        require(set(refs) <= set(history), "artifact_version", "Published artifact pin history is incomplete.")
    topology = parse_topology(declaration.topology_json)
    peers = []
    for item, ref in zip(prepared, refs, strict=True):
        uid = artifacts.publication_uid(host)
        target, mode = rollback_archive.published_peer(host, entry, ref, item.payload, progress)
        parent = target.parent
        while admission._mode(parent) is None:
            parent = parent.parent
        require(rollback_archive._mount(parent, parent.stat()) == rollback_archive._mount(item.tree, item.tree.stat()),
                "artifact_filesystem", "Artifact staging and publication must share a mount.")
        abi = lifecycle.artifact_abi(host, topology, item)
        artifacts.validate_abi(item.artifact, abi)
        artifacts.verify_tree(item.tree, item.payload.members, uid=uid)
        for bundle, _ in item.artifact.bundles:
            artifacts.export_directory(ref, item.artifact, target if mode is not None else item.tree, bundle)
        peers.append(Peer(item, ref, target, mode))
    return peers


def _sync_release(root):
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


def restore(host, registry, entry, operation, target, expected_current, archive, checksum):
    rollback_archive.staging_mount(host, entry, operation)
    with release.historical_upload(archive, checksum) as snapshot:
        binding, manifest = rollback_archive.reserve(host, registry, entry, operation, target, expected_current,
                                                    archive, checksum, snapshot=snapshot)
        trail = operations.directory(host, operation)
        saved = release.target_declaration(host, entry, manifest, historical=True)
        declaration = ReleaseDeclaration.parse(manifest["deployment"])
        topology = parse_topology(saved["topology"])
        lifecycle.require_import_packages(host, topology, parse_profile(saved["profile"], topology))
        stage = rollback_archive.scratch(host, entry, binding)
        staging = stage / "release"
        budget = artifacts.ExpansionBudget()
        release.unpack_archive(host, archive, staging, entry, checksum, expansion_budget=budget, reviewed=True,
                               historical=(target, binding.manifest_sha256), snapshot=snapshot)
    prepared = artifacts.verify_release_tree(declaration, staging, budget, artifact_staging=stage / "artifacts", outer_charged=True)
    live = admission.protected_path(host, release.release_path(host, entry, target), "directory")
    present = admission._mode(live) is not None
    if present:
        release.verified_release(host, entry, manifest, reviewed=True, protected=True)
        artifacts.verify_release_members(declaration, live, exact=True, uid=artifacts.publication_uid(host))
        release.verify_rollback_access(host, entry, live, manifest)
    progress_path = trail / "rollback-leaves.json"
    progress = rollback_archive.leaf_progress(host, trail)
    peers = _peers(host, entry, declaration, prepared, progress)
    require(canonical_digest(read_json(staging / "manifest.json")) == binding.manifest_sha256,
            "release_identity", "Staged manifest differs from the published rollback target.")
    if not present:
        release.verify_rollback_access(host, entry, staging, manifest, destination_parent=live.parent)
        _sync_release(staging)
    base = host.paths.opt(entry["name"]) / "artifacts"
    for peer in peers:
        if peer.mode is None:
            artifacts.publication_ancestors(host, base, peer.target, create=True)
            members = peer.prepared.payload.members
            directories = {p.as_posix() for member in members for p in Path(member.path).parents}
            access = [(name, os.R_OK | os.X_OK) for name in directories]
            access.extend((member.path, os.R_OK | (os.X_OK if member.kind == "application" else 0)) for member in members)
            release.check_rollback_access(host, entry, peer.prepared.tree, access, destination_parent=peer.target.parent)
    for peer in peers:
        if peer.mode is None:
            progress[peer.reference.relative_path()] = rollback_archive._inode(peer.prepared.tree)
            atomic_json(progress_path, progress, mode=0o600)
            peer.prepared.tree.chmod(0o755)
            os.rename(peer.prepared.tree, peer.target)
        if peer.mode != 0o555:
            peer.target.chmod(0o555)
        admission._fsync_directory(peer.target)
        admission._fsync_directory(peer.target.parent)
    if not present:
        os.rename(staging, live)
    admission._fsync_directory(live.parent)
    roots = release_publication.expected_roots(host, entry, declaration)
    atomic_json(trail / "prepared-release.json", {"archive_sha256": checksum, "manifest": manifest, "roots": roots}, mode=0o600)
