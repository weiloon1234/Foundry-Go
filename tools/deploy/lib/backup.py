"""pgBackRest PITR and age-encrypted instance recovery material.

The repository belongs to the Foundry cluster, not one application. Public state
contains completion receipts only. Root-owned intake files hold credentials;
no secret, key, or secret-derived digest is included in a command argument.
"""
from __future__ import annotations

from contextlib import contextmanager
from dataclasses import replace
import configparser
import fcntl
from datetime import datetime, timezone
import json
import io
import copy
import os
from pathlib import Path
import pwd
import re
import secrets
import shutil
import stat
import sys
import tarfile
import tempfile
import time
import uuid
from urllib.parse import urlsplit

# Executable service/archiver entrypoints use Python isolated mode. Import only
# this immutable bundle's sibling modules, never the caller's working directory.
if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))

from contracts import (BACKUP_FRESH_SECONDS, BACKUP_POLICY, BACKUP_JITTER_SECONDS, DeployError, POSTGRES_PORT,
                       Deployment, DeploymentSelection, ReleaseDeclaration, RuntimeResolution,
                       canonical_digest, check_path, contract_object, instance_paths, is_feature, keeps_real_data,
                       normalize_backup_repository, now, parse_env, read_json, record_document, require, runtime_storage,
                       shared_backup_access, valid_uuid)
from host import Host
import packages
import postgres
import runtime_config
import services
from contracts import unit_selection_names, unit_selection_identities
from topology import ExecutableRole, parse_profile, parse_topology

STANZA = "foundry"
REPO_PATH = "/foundry"
# A week of WAL can replay for a long time on a small host.
DRILL_REPLAY_SECONDS = 3600
# Foundry-owned paths only: never the distro /etc/pgbackrest or /var/lib/pgbackrest,
# which a foreign pgBackRest may use and foundry-postgres cannot traverse.
CONFIG_DIR = "/etc/foundry/pgbackrest"
CONFIG = CONFIG_DIR + "/foundry.conf"
_CANDIDATE_NAME = r"bootstrap-[0-9a-f]{32}\.conf"
# Match published candidates and atomic_write's "." + name + "." + suffix temp files.
CANDIDATE_CONFIG = re.compile(rf"(?:{_CANDIDATE_NAME}|\.{_CANDIDATE_NAME}\.[^/]+)")
WORK = postgres.CLUSTER_HOME + "/pgbackrest"
REPOSITORY = "/etc/foundry/backup/repository.json"
BACKUP_LABEL = r"[0-9]{8}-[0-9]{6}F(?:_[0-9]{8}-[0-9]{6}[DI])?"
MAX_ARCHIVE_BYTES = 64 * 1024 * 1024
MAX_ARCHIVE_ENTRIES = 4096 + runtime_config.MAX_SERVICE_SECRET_PATHS


def parse_feature_snapshot(value, entry):
    """Validate the archived selection using the runtime's existing typed owners."""
    contract_object(value, ("deployment", "resolution", "selection", "declaration", "secret_paths"), ("service_secret_files",))
    declaration = ReleaseDeclaration.parse(value["declaration"])
    topology = parse_topology(declaration.topology_json)
    # The immutable declaration describes the release's source host. Archived
    # metadata owns the effective runtime profile, including accepted takeover bindings.
    profile = parse_profile(entry["profile"], topology)
    inventory = services.UnitInventory(entry["name"], topology, profile,
                                      Deployment.parse(value["deployment"]), RuntimeResolution.parse(value["resolution"]))
    selection = DeploymentSelection.parse(value["selection"])
    registered = parse_topology(entry["topology"], registered="sha256" in entry["topology"])
    require(profile.projection() == entry["profile"] and topology.sha256 == registered.sha256
            and selection.instance_id == profile.instance_id
            and selection.selected_resolution_id == inventory.resolution.id
            and selection.admission.deployment_sha256 == canonical_digest(value["deployment"])
            and selection.admission.private_revision == inventory.resolution.private_revision == entry["configuration_revision"]
            and value["selection"] == entry.get("deployment_selection")
            and set(unit_selection_identities(profile.instance_id, selection.enabled_roles)) <= inventory.units.keys()
            and set(unit_selection_identities(profile.instance_id, selection.maintenance_holds)) <= inventory.units.keys(),
            "backup_deployment_mismatch", "Recovery descriptor differs from the selected deployment or configuration.")
    inventory.start_order(unit_selection_identities(inventory.profile.instance_id, selection.enabled_roles))
    http = next(e for e in inventory.resolution.endpoints if e.role == "http" and e.listener == "http")
    require(entry["allocations"].get("http_port") == http.port,
            "backup_deployment_mismatch", "Recovery HTTP allocation differs from the selected runtime resolution.")
    paths = value["secret_paths"]
    roles = {unit_selection_names((identity,))[0]: inventory.roles[identity.role]
             for identity in inventory.units if isinstance(inventory.roles[identity.role], ExecutableRole)}
    require(isinstance(paths, dict) and set(paths) == set(roles),
            "backup_service_secrets", "Recovery requires the selected copy secret snapshot paths.")
    configuration = instance_paths(entry["name"])["configuration"] + "/"
    for name, role in roles.items():
        require(isinstance(paths[name], dict) and set(paths[name]) == {key for key, _ in role.secret_files},
                "backup_service_secrets", f"Recovery requires the selected secret snapshots for role {name}.")
        require(all(isinstance(path, str) and path.startswith(configuration)
                    and ".." not in Path(path).parts and str(Path(path)) == path for path in paths[name].values()),
                "backup_service_secrets", f"Role {name} secret snapshots must be inside the encrypted configuration tree.")
    secret_files = value.get("service_secret_files", [])
    require(isinstance(secret_files, list) and len(secret_files) <= runtime_config.MAX_SERVICE_SECRET_PATHS + 1
            and all(isinstance(path, str) and path.startswith(configuration)
                    and ".." not in Path(path).parts and str(Path(path)) == path for path in secret_files)
            and len(set(secret_files)) == len(secret_files),
            "backup_service_secrets", "Invalid configuration-owner service secret file inventory.")
    return inventory


def service_coverage(inventory):
    states, findings = [], []
    for identity in inventory.units:
        name, role = identity.role, inventory.roles[identity.role]
        if not isinstance(role, ExecutableRole):
            continue
        scope = {"role": name}
        state = {**scope, "kind": role.state.kind}
        if len(inventory.copies(name)) > 1:
            scope["ordinal"] = identity.ordinal
            state.update(ordinal=identity.ordinal,
                         persistent_state_paths=[services.ServicePaths.for_unit(identity, inventory.resolution.id, role).state])
        if role.state.kind == "local-unprotected":
            findings.append({"code": "service_state_unprotected", **scope})
        elif role.state.kind == "external":
            state["recovery_owner"] = role.state.recovery_owner
            if role.state.recovery_owner is None:
                findings.append({"code": "service_state_external_owner_required", **scope})
        states.append(state)
    import shared_directories
    result = {"supported_components": ["postgresql", "encrypted_configuration", "selected_deployment"],
              "complete_instance_coverage": not findings, "service_state": states, "findings": findings}
    if inventory.topology.shared_directories:
        result["shared_directories"] = shared_directories.coverage(inventory.topology, inventory.profile.instance_id)
    return result


def _feature_snapshot(host, entry, files):
    from feature_lifecycle import load
    if not is_feature(entry):
        return None
    require("deployment_selection" in entry, "backup_deployment_missing",
            "Select a feature deployment before archiving recovery material.")
    _, selection, inventory, launch = load(host, entry)
    require(record_document(selection) == entry.get("deployment_selection"),
            "backup_deployment_mismatch", "Registry and selected deployment differ.")
    selection = replace(selection, enabled_roles=unit_selection_names(services.enabled_units(host, inventory.units)))
    value = {"deployment": record_document(inventory.deployment), "resolution": record_document(inventory.resolution),
             "selection": record_document(selection), "declaration": launch["declaration"],
             "secret_paths": launch["secret_paths"]}
    snapshot_entry = {**entry, "deployment_selection": value["selection"]}
    parse_feature_snapshot(value, snapshot_entry)
    require((host.load_state(entry).get("current") or {}).get("version") == inventory.deployment.release,
            "backup_deployment_mismatch", "Running release differs from the selected recovery descriptor.")
    canonical = instance_paths(entry["name"])["configuration"] + "/"
    prefix = "instances/" + entry["name"] + "/"
    index = host.paths.instance_config(entry["name"]) / "service-secrets.json"
    current_files = []
    for path in runtime_config.service_secret_snapshot_paths(host, entry):
        path = check_path(Path(path), "file")
        require(path.is_relative_to(host.paths.instance_config(entry["name"])),
                "backup_service_secrets", "Service secret snapshots must remain inside the configuration tree.")
        relative = path.relative_to(host.paths.instance_config(entry["name"])).as_posix()
        require(prefix + relative in files, "backup_service_secrets", "A current service secret snapshot is missing from the archive.")
        if path == index:
            _private(host, path)
        else:
            runtime_config._read_value_file(host, entry, str(path))
            current_files.append(canonical + relative)
    value["service_secret_files"] = sorted(current_files)
    for paths in value["secret_paths"].values():
        for path in paths.values():
            member = prefix + path.removeprefix(canonical)
            require(member in files, "backup_service_secrets", "A selected service secret snapshot is missing from the configuration archive.")
            require(path in current_files, "backup_service_secrets", "Selected service secrets differ from the current configuration-owner snapshot.")
            runtime_config._read_value_file(host, entry, str(files[member]))
    parse_feature_snapshot(value, snapshot_entry)
    return value


def _selection_binding(entry):
    if not is_feature(entry):
        return None
    require("deployment_selection" in entry, "backup_deployment_missing", "Select a feature deployment before backup.")
    return canonical_digest(record_document(DeploymentSelection.parse(entry["deployment_selection"])))


def require_writable(host):
    registry = host.read_registry(missing=True)
    require(not registry or not any(entry.get("recovered_from", {}).get("mode") == "rehearsal"
                                   for entry in registry["instances"].values()),
            "rehearsal_read_only", "A rehearsal cannot mutate backup configuration or its source repository.")


