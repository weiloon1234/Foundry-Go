"""Operation-local identity and staging for a historical rollback upload."""
from dataclasses import asdict, dataclass
import os
from pathlib import Path
import stat
import sys
import uuid

import admission
import artifacts
import operations
import release
import release_publication
from contracts import (DeployError, atomic_json, canonical_digest, contract_digest, contract_uuid,
                       is_feature, open_directory, require)

RECORD = "rollback-archive.json"
SCRATCH = "rollback-scratch.json"


def identity(condition):
    require(condition, "operation_identity", "This operation UUID belongs to a different or incomplete request.")


@dataclass(frozen=True)
class Binding:
    schema: int
    host_id: str
    project_id: str
    instance_id: str
    operation_id: str
    action: str
    target: str
    expected_current: str
    archive_sha256: str
    manifest_sha256: str
    scratch_id: str

    @classmethod
    def parse(cls, value):
        try:
            binding = cls(**value)
            identity(type(binding.schema) is int and binding.schema == 1 and binding.action == "rollback")
            for identifier in (binding.host_id, binding.project_id, binding.instance_id, binding.operation_id, binding.scratch_id):
                contract_uuid(identifier)
            identity(release.valid_version(binding.target) and release.valid_version(binding.expected_current))
            contract_digest(binding.archive_sha256)
            contract_digest(binding.manifest_sha256)
        except (TypeError, ValueError):
            raise DeployError("operation_identity", "Invalid rollback archive binding.") from None
        return binding


def private_record(host, path, parser):
    admission.protected_path(host, path, "file")
    info = path.lstat()
    identity(stat.S_IMODE(info.st_mode) == 0o600 and info.st_nlink == 1)
    return admission.read_owned(host, path, parser)


def binding_at(host, trail, *, retiring=False):
    path = admission.protected_path(host, trail / RECORD, "file")
    if admission._mode(path) is None:
        if retiring:
            # A mount over the UUID directory can hide a still-live binding.
            checked_mount_path(host, host.paths.state, trail)
        return None
    mount = checked_mount_path(host, host.paths.state, path, "file")
    _check_contents(trail, mount)
    return private_record(host, path, Binding.parse)


def guard(host, entry, operation, action, *, registry, target=None, expected_current=None, checksum=None):
    """Called with the host lock by every claimant, before any operation-local writes."""
    trail = operations.directory(host, operation)
    for instance_id in registry["instances"]:
        pending = admission.AdmissionStore(host, instance_id).retiring_trails / operation
        if admission._mode(pending / RECORD) is not None:
            identity(binding_at(host, pending) is None)
        elif stat.S_ISDIR(admission._mode(pending) or 0):
            # This exact UUID exists. A foreign mount could conceal a binding,
            # but an unbound trail on the state mount belongs to ordinary compaction.
            state = host.paths.state
            identity(_mount(pending, pending.lstat()) == _mount(state, state.lstat()))
    binding = binding_at(host, trail)
    if binding is not None:
        identity((binding.host_id, binding.project_id, binding.instance_id, binding.operation_id,
                  binding.action, binding.target, binding.expected_current) ==
                 (entry["profile"]["host"]["host_id"], entry["project_id"], entry["profile"]["instance_id"],
                  operation, action, target, expected_current))
        identity(checksum is None or checksum == binding.archive_sha256)
        check_bound_trail(host, entry, binding)
        identity(admission._mode(trail / "owner.json") is None or admission._mode(trail / "request.json") is not None)
    return binding


def check_fresh_claim(host, registry, operation):
    """Exact UUID lookups only. Compaction must not erase a conflicting claim first."""
    trail = operations.directory(host, operation)
    for candidate in registry["instances"].values():
        store = admission.AdmissionStore(host, candidate["profile"]["instance_id"])
        identity(admission._mode(admission.protected_path(host, store.retiring_trails / operation, "directory")) is None)
        for path, kind in ((store.durable / "cleanup" / (operation + ".json"), "file"),
                           (store.durable / "operations" / (operation + ".json"), "file"),
                           (operations.staging(host, candidate, operation), "directory")):
            identity(admission._mode(admission.protected_path(host, path, kind)) is None)
        identity(not release.operation_record_exists(host, candidate, operation))
    identity(admission._mode(admission.protected_path(host, trail, "directory")) is None)