def _private(host, path, *, directory=False):
    path = check_path(path, "directory" if directory else "file")
    require(path.exists(), "backup_configuration_missing", "Configure the private backup repository and recovery recipients first.")
    info = path.stat()
    require(stat.S_IMODE(info.st_mode) == (0o700 if directory else 0o600)
            and (info.st_uid == 0 or host.paths.root != Path("/")),
            "backup_private_permissions", "Backup secret files must be root-owned 0600, directories 0700.")
    return path


def _private_directory(host, path):
    check_path(path, "directory")
    host.check_control_directory(path.parent)
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    return _private(host, path, directory=True)


def _write_private(host, path, value):
    check_path(path.parent, "directory")
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    host.check_control_directory(path.parent)
    host.owned_write(check_path(path, "file"), json.dumps(value, sort_keys=True) + "\n", mode=0o600)


def _instance_settings_path(host, entry):
    return host.paths.instance_config(entry["name"]) / "backup.json"


def _settings(host, entry):
    value = read_json(_private(host, _instance_settings_path(host, entry)))
    require(value.get("instance_id") == entry["profile"]["instance_id"],
            "backup_ownership", "Backup configuration belongs to a different instance.")
    _recipients(value.get("age_recipients"))
    return value


def _line(value):
    require(isinstance(value, str) and 0 < len(value) <= 4096
            and all(32 <= ord(c) < 127 for c in value),
            "backup_configuration_invalid", "Backup configuration contains an invalid value.")
    return value


def _repository(value):
    require(isinstance(value, dict), "backup_configuration_invalid", "A private S3 repository binding is required.")
    for key in ("endpoint", "region", "bucket", "access_key_id", "secret_access_key"):
        _line(value.get(key))
    endpoint = urlsplit(value["endpoint"])
    require(endpoint.scheme in ("https", "http") and endpoint.hostname
            and not endpoint.username and not endpoint.password
            and endpoint.path in ("", "/") and not endpoint.query and not endpoint.fragment,
            "backup_configuration_invalid", "Use an explicit S3 endpoint without credentials or a path.")
    require(endpoint.scheme == "https" or value.get("allow_http") is True,
            "backup_configuration_invalid", "HTTP S3 endpoints require explicit disposable-fixture permission.")
    require(re.fullmatch(r"[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]", value["bucket"]) is not None
            and value.get("uri_style", "path") in ("path", "host"),
            "backup_configuration_invalid", "Invalid bucket or S3 URI style.")
    return endpoint


def _recipients(value):
    require(isinstance(value, list) and 0 < len(value) <= 16
            and all(isinstance(item, str) and re.fullmatch(r"age1[0-9a-z]{58}", item) for item in value)
            and len(set(value)) == len(value),
            "backup_recipients_invalid", "Supply public age recipients only; decryption identities must stay off-host.")
    return value


def _repository_settings(host):
    value = read_json(_private(host, host.paths.p(REPOSITORY)))
    _repository(value)
    require(re.fullmatch(r"[A-Za-z0-9_-]{43,128}", value.get("cipher_pass", "")) is not None,
            "backup_configuration_invalid", "Restore the repository encryption passphrase; never regenerate it for an existing repository.")
    return value


def _cluster(host, registry):
    cluster = registry.get("shared", {}).get("postgresql", {})
    observed = postgres.inspect(host, registry)
    require(cluster.get("owner") == observed.get("owner") == "foundry"
            and cluster.get("cluster") == observed.get("cluster") == "foundry"
            and cluster.get("state") == observed.get("state") == "ready"
            and cluster.get("port") == observed.get("port")
            and type(cluster.get("port")) is int and POSTGRES_PORT <= cluster["port"] <= POSTGRES_PORT + 99
            and cluster.get("ownership_token") and cluster["ownership_token"] == observed.get("ownership_token")
            and cluster.get("major") in (16, 18)
            and cluster.get("unit") == f"postgresql@{cluster.get('major')}-foundry.service",
            "backup_cluster_ownership", "Only the verified Foundry PostgreSQL cluster may be backed up.")
    data = cluster.get("data_path")
    require(data == f"{postgres.CLUSTER_HOME}/{cluster['major']}/foundry",
            "backup_cluster_ownership", "Foundry data directory must match its dedicated cluster allocation.")
    return cluster


def _backrest(host, arguments, *, timeout=1800, config=None, user=None):
    registry = host.read_registry(missing=True)
    if registry and any(item.get("recovered_from", {}).get("mode") == "rehearsal"
                        for item in registry["instances"].values()):
        require(arguments[-1] in {"info", "repo-ls", "restore", "archive-get"},
                "rehearsal_read_only", "A rehearsal must never write to its source repository.")
    if user == "root":
        require(config is not None and arguments == ["--output=json", "info"],
                "backup_preflight", "Root repository access is limited to private-config inventory.")
    return host.run(["runuser", "-u", user or postgres.cluster_owner(), "--", "pgbackrest",
                     "--config=" + str(config if config is not None else host.paths.p(CONFIG)), "--stanza=" + STANZA, *arguments],
                    timeout=timeout)


@contextmanager
def _repository_lock(host):
    path = check_path(host.paths.p("/run/lock/foundry/backup.lock"), "file")
    path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise DeployError("backup_busy", "A Foundry repository operation is active; retry when it finishes.") from None
        yield
    finally:
        os.close(fd)


def _private_root(host, entry):
    return _private_directory(host, host.paths.p(instance_paths(entry["name"])["private"]) / "backups")


def _private_temporary(root, prefix):
    """A directory for readable secrets under the caller's lock. A killed process leaves its own, which goes first."""
    for left in root.glob(prefix + "*"):
        shutil.rmtree(check_path(left, "directory"))
    return tempfile.TemporaryDirectory(prefix=prefix, dir=root)


def _record(host, entry, kind, receipt):
    if kind == "database":
        require(isinstance(receipt.get("fresh_at"), str) and bool(receipt["fresh_at"]),
                "invalid_backup_receipt", "The backup receipt requires an explicit freshness timestamp.")
    state = host.load_state(entry)
    value = state.setdefault("backup", dict(entry.get("backup", {})))
    value[kind] = receipt
    if kind == "database":
        value.update(last_complete_id=receipt["backup_id"], last_complete_at=receipt["fresh_at"],
                     last_attempt_outcome="complete")
    elif kind == "restore_drill":
        value.update(restore_drill_outcome=receipt["status"], last_restore_drill_at=receipt.get("completed_at"))
    elif kind == "attempt":
        value["last_attempt_outcome"] = receipt["outcome"]
    elif kind == "policy":
        value["destination_ref"] = CONFIG
    entry.setdefault("backup", {}).update(value)
    host.save_state(entry, state)


@contextmanager
def _attempt(host, entry):
    _record(host, entry, "attempt", {"outcome": "running", "at": now()})
    try:
        yield
    except BaseException:
        _record(host, entry, "attempt", {"outcome": "unknown", "at": now()})
        raise
    _record(host, entry, "attempt", {"outcome": "complete", "at": now()})


def _info(host, *, config=None, allow_missing=False, inventory=False, user=None):
    try:
        options = {"user": user} if user is not None else {}
        result = json.loads(_backrest(host, ["--output=json", "info"], timeout=60, config=config, **options).stdout)
        found = [item for item in result if item["name"] == STANZA]
        require(len(found) == 1 and type(found[0]["status"]["code"]) is int
                and found[0]["status"]["code"] in ((0, 1, 2) if allow_missing else (0, 2)),
                "backup_repository_unhealthy", "The Foundry backup repository is not healthy.")
        backups = found[0].get("backup")
        require(isinstance(backups, list), "backup_repository_unhealthy", "Invalid repository backup inventory.")
        return found[0] if inventory else backups
    except (ValueError, TypeError, KeyError, AttributeError):
        raise DeployError("backup_repository_unhealthy", "Cannot read the Foundry backup inventory.") from None


def _repository_entries(host, *, config=None):
    """List objects under REPO_PATH without decrypting repository metadata."""
    try:
        result = _backrest(host, ["--output=json", "repo-ls"], timeout=60, config=config)
    except DeployError as error:
        if error.code == "rehearsal_read_only":
            raise
        raise DeployError("backup_repository_unhealthy", "Cannot list the Foundry backup repository.") from None
    try:
        entries = json.loads(result.stdout)
        require(isinstance(entries, dict), "backup_repository_unhealthy", "Invalid backup repository listing.")
        children = {}
        for name, details in entries.items():
            require(isinstance(name, str) and isinstance(details, dict) and isinstance(details.get("type"), str),
                    "backup_repository_unhealthy", "Invalid backup repository listing.")
            if name == "." and details["type"] == "path":
                continue
            children[name] = details
        return children
    except (ValueError, TypeError, KeyError, AttributeError):
        raise DeployError("backup_repository_unhealthy", "Cannot list the Foundry backup repository.") from None


def _database_backup(host, kind):
    require(kind in ("full", "diff"), "backup_type_invalid", "Select a full or differential backup.")
    before = {item["label"] for item in _info(host)}
    _backrest(host, ["--type=" + kind, "--no-expire-auto", "backup"])
    completed = [item for item in _info(host) if item["label"] not in before and item["type"] == kind
                 and not item.get("error") and item.get("timestamp", {}).get("stop")]
    require(len(completed) == 1 and re.fullmatch(BACKUP_LABEL, completed[0]["label"]),
            "backup_outcome_unknown", "Backup completion is uncertain; inspect the repository before retrying.")
    _backrest(host, ["check"], timeout=300)
    return completed[0]["label"]


def _rclone_config(repository):
    # Buckets exist up front and credentials are object-scoped, so never probe or
    # create one. R2 returns a version ID on upload and answers 501 to rclone's
    # following HEAD ?versionId=; archive_keys checks the uploaded bytes instead.
    return ("[backup]\ntype = s3\nprovider = Other\nno_check_bucket = true\nno_head = true\nenv_auth = false\n"
            f"endpoint = {repository['endpoint']}\nregion = {repository['region']}\n"
            f"access_key_id = {repository['access_key_id']}\nsecret_access_key = {repository['secret_access_key']}\n"
            f"force_path_style = {str(repository.get('uri_style', 'path') == 'path').lower()}\n")


def _rclone(host, arguments):
    repository = _repository_settings(host)
    root = _private_directory(host, host.paths.p("/etc/foundry/backup"))
    with _private_temporary(root, "rclone-") as temporary:
        config = Path(temporary) / "rclone.conf"
        host.owned_write(config, _rclone_config(repository), mode=0o600)
        return host.run(["rclone", "--config=" + str(config), "--retries=1", "--low-level-retries=1", *arguments],
                        timeout=1800)


def encrypt_archive(host, plain, encrypted, recipients):
    """Shared private age boundary; publish durable ciphertext before discarding plaintext."""
    _private(host, plain)
    arguments = [argument for recipient in _recipients(recipients) for argument in ("-r", recipient)]
    host.run(["age", *arguments, "-o", str(encrypted), str(plain)], timeout=120)
    check_path(encrypted, "file")
    require(encrypted.is_file() and encrypted.stat().st_size > 0,
            "backup_encryption_failed", "age did not produce a completed encrypted archive.")
    os.chmod(encrypted, 0o600)
    with open(encrypted, "rb") as stream:
        os.fsync(stream.fileno())


def upload_archive(host, encrypted, object_key):
    repository = _repository_settings(host)
    _rclone(host, ["copyto", str(encrypted), f"backup:{repository['bucket']}/{object_key}", "--immutable"])


def verify_archive(host, encrypted, object_key):
    repository = _repository_settings(host)
    parent, name = object_key.rsplit("/", 1)
    require(encrypted.name == name, "backup_archive_path", "Archive filename must match its repository object.")
    _rclone(host, ["check", str(encrypted.parent), f"backup:{repository['bucket']}/{parent}",
                   "--include", "/" + name, "--one-way", "--download"])


def _archive_files(host, entry):
    directory = host.paths.instance_config(entry["name"])
    files = {}
    # The age recipient holders must also recover the repository's encryption
    # key after loss of this host. This remains inside the encrypted archive.
    files["recovery/pgbackrest-repository.json"] = _private(host, host.paths.p(REPOSITORY))
    for name in ("app.env", "secrets.json"):
        path = check_path(directory / name, "file")
        require(path.exists(), "backup_configuration_missing", "Instance environment and keyring must exist before backup.")
        files["instances/" + entry["name"] + "/" + name] = path
    # The whole keyring/config revision is retained, not only the active key.
    for count, path in enumerate(directory.rglob("*"), start=1):
        require(count <= MAX_ARCHIVE_ENTRIES, "backup_archive_size", "Key/config archive contains too many entries.")
        check_path(path)
        if path.is_file():
            files["instances/" + entry["name"] + "/" + str(path.relative_to(directory))] = path
    from feature_lifecycle import load
    if is_feature(entry):
        require("deployment_selection" in entry, "backup_deployment_missing",
                "Select a feature deployment before archiving recovery material.")
        _, _, inventory, _ = load(host, entry)
        # Recovery's canonical environment must describe the selected allocation,
        # not the bootstrap port retained in the base configuration file.
        files["instances/" + entry["name"] + "/app.env"] = runtime_config.effective_environment_path(
            host, entry, inventory.resolution)
    for key, value in parse_env(files["instances/" + entry["name"] + "/app.env"].read_text()).items():
        if key.endswith("_FILE") and value:
            require(value.startswith("/") and ".." not in Path(value).parts,
                    "backup_archive_path", "Config file references must be absolute and bounded.")
            # Only this instance's configuration can authorize an archive input.
            require(Path(value).is_relative_to(Path(instance_paths(entry["name"])["configuration"])),
                    "backup_archive_path", "Move referenced config/key files beneath this instance's configuration directory.")
            files["files/" + value.lstrip("/")] = check_path(host.paths.p(value), "file")
    size = 0
    for path in files.values():
        require(path.is_file() and not path.stat().st_mode & 0o007
                and (path.stat().st_uid == 0 or host.paths.root != Path("/")),
                "backup_archive_path", "Key archive inputs must be root-owned private regular files.")
        size += path.stat().st_size
        require(path.stat().st_size <= 16 * 1024 * 1024 and size <= MAX_ARCHIVE_BYTES,
                "backup_archive_size", "Key/config archive exceeds its bounded size.")
    return files, size


def archive_keys(host: Host, entry: dict) -> dict:
    """Encrypt the keyring/config and referenced values before any upload."""
    require(entry.get("recovered_from", {}).get("mode") != "rehearsal",
            "rehearsal_read_only", "A rehearsal cannot upload a key archive.")
    settings = _settings(host, entry)
    _repository_settings(host)
    files, size = _archive_files(host, entry)
    metadata = copy.deepcopy(entry)
    snapshot = _feature_snapshot(host, entry, files)
    if snapshot is not None:
        metadata["feature_recovery"] = snapshot
        metadata["deployment_selection"] = snapshot["selection"]
    for name in ("uid", "gid"):
        metadata["allocations"].pop(name, None)
    metadata["release_commit"] = (host.load_state(entry).get("current") or {}).get("commit")
    content = json.dumps(metadata, sort_keys=True).encode()
    size += len(content)
    require(len(content) <= 16 * 1024 * 1024 and size <= MAX_ARCHIVE_BYTES,
            "backup_archive_size", "Key/config archive exceeds its bounded size.")
    root = _private_root(host, entry)
    require(shutil.disk_usage(root).free >= 2 * size + 64 * 1024 * 1024,
            "backup_space", "Insufficient private staging space for the encrypted key archive.")
    archive_id = uuid.uuid4().hex
    key = f"keys/{entry['profile']['instance_id']}/{archive_id}.tar.age"
    with _private_temporary(root, "keys-") as temporary:
        plain = Path(temporary) / "keys.tar"
        encrypted = Path(temporary) / (archive_id + ".tar.age")
        with tarfile.open(plain, "w", dereference=False) as archive:
            member = tarfile.TarInfo("recovery/instance.json")
            member.size, member.mode = len(content), 0o600
            archive.addfile(member, io.BytesIO(content))
            for name, path in sorted(files.items()):
                check_path(path, "file")
                archive.add(path, arcname=name, recursive=False)
        os.chmod(plain, 0o600)
        encrypt_archive(host, plain, encrypted, settings["age_recipients"])
        plain.unlink()
        upload_archive(host, encrypted, key)
        # Download-check compares the uploaded bytes; an exit-zero upload alone
        # is not a completion receipt and a timeout never becomes success.
        verify_archive(host, encrypted, key)
    receipt = {"object_key": key, "completed_at": now(), "status": "complete"}
    if snapshot is not None:
        receipt["deployment_sha256"] = canonical_digest(snapshot["deployment"])
        receipt["coverage"] = service_coverage(parse_feature_snapshot(snapshot, metadata))
        receipt["coverage"].update(supported_components=["encrypted_configuration", "selected_deployment"],
                                   complete_instance_coverage=False)
    _record(host, entry, "keys", receipt)
    return receipt


def _receipt_path(host, entry, backup_id):
    require(valid_uuid(backup_id), "backup_id_invalid", "Select an explicit completed backup UUID.")
    return _private_root(host, entry) / "complete" / (backup_id + ".json")


def _operation_path(host, entry, operation):
    require(valid_uuid(operation), "backup_id_invalid", "Backup operations require a UUID.")
    return _private_root(host, entry) / (operation + ".json")


def _database_phase(host, path, operation, kind, *, reconcile=False, database_label=None):
    journal = read_json(_private(host, path)) if path.exists() else {
        "operation_id": operation, "kind": kind, "started_at": now(), "components": {}}
    require(journal.get("kind") == kind and journal.get("operation_id") == operation,
            "backup_operation_conflict", "This operation belongs to a different backup request.")
    require(not journal.get("abandoned_at"), "backup_abandoned", "This operation was abandoned with its outcome unresolved; select a new operation UUID.")
    database = journal["components"].get("database", {})
    if database.get("status") == "complete":
        return journal
    if database:
        require(reconcile and isinstance(database_label, str) and re.fullmatch(BACKUP_LABEL, database_label),
                "backup_outcome_unknown", "Explicit reconciliation must identify the original database label after inspecting repository evidence.")
        candidates = [item for item in _info(host) if item["label"] == database_label and item["label"] not in database["before"]
                      and item.get("type") == database["kind"] and not item.get("error")
                      and database["started_epoch"] <= item.get("timestamp", {}).get("start", 0)
                      <= item.get("timestamp", {}).get("stop", 0) <= database["deadline_epoch"]]
        require(len(candidates) == 1, "backup_outcome_unknown",
                "Repository evidence does not identify one completed backup; preserve this operation for investigation.")
        label = candidates[0]["label"]
        require(re.fullmatch(BACKUP_LABEL, label), "backup_outcome_unknown", "Invalid repository label.")
        _backrest(host, ["check"], timeout=300)
    else:
        inventory = _info(host)
        recent = [item for item in inventory if item.get("type") in ("full", "diff") and not item.get("error")
                  and 0 <= time.time() - item.get("timestamp", {}).get("stop", 0) < BACKUP_FRESH_SECONDS]
        if kind == "recovery" and recent:
            label = max(recent, key=lambda item: item["timestamp"]["stop"])["label"]
        else:
            actual = "full" if kind == "full" or not any(item.get("type") == "full" and not item.get("error") for item in inventory) else "diff"
            database = {"status": "running", "kind": actual, "before": [item["label"] for item in inventory],
                        "started_epoch": int(time.time()), "deadline_epoch": int(time.time()) + 1800}
            journal["components"]["database"] = database
            _write_private(host, path, journal)
            label = _database_backup(host, actual)
    metadata = next((item for item in _info(host) if item["label"] == label), None)
    require(metadata and metadata.get("timestamp", {}).get("stop"),
            "backup_outcome_unknown", "Completed database metadata is unavailable.")
    database = {"status": "complete", "pgbackrest_label": label,
                "completed_at": datetime.fromtimestamp(metadata["timestamp"]["stop"], timezone.utc).isoformat()}
    journal["components"]["database"] = database
    _write_private(host, path, journal)
    return journal