def check_bound_trail(host, entry, binding):
    trail = operations.directory(host, binding.operation_id)
    store = admission.AdmissionStore(host, binding.instance_id)
    identity(store.trail_instance(entry, binding.operation_id, trail) == binding.instance_id)
    for name in ("recovery-source.json", "recovery.json"):
        identity(admission._mode(trail / name) is None)
    if admission._mode(trail / "prepared-release.json") is not None:
        prepared = private_record(host, trail / "prepared-release.json", lambda v: v)
        manifest = prepared["manifest"]
        from contracts import ReleaseDeclaration
        identity(prepared["archive_sha256"] == binding.archive_sha256 and
                 canonical_digest(manifest) == binding.manifest_sha256 and
                 prepared["roots"] == release_publication.expected_roots(host, entry, ReleaseDeclaration.parse(manifest["deployment"])))
    if admission._mode(trail / "release-plan.json") is not None:
        plan = private_record(host, trail / "release-plan.json", lambda v: v)
        public = plan["public"]
        identity(public["action"] == binding.action and public["release"] == binding.target
                 and public["expected_current"] == binding.expected_current and public["operation_id"] == binding.operation_id
                 and canonical_digest(plan["manifest"]) == binding.manifest_sha256
                 and public["plan_token"] == canonical_digest({k: v for k, v in public.items() if k != "plan_token"}))


def require_no_executor(host, entry, operation):
    trail = operations.directory(host, operation)
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    for path in (trail / "owner.json", trail / "request.json", trail / "result.json", trail / "complete.json",
                 store.durable / "cleanup" / (operation + ".json"), store.durable / "operations" / (operation + ".json")):
        identity(admission._mode(admission.protected_path(host, path, "file")) is None)
    identity(not release.operation_record_exists(host, entry, operation))


def reserve(host, registry, entry, operation, target, expected_current, archive, checksum, *, snapshot=None):
    """The review owner holds both locks. Validate the header before publishing the binding."""
    from feature_plan import retained_release
    require(is_feature(entry) and release.valid_version(target) and release.valid_version(expected_current)
            and release.current_version(host, entry) == expected_current, "stale_current",
            "Review an explicit rollback target against the current release.")
    binding = guard(host, entry, operation, "rollback", registry=registry, target=target, expected_current=expected_current, checksum=checksum)
    staging_mount(host, entry, operation)
    trail = operations.directory(host, operation)
    trail_mount = checked_mount_path(host, host.paths.state, trail)
    if binding is None:
        check_fresh_claim(host, registry, operation)
    require_no_executor(host, entry, operation)
    saved = release.indexed_declaration(host, entry, target)
    manifest = release.unpack_archive(host, Path(archive), None, entry, checksum,
        historical=(target, saved["manifest_sha256"]), reviewed=True, snapshot=snapshot)
    if binding is None:
        try:
            retained_release(host, entry, target)
        except DeployError as error:
            if error.code != "rollback_payload_absent":
                raise
        else:
            raise DeployError("invalid_rollback", "The target is retained. Review rollback without an upload.")
        binding = Binding(1, entry["profile"]["host"]["host_id"], entry["project_id"], entry["profile"]["instance_id"],
                          operation, "rollback", target, expected_current, checksum, saved["manifest_sha256"], str(uuid.uuid4()))
        _create_private_directory(host.paths.state, trail, trail_mount, parent_mode=0o755)
        checked_mount_path(host, host.paths.state, trail / RECORD, "file")
        atomic_json(trail / RECORD, asdict(binding), mode=0o600)
    else:
        identity(binding.manifest_sha256 == saved["manifest_sha256"])
        require(release_publication.validate_existing(host, entry, target, binding.manifest_sha256),
                "rollback_publication_unproved", "The historical publication record is unavailable.")
    # A prior write may have failed after rename and before a directory sync.
    trail = operations.directory(host, operation)
    admission._fsync_directory(trail)
    admission._fsync_directory(trail.parent)
    return binding, manifest


def _mount(path, info):
    # Device numbers alone cannot distinguish a Linux bind mount on the same filesystem.
    if sys.platform != "linux":
        return info.st_dev
    fd = os.open(path, os.O_PATH | os.O_NOFOLLOW)
    try:
        return _descriptor_mount(fd)
    finally:
        os.close(fd)


def _descriptor_mount(fd):
    if sys.platform != "linux":
        return os.fstat(fd).st_dev
    with open(f"/proc/self/fdinfo/{fd}", encoding="ascii") as stream:
        for line in stream:
            if line.startswith("mnt_id:"):
                return int(line.split()[1])
    raise DeployError("operation_identity", "Cannot establish the rollback staging mount.")


def _inode(path):
    info = path.lstat()
    return [info.st_dev, info.st_ino]


def _check_contents(root, expected_mount):
    def failed(error):
        raise error
    for directory, dirs, files in os.walk(root, onerror=failed, followlinks=False):
        for name in (*dirs, *files):
            path = Path(directory) / name
            info = path.lstat()
            identity((stat.S_ISDIR(info.st_mode) or stat.S_ISREG(info.st_mode)) and _mount(path, info) == expected_mount)