def _component(host, path, journal, name, action, *, reconcile=False):
    component = journal["components"].get(name, {})
    if component.get("status") == "complete":
        return component
    require(not component or reconcile, "backup_outcome_unknown",
            "A component outcome is unknown; use explicit backup reconciliation.")
    journal["components"][name] = {"status": "running"}
    _write_private(host, path, journal)
    result = action()
    journal["components"][name] = result
    _write_private(host, path, journal)
    return result


def _complete(host, entry, backup_id, database, *, restore_point=None, reconcile=False):
    path = _operation_path(host, entry, backup_id)
    journal = read_json(_private(host, path)) if path.exists() else {
        "operation_id": backup_id, "configuration_revision": entry["configuration_revision"],
        "selection_sha256": _selection_binding(entry), "components": {}}
    require(not journal.get("abandoned_at"), "backup_abandoned", "This bundle was abandoned; select a new operation UUID.")
    require(journal.get("configuration_revision") == entry["configuration_revision"],
            "backup_operation_conflict", "The runtime revision changed; start a new bundle and retain this operation's evidence.")
    require(journal.get("selection_sha256") == _selection_binding(entry),
            "backup_operation_conflict", "The selected deployment changed; retain this bundle and start a new operation.")
    journal["components"]["database"] = database
    _write_private(host, path, journal)
    keys = _component(host, path, journal, "keys", lambda: archive_keys(host, entry), reconcile=reconcile)
    receipt = {"backup_id": backup_id, "pgbackrest_label": database["pgbackrest_label"],
               "instance_id": entry["profile"]["instance_id"], "database_point": database,
               "key_archive": keys, "configuration_revision": entry["configuration_revision"],
               "kind": journal.get("kind", "scheduled"), "fresh_at": database["completed_at"],
               "completed_at": now(), "status": "complete"}
    if _selection_binding(entry) is not None:
        require("coverage" in keys and "deployment_sha256" in keys,
                "backup_deployment_missing", "The encrypted archive lacks feature recovery coverage evidence.")
        coverage = copy.deepcopy(keys["coverage"])
        coverage.update(supported_components=["postgresql", "encrypted_configuration", "selected_deployment"],
                        complete_instance_coverage=not coverage["findings"])
        receipt.update(coverage=coverage, deployment_sha256=keys["deployment_sha256"])
    if restore_point:
        receipt["restore_point"] = restore_point
    _write_private(host, _receipt_path(host, entry, backup_id), receipt)
    _record(host, entry, "database", receipt)
    return receipt


def _run_bundle(host, entry, operation, kind, *, reconcile=False, database_label=None):
    complete = _receipt_path(host, entry, operation)
    if complete.exists():
        receipt = read_json(_private(host, complete))
        require(receipt.get("kind") == kind and bool(receipt.get("restore_point")) == (kind == "recovery"),
                "backup_operation_conflict", "This UUID belongs to another backup request.")
        _record(host, entry, "database", receipt)
        return receipt
    with _repository_lock(host), _attempt(host, entry):
        path = _operation_path(host, entry, operation)
        if not path.exists():
            _write_private(host, path, {"operation_id": operation, "kind": kind, "started_at": now(),
                "configuration_revision": entry["configuration_revision"],
                "selection_sha256": _selection_binding(entry), "components": {}})
        else:
            require(read_json(_private(host, path)).get("configuration_revision") == entry["configuration_revision"],
                    "backup_operation_conflict", "The runtime revision changed; preserve this operation and start a new bundle.")
        require(read_json(_private(host, path)).get("selection_sha256") == _selection_binding(entry),
                "backup_operation_conflict", "The selected deployment changed; preserve this operation and start a new bundle.")
        journal = _database_phase(host, path, operation, kind, reconcile=reconcile, database_label=database_label)
        point = None
        database = journal["components"]["database"]
        if kind == "recovery":
            point = "foundry_" + uuid.UUID(operation).hex
            def create_point():
                result = _admin(host, _cluster(host, host.read_registry()),
                                f"SELECT pg_create_restore_point('{point}');\nSELECT pg_switch_wal();\n")
                require(bool(result.stdout.strip()), "backup_restore_point_failed", "PostgreSQL did not confirm the named restore point.")
                _backrest(host, ["check"], timeout=300)
                return {"status": "complete", "completed_at": now(), "restore_point": point}
            # A repeated named point would make recovery ambiguous. Unknown WAL
            # publication remains unresolved; an operator must choose a new operation.
            named = _component(host, path, journal, "restore_point", create_point)
            database = {**database, "completed_at": named["completed_at"]}
        receipt = _complete(host, entry, operation, database, restore_point=point, reconcile=reconcile)
        _backrest(host, ["expire"], timeout=300)
        return receipt


def run_backup(host: Host, entry: dict, backup_id: str, kind: str = "full") -> dict:
    require(kind in ("full", "diff"), "backup_type_invalid", "Select a full or differential backup.")
    return _run_bundle(host, entry, backup_id, kind)


def initial_backup(host: Host, entry: dict) -> list[str]:
    """Complete the first deployment's backup without changing its outcome."""
    operation = None
    try:
        state = host.load_state(entry)
        value = {**entry.get("backup", {}), **state.get("backup", {})}
        if not value.get("destination_ref") or value.get("last_complete_id"):
            return []
        operation = value.get("initial_operation_id")
        if operation is None:
            operation = str(uuid.uuid4())
            value["initial_operation_id"] = operation
            state["backup"] = value
            host.save_state(entry, state)
        run_backup(host, entry, operation, "full")
        return []
    except Exception as error:  # nothing here may change a committed deploy's outcome
        # The deploy is already committed. Preserve the backup identity and
        # unknown outcome for explicit reconciliation, without retrying it here.
        try:
            _record(host, entry, "attempt", {"outcome": "unknown", "at": now(),
                "operation_id": operation,
                "error": error.code if isinstance(error, DeployError) else "backup_failed"})
        except (DeployError, OSError, ValueError):
            pass
        return ["backup_missing"]


def archive_migrated_release(host: Host, entry: dict) -> list[str]:
    """Archive the recovery material again after a deploy with a migration.

    Its recovery point was taken while the release before it ran, so that key archive names the earlier release.
    A recovery of the migrated database needs the new one. The next scheduled backup archives it too.
    """
    state = host.load_state(entry)
    recorded = {**entry.get("backup", {}), **state.get("backup", {})}.get("keys") or {}
    selected = entry["deployment_selection"]["admission"]["deployment_sha256"]
    if not (state.get("last_attempt") or {}).get("backup") or recorded.get("deployment_sha256") == selected:
        return []
    try:
        archive_keys(host, entry)
    except Exception:  # The release is public, so nothing here may change its outcome.
        return ["key_archive_outdated"]
    return []


def reconcile_backup(host: Host, entry: dict, operation: str, database_label=None) -> dict:
    path = _operation_path(host, entry, operation)
    journal = read_json(_private(host, path))
    if database_label == "--abandon":
        require(not _receipt_path(host, entry, operation).exists(), "backup_operation_conflict", "A completed bundle cannot be abandoned.")
        journal["abandoned_at"] = now()
        _write_private(host, path, journal)
        _record(host, entry, "attempt", {"outcome": "unknown", "operation_id": operation, "abandoned_at": journal["abandoned_at"]})
        return {"operation_id": operation, "status": "abandoned", "outcome": "unknown"}
    require(not journal.get("abandoned_at"), "backup_abandoned", "Select a new operation UUID; the abandoned outcome remains unknown.")
    if journal.get("schedule_operation"):
        raise DeployError("backup_schedule_reconcile", "Reconcile this bundle's parent scheduled operation.")
    return _run_bundle(host, entry, operation, journal["kind"], reconcile=True, database_label=database_label)


def recovery_point(host: Host, entry: dict, operation_id: str) -> dict:
    """Use a recent cluster backup, then create and archive a named WAL point."""
    return _run_bundle(host, entry, operation_id, "recovery")


def _admin(host, cluster, sql, *, socket=None, database="postgres", port=None):
    return host.run(["runuser", "-u", postgres.cluster_owner(), "--", "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1",
                     "-h", socket or cluster["socket_directory"], "-p", str(port or cluster["port"]),
                     "-U", postgres.cluster_owner(), "-d", database, "-f", "-"], input=sql, timeout=30)


def _recovery_limits(host, cluster):
    names = ("max_connections", "max_worker_processes", "max_wal_senders",
             "max_prepared_transactions", "max_locks_per_transaction")
    # Hot standby refuses replay when these limits are below the primary's.
    query = "SELECT json_build_object(" + ",".join("'" + name + "',current_setting('" + name + "')" for name in names) + ");\n"
    try:
        value = json.loads(_admin(host, cluster, query).stdout)
        require(set(value) == set(names) and all(str(value[name]).isdigit() and int(value[name]) <= 100000 for name in names),
                "backup_drill_limits", "Cannot determine the cluster's recovery resource limits.")
        return "".join(f"{name} = {postgres.recovery_limit(name, int(value[name]))}\n" for name in names)
    except (ValueError, TypeError):
        raise DeployError("backup_drill_limits", "Cannot determine the cluster's recovery resource limits.") from None


def _restore_target(value):
    """Canonicalize: PostgreSQL refuses forms such as 2026-11-02T07:55:00Z at startup."""
    require(isinstance(value, str) and re.fullmatch(
        r"[0-9]{4}-[0-9]{2}-[0-9]{2}[ T][0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?(?:Z|[+-][0-9]{2}(?::?[0-9]{2})?)", value),
        "backup_restore_target", "Use an explicit timestamp with timezone.")
    try:
        return datetime.fromisoformat(value).astimezone(timezone.utc).isoformat(sep=" ")
    except ValueError:
        raise DeployError("backup_restore_target", "Use an explicit timestamp with timezone.") from None


def _restore_configuration(host, directory, data, socket, limits, port=55433):
    configuration = (f"listen_addresses = ''\nport = {port}\nssl = off\n"
                     "hot_standby = on\ndefault_transaction_read_only = on\n"
                     "archive_mode = off\narchive_command = ''\nshared_preload_libraries = ''\n"
                     "shared_buffers = '32MB'\n"
                     f"unix_socket_directories = '{socket}'\nunix_socket_permissions = 0700\n")
    configuration += limits
    host.owned_write(directory / "postgresql.conf", configuration, mode=0o600, owner=postgres.cluster_owner(), group=postgres.cluster_owner())
    host.owned_write(directory / "pg_hba.conf", f"local all {postgres.cluster_owner()} peer\nlocal all all reject\n",
                     mode=0o600, owner=postgres.cluster_owner(), group=postgres.cluster_owner())
    # auto.conf contains pgBackRest's recovery settings. Retain only recovery
    # directives; application ALTER SYSTEM settings must not escape isolation.
    auto = check_path(data / "postgresql.auto.conf", "file")
    recovery = []
    for line in auto.read_text().splitlines():
        setting = line.split("=", 1)[0].strip()
        if setting in {"restore_command", "recovery_target", "recovery_target_name", "recovery_target_time",
                       "recovery_target_inclusive", "recovery_target_action", "recovery_target_timeline"}:
            recovery.append(line)
    require(any(line.strip().startswith("restore_command") for line in recovery),
            "backup_drill_invalid", "Restored cluster has no WAL recovery command.")
    host.owned_write(auto, "\n".join(recovery) + "\n", mode=0o600, owner=postgres.cluster_owner(), group=postgres.cluster_owner())


def restore_drill(host: Host, entry: dict, backup_id: str, *, target_time: str | None = None,
                  target_inclusive: bool = True, retain: bool = False) -> dict:
    """Replay into a new Unix-socket-only cluster; never expose live credentials.

    Optional time targets select a PITR point; `retain` keeps the drill cluster
    for inspection, as the PITR acceptance test does.
    Default recovery uses the pre-migration named point, or the backup's first
    consistent point. This proves database recovery, not domain invariants or
    age decryption (the server deliberately has no recovery identities).
    """
    receipt = read_json(_private(host, _receipt_path(host, entry, backup_id)))
    require(receipt.get("instance_id") == entry["profile"]["instance_id"]
            and receipt.get("status") == "complete"
            and re.fullmatch(BACKUP_LABEL, receipt.get("pgbackrest_label", "")),
            "backup_incomplete", "Only a completed backup for this instance can be restored.")
    require(type(target_inclusive) is bool and type(retain) is bool,
            "backup_restore_target", "Invalid restore target options.")
    if target_time is not None:
        target_time = _restore_target(target_time)
    registry = host.read_registry()
    cluster = _cluster(host, registry)
    intent = {"backup_id": backup_id, "target_time": target_time, "target_inclusive": target_inclusive, "retain": retain}
    drill_id = uuid.uuid5(uuid.UUID(backup_id), json.dumps(intent, sort_keys=True)).hex
    journal_path = _private_root(host, entry) / "drills" / (drill_id + ".json")
    directory = check_path(host.paths.p(f"{postgres.CLUSTER_HOME}/drills/" + drill_id), "directory")
    data, socket = directory / "data", directory / "socket"
    unit = "foundry-restore-" + drill_id + ".service"
    unit_path = check_path(host.paths.p("/etc/systemd/system/" + unit), "file")
    restore_unit = "foundry-restore-" + drill_id + "-prepare.service"
    restore_unit_path = check_path(host.paths.p("/etc/systemd/system/" + restore_unit), "file")
    if journal_path.exists():
        result = read_json(_private(host, journal_path))
        require(result.get("intent") == intent and result.get("data_path") == str(data) and result.get("unit") == unit,
                "backup_drill_conflict", "Drill identity or resource ownership differs.")
        if result["phase"] == "complete":
            _record(host, entry, "restore_drill", result)
            return result
    else:
        require(not directory.exists() and not unit_path.exists() and not restore_unit_path.exists(), "backup_drill_conflict", "Drill resources already exist without an intent.")
        result = {"intent": intent, "backup_id": backup_id, "drill_id": drill_id, "started_at": now(),
                  "unit": unit, "data_path": str(data), "socket_path": str(socket), "unit_path": str(unit_path),
                  "restore_unit": restore_unit, "restore_unit_path": str(restore_unit_path),
                  "phase": "allocating", "status": "running", "retained": True}
        _write_private(host, journal_path, result)
    start = time.monotonic()
    def save_phase(phase):
        result["phase"] = phase
        _write_private(host, journal_path, result)
    def cleanup():
        save_phase("cleanup_pending")
        _stop_drill(host, unit)
        _stop_drill(host, restore_unit)
        for path in (unit_path, restore_unit_path):
            if path.exists():
                path.unlink()
        host.run(["systemctl", "daemon-reload"])
        # A deleted unit must not leave a failed record behind.
        host.run(["systemctl", "reset-failed", unit, restore_unit], check=False)
        if directory.exists():
            shutil.rmtree(directory)
        result.update(status="complete", retained=False)
        save_phase("complete")
    if result["phase"] in ("verified", "cleanup_pending"):
        if retain:
            result.update(status="complete", retained=True)
            save_phase("complete")
        else:
            cleanup()
        _record(host, entry, "restore_drill", result)
        return result
    try:
        if result["phase"] == "restoring":
            # Only this journal's isolated restore target can be discarded. The
            # service must be gone before retrying an interrupted restore command.
            _stop_drill(host, unit)
            _stop_drill(host, restore_unit)
            for path in (data, directory / "tablespaces"):
                check_path(path, "directory")
                if path.exists():
                    shutil.rmtree(path)
            save_phase("allocating")
        if result["phase"] == "allocating":
            limits = _recovery_limits(host, cluster)
            selected = [item for item in _info(host) if item["label"] == receipt["pgbackrest_label"]]
            require(len(selected) == 1,
                    "backup_expired", "The selected database backup is no longer retained in the repository.")
            size = selected[0].get("info", {}).get("size")
            require(type(size) is int and size > 0, "backup_drill_size", "Repository metadata must provide the restored database size.")
            # The cluster account restores into it; implicit creation would be root-only.
            _cluster_owned_directory(host, f"{postgres.CLUSTER_HOME}/drills")
            require(shutil.disk_usage(directory.parent).free >= size * 2 + 256 * 1024 * 1024,
                    "backup_space", "Insufficient space for an isolated restore and WAL replay.")
            directory.mkdir(parents=True, mode=0o700, exist_ok=True)
            socket.mkdir(mode=0o700, exist_ok=True)
            if host.paths.root == Path("/"):
                for path in (directory, socket):
                    shutil.chown(path, user=postgres.cluster_owner(), group=postgres.cluster_owner())
        if result["phase"] == "allocating":
            options = ["--pg1-path=" + str(data), "--set=" + receipt["pgbackrest_label"],
                       "--target-action=pause", "--archive-mode=off", "--tablespace-map-all=" + str(directory / "tablespaces")]
            if target_time is not None:
                options += ["--type=time", "--target=" + target_time]
                if not target_inclusive:
                    options.append("--target-exclusive")
            elif receipt.get("restore_point"):
                require(re.fullmatch(r"foundry_[a-f0-9]{32}", receipt["restore_point"]),
                        "backup_restore_target", "Invalid named restore point.")
                options += ["--type=name", "--target=" + receipt["restore_point"]]
            else:
                options += ["--type=immediate"]
            save_phase("restoring")
            _restore_database(host, restore_unit, restore_unit_path, options)
            # Use a fresh configuration, not the restored cluster's includes, HBA,
            # preload libraries, archive command, listener or replication slots.
            _restore_configuration(host, directory, data, socket, limits)
            service = ("# Foundry isolated PITR drill\n[Unit]\nDescription=Foundry isolated PITR drill\n"
                       f"[Service]\nType=simple\nUser={postgres.cluster_owner()}\nGroup={postgres.cluster_owner()}\nUMask=0077\n"
                       f"ExecStart=/usr/lib/postgresql/{cluster['major']}/bin/postgres -D {data} "
                       f"-c config_file={directory}/postgresql.conf -c hba_file={directory}/pg_hba.conf\n"
                       # Only the postmaster may receive this. PostgreSQL 18 paused in recovery shuts
                       # down abnormally when SIGINT also reaches the checkpointer.
                       "KillSignal=SIGINT\nKillMode=mixed\nTimeoutStopSec=120\nRestart=no\n")
            host.owned_write(unit_path, service)
            save_phase("start_pending")
        host.run(["systemctl", "daemon-reload"])
        # systemd start is idempotent: reattach to a start whose acknowledgement
        # was lost, using the identity persisted before allocation.
        host.run(["systemctl", "start", unit])
        save_phase("started")
        deadline = time.monotonic() + DRILL_REPLAY_SECONDS
        while True:
            try:
                probe = _admin(host, cluster, "SELECT pg_is_in_recovery() AND pg_is_wal_replay_paused();\n",
                               socket=str(socket), port=55433)
                if probe.stdout.strip() == "t":
                    break
            except DeployError:
                pass
            # PostgreSQL exits on a refused setting or unreachable target: not slow replay.
            require(host.run(["systemctl", "is-failed", "--quiet", unit], check=False).returncode != 0,
                    "backup_drill_failed", "The drill's PostgreSQL exited; inspect its service journal.")
            require(time.monotonic() < deadline, "backup_drill_target_unreached", "PITR did not reach and pause at the selected target within the drill deadline.")
            time.sleep(0.5)
        verify = _admin(host, cluster, "SELECT current_database();\nSELECT count(*) FROM pg_catalog.pg_class;\n",
                        socket=str(socket), port=55433, database=entry["allocations"]["database"])
        rows = verify.stdout.strip().splitlines()
        require(len(rows) == 2 and rows[0] == entry["allocations"]["database"] and rows[1].isdigit() and int(rows[1]) > 0,
                "backup_drill_verification", "The isolated database did not pass catalog verification.")
        result.update(status="complete", completed_at=now(), elapsed_seconds=round(time.monotonic() - start, 3),
                      verification={"recovery_paused_at_target": True, "database_catalog": True,
                                    "key_decryption": "operator_required", "domain_invariants": "application_required",
                                    "custom_services_started": False, "network_listeners": False,
                                    "complete_instance_coverage": False},
                      retained=retain,
                      postgres={"host": str(socket), "port": 55433, "user": postgres.cluster_owner(),
                                "database": entry["allocations"]["database"], "sslmode": "disable"})
        copies = [state for state in receipt.get("coverage", {}).get("service_state", ()) if "ordinal" in state]
        if copies:
            result["verification"]["service_state"] = [{**state, "restored": False} for state in copies]
        save_phase("verified")
        if retain:
            save_phase("complete")
        else:
            cleanup()
        return result
    except BaseException:
        result.update(status="failed", retained=True)
        _write_private(host, journal_path, result)
        # Preserve the phase and owned paths even if proving exit fails.
        _stop_drill(host, unit)
        _stop_drill(host, restore_unit)
        raise
    finally:
        result.setdefault("elapsed_seconds", round(time.monotonic() - start, 3))
        _write_private(host, journal_path, result)
        _record(host, entry, "restore_drill", result)