def checked_mount_path(host, anchor, path, kind="directory"):
    """Check even existing intermediate components before a missing child is created."""
    admission.protected_path(host, path, kind)
    mount = _mount(anchor, anchor.lstat())
    parent = anchor
    for name in path.relative_to(anchor).parts:
        parent /= name
        try:
            info = parent.lstat()
        except FileNotFoundError:
            break
        identity(_mount(parent, info) == mount)
    return mount


def staging_mount(host, entry, operation):
    base = host.paths.opt(entry["name"])
    releases = admission.protected_path(host, base / "releases", "directory")
    mount = checked_mount_path(host, base, operations.staging(host, entry, operation))
    identity(_mount(releases, releases.lstat()) == mount)
    return mount


def _create_private_directory(anchor, path, mount, *, parent_mode=0o700):
    """Create the exclusive final child relative to checked, no-follow parent fds."""
    from contextlib import ExitStack
    def verify(fd):
        info = os.fstat(fd)
        identity(info.st_uid == os.geteuid() and not info.st_mode & 0o022 and _descriptor_mount(fd) == mount)

    with ExitStack() as stack:
        parent = stack.enter_context(open_directory(anchor))
        verify(parent)
        parts = path.relative_to(anchor).parts
        for index, name in enumerate(parts):
            final = index == len(parts) - 1
            if not final:
                try:
                    parent = stack.enter_context(open_directory(name, dir_fd=parent))
                    verify(parent)
                    continue
                except FileNotFoundError:
                    pass
            os.mkdir(name, 0o700, dir_fd=parent)
            child = stack.enter_context(open_directory(name, dir_fd=parent))
            verify(child)
            os.fchmod(child, 0o700 if final else parent_mode)
            os.fsync(child)
            os.fsync(parent)
            parent = child


def scratch(host, entry, binding, *, trail=None, dispose=False):
    """Reset the exclusive child only after proving both directory identities and the mount."""
    operation = binding.operation_id
    if trail is None:
        trail = operations.directory(host, operation)
    identity(binding_at(host, trail) == binding and binding.instance_id == entry["profile"]["instance_id"]
             and binding.host_id == entry["profile"]["host"]["host_id"] and binding.project_id == entry["project_id"]
             and trail.name == operation)
    if not dispose:
        require_no_executor(host, entry, operation)
    stage = admission.protected_path(host, operations.staging(host, entry, operation), "directory")
    mount = staging_mount(host, entry, operation)
    root = stage / binding.scratch_id
    receipt = trail / SCRATCH
    owned = private_record(host, receipt, lambda v: v) if admission._mode(receipt) is not None else None
    if admission._mode(stage) is None:
        if dispose:
            if admission._mode(stage.parent) is not None:
                admission._fsync_directory(stage.parent)
            return
        identity(owned is None)
        _create_private_directory(stage.parent.parent, stage, mount)
        _create_private_directory(stage, root, mount)
        owned = {"scratch_id": binding.scratch_id, "stage": _inode(stage), "root": _inode(root)}
        atomic_json(receipt, owned, mode=0o600)
    identity(owned is not None and owned["scratch_id"] == binding.scratch_id and owned["stage"] == _inode(stage))
    admission.protected_path(host, root, "directory")
    with os.scandir(stage) as listing:
        identity(all(child.name == binding.scratch_id for child in listing))
    if admission._mode(root) is not None:
        identity(owned["root"] == _inode(root) and _mount(root, root.lstat()) == mount)
        _check_contents(root, mount)
        for child in root.iterdir():
            if stat.S_ISDIR(child.lstat().st_mode):
                admission.remove_tree(child)
            else:
                child.unlink()
        admission._fsync_directory(root)
        if dispose:
            root.rmdir()
    else:
        identity(dispose)
    if dispose:
        stage.rmdir()
        admission._fsync_directory(stage.parent)
    else:
        admission._fsync_directory(trail)
        return root


def leaf_progress(host, trail):
    path = trail / "rollback-leaves.json"
    return private_record(host, path, lambda v: v) if admission._mode(path) is not None else {}


def verify_peer_access(host, entry, root, members, *, destination_parent=None):
    directories = {p.as_posix() for member in members for p in Path(member.path).parents}
    access = [(name, os.R_OK | os.X_OK) for name in directories]
    access.extend((member.path, os.R_OK | (os.X_OK if member.kind == "application" else 0)) for member in members)
    release.check_rollback_access(host, entry, root, access, destination_parent=destination_parent)


def published_peer(host, entry, ref, payload, progress):
    target = artifacts.published_path(host, entry["name"], ref)
    admission.protected_path(host, target, "directory")
    artifacts.publication_ancestors(host, host.paths.opt(entry["name"]) / "artifacts", target, create=False)
    mode = admission._mode(target)
    if mode is not None:
        mode = stat.S_IMODE(mode)
        if mode == 0o755:
            require(progress.get(ref.relative_path()) == _inode(target), "artifact_ownership",
                    "Writable artifact does not match this operation's interrupted publication.")
        else:
            require(mode == 0o555, "artifact_ownership", "Published artifact root has unsafe modes.")
        artifacts.verify_tree(target, payload.members, uid=artifacts.publication_uid(host), root_mode=mode)
        verify_peer_access(host, entry, target, payload.members)
    return target, mode


def lookup(host, registry, entry, project, operation, target, expected_current, binding, *, upload):
    """An intact executed pair precedes live current and archive observations."""
    import feature_lifecycle
    trail = operations.directory(host, operation)
    store = admission.AdmissionStore(host, entry["profile"]["instance_id"])
    if upload:
        checked_mount_path(host, host.paths.state, trail)
        staging_mount(host, entry, operation)
    feature_lifecycle.refuse_replayed_operation(host, entry, operation)
    if upload and binding is None:
        check_fresh_claim(host, registry, operation)
    cached = admission._mode(trail / "release-plan.json") is not None
    legacy_review = binding is None and cached and not upload and admission._mode(trail / "prepared-release.json") is None
    if admission._mode(trail / "request.json") is not None:
        if admission._mode(trail / "owner.json") is not None:
            owner = private_record(host, trail / "owner.json", lambda v: v)
            identity(owner["operation_id"] == operation and owner["instance_id"] == store.instance_id)
        if admission._mode(trail / "complete.json") is not None:
            complete = private_record(host, trail / "complete.json", lambda v: v)
            identity(complete["operation_id"] == operation)
        request = private_record(host, trail / "request.json", lambda v: v)
        identity(request["action"] == "rollback" and request["operation_id"] == operation
                 and request["project"]["id"] == entry["project_id"]
                 and release.legacy_profile(request["profile"]) == release.legacy_profile(entry["profile"])
                 and (request.get("target"), request.get("expected_current")) == (target, expected_current)
                 and "archive" not in request and "archive_sha256" not in request)
        if admission._mode(trail / "result.json") is None:
            if legacy_review:
                return matching_review(host, trail, operation, target, expected_current, request["plan_token"])
            feature_lifecycle.refuse("interrupted-operation reconciliation")
        store.require_cleanup_clear()
        if legacy_review:
            return matching_review(host, trail, operation, target, expected_current, request["plan_token"])
        return {"ok": True, "replay": True, "operation_id": operation,
                "release": target, "expected_current": expected_current, "plan_token": contract_digest(request["plan_token"])}
    if legacy_review and admission._mode(trail / "owner.json") is not None:
        plan = matching_review(host, trail, operation, target, expected_current)
        request = {"schema": 1, "action": "rollback", "operation_id": operation, "project": project,
                   "profile": entry["profile"], "target": target, "expected_current": expected_current, "plan_token": plan["plan_token"]}
        owner = private_record(host, trail / "owner.json", lambda v: v)
        identity(owner["request_sha256"] == canonical_digest(request))
        return plan
    require_no_executor(host, entry, operation)
    if binding is None:
        identity(admission._mode(admission.protected_path(host, operations.staging(host, entry, operation), "directory")) is None)
    if binding is None and admission._mode(trail) is not None:
        # A retained legacy review has a plan; other preparations cannot become rollbacks.
        identity(admission._mode(trail / "release-plan.json") is not None
                 and admission._mode(trail / "prepared-release.json") is None)
    if binding and not upload and admission._mode(trail / "prepared-release.json") is None:
        require(release.current_version(host, entry) == expected_current, "stale_current",
                "Review rollback against the current release.")
        live = admission.protected_path(host, release.release_path(host, entry, target), "directory")
        if admission._mode(live) is not None:
            from feature_plan import retained_artifacts
            from contracts import ReleaseDeclaration
            manifest = admission.read_owned(host, live / "manifest.json", lambda v: v)
            identity(canonical_digest(manifest) == binding.manifest_sha256 and manifest["version"] == target)
            release.verify_rollback_access(host, entry, live, manifest)
            declaration = ReleaseDeclaration.parse(manifest["deployment"])
            artifacts.verify_release_members(declaration, live, exact=True, uid=artifacts.publication_uid(host))
            retained_artifacts(host, entry, declaration, leaf_progress(host, trail))
        raise DeployError("rollback_payload_absent", "Resume this rollback preparation with the same release archive.")
    return None

def matching_review(host, trail, operation, target, expected_current, token=None):
    public = private_record(host, trail / "release-plan.json", lambda value: value["public"])
    identity(public["operation_id"] == operation and public["action"] == "rollback" and public["release"] == target
             and public["expected_current"] == expected_current and (token is None or public["plan_token"] == token)
             and public["plan_token"] == canonical_digest({k: v for k, v in public.items() if k != "plan_token"}))
    return public