def _restore_database(host, unit, path, options, *, retain=False):
    arguments = ["/usr/bin/pgbackrest", "--config=" + str(host.paths.p(CONFIG)), "--stanza=" + STANZA, *options, "restore"]
    command = " ".join(json.dumps(value.replace("%", "%%").replace("$", "$$")) for value in arguments)
    service = ("# Foundry isolated PITR restore\n[Unit]\nDescription=Foundry isolated PITR restore\n"
               f"[Service]\nType=oneshot\nRemainAfterExit=yes\nUser={postgres.cluster_owner()}\n"
               f"Group={postgres.cluster_owner()}\nUMask=0077\nExecStart={command}\n"
               "KillMode=control-group\nTimeoutStartSec=1800\nTimeoutStopSec=120\n")
    _owned_public(host, path, service, "# Foundry isolated PITR restore")
    host.run(["systemctl", "daemon-reload"])
    if retain:
        observed = host.run(["systemctl", "show", unit, "--property=ActiveState,ExecMainStartTimestampMonotonic"])
        fields = dict(line.split("=", 1) for line in observed.stdout.splitlines() if "=" in line)
        data = Path(next(value.split("=", 1)[1] for value in options if value.startswith("--pg1-path=")))
        if fields.get("ActiveState") not in ("active", "activating"):
            require(fields.get("ActiveState") == "inactive"
                    and fields.get("ExecMainStartTimestampMonotonic") == "0" and not data.exists(),
                    "recovery_restore_unknown", "Restore outcome is unknown; inspect its journal and recreate the target rather than retrying restore.")
            host.run(["systemctl", "start", "--no-block", unit])
    else:
        host.run(["systemctl", "start", "--no-block", unit])
    deadline = time.monotonic() + 1800
    while True:
        result = host.run(["systemctl", "show", unit, "--property=ActiveState,SubState,Result,ExecMainStatus"])
        fields = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
        if fields.get("ActiveState") == "active" and fields.get("SubState") == "exited":
            require(fields.get("Result") == "success" and fields.get("ExecMainStatus") == "0",
                    "backup_drill_restore_failed", "The isolated restore command failed.")
            if not retain:
                _stop_drill(host, unit)
            return
        require(fields.get("ActiveState") != "failed", "backup_drill_restore_failed", "The isolated restore command failed.")
        require(fields.get("ActiveState") in ("activating", "inactive") and time.monotonic() < deadline,
                "backup_drill_restore_failed", "The isolated restore did not complete within its deadline.")
        time.sleep(.5)


def _stop_drill(host, unit):
    host.run(["systemctl", "stop", unit], timeout=150, check=False)
    observed = host.run(["systemctl", "show", unit, "--property=LoadState,ActiveState,MainPID,ControlGroup"], check=False)
    fields = dict(line.split("=", 1) for line in observed.stdout.splitlines() if "=" in line)
    require(fields.get("MainPID") == "0" and fields.get("ActiveState") in ("inactive", "failed"),
            "backup_drill_cleanup_pending", "Drill process exit is unproven; retain private resources.")
    group = fields.get("ControlGroup")
    require(group is not None, "backup_drill_cleanup_pending", "Drill cgroup ownership is unknown.")
    if group:
        require(group.startswith("/") and ".." not in Path(group).parts and Path(group).name == unit,
                "backup_drill_cleanup_pending", "Unexpected drill cgroup identity.")
        root = check_path(host.paths.p("/sys/fs/cgroup" + group), "directory")
        if root.exists():
            for processes in root.rglob("cgroup.procs"):
                require(not check_path(processes, "file").read_text().strip(),
                        "backup_drill_cleanup_pending", "Drill cgroup still contains processes.")


def _cleanup_stale_candidates(host, directory):
    """Remove owned published/staged candidate configs without blocking on other entries."""
    allowed_uids = None
    if host.paths.root == Path("/"):
        try:
            allowed_uids = {0, pwd.getpwnam(postgres.cluster_owner()).pw_uid}
        except KeyError:
            return
    try:
        entries = list(directory.iterdir())
    except OSError:
        return
    for item in entries:
        if not CANDIDATE_CONFIG.fullmatch(item.name):
            continue
        try:
            info = item.lstat()
        except OSError:
            continue
        if (not stat.S_ISREG(info.st_mode)
                or info.st_mode & 0o077
                or (allowed_uids is not None and info.st_uid not in allowed_uids)):
            continue
        try:
            item.unlink()
        except OSError:
            continue


def _refuse_not_empty(repository):
    raise DeployError(
        "backup_repository_not_empty",
        f"Backup repository bucket {repository['bucket']} path {REPO_PATH} is not empty; "
        "supply an empty bucket; if the path holds a previous server's backups, recover them onto a new empty server.",
    )


def _require_empty_or_owned_repository(host, cluster, repository, *, allow_own_stanza=False):
    """Prove REPO_PATH holds no objects, or holds a stanza readable with this host's saved passphrase."""
    directory = check_path(host.paths.p(CONFIG_DIR), "directory")
    _cluster_owned_directory(host, CONFIG_DIR)
    _configuration_path(host)
    _cleanup_stale_candidates(host, directory)
    candidate = directory / ("bootstrap-" + uuid.uuid4().hex + ".conf")
    # Placeholder cipher_pass satisfies config syntax for listing; own-stanza proof uses the saved passphrase.
    config_repository = repository if allow_own_stanza else {**repository, "cipher_pass": "0" * 43}
    try:
        host.owned_write(candidate, _configuration(host, cluster, config_repository), mode=0o600,
                         owner=postgres.cluster_owner(), group=postgres.cluster_owner())
        if not _repository_entries(host, config=candidate):
            return
        if allow_own_stanza:
            try:
                _info(host, config=candidate, allow_missing=False)
                return
            except (DeployError, OSError):
                pass
        _refuse_not_empty(repository)
    finally:
        if candidate.exists():
            candidate.unlink()


def _bootstrap_repository_unused(host, registry, cluster, existing, corrected):
    """Require both untouched local history and an empty readable repository."""
    for item in registry["instances"].values():
        if "backup" in item["provisioning"]["completed_steps"]:
            return False
        for evidence in (item.get("backup", {}), host.load_state(item).get("backup", {})):
            if not isinstance(evidence, dict) or any(evidence.get(key) for key in (
                    "last_complete_id", "last_complete_at", "last_attempt_outcome", "database", "attempt", "keys", "restore_drill")):
                return False
        private = check_path(host.paths.p(instance_paths(item["name"])["private"]) / "backups", "directory")
        if private.exists() and any(private.iterdir()):
            return False  # Completed, unresolved and abandoned operations all retain evidence.
    operations = check_path(host.paths.p("/etc/foundry/backup/operations"), "directory")
    if operations.exists() and any(operations.iterdir()):
        return False
    # Use corrected credentials without selecting them for the live WAL archiver.
    # If the destination changes, the old destination must also be provably empty.
    destination_changed = any(existing[key] != corrected[key] for key in ("endpoint", "region", "bucket"))
    repositories = [existing, corrected] if destination_changed else [corrected]
    directory = check_path(host.paths.p(CONFIG_DIR), "directory")
    if not directory.exists():
        return False  # No safe pgBackRest control directory: preserve ambiguous partial state.
    candidate = directory / ("bootstrap-" + uuid.uuid4().hex + ".conf")
    try:
        _cluster_owned_directory(host, CONFIG_DIR)
        _configuration_path(host)
        _cleanup_stale_candidates(host, directory)
        for repository in repositories:
            host.owned_write(candidate, _configuration(host, cluster, repository), mode=0o600,
                             owner=postgres.cluster_owner(), group=postgres.cluster_owner())
            if destination_changed and repository is corrected and _repository_entries(host, config=candidate):
                _refuse_not_empty(corrected)
            if _info(host, config=candidate, allow_missing=True):
                return False
        return True
    except (DeployError, OSError) as error:
        if isinstance(error, DeployError) and error.code == "backup_repository_not_empty":
            raise
        return False  # Authentication, missing metadata and inspection failures do not prove emptiness.
    finally:
        if candidate.exists():
            candidate.unlink()


def _stage_settings(host, registry, entry, cluster, *, on_first_create=None):
    intake = read_json(_private(host, host.paths.instance_config(entry["name"]) / "bootstrap-secrets.json"))
    require(intake.get("instance_id") == entry["profile"]["instance_id"], "backup_ownership", "Private backup intake belongs to another instance.")
    repository = intake.get("backup_s3")
    _repository(repository)
    recipients = _recipients(intake.get("age_recipients"))
    record = {"instance_id": entry["profile"]["instance_id"], "age_recipients": recipients}
    existing_instance = _instance_settings_path(host, entry)
    previous_instance = _settings(host, entry) if existing_instance.exists() else None
    instance_changed = previous_instance is not None and previous_instance != record
    path = host.paths.p(REPOSITORY)
    existing = _repository_settings(host) if path.exists() else None
    if existing is not None:
        require(existing.get("host_id") == registry["host_id"]
                and existing.get("cluster_token") == cluster["ownership_token"],
                "backup_repository_conflict", "All instances on the Foundry cluster must reuse its existing backup repository and encryption key.")
        repository_changed = any(existing.get(key) != value for key, value in repository.items())
        if repository_changed or instance_changed:
            require(_bootstrap_repository_unused(host, registry, cluster, existing, {**existing, **repository}),
                    "backup_configuration_conflict" if instance_changed else "backup_repository_conflict",
                    "Backup settings have completed or uncertain use; use an explicit reviewed rotation or recovery operation.")
        if repository_changed:
            _write_private(host, path, {**existing, **repository})
    else:
        require(not instance_changed, "backup_configuration_conflict", "Restore the repository before changing backup settings.")
        require(not host.paths.p(CONFIG).exists() and not registry.get("shared", {}).get("backup"),
                "backup_repository_missing", "Restore the existing repository credentials and encryption key; never generate a replacement.")
        if on_first_create is not None:
            on_first_create(repository)
        _write_private(host, path, {**repository, "cipher_pass": secrets.token_urlsafe(48),
                                    "host_id": registry["host_id"], "cluster_token": cluster["ownership_token"]})
    _write_private(host, existing_instance, record)


def shared_access(host, registry, entry, *, repository=None, values=None):
    """Ways from this instance to the backups, with its selected or other values and with the installed or another key."""
    if not keeps_real_data(registry, entry) or not host.paths.p(REPOSITORY).exists():
        return []
    if values is None:
        values, _ = runtime_config.read_runtime_environment(host, entry)
    storage = runtime_storage(values, lambda value: runtime_config._read_value_file(host, entry, value))
    return shared_backup_access(repository or _repository_settings(host), storage)


def refuse_shared_access(host, registry, entry, values, updated):
    """Refuse a configuration that opens a way to the backups. The report names one that is open already."""
    found = shared_access(host, registry, entry, values=updated)
    known = {code for code, _ in shared_access(host, registry, entry, values=values)} if found else ()
    for code, detail in found:
        require(code in known, code, detail)


def _recoverable(entry):
    """Whether there is something to archive. A feature instance has nothing before its first release."""
    return not is_feature(entry) or "deployment_selection" in entry


def rotate_keys(host, registry, entry, repository):
    """Replace only shared repository access keys; never move or rekey backups."""
    from runtime_config import update_bootstrap_secrets
    fields = {"endpoint", "region", "bucket", "access_key_id", "secret_access_key"}
    require(isinstance(repository, dict) and set(repository) == fields,
            "backup_configuration_invalid", "Supply the existing destination and both replacement backup keys.")
    for value in repository.values():
        _line(value)
    repository = normalize_backup_repository(repository)
    _repository(repository)
    cluster = _cluster(host, registry)
    _settings(host, entry)
    with _repository_lock(host):
        prior = _repository_settings(host)
        normalized = normalize_backup_repository(prior)
        require(all(repository[key] == normalized[key] for key in ("endpoint", "region", "bucket")),
                "backup_destination_conflict", "Key rotation cannot change the backup endpoint, region or bucket.")
        require(prior.get("host_id") == registry["host_id"] and prior.get("cluster_token") == cluster["ownership_token"],
                "backup_ownership", "The backup repository belongs to another host or cluster.")
        for item in registry["instances"].values():
            try:
                found = shared_access(host, registry, item, repository=repository)
            except (DeployError, OSError, ValueError):
                continue  # Unreadable settings of one instance must not keep an old key in use. The report names them.
            for code, detail in found:
                require(code != "backup_key_shared", code, item["name"] + ": " + detail)  # The bucket cannot change here.
        updated = {**prior, **{key: repository[key] for key in ("access_key_id", "secret_access_key")}}
        configured = [item for item in registry["instances"].values() if _instance_settings_path(host, item).exists()]
        affected = [item for item in registry["instances"].values()
                    if item in configured or (host.paths.instance_config(item["name"]) / "bootstrap-secrets.json").exists()]
        path = _configuration_path(host)
        original = path.read_text()
        if not {f"repo1-s3-key={prior['access_key_id']}", f"repo1-s3-key-secret={prior['secret_access_key']}"} <= set(original.splitlines()):
            original = _configuration(host, cluster, prior)  # An interrupted replacement left a key that was never proven.
        try:
            _install_configuration(host, cluster, updated)
            _backrest(host, ["check"], timeout=300)
            _write_private(host, host.paths.p(REPOSITORY), updated)
            update_bootstrap_secrets(host, affected, {"backup_s3": repository})
        except (DeployError, OSError):
            _write_private(host, host.paths.p(REPOSITORY), prior)
            host.owned_write(path, original, mode=0o600,
                             owner=postgres.cluster_owner(), group=postgres.cluster_owner())
            raise DeployError("backup_keys_rotation_failed", "Backup key verification or publication failed; previous settings were restored.") from None
        # The new key is in use for the whole server, so one instance must not keep the others from their archive.
        archives, failed = {}, []
        for item in filter(_recoverable, configured):
            try:
                archives[item["profile"]["instance_id"]] = archive_keys(host, item)
            except (DeployError, OSError, ValueError):
                failed.append(item["name"])
        host.journal(registry)
        require(not failed, "backup_keys_archive_failed", "Backup keys were replaced; recovery archive refresh is incomplete for "
                + ", ".join(sorted(failed)) + ". Inspect ACTION=status before retrying.")
        return {"ok": True, "key_archives": archives}


def rotate_recipients(host, registry, entry, recipients):
    from runtime_config import update_bootstrap_secrets
    recipients = _recipients(recipients)
    with _repository_lock(host):
        prior = _settings(host, entry)
        path = _instance_settings_path(host, entry)
        try:
            _write_private(host, path, {**prior, "age_recipients": recipients})
            update_bootstrap_secrets(host, [entry], {"age_recipients": recipients})
        except (DeployError, OSError):
            _write_private(host, path, prior)
            raise
        result = {"ok": True}
        try:
            if _recoverable(entry):
                result["key_archive"] = archive_keys(host, entry)
        except (DeployError, OSError, ValueError):
            raise DeployError("backup_recipients_archive_failed", "Recipients were replaced; the fresh archive is incomplete. Inspect ACTION=status before retrying.") from None
        host.journal(registry, entry)
        return result


def _configuration(host, cluster, repository, *, work=None):
    endpoint = _repository(repository)
    require(endpoint.scheme == "https", "backup_repository_tls_required",
            "The WAL repository requires HTTPS; give the MinIO fixture a trusted TLS endpoint.")
    port = endpoint.port or 443
    return ("# Foundry owned pgBackRest repository\n[global]\n"
            f"repo1-type=s3\nrepo1-path={REPO_PATH}\n"
            f"repo1-s3-endpoint={endpoint.hostname}\nrepo1-storage-port={port}\n"
            "repo1-storage-verify-tls=y\n"
            f"repo1-s3-bucket={repository['bucket']}\nrepo1-s3-region={repository['region']}\n"
            f"repo1-s3-uri-style={repository.get('uri_style', 'path')}\n"
            "repo1-cipher-type=aes-256-cbc\n"
            f"repo1-s3-key={repository['access_key_id']}\nrepo1-s3-key-secret={repository['secret_access_key']}\n"
            f"repo1-cipher-pass={repository['cipher_pass']}\n"
            "repo1-retention-full-type=time\n"
            f"repo1-retention-full={BACKUP_POLICY['full_retention_days']}\n"
            "repo1-retention-archive-type=full\n"
            "log-level-console=error\nlog-level-file=off\nstart-fast=y\narchive-timeout=120\n"
            f"lock-path={Path(work) / 'lock' if work is not None else host.paths.p(WORK + '/lock')}\n"
            f"spool-path={Path(work) / 'spool' if work is not None else host.paths.p(WORK + '/spool')}\n"
            f"[{STANZA}]\npg1-path={cluster['data_path']}\npg1-port={cluster['port']}\n"
            f"pg1-socket-path={cluster['socket_directory']}\npg1-user={postgres.cluster_owner()}\n")


def _owned_public(host, path, content, marker, mode=0o644):
    path = check_path(path, "file")
    if path.exists():
        info = path.stat()
        require(path.read_text().startswith(marker) and not info.st_mode & 0o022
                and (info.st_uid == 0 or host.paths.root != Path("/")),
                "backup_resource_conflict", "An existing backup control file has no matching Foundry ownership marker.")
    return host.owned_write(path, content, mode=mode)


def _install_timers(host, registry):
    require_writable(host)
    script = registry["tools"]["active_path"] + "/lib/backup.py"
    template = Path(__file__).resolve().parents[1] / "server/templates"
    timers = []
    for task, calendar, identity in (("full", "Sun *-*-* 02:00:00 UTC", "cluster"),
                                     ("diff", "*-*-* 05:00:00 UTC", "cluster")):
        name = "foundry-backup-" + task + "-" + identity
        values = {"@TASK@": task, "@IDENTITY@": identity, "@SCRIPT@": script, "@CALENDAR@": calendar,
                  "@JITTER_SECONDS@": str(BACKUP_JITTER_SECONDS)}
        for suffix in ("service", "timer"):
            content = (template / ("foundry-backup." + suffix)).read_text()
            for token, value in values.items():
                content = content.replace(token, value)
            _owned_public(host, host.paths.p("/etc/systemd/system/" + name + "." + suffix),
                                     content, "# Foundry owned backup")
        timers.append(name + ".timer")
    host.run(["systemctl", "daemon-reload"])
    for timer in timers:
        service = timer.removesuffix(".timer") + ".service"
        command = host.run(["systemctl", "show", service, "--property=ExecStart", "--value"])
        task, identity = service.removeprefix("foundry-backup-").removesuffix(".service").split("-", 1)
        require(f"/usr/bin/python3 -I {script} scheduled {task} {identity}" in command.stdout,
                "backup_rebind_failed", "The loaded backup service does not select the registered bundle.")
        timer_unit = host.run(["systemctl", "show", timer, "--property=Unit", "--value"])
        require(timer_unit.stdout.strip() == service, "backup_rebind_failed", "The backup timer selects an unexpected service.")
        host.run(["systemctl", "enable", "--now", timer])
        require(host.run(["systemctl", "is-enabled", timer], check=False).returncode == 0
                and host.run(["systemctl", "is-active", timer], check=False).returncode == 0,
                "backup_timer_failed", "Foundry backup timer is not enabled and active.")



def _cluster_owned_directory(host, path):
    """Create or verify a private directory owned by the dedicated cluster account."""
    directory = check_path(host.paths.p(path), "directory")
    if directory.exists():
        require(not directory.stat().st_mode & 0o077
                and (host.paths.root != Path("/") or directory.stat().st_uid == pwd.getpwnam(postgres.cluster_owner()).pw_uid),
                "backup_resource_conflict", "A pgBackRest directory has unexpected ownership or permissions.")
        return
    require(directory.parent.is_dir(), "backup_resource_conflict", "A pgBackRest directory parent is missing.")
    directory.mkdir(mode=0o700)
    if host.paths.root == Path("/"):
        shutil.chown(directory, user=postgres.cluster_owner(), group=postgres.cluster_owner())

def _configuration_path(host):
    path = check_path(host.paths.p(CONFIG), "file")
    if path.exists():
        require(path.read_text().startswith("# Foundry owned pgBackRest") and not path.stat().st_mode & 0o022,
                "backup_resource_conflict", "The repository config is not Foundry-owned.")
        require(host.paths.root != Path("/") or path.stat().st_uid in (0, pwd.getpwnam(postgres.cluster_owner()).pw_uid),
                "backup_resource_conflict", "The repository config has an unexpected owner.")
    return path


def _install_configuration(host, cluster, repository=None):
    path = _configuration_path(host)
    host.owned_write(path, _configuration(host, cluster, repository if repository is not None else _repository_settings(host)), mode=0o600,
                     owner=postgres.cluster_owner(), group=postgres.cluster_owner())


def _archive_command():
    # pgBackRest's own check requires PostgreSQL to call it directly; the cluster
    # already runs as the dedicated account that owns the private config.
    return f"/usr/bin/pgbackrest --config={CONFIG} --stanza={STANZA} archive-push %p"


def rebind(host, registry):
    """Converge every privileged entrypoint before an upgrade can complete."""
    require_writable(host)
    if not registry.get("shared", {}).get("backup"):
        return
    cluster = _cluster(host, registry)
    _install_configuration(host, cluster)
    plan = postgres.cluster_settings(host, registry)
    plan["archive_command"] = _archive_command()
    postgres.prepare(host, registry, shared_service_plan=plan)
    observed = _admin(host, cluster, "SHOW archive_command;\n").stdout.strip()
    require(observed == plan["archive_command"], "backup_rebind_failed", "The live WAL command is not the Foundry pgBackRest command.")
    observed = _admin(host, cluster, "SHOW archive_timeout;\n").stdout.strip()
    require(observed == postgres.ARCHIVE_TIMEOUT, "backup_rebind_failed", "The live WAL archive timeout differs from its plan.")
    _install_timers(host, registry)
    _backrest(host, ["check"], timeout=300)
    registry["shared"]["backup"] = {"stanza": STANZA, "pgbackrest_config": CONFIG, "owner": "foundry",
                                     "retention_full_type": "time", "retention_full_days": BACKUP_POLICY["full_retention_days"]}
    for entry in registry["instances"].values():
        if _instance_settings_path(host, entry).exists():
            _record(host, entry, "policy", dict(BACKUP_POLICY))
    host.write_registry(registry)


def configure(host: Host, registry: dict, entry: dict) -> None:
    """Install private repository config and directly owned WAL/schedule commands."""
    require_writable(host)
    cluster = _cluster(host, registry)
    with _repository_lock(host):
        config_dir = check_path(host.paths.p(CONFIG_DIR), "directory")
        if config_dir.exists():
            _cluster_owned_directory(host, CONFIG_DIR)
            _configuration_path(host)
            _cleanup_stale_candidates(host, config_dir)
        prepared, verified = False, False
        def prepare_tools():
            nonlocal prepared
            if prepared:
                return
            packages.install_missing(host, ["pgbackrest", "age", "rclone"])
            for path in (CONFIG_DIR, WORK):
                _cluster_owned_directory(host, path)
            prepared = True
        def ensure_empty_destination(repository):
            nonlocal verified
            prepare_tools()
            _require_empty_or_owned_repository(host, cluster, repository)
            verified = True
        # Until registry["shared"]["backup"] exists, list REPO_PATH before stanza-create
        # and accept non-empty paths only when readable with this host's saved passphrase.
        _stage_settings(host, registry, entry, cluster, on_first_create=ensure_empty_destination)
        prepare_tools()
        if not verified and not registry.get("shared", {}).get("backup"):
            _require_empty_or_owned_repository(host, cluster, _repository_settings(host), allow_own_stanza=True)
        _install_configuration(host, cluster)
        _backrest(host, ["stanza-create"], timeout=300)
        registry["shared"]["backup"] = {"owner": "foundry"}
        rebind(host, registry)
        entry["backup"].update(destination_ref=CONFIG, policy=dict(BACKUP_POLICY))
        host.journal(registry, entry)


def _schedule_path(host, operation):
    require(valid_uuid(operation), "backup_id_invalid", "Select a scheduled operation UUID.")
    return host.paths.p("/etc/foundry/backup/operations/" + operation + ".json")


def _scheduled_bundle(host, registry, operation, kind, *, reconcile=False, database_label=None):
    path = _schedule_path(host, operation)
    journal = _database_phase(host, path, operation, kind, reconcile=reconcile, database_label=database_label)
    if "instances" not in journal:
        journal["instances"] = {identity: str(uuid.uuid4()) for identity, entry in registry["instances"].items()
                                if _instance_settings_path(host, entry).exists()}
        _write_private(host, path, journal)
    failed = False
    for identity, bundle_id in journal["instances"].items():
        entry = registry["instances"][identity]
        with host.lock(identity):
            try:
                with _attempt(host, entry):
                    if not _receipt_path(host, entry, bundle_id).exists():
                        # Bind the child to its parent for explicit reconciliation.
                        child = _operation_path(host, entry, bundle_id)
                        if not child.exists():
                            _write_private(host, child, {"operation_id": bundle_id, "schedule_operation": operation,
                                "configuration_revision": entry["configuration_revision"],
                                "selection_sha256": _selection_binding(entry), "components": {}})
                        _complete(host, entry, bundle_id, journal["components"]["database"], reconcile=reconcile)
                    else:
                        _record(host, entry, "database", read_json(_private(host, _receipt_path(host, entry, bundle_id))))
            except (DeployError, OSError):
                failed = True
            host.journal(registry, entry)
    # Expiration is cluster-wide and time-based, independent of bundle counts.
    _backrest(host, ["expire"], timeout=300)
    journal.update(status="incomplete" if failed else "complete", updated_at=now())
    _write_private(host, path, journal)
    require(not failed, "backup_bundle_incomplete", "One or more instance bundles need explicit reconciliation; later schedules remain enabled.")


def reconcile_scheduled(host, operation, database_label=None):
    with host.lock("host"), _repository_lock(host):
        registry = host.read_registry()
        journal = read_json(_private(host, _schedule_path(host, operation)))
        if database_label == "--abandon":
            require(journal.get("status") != "complete", "backup_operation_conflict", "A completed schedule cannot be abandoned.")
            journal["abandoned_at"] = now()
            _write_private(host, _schedule_path(host, operation), journal)
            return
        _scheduled_bundle(host, registry, operation, journal["kind"], reconcile=True, database_label=database_label)


def _scheduled(host, task, identity):
    require(task in ("full", "diff") and identity == "cluster",
            "backup_schedule_invalid", "Unknown Foundry backup schedule.")
    with host.lock("host"):
        registry = host.read_registry()
        _cluster(host, registry)
        with _repository_lock(host):
            # Every calendar invocation gets its own identity. Unresolved older
            # operations retain their evidence and never disable this schedule.
            _scheduled_bundle(host, registry, str(uuid.uuid4()), task)


def _main(arguments):
    host = Host()
    require_writable(host)
    if len(arguments) == 3 and arguments[0] == "scheduled":
        require(os.geteuid() == 0, "root_required", "Backup control operations require root.")
        _scheduled(host, arguments[1], arguments[2])
    elif len(arguments) in (2, 3) and arguments[0] == "reconcile-scheduled":
        require(os.geteuid() == 0, "root_required", "Backup control operations require root.")
        reconcile_scheduled(host, arguments[1], arguments[2] if len(arguments) == 3 else None)
    elif len(arguments) in (3, 4) and arguments[0] == "reconcile":
        require(os.geteuid() == 0, "root_required", "Backup control operations require root.")
        identity, operation = arguments[1:3]
        require(valid_uuid(identity), "backup_id_invalid", "Select an instance UUID.")
        with host.lock("host"), host.lock(identity):
            registry = host.read_registry()
            require(identity in registry["instances"], "backup_ownership", "Unknown backup instance.")
            entry = registry["instances"][identity]
            reconcile_backup(host, entry, operation, arguments[3] if len(arguments) == 4 else None)
            host.journal(registry, entry)
    else:
        raise DeployError("backup_command_invalid", "Unknown backup control operation.")


if __name__ == "__main__":
    try:
        _main(sys.argv[1:])
    except (DeployError, OSError, ValueError, KeyError, configparser.Error):
        # WAL archiver/systemd diagnostics must never print private command
        # output, config, exception reprs or request payloads.
        sys.stderr.write("Foundry backup operation failed; inspect private configuration and operation state.\n")
        sys.exit(1)
